package service

import (
	"reflect"
	"sort"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestRelayListReplayPersistence(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.ServerCmdState{}); err != nil {
		t.Fatal(err)
	}
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
	svc := &ServerCmdService{}
	target := model.ServerCmdTargetRelayServer
	persist := func(cmd, option string) {
		t.Helper()
		if err := svc.PersistCmd(target, cmd, option); err != nil {
			t.Fatal(err)
		}
	}
	assertOptions := func(cmd string, want ...string) {
		t.Helper()
		var got []string
		if err := db.Model(&model.ServerCmdState{}).Where("target = ? AND cmd = ?", target, cmd).Pluck("option", &got).Error; err != nil {
			t.Fatal(err)
		}
		sort.Strings(got)
		sort.Strings(want)
		if len(got) != len(want) || (len(got) > 0 && !reflect.DeepEqual(got, want)) {
			t.Fatalf("%s: got %v, want %v", cmd, got, want)
		}
	}

	// Legacy rows can contain packed arguments and short aliases.
	for _, row := range []model.ServerCmdState{
		{Target: target, Cmd: "blocklist-add", Option: "192.0.2.1|192.0.2.2"},
		{Target: target, Cmd: "blocklist-add", Option: "::ffff:192.0.2.9|2001:0DB8:0:0:0:0:0:1"},
		{Target: target, Cmd: "Ba", Option: "192.0.2.3"},
		{Target: target, Cmd: "Br", Option: "192.0.2.3"},
		{Target: target, Cmd: "blacklist-add", Option: "192.0.2.1"},
		{Target: model.ServerCmdTargetIdServer, Cmd: "rs", Option: "example.com"},
	} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	persist("Br", "192.0.2.1")
	assertOptions("blocklist-add", "192.0.2.2", "192.0.2.9", "2001:db8::1")
	assertOptions("Ba")
	assertOptions("Br")
	// A legacy mapped-IPv6 row is removed by its equivalent IPv4 address.
	persist("Br", "192.0.2.9")
	assertOptions("blocklist-add", "192.0.2.2", "2001:db8::1")
	// Expanded and compressed IPv6 forms share one persisted key.
	persist("Br", "2001:0DB8:0:0:0:0:0:1")
	assertOptions("blocklist-add", "192.0.2.2")
	persist("Ba", "192.0.2.2|192.0.2.4")
	assertOptions("blocklist-add", "192.0.2.2", "192.0.2.4")
	persist("blocklist-remove", "192.0.2.2|192.0.2.4")
	assertOptions("blocklist-add")
	persist("blocklist-add", "192.0.2.5|192.0.2.6")
	// The relay parser reads the first ASCII-space-delimited argument.
	persist("blocklist-remove", " all")
	assertOptions("blocklist-add", "192.0.2.5", "192.0.2.6")
	persist("blocklist-remove", "all trailing")
	assertOptions("blocklist-add")
	persist("ba", "::ffff:192.0.2.7")
	assertOptions("blacklist-add", "192.0.2.1", "192.0.2.7")
	persist("br", "192.0.2.7")
	assertOptions("blacklist-add", "192.0.2.1")
	persist("br", "all")
	assertOptions("blacklist-add")
	rows, err := svc.AllCmdStates()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Target == target {
			t.Fatalf("cleared relay list would replay: %+v", row)
		}
	}
	var count int64
	if err := db.Model(&model.ServerCmdState{}).Where("target = ? AND cmd = ?", model.ServerCmdTargetIdServer, "rs").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("unrelated ID server state changed: %d (%v)", count, err)
	}
}

// SQLite's NOCASE simulates a case-insensitive cmd column. The relay uses
// case-sensitive short aliases, so SQL matching must never mix the two lists.
func TestRelayListReplayCaseInsensitiveCommandColumn(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.Exec(`CREATE TABLE server_cmd_states (
		id integer primary key, target text, cmd text COLLATE NOCASE,
		option text, identity_key text, created_at timestamp, updated_at timestamp
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE UNIQUE INDEX idx_server_cmd_states_identity_key ON server_cmd_states (identity_key)`).Error; err != nil {
		t.Fatal(err)
	}
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
	target := model.ServerCmdTargetRelayServer
	for _, row := range []model.ServerCmdState{
		{Target: target, Cmd: "Ba", Option: "192.0.2.1"},
		{Target: target, Cmd: "ba", Option: "192.0.2.2"},
	} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := &ServerCmdService{}
	if err := svc.PersistCmd(target, "Br", "all"); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.AllCmdStates()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Cmd != "ba" || rows[0].Option != "192.0.2.2" {
		t.Fatalf("clearing blocklist altered blacklist aliases: %+v", rows)
	}
	if err := svc.PersistCmd(target, "Ba", "192.0.2.3"); err != nil {
		t.Fatal(err)
	}
	if err := svc.PersistCmd(target, "br", "all"); err != nil {
		t.Fatal(err)
	}
	rows, err = svc.AllCmdStates()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Cmd != "blocklist-add" || rows[0].Option != "192.0.2.3" {
		t.Fatalf("clearing blacklist altered blocklist entries: %+v", rows)
	}
}

func TestNormalizeRelayListIP(t *testing.T) {
	for input, want := range map[string]string{
		"192.0.2.1":             "192.0.2.1",
		"::ffff:192.0.2.1":      "192.0.2.1",
		"::ffff:127.0.0.1":      "127.0.0.1",
		"::192.0.2.1":           "192.0.2.1",
		"::127.0.0.1":           "127.0.0.1",
		"::1":                   "::1",
		"::":                    "0.0.0.0",
		"2001:0DB8:0:0:0:0:0:1": "2001:db8::1",
		"fe80::1%eth0":          "fe80::1%eth0",
		"not-an-ip":             "not-an-ip",
	} {
		if got := normalizeRelayListIP(input); got != want {
			t.Errorf("normalizeRelayListIP(%q) = %q, want %q", input, got, want)
		}
	}
}
