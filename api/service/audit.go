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

const auditConnMatchPageSize = 500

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

// auditOrganizationLookup caches schema probes and enabled-organization results
// for one client audit event, so reporter and optional source attribution share
// them without querying missing tables or repeating organization loads.
type auditOrganizationLookup struct {
	db          *gorm.DB
	peerChecked bool
	peerReady   bool
	orgChecked  bool
	orgReady    bool
	enabledOrgs map[uint]uint
}

// auditTableExists probes the engine metadata catalogue instead of selecting
// from the target table, so a missing table is a clean false without a failing
// query that could abort an enclosing PostgreSQL transaction. A transient
// metadata query failure propagates instead of being mistaken for absence.
func auditTableExists(db *gorm.DB, table string) (bool, error) {
	if db == nil {
		return false, errors.New("audit attribution: database is nil")
	}
	var count int64
	var err error
	switch db.Dialector.Name() {
	case "sqlite":
		err = db.Table("sqlite_master").
			Where("type = ? AND name = ?", "table", table).
			Count(&count).Error
	case "mysql":
		err = db.Table("information_schema.tables").
			Where("table_schema = DATABASE() AND table_name = ? AND table_type = ?", table, "BASE TABLE").
			Count(&count).Error
	case "postgres":
		err = db.Table("information_schema.tables").
			Where("table_schema = current_schema() AND table_name = ? AND table_type = ?", table, "BASE TABLE").
			Count(&count).Error
	default:
		return false, fmt.Errorf("audit attribution: unsupported database dialect %q", db.Dialector.Name())
	}
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (l *auditOrganizationLookup) peerAttributionReady() (bool, error) {
	if l.peerChecked {
		return l.peerReady, nil
	}
	if l.db == nil {
		l.peerChecked = true
		l.peerReady = false
		return false, nil
	}
	for _, table := range []string{"peers", "users", "device_groups"} {
		ok, err := auditTableExists(l.db, table)
		if err != nil {
			return false, err
		}
		if !ok {
			l.peerChecked = true
			l.peerReady = false
			return false, nil
		}
	}
	l.peerChecked = true
	l.peerReady = true
	return true, nil
}

func (l *auditOrganizationLookup) organizationTableReady() (bool, error) {
	if l.orgChecked {
		return l.orgReady, nil
	}
	if l.db == nil {
		l.orgChecked = true
		l.orgReady = false
		return false, nil
	}
	ok, err := auditTableExists(l.db, "organizations")
	if err != nil {
		return false, err
	}
	l.orgChecked = true
	l.orgReady = ok
	return ok, nil
}

// peerOrganizations returns the derived organization of every matched peer row
// selected by query. Compact fixtures without the peer/user/device group tables
// yield no attribution.
func (l *auditOrganizationLookup) peerOrganizations(query string, args ...any) ([]uint, error) {
	ready, err := l.peerAttributionReady()
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	expr := PeerAttributionExpr("peers", "audit_peer_owner", "audit_peer_dg")
	var rows []struct {
		OrganizationId uint `gorm:"column:organization_id"`
	}
	err = l.db.Model(&model.Peer{}).
		Joins("LEFT JOIN users AS audit_peer_owner ON audit_peer_owner.id = peers.user_id").
		Joins("LEFT JOIN device_groups AS audit_peer_dg ON audit_peer_dg.id = peers.group_id").
		Where("peers.match_state = ?", model.PeerMatchStateMatched).
		Where(query, args...).
		Select(expr+" AS organization_id", PeerAttributionArgs(0)[:4]...).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	orgs := make([]uint, 0, len(rows))
	for _, row := range rows {
		orgs = append(orgs, row.OrganizationId)
	}
	return orgs, nil
}

// enabledOrganization returns orgID only when it is an existing enabled
// organization. Missing, disabled or absent organization tables yield 0.
func (l *auditOrganizationLookup) enabledOrganization(orgID uint) (uint, error) {
	if l.db == nil || orgID == 0 {
		return 0, nil
	}
	if enabled, ok := l.enabledOrgs[orgID]; ok {
		return enabled, nil
	}
	ready, err := l.organizationTableReady()
	if err != nil {
		return 0, err
	}
	if !ready {
		l.enabledOrgs[orgID] = 0
		return 0, nil
	}
	_, err = loadEnabledOrganization(scopeSubqueryDB(l.db), orgID)
	if err != nil {
		if errors.Is(err, ErrOrgContextDenied) {
			l.enabledOrgs[orgID] = 0
			return 0, nil
		}
		return 0, err
	}
	l.enabledOrgs[orgID] = orgID
	return orgID, nil
}

// reporterOrganization derives the reporter's organization from the matched
// peer projection carrying its resolved registration GUID. Missing or
// ambiguous rows and non-enabled organizations yield 0.
func (l *auditOrganizationLookup) reporterOrganization(guid *string) (uint, error) {
	value := auditGuid(guid)
	if value == "" {
		return 0, nil
	}
	orgs, err := l.peerOrganizations("peers.guid = ?", value)
	if err != nil || len(orgs) != 1 {
		return 0, err
	}
	return l.enabledOrganization(orgs[0])
}

// auditEventOrganization derives the organization of one client audit event.
// An empty source keeps the reporter organization; a present source must
// resolve unambiguously to the same enabled reporter organization, otherwise
// the row is server-level (0).
func auditEventOrganization(db *gorm.DB, guid *string, fromPeer string) (uint, error) {
	lookup := &auditOrganizationLookup{db: db, enabledOrgs: make(map[uint]uint)}
	reporterOrg, err := lookup.reporterOrganization(guid)
	if err != nil || reporterOrg == 0 {
		return 0, err
	}
	if fromPeer == "" {
		return reporterOrg, nil
	}
	sourceOrgs, err := lookup.peerOrganizations("peers.id = ?", fromPeer)
	if err != nil || len(sourceOrgs) == 0 {
		return 0, err
	}
	for _, sourceOrg := range sourceOrgs {
		enabledOrg, err := lookup.enabledOrganization(sourceOrg)
		if err != nil {
			return 0, err
		}
		if enabledOrg != reporterOrg {
			return 0, nil
		}
	}
	return reporterOrg, nil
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
// registration GUID, connection id and nonce. The connection id is always
// included, even when it is zero: omitting it would make conn_id=0,
// nonce="7:x" collide with conn_id=7, nonce="x" (both "<guid>:7:x"), so one
// event could be silently dropped as a duplicate of another.
func auditFileDedupKey(guid *string, connId int64, nonce string) *string {
	registration := auditGuid(guid)
	if registration == "" || nonce == "" {
		return nil
	}
	key := registration + ":" + strconv.FormatInt(connId, 10) + ":" + nonce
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
// ErrAuditAmbiguous, never a guess, and a missing row is ErrAuditNoMatch. A
// non-empty payload session id matches open rows carrying it, or else open rows
// with an empty stored session id (the stock client's pre-login "new" event);
// rows with a different non-empty session id are never matched. Rows with a
// NULL GUID and already closed rows are never matched.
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

// auditDedupRowStored reports whether a row with the stable dedup key already
// exists. It runs only on the attribution-error fallback path so the happy
// path adds no query.
func auditDedupRowStored(db *gorm.DB, value any, dedupKey *string) bool {
	if db == nil || dedupKey == nil || *dedupKey == "" {
		return false
	}
	var count int64
	if err := db.Model(value).Where("dedup_key = ?", *dedupKey).Count(&count).Error; err != nil {
		return false
	}
	return count > 0
}

// insertAuditConnOnce inserts a new event. The unique dedup key makes a
// retried report idempotent: the losing insert is already recorded.
func insertAuditConnOnce(u *model.AuditConn) error {
	u.DedupKey = auditConnDedupKey(u.RegistrationGuid, u.ConnId, u.Nonce)
	if organizationsFeatureEnabled() {
		organizationID, err := auditEventOrganization(DB, u.RegistrationGuid, u.FromPeer)
		if err != nil {
			if auditDedupRowStored(DB, &model.AuditConn{}, u.DedupKey) {
				return nil
			}
			return err
		}
		u.OrganizationId = organizationID
	}
	err := DB.Create(u).Error
	if err != nil && isDuplicateKeyError(err) {
		return nil
	}
	return err
}

// matchingAuditConns returns up to two open rows for the correlation key. The
// caller decides: zero is a no-op, one is unambiguous, two means ambiguous.
//
// Candidates are paged in id order with only the columns selection and stored
// comparison need; UUID bytes compare via normalizePeerUuid and scanning stops
// once two exact matches are found.
//
// Closed rows (close_time != 0) are not candidates: a conn_id can be reused
// after its historical row was closed, and a later event must neither rewrite
// that row nor become ambiguous because of it.
//
// A payload session id selects open rows carrying that exact session id first;
// if none exists, open rows with an empty stored session id are candidates
// because the stock client posts "new" before login is parsed (session_id 0).
// The empty-session fallback never applies when an exact row matches, and open
// rows carrying a different non-empty session id are never candidates. With no
// exact match, one empty-session row is selected, several are ambiguous and
// none is no-match. Without a payload session id every open UUID-matching row
// is a candidate.
func matchingAuditConns(db *gorm.DB, u *model.AuditConn) ([]model.AuditConn, error) {
	payloadUuid, err := normalizePeerUuid(u.Uuid)
	if err != nil || payloadUuid == "" {
		// An undecodable payload UUID matches nothing; it is never guessed.
		return nil, nil
	}
	matched := make([]model.AuditConn, 0, 2)
	emptySession := make([]model.AuditConn, 0, 2)
	var lastId uint
	for {
		var rows []model.AuditConn
		if err := db.Select("id", "uuid", "session_id", "from_peer", "from_name", "type", "organization_id").
			Where(
				"registration_guid = ? AND conn_id = ? AND close_time = 0 AND id > ?",
				auditGuid(u.RegistrationGuid), u.ConnId, lastId,
			).
			Order("id ASC").
			Limit(auditConnMatchPageSize).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			storedUuid, err := normalizePeerUuid(row.Uuid)
			if err != nil || storedUuid != payloadUuid {
				continue
			}
			switch {
			case u.SessionId == "" || row.SessionId == u.SessionId:
				matched = append(matched, row)
			case row.SessionId == "" && len(emptySession) < 2:
				emptySession = append(emptySession, row)
			}
			if len(matched) == 2 {
				return matched, nil
			}
		}
		if len(rows) < auditConnMatchPageSize {
			break
		}
		lastId = rows[len(rows)-1].Id
	}
	if u.SessionId != "" && len(matched) == 0 {
		return emptySession, nil
	}
	return matched, nil
}

func selectAuditConn(db *gorm.DB, u *model.AuditConn) (*model.AuditConn, error) {
	rows, err := matchingAuditConns(db, u)
	if err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		return nil, ErrAuditNoMatch
	case 1:
		return &rows[0], nil
	default:
		logAuditAmbiguous()
		return nil, ErrAuditAmbiguous
	}
}

// auditConnUpdateStored reports whether every requested field already equals
// the stored value. Such an update needs no write: reporting it as applied is
// accurate, and it avoids a zero-affected-row answer on engines (MySQL) that
// count changed rows instead of matched rows.
func auditConnUpdateStored(fields map[string]any, row model.AuditConn) bool {
	for column, value := range fields {
		switch column {
		case "from_peer":
			if row.FromPeer != value.(string) {
				return false
			}
		case "from_name":
			if row.FromName != value.(string) {
				return false
			}
		case "session_id":
			if row.SessionId != value.(string) {
				return false
			}
		case "type":
			if row.Type != value.(int) {
				return false
			}
		case "organization_id":
			if row.OrganizationId != value.(uint) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// closeAuditConn closes the single correlated open row. Its candidate read runs
// outside a transaction; a real close re-runs selection and the guarded UPDATE
// inside one. close_time is written by one conditional UPDATE guarded by the
// same identity and by close_time = 0, so an already closed row keeps its first
// close time. A payload session id also guards on the row still being unclaimed
// or carrying that session, so a concurrent session claim loses as no-match. No
// open row is ErrAuditNoMatch; more than one is ErrAuditAmbiguous and writes
// nothing. A concurrent close that wins the guard leaves zero affected rows,
// which is reported as ErrAuditNoMatch instead of a false success.
func closeAuditConn(u *model.AuditConn) error {
	if _, err := selectAuditConn(DB, u); err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		row, err := selectAuditConn(tx, u)
		if err != nil {
			return err
		}
		query := tx.Model(&model.AuditConn{}).
			Where(
				"id = ? AND registration_guid = ? AND conn_id = ? AND close_time = 0",
				row.Id, auditGuid(u.RegistrationGuid), u.ConnId,
			)
		if u.SessionId != "" {
			query = query.Where("(session_id = ? OR session_id = '')", u.SessionId)
		}
		res := query.Update("close_time", time.Now().Unix())
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrAuditNoMatch
		}
		return nil
	})
}

// auditConnUpdateFields copies the payload fields for one stored row and, when
// organizations are enabled and the payload supplies a non-empty from_peer,
// recomputes the event organization from the reporter and that source. A stored
// non-zero organization degrades to 0 when the recomputed result disagrees
// (including 0 for cross-organization, unknown, ambiguous or disabled
// attribution); a matching result preserves it and a stored 0 is never promoted.
func auditConnUpdateFields(fields map[string]any, row *model.AuditConn, db *gorm.DB, u *model.AuditConn) (map[string]any, error) {
	next := make(map[string]any, len(fields)+1)
	for column, value := range fields {
		next[column] = value
	}
	fromPeer, hasFromPeer := next["from_peer"]
	if !hasFromPeer || !organizationsFeatureEnabled() {
		return next, nil
	}
	source := fromPeer.(string)
	if source == "" {
		return next, nil
	}
	organizationID, err := auditEventOrganization(db, u.RegistrationGuid, source)
	if err != nil {
		return nil, err
	}
	if row.OrganizationId > 0 && organizationID != row.OrganizationId {
		next["organization_id"] = uint(0)
	}
	return next, nil
}

// updateAuditConnFields writes only non-empty payload fields to the single
// correlated open row. Empty payload values are never written, so a stored
// non-empty value cannot be overwritten by an empty one. The candidate read and
// stored-value check run outside a transaction; only a real write opens one.
// The candidate selection and the UPDATE both require close_time = 0, so a
// reused conn_id never rewrites a closed historical row. The UPDATE repeats the
// identity conditions and, for a payload session id, the unclaimed-or-same-session
// condition so a concurrent close or session claim cannot be clobbered. No
// open row is ErrAuditNoMatch; more than one is ErrAuditAmbiguous and writes
// nothing.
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
	row, err := selectAuditConn(DB, u)
	if err != nil {
		return err
	}
	if len(fields) == 0 {
		return nil
	}
	update, err := auditConnUpdateFields(fields, row, DB, u)
	if err != nil {
		return err
	}
	if auditConnUpdateStored(update, *row) {
		return nil
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		row, err := selectAuditConn(tx, u)
		if err != nil {
			return err
		}
		update, err := auditConnUpdateFields(fields, row, tx, u)
		if err != nil {
			return err
		}
		if auditConnUpdateStored(update, *row) {
			return nil
		}
		query := tx.Model(&model.AuditConn{}).
			Where(
				"id = ? AND registration_guid = ? AND conn_id = ? AND close_time = 0",
				row.Id, auditGuid(u.RegistrationGuid), u.ConnId,
			)
		if u.SessionId != "" {
			query = query.Where("(session_id = ? OR session_id = '')", u.SessionId)
		}
		res := query.Updates(update)
		if res.Error != nil {
			return res.Error
		}
		// A zero-affected-row answer here means the guard lost: the values were
		// not already stored (checked above) and a concurrent close, delete or
		// session claim changed the row. Never confirm an unsaved write.
		if res.RowsAffected == 0 {
			return ErrAuditNoMatch
		}
		return nil
	})
}

// AuditConnListChecked reports database failures to the history UI.
func (as *AuditService) AuditConnListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditConnList, error) {
	res := &model.AuditConnList{AuditConns: []*model.AuditConn{}}
	res.SetRequest(page, pageSize)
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

// AuditConnListCheckedInScope pages connection audit rows inside scope.
func (as *AuditService) AuditConnListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditConnList, error) {
	res := &model.AuditConnList{AuditConns: []*model.AuditConn{}}
	res.SetRequest(page, pageSize)
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return res, err
	}
	tx, err := ScopeQuery(DB.Model(&model.AuditConn{}), scope)
	if err != nil {
		return res, err
	}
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

// ConnInfoByIdInScope loads one connection audit row inside scope. A foreign
// or absent id returns gorm.ErrRecordNotFound.
func (as *AuditService) ConnInfoByIdInScope(scope Scope, id uint) (*model.AuditConn, error) {
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return nil, err
	}
	row := &model.AuditConn{}
	if err := FirstInScope(DB.Model(&model.AuditConn{}), scope, row, "id = ?", id); err != nil {
		return nil, err
	}
	return row, nil
}

// DeleteAuditConnInScope deletes one connection audit row inside scope.
func (as *AuditService) DeleteAuditConnInScope(scope Scope, id uint) error {
	return deleteModelInScope(DB, scope, &model.AuditConn{}, id)
}

// BatchDeleteAuditConnInScope deletes a connection audit batch inside scope
// and rejects the whole batch before mutating anything on a foreign or absent
// id.
func (as *AuditService) BatchDeleteAuditConnInScope(scope Scope, ids []uint) error {
	return batchDeleteModelsInScope[model.AuditConn](DB, scope, ids)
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

// AuditFileListChecked reports database failures to the history UI.
func (as *AuditService) AuditFileListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditFileList, error) {
	res := &model.AuditFileList{AuditFiles: []*model.AuditFile{}}
	res.SetRequest(page, pageSize)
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
	if organizationsFeatureEnabled() {
		organizationID, err := auditEventOrganization(DB, u.RegistrationGuid, u.FromPeer)
		if err != nil {
			if auditDedupRowStored(DB, &model.AuditFile{}, u.DedupKey) {
				return nil
			}
			return err
		}
		u.OrganizationId = organizationID
	}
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

// AuditFileListCheckedInScope pages file audit rows inside scope.
func (as *AuditService) AuditFileListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.AuditFileList, error) {
	res := &model.AuditFileList{AuditFiles: []*model.AuditFile{}}
	res.SetRequest(page, pageSize)
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return res, err
	}
	tx, err := ScopeQuery(DB.Model(&model.AuditFile{}), scope)
	if err != nil {
		return res, err
	}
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

// FileInfoByIdInScope loads one file audit row inside scope. A foreign or
// absent id returns gorm.ErrRecordNotFound.
func (as *AuditService) FileInfoByIdInScope(scope Scope, id uint) (*model.AuditFile, error) {
	if _, err := RequireEnabledOrganizationForScope(DB, scope); err != nil {
		return nil, err
	}
	row := &model.AuditFile{}
	if err := FirstInScope(DB.Model(&model.AuditFile{}), scope, row, "id = ?", id); err != nil {
		return nil, err
	}
	return row, nil
}

// DeleteAuditFileInScope deletes one file audit row inside scope.
func (as *AuditService) DeleteAuditFileInScope(scope Scope, id uint) error {
	return deleteModelInScope(DB, scope, &model.AuditFile{}, id)
}

// BatchDeleteAuditFileInScope deletes a file audit batch inside scope and
// rejects the whole batch before mutating anything on a foreign or absent id.
func (as *AuditService) BatchDeleteAuditFileInScope(scope Scope, ids []uint) error {
	return batchDeleteModelsInScope[model.AuditFile](DB, scope, ids)
}
