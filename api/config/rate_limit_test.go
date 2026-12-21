package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestRateLimitConfigFromYAMLAndEnv(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("app:\n  rate-limit:\n    public: 5\n    window: 30s\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// YAML values decode into the nested struct (including the duration).
	t.Setenv("RUSTDESK_API_APP_RATE_LIMIT_PUBLIC", "")
	var cfg Config
	Init(&cfg, path)
	if cfg.App.RateLimit.Public != 5 {
		t.Fatalf("public = %d, want 5 from YAML", cfg.App.RateLimit.Public)
	}
	if cfg.App.RateLimit.Window != 30*time.Second {
		t.Fatalf("window = %v, want 30s from YAML", cfg.App.RateLimit.Window)
	}
	// Configs written before per-user/global limits existed keep zero values
	// here; the limiter normalizes them to its defaults.
	if cfg.App.RateLimit.PerUser.User != 0 || cfg.App.RateLimit.Global.Public != 0 {
		t.Fatalf("absent per-user/global keys = %+v, want zero so defaults apply", cfg.App.RateLimit)
	}

	// Environment overrides apply both to YAML keys and to keys absent from
	// the file (bound explicitly in Init).
	t.Setenv("RUSTDESK_API_APP_RATE_LIMIT_PUBLIC", "42")
	t.Setenv("RUSTDESK_API_APP_RATE_LIMIT_SENSITIVE", "7")
	t.Setenv("RUSTDESK_API_APP_REQUEST_BODY_LIMIT", "2048")
	Init(&cfg, path)
	if cfg.App.RateLimit.Public != 42 {
		t.Fatalf("public = %d, want 42 from env", cfg.App.RateLimit.Public)
	}
	if cfg.App.RateLimit.Sensitive != 7 {
		t.Fatalf("sensitive = %d, want 7 from env", cfg.App.RateLimit.Sensitive)
	}
	if cfg.App.RequestBodyLimit != 2048 {
		t.Fatalf("request-body-limit = %d, want 2048 from env", cfg.App.RequestBodyLimit)
	}
}

func TestRateLimitPerUserAndGlobalConfigFromYAMLAndEnv(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	yaml := `app:
  rate-limit:
    per-user:
      user: 11
      admin: 12
      sensitive: 13
    global:
      public: 21
      user: 22
      admin: 23
      sensitive: 24
`
	if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}

	var cfg Config
	Init(&cfg, path)
	if got := cfg.App.RateLimit.PerUser; got.User != 11 || got.Admin != 12 || got.Sensitive != 13 {
		t.Fatalf("per-user = %+v, want {11 12 13} from YAML", got)
	}
	if got := cfg.App.RateLimit.Global; got.Public != 21 || got.User != 22 || got.Admin != 23 || got.Sensitive != 24 {
		t.Fatalf("global = %+v, want {21 22 23 24} from YAML", got)
	}

	// Environment variables override YAML values and also work for keys the
	// file omits.
	t.Setenv("RUSTDESK_API_APP_RATE_LIMIT_PER_USER_USER", "31")
	t.Setenv("RUSTDESK_API_APP_RATE_LIMIT_PER_USER_SENSITIVE", "33")
	t.Setenv("RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_PUBLIC", "41")
	t.Setenv("RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_SENSITIVE", "44")
	Init(&cfg, path)
	if got := cfg.App.RateLimit.PerUser; got.User != 31 || got.Admin != 12 || got.Sensitive != 33 {
		t.Fatalf("per-user = %+v, want env overrides {31 12 33}", got)
	}
	if got := cfg.App.RateLimit.Global; got.Public != 41 || got.User != 22 || got.Admin != 23 || got.Sensitive != 44 {
		t.Fatalf("global = %+v, want env overrides {41 22 23 44}", got)
	}
}
