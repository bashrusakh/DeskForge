package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

var gormEnvKeys = []string{
	"RUSTDESK_API_GORM_TYPE",
	"RUSTDESK_API_GORM_MAX_IDLE_CONNS",
	"RUSTDESK_API_GORM_MAX_OPEN_CONNS",
	"RUSTDESK_API_GORM_CONN_MAX_LIFETIME",
	"RUSTDESK_API_GORM_CONN_MAX_IDLE_TIME",
	"RUSTDESK_API_GORM_CONNECT_TIMEOUT",
	"RUSTDESK_API_MYSQL_USERNAME",
	"RUSTDESK_API_MYSQL_PASSWORD",
	"RUSTDESK_API_MYSQL_ADDR",
	"RUSTDESK_API_MYSQL_DBNAME",
	"RUSTDESK_API_MYSQL_TLS",
	"RUSTDESK_API_POSTGRESQL_HOST",
	"RUSTDESK_API_POSTGRESQL_PORT",
	"RUSTDESK_API_POSTGRESQL_USER",
	"RUSTDESK_API_POSTGRESQL_PASSWORD",
	"RUSTDESK_API_POSTGRESQL_DBNAME",
	"RUSTDESK_API_POSTGRESQL_SSLMODE",
	"RUSTDESK_API_POSTGRESQL_TIME_ZONE",
}

func clearGormEnv(t *testing.T) {
	t.Helper()
	for _, key := range gormEnvKeys {
		t.Setenv(key, "")
	}
}

func writeGormTestConfig(t *testing.T, content string) string {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGormConfigDefaultsAndEnvOverrides(t *testing.T) {
	clearGormEnv(t)
	path := writeGormTestConfig(t, "{}\n")
	var cfg Config
	Init(&cfg, path)
	want := Gorm{
		Type:            TypeSqlite,
		MaxIdleConns:    DefaultMaxIdleConns,
		MaxOpenConns:    DefaultMaxOpenConns,
		ConnMaxLifetime: DefaultConnMaxLifetime,
		ConnMaxIdleTime: DefaultConnMaxIdleTime,
		ConnectTimeout:  DefaultConnectTimeout,
	}
	if cfg.Gorm != want {
		t.Fatalf("default gorm config = %+v, want %+v", cfg.Gorm, want)
	}
	if cfg.Postgresql.TimeZone != DefaultPostgresqlTimeZone {
		t.Fatalf("default postgresql.time-zone = %q, want %q", cfg.Postgresql.TimeZone, DefaultPostgresqlTimeZone)
	}

	t.Setenv("RUSTDESK_API_GORM_TYPE", TypePostgresql)
	t.Setenv("RUSTDESK_API_GORM_MAX_IDLE_CONNS", "3")
	t.Setenv("RUSTDESK_API_GORM_MAX_OPEN_CONNS", "12")
	t.Setenv("RUSTDESK_API_GORM_CONN_MAX_LIFETIME", "45m")
	t.Setenv("RUSTDESK_API_GORM_CONN_MAX_IDLE_TIME", "5m")
	t.Setenv("RUSTDESK_API_GORM_CONNECT_TIMEOUT", "7s")
	t.Setenv("RUSTDESK_API_POSTGRESQL_TIME_ZONE", "Europe/Berlin")
	t.Setenv("RUSTDESK_API_POSTGRESQL_SSLMODE", "require")
	t.Setenv("RUSTDESK_API_MYSQL_TLS", "skip-verify")
	Init(&cfg, path)
	if cfg.Gorm.Type != TypePostgresql || cfg.Gorm.MaxIdleConns != 3 || cfg.Gorm.MaxOpenConns != 12 ||
		cfg.Gorm.ConnMaxLifetime != 45*time.Minute || cfg.Gorm.ConnMaxIdleTime != 5*time.Minute ||
		cfg.Gorm.ConnectTimeout != 7*time.Second {
		t.Fatalf("environment gorm config = %+v", cfg.Gorm)
	}
	if cfg.Postgresql.TimeZone != "Europe/Berlin" || cfg.Postgresql.Sslmode != "require" || cfg.Mysql.Tls != "skip-verify" {
		t.Fatalf("environment database fields = %+v / %+v", cfg.Postgresql, cfg.Mysql)
	}
}

func TestGormConfigValidate(t *testing.T) {
	valid := Gorm{
		Type:            TypeMysql,
		MaxIdleConns:    10,
		MaxOpenConns:    100,
		ConnMaxLifetime: time.Minute,
		ConnMaxIdleTime: time.Second,
		ConnectTimeout:  time.Second,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid gorm config rejected: %v", err)
	}
	validIdleAboveOpen := valid
	validIdleAboveOpen.MaxIdleConns = 10
	validIdleAboveOpen.MaxOpenConns = 1
	if err := validIdleAboveOpen.Validate(); err != nil {
		t.Fatalf("gorm config with idle above open rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Gorm)
		key    string
	}{
		{"unknown type", func(g *Gorm) { g.Type = "oracle" }, "gorm.type"},
		{"empty type", func(g *Gorm) { g.Type = "" }, "gorm.type"},
		{"zero open", func(g *Gorm) { g.MaxOpenConns = 0 }, "gorm.max-open-conns"},
		{"negative open", func(g *Gorm) { g.MaxOpenConns = -1 }, "gorm.max-open-conns"},
		{"negative idle", func(g *Gorm) { g.MaxIdleConns = -1 }, "gorm.max-idle-conns"},
		{"negative lifetime", func(g *Gorm) { g.ConnMaxLifetime = -time.Second }, "gorm.conn-max-lifetime"},
		{"negative idle time", func(g *Gorm) { g.ConnMaxIdleTime = -time.Second }, "gorm.conn-max-idle-time"},
		{"zero connect timeout", func(g *Gorm) { g.ConnectTimeout = 0 }, "gorm.connect-timeout"},
		{"sub-second connect timeout", func(g *Gorm) { g.ConnectTimeout = 500 * time.Millisecond }, "gorm.connect-timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("Validate() error = %v, want mention of %s", err, tc.key)
			}
		})
	}
}
