package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestRetiredBuilderAPIBaseDoesNotPreventConfigLoad(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("app:\n  api-base: https://old.example\n  token-expire: 1h\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var cfg Config
	Init(&cfg, path)
	if cfg.App.TokenExpire != time.Hour {
		t.Fatalf("token-expire = %v, want 1h", cfg.App.TokenExpire)
	}
}
