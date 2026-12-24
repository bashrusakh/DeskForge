package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestOrganizationsEnabledDefaultAndEnvOverride(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("app:\n  token-expire: 1h\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTDESK_API_APP_ORGANIZATIONS_ENABLED", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.App.OrganizationsEnabled {
		t.Fatal("organization feature default must be false")
	}
	// Environment override works even when the older config file omits the key.
	t.Setenv("RUSTDESK_API_APP_ORGANIZATIONS_ENABLED", "true")
	Init(&cfg, path)
	if !cfg.App.OrganizationsEnabled {
		t.Fatal("environment did not enable the organization feature")
	}
	t.Setenv("RUSTDESK_API_APP_ORGANIZATIONS_ENABLED", "false")
	Init(&cfg, path)
	if cfg.App.OrganizationsEnabled {
		t.Fatal("explicit false did not disable the organization feature")
	}
}
