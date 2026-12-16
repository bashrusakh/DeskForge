package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestSwaggerConfigDefaultAndExplicitOverride(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, env string
		want            int
	}{
		{"default", "app:\n  token-expire: 1h\n", "", 1},
		{"explicit YAML disabled", "app:\n  show-swagger: 0\n", "", 0},
		{"environment disables default", "app:\n  token-expire: 1h\n", "0", 0},
		{"environment overrides YAML", "app:\n  show-swagger: 0\n", "1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			t.Setenv("RUSTDESK_API_APP_SHOW_SWAGGER", tc.env)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0600); err != nil {
				t.Fatal(err)
			}
			var cfg Config
			Init(&cfg, path)
			if cfg.App.ShowSwagger != tc.want {
				t.Fatalf("show-swagger = %d, want %d", cfg.App.ShowSwagger, tc.want)
			}
		})
	}
}
