package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestRequireAdminMFAConfig(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("app:\n  token-expire: 1h\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTDESK_API_APP_REQUIRE_ADMIN_MFA", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.App.RequireAdminMFA {
		t.Fatal("legacy configuration unexpectedly enabled mandatory enrollment")
	}
	t.Setenv("RUSTDESK_API_APP_REQUIRE_ADMIN_MFA", "true")
	Init(&cfg, path)
	if !cfg.App.RequireAdminMFA {
		t.Fatal("environment did not enable the mandatory policy")
	}
	t.Setenv("RUSTDESK_API_APP_REQUIRE_ADMIN_MFA", "false")
	Init(&cfg, path)
	if cfg.App.RequireAdminMFA {
		t.Fatal("explicit operator rollback did not disable the policy")
	}
}
