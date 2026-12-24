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

func (srs *ShareRecordService) List(page, pageSize uint, where func(tx *gorm.DB)) *model.ShareRecordList {
	res, _ := srs.ListChecked(page, pageSize, where)
	return res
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
