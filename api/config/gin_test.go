package config

import (
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestValidateTrustedProxies(t *testing.T) {
	for _, valid := range []string{
		"",
		"  ",
		"127.0.0.1",
		"127.0.0.1, 10.0.0.0/8",
		"::1, 2001:db8::/32",
	} {
		if err := ValidateTrustedProxies(valid); err != nil {
			t.Fatalf("valid %q rejected: %v", valid, err)
		}
	}
	for _, invalid := range []string{
		"0.0.0.0/0",
		"::/0",
		"127.0.0.1, 0.0.0.0/0",
		"nonsense",
		"10.0.0.0/8,",
	} {
		if err := ValidateTrustedProxies(invalid); err == nil {
			t.Fatalf("invalid %q accepted", invalid)
		}
	}
}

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
