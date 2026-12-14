package admin

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// HistoryRange filters creation time with an inclusive start and exclusive end.
type HistoryRange struct {
	CreatedFrom string `form:"created_from"`
	CreatedTo   string `form:"created_to"`
}

func (q HistoryRange) Bounds() (from, to time.Time, err error) {
	if q.CreatedFrom != "" {
		from, err = time.Parse(time.RFC3339, q.CreatedFrom)
		if err != nil {
			return
		}
		from = from.UTC()
	}
	if q.CreatedTo != "" {
		to, err = time.Parse(time.RFC3339, q.CreatedTo)
		if err != nil {
			return
		}
		to = to.UTC()
	}
	if !from.IsZero() && !to.IsZero() && !from.Before(to) {
		err = errors.New("created_from must precede created_to")
	}
	return
}

func ApplyHistoryRange(tx *gorm.DB, from, to time.Time) {
	if !from.IsZero() {
		tx.Where("created_at >= ?", from)
	}
	if !to.IsZero() {
		tx.Where("created_at < ?", to)
	}
}
