package admin

import (
	"testing"
	"time"
)

func TestHistoryRangeBounds(t *testing.T) {
	from, to, err := (HistoryRange{CreatedFrom: "2026-10-25T01:00:00+02:00", CreatedTo: "2026-10-25T03:00:00+01:00"}).Bounds()
	if err != nil || from.Format(time.RFC3339) != "2026-10-24T23:00:00Z" || to.Format(time.RFC3339) != "2026-10-25T02:00:00Z" {
		t.Fatalf("unexpected bounds: %v %v %v", from, to, err)
	}
	for _, q := range []HistoryRange{
		{CreatedFrom: "2026-10-25"},
		{CreatedTo: "invalid"},
		{CreatedFrom: "2026-10-25T01:00:00Z", CreatedTo: "2026-10-25T01:00:00Z"},
		{CreatedFrom: "2026-10-25T02:00:00Z", CreatedTo: "2026-10-25T01:00:00Z"},
	} {
		if _, _, err := q.Bounds(); err == nil {
			t.Fatalf("accepted invalid range: %+v", q)
		}
	}
	from, to, err = (HistoryRange{}).Bounds()
	if err != nil || !from.IsZero() || !to.IsZero() {
		t.Fatalf("empty range should be unrestricted")
	}
}
