package service

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

type ShareRecordService struct {
}

// shareRecordCreateError keeps driver errors discoverable for duplicate
// classification without exposing database text or credentials to responses.
type shareRecordCreateError struct {
	cause error
}

func (e *shareRecordCreateError) Error() string { return "failed to create share record" }

func (e *shareRecordCreateError) Unwrap() error { return e.cause }

// InfoById id
func (srs *ShareRecordService) InfoById(id uint) *model.ShareRecord {
	u := &model.ShareRecord{}
	DB.Where("id = ?", id).First(u)
	return u
}

// InfoByIdInScope loads one share record only when its owner belongs to scope;
// foreign and absent rows return the same empty record.
func (srs *ShareRecordService) InfoByIdInScope(scope Scope, id uint) *model.ShareRecord {
	u := &model.ShareRecord{}
	tx, err := personalScopeQuery(DB.Model(&model.ShareRecord{}), scope, "user_id")
	if err != nil {
		return u
	}
	tx = excludeForeignSharePeerRecords(tx, scope)
	tx.Where("id = ?", id).First(u)
	return u
}

// ListChecked reports database failures to the history UI.
func (srs *ShareRecordService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.ShareRecordList, error) {
	return srs.listChecked(GlobalScope(), page, pageSize, where)
}

// ListInScope pages share records whose owner belongs to scope.
func (srs *ShareRecordService) ListInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.ShareRecordList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return srs.listChecked(scope, page, pageSize, where)
}

func (srs *ShareRecordService) listChecked(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.ShareRecordList, error) {
	res := &model.ShareRecordList{ShareRecords: []*model.ShareRecord{}}
	res.SetRequest(page, pageSize)
	tx, err := personalScopeQuery(DB.Model(&model.ShareRecord{}), scope, "user_id")
	if err != nil {
		return nil, err
	}
	tx = excludeForeignSharePeerRecords(tx, scope)
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if err := tx.Scopes(Paginate(page, pageSize)).Find(&res.ShareRecords).Error; err != nil {
		return res, err
	}
	return res, nil
}

// shareExpiryExpression uses only trusted, dialect-specific SQL fragments.
// The stored expire field is a duration, not a timestamp. Null means unlimited
// or unavailable (invalid legacy duration / missing creation time).
func shareExpiryExpression(dialect string) (string, error) {
	var epoch string
	switch dialect {
	case "sqlite":
		// SQLite rounds sub-millisecond fractions near the next second.
		// Strip the fractional part of the driver timestamp, preserving its
		// UTC offset, to match time.Time.Unix() at whole-second precision.
		epoch = "CAST(strftime('%s', CASE WHEN substr(created_at, 20, 1) = '.' THEN " +
			"substr(created_at, 1, 19) || CASE WHEN substr(created_at, -6, 1) IN ('+', '-') THEN substr(created_at, -6) " +
			"WHEN substr(created_at, -1) = 'Z' THEN 'Z' ELSE '' END ELSE created_at END) AS INTEGER)"
	case "mysql":
		epoch = "CAST(FLOOR(UNIX_TIMESTAMP(created_at)) AS SIGNED)"
	case "postgres":
		epoch = "CAST(FLOOR(EXTRACT(EPOCH FROM created_at)) AS BIGINT)"
	default:
		return "", fmt.Errorf("unsupported share expiry dialect: %s", dialect)
	}
	return fmt.Sprintf("CASE WHEN expire BETWEEN 1 AND %d THEN %s + expire END",
		model.MaxShareExpirySeconds, epoch), nil
}

// ListSafeChecked projects only public columns and calculates the expiry used
// for both sorting and display in SQL, before pagination.
func (srs *ShareRecordService) ListSafeChecked(page, pageSize uint, order clause.OrderBy, where func(tx *gorm.DB)) (*model.ShareRecordSafeList, error) {
	return srs.listSafeChecked(GlobalScope(), page, pageSize, order, where)
}

// ListSafeInScope projects share records whose owner belongs to scope.
func (srs *ShareRecordService) ListSafeInScope(scope Scope, page, pageSize uint, order clause.OrderBy, where func(tx *gorm.DB)) (*model.ShareRecordSafeList, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	return srs.listSafeChecked(scope, page, pageSize, order, where)
}

func (srs *ShareRecordService) listSafeChecked(scope Scope, page, pageSize uint, order clause.OrderBy, where func(tx *gorm.DB)) (*model.ShareRecordSafeList, error) {
	res := &model.ShareRecordSafeList{ShareRecords: []*model.ShareRecordSafe{}}
	res.SetRequest(page, pageSize)
	expiry, err := shareExpiryExpression(DB.Dialector.Name())
	if err != nil {
		return res, err
	}
	tx, err := personalScopeQuery(DB.Model(&model.ShareRecord{}), scope, "user_id")
	if err != nil {
		return res, err
	}
	tx = excludeForeignSharePeerRecords(tx, scope)
	if where != nil {
		where(tx)
	}
	if err := tx.Count(&res.Total).Error; err != nil {
		return res, err
	}
	if len(order.Columns) > 0 && order.Columns[0].Column.Name == "expires_at" {
		direction := "ASC"
		if order.Columns[0].Desc {
			direction = "DESC"
		}
		// Null expiry sorts last in both directions, independently of the
		// database's default NULL order. ID resolves equal expiry seconds.
		order = clause.OrderBy{Expression: clause.Expr{SQL: "CASE WHEN (" + expiry + ") IS NULL THEN 1 ELSE 0 END, expires_at " + direction + ", id ASC"}}
	}
	selection := "id, user_id, peer_id, expire, created_at, updated_at, " + expiry + " AS expires_at"
	if err := tx.Select(selection).Clauses(order).Scopes(Paginate(page, pageSize)).Find(&res.ShareRecords).Error; err != nil {
		return res, err
	}
	return res, nil
}

// Create
func (srs *ShareRecordService) Create(u *model.ShareRecord) error {
	stored, err := encryptedShareRecord(u)
	if err != nil {
		return err
	}
	if err := DB.Create(stored).Error; err != nil {
		return &shareRecordCreateError{cause: err}
	}
	u.Id = stored.Id
	u.TimeModel = stored.TimeModel
	return nil
}

func encryptedShareRecord(u *model.ShareRecord) (*model.ShareRecord, error) {
	if u == nil {
		return nil, gorm.ErrInvalidData
	}
	stored := *u
	if stored.CredentialFormat == "" {
		stored.CredentialFormat = model.ShareCredentialHash
	}
	if stored.CredentialFormat != model.ShareCredentialHash && stored.CredentialFormat != model.ShareCredentialPassword {
		return nil, errors.New("invalid share credential format")
	}
	var err error
	stored.Password, err = utils.EncryptSecretValue(u.Password)
	if err != nil {
		return nil, err
	}
	return &stored, nil
}
func (srs *ShareRecordService) Delete(u *model.ShareRecord) error {
	return DB.Delete(u).Error
}

// DeleteInScope deletes one share record only when it belongs to scope.
func (srs *ShareRecordService) DeleteInScope(scope Scope, u *model.ShareRecord) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	if u == nil || u.Id == 0 {
		return gorm.ErrInvalidData
	}
	tx, err := personalScopeQuery(DB.Model(&model.ShareRecord{}), scope, "user_id")
	if err != nil {
		return err
	}
	tx = excludeForeignSharePeerRecords(tx, scope)
	var count int64
	if err := tx.Where("id = ?", u.Id).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return gorm.ErrRecordNotFound
	}
	return DB.Delete(u).Error
}

func (srs *ShareRecordService) BatchDelete(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.ShareRecord{}).Error
}

// BatchDeleteInScope rejects the whole flag-on batch when any distinct id is
// missing or outside scope, then deletes only after validation succeeds.
func (srs *ShareRecordService) BatchDeleteInScope(scope Scope, ids []uint) error {
	return srs.batchDeleteInScope(scope, 0, ids)
}

// BatchDeleteOwnedInScope additionally restricts the validated rows to ownerID.
func (srs *ShareRecordService) BatchDeleteOwnedInScope(scope Scope, ownerID uint, ids []uint) error {
	if ownerID == 0 {
		return gorm.ErrInvalidData
	}
	return srs.batchDeleteInScope(scope, ownerID, ids)
}

func (srs *ShareRecordService) batchDeleteInScope(scope Scope, ownerID uint, ids []uint) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	unique := make([]uint, 0, len(ids))
	seen := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return nil
	}
	tx, err := personalScopeQuery(DB.Model(&model.ShareRecord{}), scope, "user_id")
	if err != nil {
		return err
	}
	tx = excludeForeignSharePeerRecords(tx, scope)
	if ownerID != 0 {
		tx = tx.Where("user_id = ?", ownerID)
	}
	var count int64
	if err := tx.Where("id IN (?)", unique).Count(&count).Error; err != nil {
		return err
	}
	if count != int64(len(unique)) {
		return gorm.ErrRecordNotFound
	}
	deleteTx, err := personalScopeQuery(DB.Model(&model.ShareRecord{}), scope, "user_id")
	if err != nil {
		return err
	}
	deleteTx = excludeForeignSharePeerRecords(deleteTx, scope)
	if ownerID != 0 {
		deleteTx = deleteTx.Where("user_id = ?", ownerID)
	}
	return deleteTx.Where("id IN (?)", unique).Delete(&model.ShareRecord{}).Error
}
