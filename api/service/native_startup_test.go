package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestNativeStartupMutation(t *testing.T) {
	for _, tc := range []struct {
		target, cmd, option, wantCmd, wantOption string
		ok bool
	}{
		{"21115", "ml", "Y", "ml", "Y", true},
		{"21115", "ml Y", "", "ml", "Y", true},
		{"21115", "must-login", "N", "must-login", "N", true},
		{"21115", "aur", "", "", "", false},
		{"21115", "ic", "123", "", "", false},
		{"21117", "Ba", "192.0.2.8", "Ba", "192.0.2.8", true},
		{"21117", "B", "192.0.2.8", "", "", false},
		{"21117", "ml", "Y", "", "", false},
	} {
		cmd, option, ok := NativeStartupMutation(tc.target, tc.cmd, tc.option)
		if cmd != tc.wantCmd || option != tc.wantOption || ok != tc.ok {
			t.Fatalf("unexpected mutation for %+v: %q %q %t", tc, cmd, option, ok)
		}
	}
	for _, tc := range []struct{ cmd, option string }{
		{"ml", "invalid"}, {"aur", " Y"}, {"tb", "NaN"}, {"tb", "0"}, {"t", "-1"},
		{"rs", "relay.example,"}, {"rs", "https://relay.example"}, {"rs", "a.example b.example"},
	} {
		if ValidateNativeStartupMutation(tc.cmd, tc.option) == nil {
			t.Fatalf("accepted invalid mutation %+v", tc)
		}
	}
}

func TestNativeStartupStateExport(t *testing.T) {
	t.Setenv("DESKFORGE_DOMAIN", "")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ServerCmdState{}); err != nil {
		t.Fatal(err)
	}
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
	for _, row := range []model.ServerCmdState{
		{Target: "21115", Cmd: "ml", Option: "N"},
		{Target: "21117", Cmd: "Ba", Option: "192.0.2.8"},
		{Target: "21115", Cmd: "must-login", Option: "Y"},
		{Target: "21115", Cmd: "ib", Option: "1"},
		{Target: "21115", Cmd: "rs", Option: "relay.example.org"},
	} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	svc := &ServerCmdService{}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := svc.ExportNativeStartupState("21115", path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ml N", "must-login Y", "rs relay.example.org"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	t.Setenv("DESKFORGE_DOMAIN", "desk.example.org")
	commands, err := svc.NativeStartupCommands("21115")
	if err != nil || !reflect.DeepEqual(commands, []string{"ml N", "must-login Y"}) {
		t.Fatalf("standalone relay override not locked: %v %v", commands, err)
	}
	t.Setenv("DESKFORGE_DOMAIN", "")
	if err := svc.PersistCmd("21115", "relay-servers", "a.example:21117,b.example:21117"); err != nil { t.Fatal(err) }
	if err := svc.PersistCmd("21115", "rs", "c.example:21117"); err != nil { t.Fatal(err) }
	commands, err = svc.NativeStartupCommands("21115")
	if err != nil || !reflect.DeepEqual(commands, []string{"ml N", "must-login Y", "rs c.example:21117"}) {
		t.Fatalf("relay aliases did not resolve to one setting: %v %v", commands, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("native snapshot is not private: %v %v", info, err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := svc.ExportNativeStartupState("21115", path); err == nil {
		t.Fatal("database failure was treated as an empty policy")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(data) {
		t.Fatal("failed export replaced the last snapshot")
	}
}
