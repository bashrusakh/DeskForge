package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestAuditRetentionConfigFromYAMLAndEnv(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("audit:\n  retention-days: 30\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("RUSTDESK_API_AUDIT_RETENTION_DAYS", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.Audit.RetentionDays != 30 {
		t.Fatalf("retention-days = %d, want 30 from YAML", cfg.Audit.RetentionDays)
	}

	// The key is bound explicitly so env overrides work with an older config
	// file that predates the setting.
	t.Setenv("RUSTDESK_API_AUDIT_RETENTION_DAYS", "7")
	Init(&cfg, path)
	if cfg.Audit.RetentionDays != 7 {
		t.Fatalf("retention-days = %d, want 7 from env", cfg.Audit.RetentionDays)
	}
}
