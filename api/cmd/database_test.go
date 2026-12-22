package main

import (
	"os"
	"strings"
	"testing"

	"rustdesk-server/api/global"
)

func TestInitGlobalDatabaseErrors(t *testing.T) {
	t.Run("unknown gorm type", func(t *testing.T) {
		t.Setenv("RUSTDESK_API_GORM_TYPE", "")
		global.ConfigPath = prepareIsolatedStartup(t, nil)
		if err := os.WriteFile(global.ConfigPath, []byte("gorm:\n  type: not-a-database\n  max-idle-conns: 1\n  max-open-conns: 2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := InitGlobal(false)
		if err == nil || !strings.Contains(err.Error(), "gorm.type") {
			t.Fatalf("InitGlobal() error = %v, want gorm.type validation error", err)
		}
	})

	t.Run("sqlite initialization error", func(t *testing.T) {
		global.ConfigPath = prepareIsolatedStartup(t, nil)
		if err := os.RemoveAll("data"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("data", []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := InitGlobal(false)
		if err == nil || !strings.Contains(err.Error(), "initialize SQLite database") {
			t.Fatalf("InitGlobal() error = %v, want SQLite initialization error", err)
		}
	})
}
