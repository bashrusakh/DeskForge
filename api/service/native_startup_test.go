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
		ok                                       bool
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
		{"tb", "1_0"}, {"tb", "0x1p2"}, {"dt", "1_0"}, {"ls", "0X1P2"},
		{"t", "1_0"}, {"t", "0x10"}, {"t", "+1"},
	} {
		if ValidateNativeStartupMutation(tc.cmd, tc.option) == nil {
			t.Fatalf("accepted invalid mutation %+v", tc)
		}
	}
	for _, tc := range []struct{ cmd, option string }{
		{"dt", "0.5"}, {"downgrade-threshold", "1e3"}, {"ls", "1E+2"},
		{"tb", "128"}, {"sb", ".5"}, {"t", "01"}, {"t", "18446744073709551"},
	} {
		if err := ValidateNativeStartupMutation(tc.cmd, tc.option); err != nil {
			t.Fatalf("rejected valid mutation %+v: %v", tc, err)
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
	if err := svc.persistCmd("21115", "relay-servers", "a.example:21117,b.example:21117"); err != nil { t.Fatal(err) }
	if err := svc.persistCmd("21115", "rs", "c.example:21117"); err != nil { t.Fatal(err) }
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

func TestNativeStartupStateExportRejectsMalformedRows(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  model.ServerCmdState
	}{
		{"invalid boolean", model.ServerCmdState{Target: "21115", Cmd: "ml", Option: "maybe"}},
		{"missing argument", model.ServerCmdState{Target: "21115", Cmd: "rs", Option: ""}},
		{"nan limit", model.ServerCmdState{Target: "21117", Cmd: "tb", Option: "NaN"}},
		{"zero limit", model.ServerCmdState{Target: "21117", Cmd: "tb", Option: "0"}},
		{"negative delay", model.ServerCmdState{Target: "21117", Cmd: "t", Option: "-1"}},
		{"leading space option", model.ServerCmdState{Target: "21115", Cmd: "ml", Option: " Y"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			if err := db.Create(&tc.row).Error; err != nil {
				t.Fatal(err)
			}
			svc := &ServerCmdService{}
			path := filepath.Join(t.TempDir(), "state.json")
			original := []byte(`["ml Y"]`)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if err := svc.ExportNativeStartupState(tc.row.Target, path); err == nil {
				t.Fatal("malformed saved row was exported or skipped")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(original) {
				t.Fatal("failed export replaced the previous snapshot")
			}
		})
	}
}

func TestNativeStartupStateExportEmpty(t *testing.T) {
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
	svc := &ServerCmdService{}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := svc.ExportNativeStartupState("21117", path); err != nil {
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
	if string(data) != "[]\n" || len(got) != 0 {
		t.Fatalf("empty policy did not export an empty snapshot: %s", data)
	}
}
