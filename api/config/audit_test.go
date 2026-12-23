package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestAuditRetentionConfig(t *testing.T) {
	if DefaultAuditRetentionDays != 90 {
		t.Fatalf("DefaultAuditRetentionDays = %d, want 90", DefaultAuditRetentionDays)
	}
	cases := []struct {
		name    string
		content string
		env     string
		want    int
	}{
		{"key omitted defaults to 90", "lang: en\n", "", 90},
		{"yaml value", "audit:\n  retention-days: 30\n", "", 30},
		{"yaml explicit zero keeps forever", "audit:\n  retention-days: 0\n", "", 0},
		{"env overrides older config missing key", "lang: en\n", "7", 7},
		{"env zero overrides yaml", "audit:\n  retention-days: 30\n", "0", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			t.Setenv("RUSTDESK_API_AUDIT_RETENTION_DAYS", tc.env)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			var cfg Config
			Init(&cfg, path)
			if cfg.Audit.RetentionDays != tc.want {
				t.Fatalf("retention-days = %d, want %d", cfg.Audit.RetentionDays, tc.want)
			}
		})
	}
}
