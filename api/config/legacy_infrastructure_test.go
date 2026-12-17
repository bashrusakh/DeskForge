package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestLegacyInfrastructureConfigIgnored(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	legacy := []byte(`app:
  token-expire: 2h
oss:
  access-key-id: obsolete
  expire-time: invalid
cache:
  type: redis
  redis-db: invalid
redis:
  db: invalid
`)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUSTDESK_API_APP_TOKEN_EXPIRE", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.App.TokenExpire != 2*time.Hour {
		t.Fatalf("token expiry = %s, want 2h", cfg.App.TokenExpire)
	}
}
