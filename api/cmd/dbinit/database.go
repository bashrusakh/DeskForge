// Package dbinit builds database DSNs and opens the MySQL database, creating it
// when it is missing. It is a separate package because the API image builds
// cmd/apimain.go as a single file: a sibling file in package main would not be
// linked into that binary.
package dbinit

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/orm"
)

// BuildPostgresDSN builds the PostgreSQL libpq keyword/value connection string.
// The session and timestamp-scan zone is always UTC: PostgreSQL timestamp
// columns carry no zone, so scanning them in another zone re-anchors the
// stored UTC wall clock into a different instant. An empty TimeZone selects
// config.DefaultPostgresqlTimeZone (UTC); any other value is rejected.
func BuildPostgresDSN(cfg config.Postgresql, connectTimeout time.Duration) (string, error) {
	if connectTimeout < time.Second {
		return "", fmt.Errorf("connect timeout must be at least 1s, got %s", connectTimeout)
	}
	zone := cfg.TimeZone
	if zone == "" {
		zone = config.DefaultPostgresqlTimeZone
	}
	if !validPostgresTimeZone(zone) {
		return "", fmt.Errorf("postgresql.time-zone %q contains unsupported characters", zone)
	}
	if zone != config.DefaultPostgresqlTimeZone {
		return "", fmt.Errorf("postgresql.time-zone must be %q, got %q: PostgreSQL timestamps are stored and read in UTC",
			config.DefaultPostgresqlTimeZone, zone)
	}
	fields := make([]string, 0, 8)
	// GORM's PostgreSQL driver scans the keyword/value DSN for TimeZone to
	// configure timestamp scan locations, so keep the zone unquoted and first.
	fields = append(fields, "TimeZone="+zone)
	fields = append(fields,
		"host="+quotePostgresValue(cfg.Host),
		"port="+quotePostgresValue(cfg.Port),
		"user="+quotePostgresValue(cfg.User),
		"password="+quotePostgresValue(cfg.Password),
		"dbname="+quotePostgresValue(cfg.Dbname),
		"sslmode="+quotePostgresValue(cfg.Sslmode),
		"connect_timeout="+strconv.FormatInt(int64((connectTimeout+time.Second-1)/time.Second), 10),
	)
	return strings.Join(fields, " "), nil
}

func validPostgresTimeZone(zone string) bool {
	for _, r := range zone {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '/', r == '_', r == '+', r == '-', r == '.':
		default:
			return false
		}
	}
	return zone != ""
}

func quotePostgresValue(value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	b.WriteByte('\'')
	for i := 0; i < len(value); i++ {
		// Escaping '=' also prevents the driver's TimeZone scan from matching
		// password or other values that contain a TimeZone=... substring.
		if value[i] == '\\' || value[i] == '\'' || value[i] == '=' {
			b.WriteByte('\\')
		}
		b.WriteByte(value[i])
	}
	b.WriteByte('\'')
	return b.String()
}

func buildMySQLDSN(cfg config.Mysql, connectTimeout time.Duration) (string, error) {
	return formatMySQLDSN(cfg, connectTimeout, cfg.Dbname)
}

func buildMySQLServerDSN(cfg config.Mysql, connectTimeout time.Duration) (string, error) {
	return formatMySQLDSN(cfg, connectTimeout, "")
}

func formatMySQLDSN(cfg config.Mysql, connectTimeout time.Duration, database string) (string, error) {
	if connectTimeout < time.Second {
		return "", fmt.Errorf("connect timeout must be at least 1s, got %s", connectTimeout)
	}
	dsnCfg := mysqlDriver.NewConfig()
	dsnCfg.User = cfg.Username
	dsnCfg.Passwd = cfg.Password
	dsnCfg.Net = "tcp"
	dsnCfg.Addr = cfg.Addr
	dsnCfg.DBName = database
	dsnCfg.ParseTime = true
	dsnCfg.Loc = time.UTC
	dsnCfg.Timeout = connectTimeout
	dsnCfg.TLSConfig = cfg.Tls
	dsnCfg.Params = map[string]string{
		"charset":   "utf8mb4",
		"time_zone": "'+00:00'",
	}
	dsn := dsnCfg.FormatDSN()
	if _, err := mysqlDriver.ParseDSN(dsn); err != nil {
		return "", fmt.Errorf("invalid MySQL connection settings: %w", err)
	}
	return dsn, nil
}

// OpenMySQLDatabase opens the configured MySQL database, creating it first
// when the server reports that it does not exist.
func OpenMySQLDatabase(cfg config.Mysql, gormCfg config.Gorm, logwriter gormlogger.Writer) (*gorm.DB, error) {
	return openMySQLDatabaseWith(cfg, gormCfg, logwriter, orm.NewMysql, createMySQLDatabase)
}

type mysqlOpener func(*orm.MysqlConfig, gormlogger.Writer) (*gorm.DB, error)
type mysqlDatabaseCreator func(config.Mysql, time.Duration, gormlogger.Writer) error

func openMySQLDatabaseWith(cfg config.Mysql, gormCfg config.Gorm, logwriter gormlogger.Writer, open mysqlOpener, create mysqlDatabaseCreator) (*gorm.DB, error) {
	dsn, err := buildMySQLDSN(cfg, gormCfg.ConnectTimeout)
	if err != nil {
		return nil, err
	}
	mysqlCfg := &orm.MysqlConfig{
		Dsn:             dsn,
		MaxIdleConns:    gormCfg.MaxIdleConns,
		MaxOpenConns:    gormCfg.MaxOpenConns,
		ConnMaxLifetime: gormCfg.ConnMaxLifetime,
		ConnMaxIdleTime: gormCfg.ConnMaxIdleTime,
	}
	db, err := open(mysqlCfg, logwriter)
	if err == nil {
		return db, nil
	}
	if !isMySQLUnknownDatabase(err) || cfg.Dbname == "" {
		return nil, err
	}
	if err := create(cfg, gormCfg.ConnectTimeout, logwriter); err != nil {
		return nil, fmt.Errorf("create missing MySQL database %q: %w", cfg.Dbname, err)
	}
	db, err = open(mysqlCfg, logwriter)
	if err != nil {
		return nil, fmt.Errorf("open MySQL database %q after creation: %w", cfg.Dbname, err)
	}
	return db, nil
}

func createMySQLDatabase(cfg config.Mysql, connectTimeout time.Duration, logwriter gormlogger.Writer) error {
	statement, err := mysqlCreateDatabaseSQL(cfg.Dbname)
	if err != nil {
		return err
	}
	dsn, err := buildMySQLServerDSN(cfg, connectTimeout)
	if err != nil {
		return err
	}
	db, err := orm.NewMysql(&orm.MysqlConfig{Dsn: dsn, MaxIdleConns: 1, MaxOpenConns: 1}, logwriter)
	if err != nil {
		return fmt.Errorf("connect to MySQL server before creating database %q: %w", cfg.Dbname, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("get MySQL connection for database creation: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	if _, err := sqlDB.Exec(statement); err != nil {
		if isMySQLPermissionError(err) {
			return fmt.Errorf("create MySQL database %q: %w (configured MySQL user lacks CREATE privilege; grant CREATE or create the database beforehand)", cfg.Dbname, err)
		}
		return fmt.Errorf("create MySQL database %q: %w", cfg.Dbname, err)
	}
	return nil
}

func mysqlCreateDatabaseSQL(dbName string) (string, error) {
	if dbName == "" {
		return "", errors.New("MySQL database name is empty")
	}
	if strings.IndexByte(dbName, 0) >= 0 {
		return "", errors.New("MySQL database name contains a NUL byte")
	}
	identifier := "`" + strings.ReplaceAll(dbName, "`", "``") + "`"
	return "CREATE DATABASE IF NOT EXISTS " + identifier + " DEFAULT CHARSET utf8mb4", nil
}

func mysqlErrorNumber(err error) (uint16, bool) {
	var mysqlErr *mysqlDriver.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr != nil {
		return mysqlErr.Number, true
	}
	return 0, false
}

func isMySQLUnknownDatabase(err error) bool {
	number, ok := mysqlErrorNumber(err)
	return ok && number == 1049
}

func isMySQLPermissionError(err error) bool {
	number, ok := mysqlErrorNumber(err)
	return ok && (number == 1044 || number == 1045 || number == 1227)
}
