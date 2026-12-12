package admin

import "testing"

func TestParsePeerCounts(t *testing.T) {
	for _, raw := range []string{"", "unsupported", "5", "5 2 extra", "-1 0", "3 -1", "3 4", "x 2", "3 x"} {
		if total, online := parsePeerCounts(raw); total != nil || online != nil {
			t.Errorf("accepted invalid counters %q", raw)
		}
	}
	for _, test := range []struct {
		raw string
		total, online int64
	}{
		{"0 0\n", 0, 0},
		{"25 7\n", 25, 7},
	} {
		total, online := parsePeerCounts(test.raw)
		if total == nil || online == nil || *total != test.total || *online != test.online {
			t.Errorf("wrong counters for %q", test.raw)
		}
	}
}
