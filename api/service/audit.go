package service

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

type AuditService struct {
}

// Audit reference caps, in bytes. They match the model column sizes. A value
// is rejected, never truncated.
const (
	AuditNonceMaxBytes        = 128
	AuditConnAuditRefMaxBytes = 128
)

// ErrAuditRefInvalid rejects a client audit reference (nonce or
// conn_audit_ref) that is over its cap or contains a byte outside printable
// ASCII, or a negative connection id. Its text never includes the submitted
// value.
var ErrAuditRefInvalid = errors.New("audit reference invalid")

// ErrAuditNoMatch means a close/update event matched no open audit row. The
// HTTP boundary maps it to 404: a 4xx is final for the stock client, so it
// stops retrying an event that can never apply.
var ErrAuditNoMatch = errors.New("audit: no matching row")

// ErrAuditAmbiguous means a close/update event matched more than one open row.
// Nothing is written; the HTTP boundary maps it to 409.
var ErrAuditAmbiguous = errors.New("audit: ambiguous match")

// ValidateAuditConnId rejects a negative connection id. Zero means the client
// sent none and stays valid.
func ValidateAuditConnId(connId int64) error {
	if connId < 0 {
		return fmt.Errorf("%w: conn_id is negative", ErrAuditRefInvalid)
	}
	return nil
}

// ValidateAuditRefs bounds the optional client event references. Both may be
// empty; a present value is printable ASCII (0x20..0x7e) up to its cap, which
// excludes NUL and every other control character.
func ValidateAuditRefs(nonce, connAuditRef string) error {
	for _, field := range []struct {
		name  string
		value string
		max   int
	}{
		{"nonce", nonce, AuditNonceMaxBytes},
		{"conn_audit_ref", connAuditRef, AuditConnAuditRefMaxBytes},
	} {
		if len(field.value) > field.max {
			return fmt.Errorf("%w: %s exceeds %d bytes", ErrAuditRefInvalid, field.name, field.max)
		}
		for i := 0; i < len(field.value); i++ {
			if b := field.value[i]; b < 0x20 || b > 0x7e {
				return fmt.Errorf("%w: %s contains an unsupported character", ErrAuditRefInvalid, field.name)
			}
		}
	}
	return nil
}

// auditGuid returns the stored registration GUID or the empty string for an
// uncorrelated row. A NULL GUID is never treated as a wildcard.
func auditGuid(guid *string) string {
	if guid == nil {
		return ""
	}
	return *guid
}

// auditConnDedupKey is the stable identity of one client connection event:
// registration GUID, connection id and nonce. It is NULL when the event has no
// stable key, so no deduplication is claimed for it.
func auditConnDedupKey(guid *string, connId int64, nonce string) *string {
	registration := auditGuid(guid)
	if registration == "" || nonce == "" {
		return nil
	}
	key := registration + ":" + strconv.FormatInt(connId, 10) + ":" + nonce
	return &key
}

// auditFileDedupKey is the stable identity of one client file event:
// registration GUID, connection id when the client sent one, and nonce. The
// stock client posts the connection id with file events, so including it keeps
// two transfers of the same nonce on different connections distinct.
func auditFileDedupKey(guid *string, connId int64, nonce string) *string {
	registration := auditGuid(guid)
	if registration == "" || nonce == "" {
		return nil
	}
	key := registration + ":" + nonce
	if connId != 0 {
		key = registration + ":" + strconv.FormatInt(connId, 10) + ":" + nonce
	}
	return &key
}

// logAuditAmbiguous records an ambiguous correlation without any identifier.
func logAuditAmbiguous() {
	if Logger != nil {
		Logger.Debug("audit: ambiguous conn_id match; no write")
	}
}

// RecordAuditConn stores one client-reported connection audit event that the
// HTTP boundary has already correlated with an HBBS registration GUID.
//
// "new" inserts once; a unique-key conflict means the event is already
// recorded and is an idempotent success. "close" and the empty action update
// only open rows carrying the same registration GUID, connection id and
// payload UUID, and only when exactly one row matches; an ambiguous match is
// ErrAuditAmbiguous, never a guess, and a missing row is ErrAuditNoMatch. Rows
// with a NULL GUID and already closed rows are never matched.
func (as *AuditService) RecordAuditConn(u *model.AuditConn) error {
	if u == nil {
		return errors.New("audit conn: nil record")
	}
	if err := ValidateAuditRefs(u.Nonce, u.ConnAuditRef); err != nil {
		return err
	}
	if err := ValidateAuditConnId(u.ConnId); err != nil {
		return err
	}
	switch u.Action {
	case model.AuditActionNew:
		return insertAuditConnOnce(u)
	case model.AuditActionClose:
		return closeAuditConn(u)
	case "":
		return updateAuditConnFields(u)
	default:
		// Unknown actions keep the historical no-op behavior.
		return nil
	}
}

// insertAuditConnOnce inserts a new event. The unique dedup key makes a
// retried report idempotent: the losing insert is already recorded.
func insertAuditConnOnce(u *model.AuditConn) error {
	u.DedupKey = auditConnDedupKey(u.RegistrationGuid, u.ConnId, u.Nonce)
	err := DB.Create(u).Error
	if err != nil && isDuplicateKeyError(err) {
		return nil
	}
	return err
}

// matchingAuditConnIds returns up to two open-row ids for the correlation key.
// The caller decides: zero is a no-op, one is unambiguous, two means ambiguous.
//
// Closed rows (close_time != 0) are not candidates: a conn_id can be reused
// after its historical row was closed, and a later event must neither rewrite
// that row nor become ambiguous because of it. A payload session id is a
// preference, not a requirement: when exactly one open row carries it, that
// row is chosen; otherwise the broader identity match decides.
func matchingAuditConnIds(tx *gorm.DB, u *model.AuditConn) ([]uint, error) {
	// Each query starts from a fresh statement: a chained GORM query mutates
	// the handle it runs on, and the session-preferred query can be followed
	// by the general one.
	fresh := tx.Session(&gorm.Session{})
	match := func(session string) ([]uint, error) {
		var ids []uint
		query := fresh.Model(&model.AuditConn{}).
			Where(
				"registration_guid = ? AND conn_id = ? AND uuid = ? AND close_time = 0",
				auditGuid(u.RegistrationGuid), u.ConnId, u.Uuid,
			)
		if session != "" {
			query = query.Where("session_id = ?", session)
		}
		err := query.Limit(2).Pluck("id", &ids).Error
		return ids, err
	}
	if u.SessionId != "" {
		ids, err := match(u.SessionId)
		if err != nil {
			return nil, err
		}
		if len(ids) == 1 {
			return ids, nil
		}
	}
	return match("")
}

// closeAuditConn closes the single correlated open row. close_time is written
// by one conditional UPDATE guarded by the same identity and by close_time = 0,
// so an already closed row keeps its first close time. No open row is
// ErrAuditNoMatch; more than one is ErrAuditAmbiguous and writes nothing.
func closeAuditConn(u *model.AuditConn) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		ids, err := matchingAuditConnIds(tx, u)
		if err != nil {
			return err
		}
		switch len(ids) {
		case 0:
			return ErrAuditNoMatch
		case 1:
		default:
			logAuditAmbiguous()
			return ErrAuditAmbiguous
		}
		return tx.Model(&model.AuditConn{}).
			Where(
				"id = ? AND registration_guid = ? AND conn_id = ? AND uuid = ? AND close_time = 0",
				ids[0], auditGuid(u.RegistrationGuid), u.ConnId, u.Uuid,
			).
			Update("close_time", time.Now().Unix()).Error
	})
}

// updateAuditConnFields writes only non-empty payload fields to the single
// correlated open row. Empty payload values are never written, so a stored
// non-empty value cannot be overwritten by an empty one. The candidate
// selection and the UPDATE both require close_time = 0, so a reused conn_id
// never rewrites a closed historical row. The UPDATE repeats the identity
// conditions so a concurrent close or update cannot be clobbered. No open row
// is ErrAuditNoMatch; more than one is ErrAuditAmbiguous and writes nothing.
func updateAuditConnFields(u *model.AuditConn) error {
	fields := map[string]any{}
	if u.FromPeer != "" {
		fields["from_peer"] = u.FromPeer
	}
	if u.FromName != "" {
		fields["from_name"] = u.FromName
	}
	if u.SessionId != "" {
		fields["session_id"] = u.SessionId
	}
	if u.Type != 0 {
		fields["type"] = u.Type
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		ids, err := matchingAuditConnIds(tx, u)
		if err != nil {
			return err
		}
		switch len(ids) {
		case 0:
			return ErrAuditNoMatch
		case 1:
		default:
			logAuditAmbiguous()
			return ErrAuditAmbiguous
		}
		if len(fields) == 0 {
			return nil
		}
		return tx.Model(&model.AuditConn{}).
			Where(
				"id = ? AND registration_guid = ? AND conn_id = ? AND uuid = ? AND close_time = 0",
				ids[0], auditGuid(u.RegistrationGuid), u.ConnId, u.Uuid,
			).
			Updates(fields).Error
	})
}

func (as *AuditService) AuditConnList(page, pageSize uint, where func(tx *gorm.DB)) *model.AuditConnList {
	res, _ := as.AuditConnListChecked(page, pageSize, where)
	return res
}

// AuditConnListChecked reports database failures to the history UI.
func (as *AuditService) AuditConnListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditConnList, error) {
	res := &model.AuditConnList{AuditConns: []*model.AuditConn{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.AuditConn{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.AuditConns).Error; err != nil {
		return res, err
	}
	return res, nil
}

func (as *AuditService) DeleteAuditConn(u *model.AuditConn) error {
	return DB.Delete(u).Error
}

// ConnInfoById
func (as *AuditService) ConnInfoById(id uint) (res *model.AuditConn) {
	res = &model.AuditConn{}
	DB.Where("id = ?", id).First(res)
	return
}

// FileInfoById
func (as *AuditService) FileInfoById(id uint) (res *model.AuditFile) {
	res = &model.AuditFile{}
	DB.Where("id = ?", id).First(res)
	return
}

func (as *AuditService) AuditFileList(page, pageSize uint, where func(tx *gorm.DB)) *model.AuditFileList {
	res, _ := as.AuditFileListChecked(page, pageSize, where)
	return res
}

// AuditFileListChecked reports database failures to the history UI.
func (as *AuditService) AuditFileListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditFileList, error) {
	res := &model.AuditFileList{AuditFiles: []*model.AuditFile{}}
	res.Page = int64(page)
	res.PageSize = int64(pageSize)
	tx := DB.Model(&model.AuditFile{})
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.AuditFiles).Error; err != nil {
		return res, err
	}
	return res, nil
}

// RecordAuditFile stores one client-reported file audit event. Correlation
// and deduplication follow RecordAuditConn: the row carries the resolved
// registration GUID, the client source marker and a dedup key only when the
// event has a stable one. The connection id, when the client sent one, is part
// of that key.
func (as *AuditService) RecordAuditFile(u *model.AuditFile) error {
	if u == nil {
		return errors.New("audit file: nil record")
	}
	if err := ValidateAuditRefs(u.Nonce, u.ConnAuditRef); err != nil {
		return err
	}
	if err := ValidateAuditConnId(u.ConnId); err != nil {
		return err
	}
	u.DedupKey = auditFileDedupKey(u.RegistrationGuid, u.ConnId, u.Nonce)
	err := DB.Create(u).Error
	if err != nil && isDuplicateKeyError(err) {
		return nil
	}
	return err
}

func (as *AuditService) DeleteAuditFile(u *model.AuditFile) error {
	return DB.Delete(u).Error
}

func (as *AuditService) BatchDeleteAuditConn(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.AuditConn{}).Error
}

func (as *AuditService) BatchDeleteAuditFile(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.AuditFile{}).Error
}
