package config

import (
	"os"
	"path/filepath"
	"testing"
)

// LoadForRestore is the offline restore entry point: a missing file is
// tolerated (the archive may hold the only surviving configuration), while a
// malformed one is not.
func TestLoadForRestoreMissingConfig(t *testing.T) {
	cfg := Config{}
	v, err := LoadForRestore(&cfg, filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil {
		t.Fatalf("missing configuration file: %v", err)
	}
	if v == nil {
		t.Fatal("LoadForRestore returned no viper instance")
	}
}

func TestLoadForRestoreEnvironmentOnlyKeyFile(t *testing.T) {
	t.Setenv("RUSTDESK_API_RUSTDESK_KEY_FILE", "/data/id_ed25519.pub")
	cfg := Config{}
	if _, err := LoadForRestore(&cfg, filepath.Join(t.TempDir(), "missing.yaml")); err != nil {
		t.Fatal(err)
	}
	if cfg.Rustdesk.KeyFile != "/data/id_ed25519.pub" {
		t.Fatalf("key file = %q", cfg.Rustdesk.KeyFile)
	}
}

func TestLoadForRestoreRejectsMalformedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(path, []byte("gorm: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{}
	if _, err := LoadForRestore(&cfg, path); err == nil {
		t.Fatal("malformed configuration was accepted")
	}
}

// TestLoadForRestoreEnvironmentOnlyDatabaseSettings is the regression for a
// restore without a YAML file: Viper's Unmarshal ignores automatic-env keys
// that no YAML key declares, so the database settings must be read directly.
func TestLoadForRestoreEnvironmentOnlyDatabaseSettings(t *testing.T) {
	t.Setenv("RUSTDESK_API_MYSQL_DBNAME", "deskforge")
	t.Setenv("RUSTDESK_API_MYSQL_ADDR", "db.example.com:3306")
	t.Setenv("RUSTDESK_API_POSTGRESQL_HOST", "pg.example.com")
	cfg := Config{}
	if _, err := LoadForRestore(&cfg, filepath.Join(t.TempDir(), "missing.yaml")); err != nil {
		t.Fatal(err)
	}
	if cfg.Mysql.Dbname != "deskforge" || cfg.Mysql.Addr != "db.example.com:3306" || cfg.Postgresql.Host != "pg.example.com" {
		t.Fatalf("env-only database settings were not loaded: %+v", cfg)
	}
}

func TestLoadForRestorePostgresTimeZoneDefaultAndEnv(t *testing.T) {
	t.Setenv("RUSTDESK_API_POSTGRESQL_TIME_ZONE", "")
	cfg := Config{}
	if _, err := LoadForRestore(&cfg, filepath.Join(t.TempDir(), "missing.yaml")); err != nil {
		t.Fatal(err)
	}
	if cfg.Postgresql.TimeZone != DefaultPostgresqlTimeZone {
		t.Fatalf("restore default postgresql.time-zone = %q, want %q", cfg.Postgresql.TimeZone, DefaultPostgresqlTimeZone)
	}

	t.Setenv("RUSTDESK_API_POSTGRESQL_TIME_ZONE", "America/New_York")
	cfg = Config{}
	if _, err := LoadForRestore(&cfg, filepath.Join(t.TempDir(), "missing.yaml")); err != nil {
		t.Fatal(err)
	}
	if cfg.Postgresql.TimeZone != "America/New_York" {
		t.Fatalf("restore env postgresql.time-zone = %q", cfg.Postgresql.TimeZone)
	}
}
