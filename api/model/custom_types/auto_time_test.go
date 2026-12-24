package custom_types

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAutoTimeValueNormalizesUTC(t *testing.T) {
	original := time.Date(2026, 1, 10, 11, 0, 0, 123456789, time.FixedZone("test", 2*60*60))
	value, err := AutoTime(original).Value()
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}
	stored, ok := value.(time.Time)
	if !ok {
		t.Fatalf("Value() = %#v, want time.Time", value)
	}
	if !stored.Equal(original) || stored.Location() != time.UTC || stored.Format(time.RFC3339) != "2026-01-10T09:00:00Z" {
		t.Fatalf("Value() = %v (%v), want UTC instant", stored, stored.Location())
	}

	zero, err := AutoTime(time.Time{}).Value()
	if err != nil || zero != nil {
		t.Fatalf("zero Value() = (%v, %v), want (nil, nil)", zero, err)
	}
}

func TestAutoTimeMarshalJSONUsesRFC3339UTC(t *testing.T) {
	zone := time.FixedZone("test", 2*60*60)
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"non-UTC", time.Date(2026, 1, 10, 11, 0, 0, 0, zone), `"2026-01-10T09:00:00Z"`},
		{"UTC", time.Date(2026, 12, 23, 10, 15, 30, 0, time.UTC), `"2026-12-23T10:15:30Z"`},
		{"zero", time.Time{}, `"0001-01-01T00:00:00Z"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(AutoTime(tc.at))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("MarshalJSON = %s, want %s", got, tc.want)
			}
		})
	}
}
