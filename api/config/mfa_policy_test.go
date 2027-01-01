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

func TestRequireOrgAdminMFAConfig(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "legacy.yaml")
	if err := os.WriteFile(legacyPath, []byte("app:\n  token-expire: 1h\n"), 0600); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(filePath, []byte("app:\n  require-org-admin-mfa: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA", "")
	var cfg Config
	Init(&cfg, legacyPath)
	if cfg.App.RequireOrgAdminMFA {
		t.Fatal("legacy configuration unexpectedly enabled org-admin enrollment")
	}
	t.Setenv("RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA", "true")
	Init(&cfg, legacyPath)
	if !cfg.App.RequireOrgAdminMFA {
		t.Fatal("environment did not enable org-admin enrollment")
	}
	t.Setenv("RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA", "")
	Init(&cfg, filePath)
	if !cfg.App.RequireOrgAdminMFA {
		t.Fatal("config file did not enable org-admin enrollment")
	}
	t.Setenv("RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA", "false")
	Init(&cfg, filePath)
	if cfg.App.RequireOrgAdminMFA {
		t.Fatal("environment did not override the config file")
	}
}
