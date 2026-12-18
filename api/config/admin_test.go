package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestAdminInitInternalPort(t *testing.T) {
	if DefaultInternalPort != 21120 {
		t.Fatalf("DefaultInternalPort = %d, want 21120", DefaultInternalPort)
	}
	admin := Admin{}
	admin.Init()
	if admin.InternalPort != DefaultInternalPort {
		t.Fatalf("InternalPort = %d, want default %d", admin.InternalPort, DefaultInternalPort)
	}
	admin = Admin{InternalPort: 23456}
	admin.Init()
	if admin.InternalPort != 23456 {
		t.Fatalf("InternalPort = %d, want configured 23456", admin.InternalPort)
	}
}

// The internal listener port is deployment configuration: the environment
// must reach the loaded config, not only the struct default.
func TestAdminInternalPortEnvironment(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("admin:\n  title: test\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("RUSTDESK_API_ADMIN_INTERNAL_PORT", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.Admin.InternalPort != DefaultInternalPort {
		t.Fatalf("InternalPort = %d, want default %d", cfg.Admin.InternalPort, DefaultInternalPort)
	}

	t.Setenv("RUSTDESK_API_ADMIN_INTERNAL_PORT", "23456")
	Init(&cfg, path)
	if cfg.Admin.InternalPort != 23456 {
		t.Fatalf("InternalPort = %d, want 23456 from the environment", cfg.Admin.InternalPort)
	}
}

// The port has one authoritative representation: the environment. A leftover
// YAML key must not move the API listener away from the port HBBS queries.
func TestAdminInternalPortIgnoresConfigFile(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	// Shared with HBBS (server/src/api_policy.rs); both sides pin the literal
	// so a rename cannot silently split the two readers.
	if InternalPortEnv != "RUSTDESK_API_ADMIN_INTERNAL_PORT" {
		t.Fatalf("InternalPortEnv = %q", InternalPortEnv)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("admin:\n  internal-port: 29999\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTDESK_API_ADMIN_INTERNAL_PORT", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.Admin.InternalPort != DefaultInternalPort {
		t.Fatalf("InternalPort = %d, want default %d: the YAML key is a retired representation", cfg.Admin.InternalPort, DefaultInternalPort)
	}
	t.Setenv("RUSTDESK_API_ADMIN_INTERNAL_PORT", "23456")
	Init(&cfg, path)
	if cfg.Admin.InternalPort != 23456 {
		t.Fatalf("InternalPort = %d, want 23456 from the environment", cfg.Admin.InternalPort)
	}

	// An explicit invalid value is reported and keeps the shared default
	// rather than silently listening somewhere HBBS never queries.
	t.Setenv("RUSTDESK_API_ADMIN_INTERNAL_PORT", "not-a-port")
	Init(&cfg, path)
	if cfg.Admin.InternalPort != DefaultInternalPort {
		t.Fatalf("InternalPort = %d, want default %d for an invalid value", cfg.Admin.InternalPort, DefaultInternalPort)
	}
}
