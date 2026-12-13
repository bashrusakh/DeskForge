package model

import (
	"testing"
	"time"

	"rustdesk-server/api/model/custom_types"
)

func TestShareExpiryValidation(t *testing.T) {
	created := time.Date(2026, 1, 1, 0, 0, 0, 123, time.UTC)
	for _, tc := range []struct {
		name string
		seconds int64
		created time.Time
		valid bool
		unlimited bool
	}{
		{"unlimited", 0, time.Time{}, true, true},
		{"positive", 3600, created, true, false},
		{"maximum", MaxShareExpirySeconds, created, true, false},
		{"overflow", MaxShareExpirySeconds + 1, created, false, false},
		{"negative", -1, created, false, false},
		{"minimum integer", -1 << 63, created, false, false},
		{"maximum integer", 1<<63 - 1, created, false, false},
		{"missing creation", 1, time.Time{}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &ShareRecord{Expire: tc.seconds, TimeModel: TimeModel{CreatedAt: custom_types.AutoTime(tc.created)}}
			got, valid := r.Expiry()
			if valid != tc.valid || (got != nil) != (tc.valid && !tc.unlimited) {
				t.Fatalf("unexpected expiry: %v, valid=%v", got, valid)
			}
			safe := r.Safe()
			if got != nil {
				want := tc.created.Add(time.Duration(tc.seconds) * time.Second)
				if !got.Equal(want) || safe.ExpiresAt == nil || *safe.ExpiresAt != want.Unix() {
					t.Fatalf("expiry and safe representation disagree: %v, %v", got, safe.ExpiresAt)
				}
			} else if safe.ExpiresAt != nil {
				t.Fatal("invalid or unlimited expiry represented as finite")
			}
		})
	}
}
