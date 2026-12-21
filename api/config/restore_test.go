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
