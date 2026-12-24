package custom_types

import (
	"database/sql/driver"
	"time"
)

// AutoTime stores and serializes UTC timestamps; zero stores NULL.
type AutoTime time.Time

func (mt AutoTime) Value() (driver.Value, error) {
	var zeroTime time.Time
	t := time.Time(mt)
	if t.UnixNano() == zeroTime.UnixNano() {
		return nil, nil
	}
	return t.UTC(), nil
}

func (mt AutoTime) MarshalJSON() ([]byte, error) {
	b := time.Time(mt).UTC().AppendFormat([]byte{'"'}, time.RFC3339)
	return append(b, '"'), nil
}
