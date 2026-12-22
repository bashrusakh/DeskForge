package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/orm"
)

func TestBuildPostgresDSN(t *testing.T) {
	t.Setenv("PGPASSFILE", filepath.Join(t.TempDir(), "missing.pgpass"))

	t.Run("special characters", func(t *testing.T) {
		cfg := config.Postgresql{
			Host:     "db.example",
			Port:     "5432",
			User:     "desk user",
			Password: "p a's\\s:w@/?%&= TimeZone=bad",
			Dbname:   "desk/db",
			Sslmode:  "require",
			TimeZone: "Asia/Shanghai",
		}
		dsn, err := buildPostgresDSN(cfg, 1500*time.Millisecond)
		if err != nil {
			t.Fatalf("buildPostgresDSN: %v", err)
		}
		parsed, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("pgx.ParseConfig(%q): %v", dsn, err)
		}
		if parsed.Host != cfg.Host || parsed.Port != 5432 || parsed.User != cfg.User ||
			parsed.Password != cfg.Password || parsed.Database != cfg.Dbname {
			t.Fatalf("parsed connection fields = host %q port %d user %q password %q db %q",
				parsed.Host, parsed.Port, parsed.User, parsed.Password, parsed.Database)
		}
		if parsed.ConnectTimeout != 2*time.Second {
			t.Fatalf("connect timeout = %v, want 2s", parsed.ConnectTimeout)
		}
		if parsed.TLSConfig == nil {
			t.Fatal("sslmode=require did not configure TLS")
		}
		if !strings.HasPrefix(dsn, "TimeZone=Asia/Shanghai ") || strings.Count(dsn, "TimeZone=") != 1 {
			t.Fatalf("DSN TimeZone form = %q", dsn)
		}
		if parsed.RuntimeParams["TimeZone"] != cfg.TimeZone {
			t.Fatalf("runtime TimeZone = %q, want %q", parsed.RuntimeParams["TimeZone"], cfg.TimeZone)
		}
	})

	t.Run("empty optional fields", func(t *testing.T) {
		cfg := config.Postgresql{
			Host: "127.0.0.1", Port: "5432", User: "desk",
			Password: "", Dbname: "postgres", Sslmode: "", TimeZone: "",
		}
		dsn, err := buildPostgresDSN(cfg, 10*time.Second)
		if err != nil {
			t.Fatalf("buildPostgresDSN: %v", err)
		}
		parsed, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("pgx.ParseConfig(%q): %v", dsn, err)
		}
		if parsed.Password != "" || parsed.Database != "postgres" || parsed.User != "desk" ||
			parsed.Host != "127.0.0.1" || parsed.Port != 5432 || parsed.ConnectTimeout != 10*time.Second {
			t.Fatalf("parsed empty-field connection = %+v", parsed)
		}
		if strings.Contains(dsn, "TimeZone=") {
			t.Fatalf("empty time zone emitted in DSN %q", dsn)
		}
	})

	t.Run("invalid time zone", func(t *testing.T) {
		cfg := config.Postgresql{Password: "do-not-leak", TimeZone: "Asia/Shang hai"}
		_, err := buildPostgresDSN(cfg, time.Second)
		if err == nil || strings.Contains(err.Error(), cfg.Password) {
			t.Fatalf("error = %v, want sanitized time-zone rejection", err)
		}
	})

	t.Run("short timeout", func(t *testing.T) {
		if _, err := buildPostgresDSN(config.Postgresql{}, 500*time.Millisecond); err == nil {
			t.Fatal("sub-second connect timeout accepted")
		}
	})
}

func TestBuildMySQLDSN(t *testing.T) {
	cfg := config.Mysql{
		Username: "desk",
		Password: "p@ss:w/rd?#&% ",
		Addr:     "db.example:3306",
		Dbname:   "desk forge",
		Tls:      "skip-verify",
	}
	dsn, err := buildMySQLDSN(cfg, 5*time.Second)
	if err != nil {
		t.Fatalf("buildMySQLDSN: %v", err)
	}
	parsed, err := mysqlDriver.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("mysql.ParseDSN(%q): %v", dsn, err)
	}
	if parsed.User != cfg.Username || parsed.Passwd != cfg.Password || parsed.Addr != cfg.Addr ||
		parsed.DBName != cfg.Dbname || parsed.Net != "tcp" || !parsed.ParseTime ||
		parsed.Loc.String() != "Local" || parsed.Timeout != 5*time.Second {
		t.Fatalf("parsed MySQL connection = %+v", parsed)
	}
	if parsed.ReadTimeout != 0 || parsed.WriteTimeout != 0 {
		t.Fatalf("statement timeouts set: read=%v write=%v", parsed.ReadTimeout, parsed.WriteTimeout)
	}
	if parsed.TLSConfig != "skip-verify" || parsed.TLS == nil || !parsed.TLS.InsecureSkipVerify {
		t.Fatalf("TLS = %+v (config %q)", parsed.TLS, parsed.TLSConfig)
	}
	if !strings.Contains(dsn, "charset=utf8mb4") {
		t.Fatalf("charset missing from DSN %q", dsn)
	}

	for _, tlsMode := range []string{"false", "true", "skip-verify", "preferred"} {
		t.Run("tls "+tlsMode, func(t *testing.T) {
			cfg.Tls = tlsMode
			built, err := buildMySQLDSN(cfg, time.Second)
			if err != nil {
				t.Fatalf("buildMySQLDSN: %v", err)
			}
			got, err := mysqlDriver.ParseDSN(built)
			if err != nil {
				t.Fatalf("ParseDSN: %v", err)
			}
			if got.TLSConfig != tlsMode || (tlsMode == "false") != (got.TLS == nil) {
				t.Fatalf("TLSConfig=%q TLS=%v for mode %q", got.TLSConfig, got.TLS, tlsMode)
			}
		})
	}

	cfg.Tls = "false"
	serverDSN, err := buildMySQLServerDSN(cfg, 5*time.Second)
	if err != nil {
		t.Fatalf("buildMySQLServerDSN: %v", err)
	}
	serverCfg, err := mysqlDriver.ParseDSN(serverDSN)
	if err != nil {
		t.Fatalf("ParseDSN server DSN: %v", err)
	}
	if serverCfg.DBName != "" || serverCfg.Timeout != 5*time.Second || serverCfg.TLSConfig != "false" {
		t.Fatalf("server DSN = %+v", serverCfg)
	}

	cfg.Tls = "not-registered"
	cfg.Password = "do-not-leak"
	if _, err := buildMySQLDSN(cfg, time.Second); err == nil || strings.Contains(err.Error(), cfg.Password) {
		t.Fatalf("error = %v, want sanitized invalid TLS rejection", err)
	}
}

func TestMySQLDatabaseCreationSQL(t *testing.T) {
	for _, tc := range []struct {
		name, dbName, want string
		wantErr            bool
	}{
		{"normal", "deskforge", "CREATE DATABASE IF NOT EXISTS `deskforge` DEFAULT CHARSET utf8mb4", false},
		{"backtick", "desk`forge", "CREATE DATABASE IF NOT EXISTS `desk``forge` DEFAULT CHARSET utf8mb4", false},
		{"injection", "x; DROP DATABASE y", "CREATE DATABASE IF NOT EXISTS `x; DROP DATABASE y` DEFAULT CHARSET utf8mb4", false},
		{"empty", "", "", true},
		{"nul", "bad\x00name", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mysqlCreateDatabaseSQL(tc.dbName)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("mysqlCreateDatabaseSQL(%q) = %q, %v; want %q, err=%v", tc.dbName, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestMySQLDatabaseFlow(t *testing.T) {
	cfg := config.Mysql{
		Username: "desk", Password: "secret", Addr: "127.0.0.1:3306",
		Dbname: "desk`forge", Tls: "false",
	}
	gormCfg := config.Gorm{
		Type:            config.TypeMysql,
		MaxIdleConns:    1,
		MaxOpenConns:    2,
		ConnMaxLifetime: time.Minute,
		ConnMaxIdleTime: time.Second,
		ConnectTimeout:  3 * time.Second,
	}
	writer := log.New(io.Discard, "", 0)
	unknownDB := &mysqlDriver.MySQLError{Number: 1049, Message: "Unknown database"}

	t.Run("creates and retries", func(t *testing.T) {
		wantDB := &gorm.DB{}
		opens, creates := 0, 0
		var dsns []string
		open := func(c *orm.MysqlConfig, _ gormlogger.Writer) (*gorm.DB, error) {
			opens++
			dsns = append(dsns, c.Dsn)
			if opens == 1 {
				return nil, fmt.Errorf("initialize: %w", unknownDB)
			}
			if c.MaxOpenConns != gormCfg.MaxOpenConns || c.ConnMaxLifetime != gormCfg.ConnMaxLifetime {
				t.Fatalf("open pool config = %+v", c)
			}
			return wantDB, nil
		}
		create := func(got config.Mysql, timeout time.Duration, _ gormlogger.Writer) error {
			creates++
			if got != cfg || timeout != gormCfg.ConnectTimeout {
				t.Fatalf("create args = %+v, %v", got, timeout)
			}
			return nil
		}
		db, err := openMySQLDatabaseWith(cfg, gormCfg, writer, open, create)
		if err != nil || db != wantDB || opens != 2 || creates != 1 {
			t.Fatalf("openMySQLDatabaseWith = (%v, %v), opens=%d creates=%d", db, err, opens, creates)
		}
		if len(dsns) != 2 || dsns[0] != dsns[1] {
			t.Fatalf("retry DSNs = %v", dsns)
		}
	})

	t.Run("propagates non-missing error", func(t *testing.T) {
		authErr := errors.New("access denied")
		opens := 0
		open := func(*orm.MysqlConfig, gormlogger.Writer) (*gorm.DB, error) {
			opens++
			return nil, authErr
		}
		create := func(config.Mysql, time.Duration, gormlogger.Writer) error {
			t.Fatal("create called for non-missing database error")
			return nil
		}
		if _, err := openMySQLDatabaseWith(cfg, gormCfg, writer, open, create); !errors.Is(err, authErr) || opens != 1 {
			t.Fatalf("error = %v, opens = %d", err, opens)
		}
	})

	t.Run("create failure does not retry", func(t *testing.T) {
		createErr := errors.New("CREATE denied")
		opens := 0
		open := func(*orm.MysqlConfig, gormlogger.Writer) (*gorm.DB, error) {
			opens++
			return nil, unknownDB
		}
		create := func(config.Mysql, time.Duration, gormlogger.Writer) error { return createErr }
		_, err := openMySQLDatabaseWith(cfg, gormCfg, writer, open, create)
		if !errors.Is(err, createErr) || opens != 1 || !strings.Contains(err.Error(), "create missing MySQL database") {
			t.Fatalf("error = %v, opens = %d", err, opens)
		}
	})

	t.Run("empty dbname does not create", func(t *testing.T) {
		emptyCfg := cfg
		emptyCfg.Dbname = ""
		open := func(*orm.MysqlConfig, gormlogger.Writer) (*gorm.DB, error) { return nil, unknownDB }
		create := func(config.Mysql, time.Duration, gormlogger.Writer) error {
			t.Fatal("create called for empty database name")
			return nil
		}
		if _, err := openMySQLDatabaseWith(emptyCfg, gormCfg, writer, open, create); !errors.Is(err, unknownDB) {
			t.Fatalf("error = %v, want original unknown database error", err)
		}
	})
}

func TestMySQLPermissionErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		unknown  bool
		permFail bool
	}{
		{"unknown database", &mysqlDriver.MySQLError{Number: 1049}, true, false},
		{"wrapped unknown database", fmt.Errorf("wrap: %w", &mysqlDriver.MySQLError{Number: 1049}), true, false},
		{"access denied database", &mysqlDriver.MySQLError{Number: 1044}, false, true},
		{"access denied login", &mysqlDriver.MySQLError{Number: 1045}, false, true},
		{"create privilege", &mysqlDriver.MySQLError{Number: 1227}, false, true},
		{"other mysql error", &mysqlDriver.MySQLError{Number: 1064}, false, false},
		{"other error", errors.New("boom"), false, false},
		{"nil", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isMySQLUnknownDatabase(tc.err); got != tc.unknown {
				t.Fatalf("isMySQLUnknownDatabase = %v, want %v", got, tc.unknown)
			}
			if got := isMySQLPermissionError(tc.err); got != tc.permFail {
				t.Fatalf("isMySQLPermissionError = %v, want %v", got, tc.permFail)
			}
		})
	}
}

func TestInitGlobalDatabaseErrors(t *testing.T) {
	t.Run("unknown gorm type", func(t *testing.T) {
		t.Setenv("RUSTDESK_API_GORM_TYPE", "")
		global.ConfigPath = prepareIsolatedStartup(t, nil)
		if err := os.WriteFile(global.ConfigPath, []byte("gorm:\n  type: not-a-database\n  max-idle-conns: 1\n  max-open-conns: 2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := InitGlobal(false)
		if err == nil || !strings.Contains(err.Error(), "gorm.type") {
			t.Fatalf("InitGlobal() error = %v, want gorm.type validation error", err)
		}
	})

	t.Run("sqlite initialization error", func(t *testing.T) {
		global.ConfigPath = prepareIsolatedStartup(t, nil)
		if err := os.RemoveAll("data"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("data", []byte("not a directory"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := InitGlobal(false)
		if err == nil || !strings.Contains(err.Error(), "initialize SQLite database") {
			t.Fatalf("InitGlobal() error = %v, want SQLite initialization error", err)
		}
	})
}
