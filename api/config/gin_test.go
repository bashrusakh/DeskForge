package config

import (
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestGinTrustProxyConfig(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join("..", "conf", "config.yaml")

	var cfg Config
	t.Setenv("RUSTDESK_API_GIN_TRUST_PROXY", "")
	Init(&cfg, path)
	if cfg.Gin.TrustProxy != "" {
		t.Fatalf("default trust proxy = %q, want empty", cfg.Gin.TrustProxy)
	}

	cfg = Config{}
	t.Setenv("RUSTDESK_API_GIN_TRUST_PROXY", "10.0.0.0/24, 192.0.2.5")
	Init(&cfg, path)
	if cfg.Gin.TrustProxy != "10.0.0.0/24, 192.0.2.5" {
		t.Fatalf("trust proxy = %q, want environment value", cfg.Gin.TrustProxy)
	}
}
