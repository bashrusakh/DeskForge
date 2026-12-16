package admin

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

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

func TestParseRelayValue(t *testing.T) {
	for _, raw := range []string{"", "unsupported", "NaNMb/s", "+InfMb/s", "-1Mb/s", "10", "10kb/s"} {
		if got := parseRelayValue(raw); got != nil {
			t.Errorf("accepted invalid bandwidth %q: %v", raw, *got)
		}
	}
	for _, test := range []struct {
		raw string
		want float64
	}{
		{"0Mb/s\n", 0},
		{"12.5Mb/s\n", 12.5},
	} {
		if got := parseRelayValue(test.raw); got == nil || *got != test.want {
			t.Errorf("incorrect bandwidth for %q: %v", test.raw, got)
		}
	}
}

func TestParseRelayUsage(t *testing.T) {
	if got := parseRelayUsage(""); got == nil || len(got) != 0 {
		t.Fatal("successful empty usage must be a known zero")
	}
	valid := "192.0.2.1: 20s 0.00MB 3kb/s 2kb/s 0kb/s"
	if got := parseRelayUsage(valid); len(got) != 1 || got[0].Speed != 0 || got[0].Time != 20 {
		t.Errorf("invalid parsed usage: %+v", got)
	}
	for _, raw := range []string{"unsupported", valid+"\nmalformed", "192.0.2.1: 20s 0MB 3kb/s 2kb/s NaNkb/s"} {
		if got := parseRelayUsage(raw); got != nil {
			t.Errorf("accepted invalid usage %q", raw)
		}
	}
}

func TestDatabaseReachable(t *testing.T) {
	ctx := context.Background()
	if databaseReachable(ctx, nil) {
		t.Fatal("missing database reported reachable")
	}
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if !databaseReachable(ctx, db) {
		_ = sqlDB.Close()
		t.Fatal("open database reported unreachable")
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if databaseReachable(ctx, db) {
		t.Fatal("closed database reported reachable")
	}
}
