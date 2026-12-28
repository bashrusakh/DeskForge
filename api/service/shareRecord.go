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

// InfoByIdChecked distinguishes an absent share record from a database
// failure.
func (srs *ShareRecordService) InfoByIdChecked(id uint) (*model.ShareRecord, error) {
	if DB == nil {
		return nil, errors.New("load share record: database is nil")
	}
	var u model.ShareRecord
	err := DB.Where("id = ?", id).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// InfoById id
func (srs *ShareRecordService) InfoById(id uint) *model.ShareRecord {
	u, err := srs.InfoByIdChecked(id)
	if err != nil || u == nil {
		return &model.ShareRecord{}
	}
	return u
}

// InfoByIdAndOwnerChecked loads one share record owned by ownerID and
// distinguishes an absent or foreign-owned row (nil, nil) from a database
// failure.
func (srs *ShareRecordService) InfoByIdAndOwnerChecked(ownerID, id uint) (*model.ShareRecord, error) {
	if DB == nil {
		return nil, errors.New("load share record: database is nil")
	}
	var record model.ShareRecord
	err := DB.Where("id = ? AND user_id = ?", id, ownerID).First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// DeleteOwned removes one share record owned by ownerID. A foreign or absent
// id returns gorm.ErrRecordNotFound without deleting anything.
func (srs *ShareRecordService) DeleteOwned(ownerID, id uint) error {
	if DB == nil {
		return errors.New("delete share record: database is nil")
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var record model.ShareRecord
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ?", id, ownerID).
			First(&record).Error
		if err != nil {
			return err
		}
		return tx.Where("id = ? AND user_id = ?", id, ownerID).Delete(&model.ShareRecord{}).Error
	})
}

// BatchDeleteOwned removes the whole batch of owned share records and rejects
// the batch without deleting anything if any distinct id is foreign or absent.
func (srs *ShareRecordService) BatchDeleteOwned(ownerID uint, ids []uint) error {
	if DB == nil {
		return errors.New("delete share records: database is nil")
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
	return DB.Transaction(func(tx *gorm.DB) error {
		var rows []model.ShareRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").
			Where("user_id = ? AND id IN ?", ownerID, unique).
			Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != len(unique) {
			return gorm.ErrRecordNotFound
		}
		return tx.Where("user_id = ? AND id IN ?", ownerID, unique).
			Delete(&model.ShareRecord{}).Error
	})
}

// ListChecked reports database failures to the history UI.
func (srs *ShareRecordService) ListChecked(page, pageSize uint, where func(tx *gorm.DB)) (*model.ShareRecordList, error) {
	res := &model.ShareRecordList{ShareRecords: []*model.ShareRecord{}}
	res.SetRequest(page, pageSize)
	tx := DB.Model(&model.ShareRecord{})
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

func scopedShareRecordQuery(db *gorm.DB, scope Scope) (*gorm.DB, error) {
	return ScopedUserOwnedQuery(db, scope, "share_records")
}

// ListCheckedInScope pages share records whose owner belongs to scope.
func (srs *ShareRecordService) ListCheckedInScope(scope Scope, page, pageSize uint, where func(tx *gorm.DB)) (*model.ShareRecordList, error) {
	res := &model.ShareRecordList{ShareRecords: []*model.ShareRecord{}}
	res.SetRequest(page, pageSize)
	tx, err := scopedShareRecordQuery(scopeSubqueryDB(DB).Model(&model.ShareRecord{}), scope)
	if err != nil {
		return res, err
	}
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

// ListSafeCheckedInScope projects only public columns inside scope.
func (srs *ShareRecordService) ListSafeCheckedInScope(scope Scope, page, pageSize uint, order clause.OrderBy, where func(tx *gorm.DB)) (*model.ShareRecordSafeList, error) {
	res := &model.ShareRecordSafeList{ShareRecords: []*model.ShareRecordSafe{}}
	res.SetRequest(page, pageSize)
	expiry, err := shareExpiryExpression(DB.Dialector.Name())
	if err != nil {
		return res, err
	}
	tx, err := scopedShareRecordQuery(scopeSubqueryDB(DB).Model(&model.ShareRecord{}), scope)
	if err != nil {
		return res, err
	}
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
		order = clause.OrderBy{Expression: clause.Expr{SQL: "CASE WHEN (" + expiry + ") IS NULL THEN 1 ELSE 0 END, expires_at " + direction + ", id ASC"}}
	}
	selection := "id, user_id, peer_id, expire, created_at, updated_at, " + expiry + " AS expires_at"
	if err := tx.Select(selection).Clauses(order).Scopes(Paginate(page, pageSize)).Find(&res.ShareRecords).Error; err != nil {
		return res, err
	}
	return res, nil
}

// InfoByIdInScope loads one share record inside scope; foreign or missing rows
// return gorm.ErrRecordNotFound.
func (srs *ShareRecordService) InfoByIdInScope(scope Scope, id uint) (*model.ShareRecord, error) {
	tx, err := scopedShareRecordQuery(scopeSubqueryDB(DB).Model(&model.ShareRecord{}), scope)
	if err != nil {
		return nil, err
	}
	var record model.ShareRecord
	if err := tx.Where("share_records.id = ?", id).First(&record).Error; err != nil {
		return nil, err
	}
	return &record, nil
}

// DeleteInScope removes one share record inside scope. The scope predicate is
// part of the DELETE so a row that leaves scope concurrently is not removed;
// foreign, missing or escaped ids return gorm.ErrRecordNotFound without
// deleting anything.
func (srs *ShareRecordService) DeleteInScope(scope Scope, id uint) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		query, err := scopedShareRecordQuery(tx.Model(&model.ShareRecord{}), scope)
		if err != nil {
			return err
		}
		var record model.ShareRecord
		if err := query.Where("share_records.id = ?", id).First(&record).Error; err != nil {
			return err
		}
		delQuery, err := scopedShareRecordQuery(tx.Model(&model.ShareRecord{}), scope)
		if err != nil {
			return err
		}
		res := delQuery.Where("share_records.id = ?", id).Delete(&model.ShareRecord{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// BatchDeleteInScope removes the whole batch inside scope. The scope predicate
// is part of the DELETE and every distinct requested row must be deleted or
// the whole transaction rolls back with gorm.ErrRecordNotFound.
func (srs *ShareRecordService) BatchDeleteInScope(scope Scope, ids []uint) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	unique := uniqueIDs(ids)
	if len(unique) == 0 {
		return nil
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		query, err := scopedShareRecordQuery(tx.Model(&model.ShareRecord{}), scope)
		if err != nil {
			return err
		}
		var rows []model.ShareRecord
		if err := query.Where("share_records.id IN (?)", unique).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != len(unique) {
			return gorm.ErrRecordNotFound
		}
		delQuery, err := scopedShareRecordQuery(tx.Model(&model.ShareRecord{}), scope)
		if err != nil {
			return err
		}
		res := delQuery.Where("share_records.id IN (?)", unique).Delete(&model.ShareRecord{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != int64(len(unique)) {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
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
	res := &model.ShareRecordSafeList{ShareRecords: []*model.ShareRecordSafe{}}
	res.SetRequest(page, pageSize)
	expiry, err := shareExpiryExpression(DB.Dialector.Name())
	if err != nil {
		return res, err
	}
	tx := DB.Model(&model.ShareRecord{})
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

func (srs *ShareRecordService) BatchDelete(ids []uint) error {
	return DB.Where("id in (?)", ids).Delete(&model.ShareRecord{}).Error
}
