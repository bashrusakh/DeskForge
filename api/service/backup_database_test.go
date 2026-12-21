package service

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
)

// TestPostgresRestoreCommandReplacesExistingObjects pins the defined
// restore-over-existing behavior: dumped objects are dropped and recreated in
// one transaction, and no credential reaches argv.
func TestPostgresRestoreCommandReplacesExistingObjects(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "pg_restore")
	writeBackupTestFile(t, client, "#!/bin/sh\n", 0o755)
	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	backupLookPath = func(name string) (string, error) {
		if name == "pg_restore" {
			return client, nil
		}
		return "", fmt.Errorf("unexpected lookup %q", name)
	}
	cfg := &config.Config{Postgresql: config.Postgresql{
		Dbname: "deskforge", Host: "db.example.com", Port: "5432", User: "operator", Password: "dump-secret",
	}}
	command, err := postgresRestoreCommand(cfg)
	if err != nil {
		t.Fatalf("postgresRestoreCommand: %v", err)
	}
	joined := strings.Join(command.args, " ")
	for _, want := range []string{"--clean", "--if-exists", "--single-transaction", "--dbname=deskforge"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("pg_restore args %v are missing %q", command.args, want)
		}
	}
	if strings.Contains(joined, "dump-secret") {
		t.Fatalf("password leaked into argv: %v", command.args)
	}
	if !strings.Contains(strings.Join(command.env, " "), "PGPASSWORD=dump-secret") {
		t.Fatalf("credential env = %v", command.env)
	}
}

// TestPostgresDumpCommand pins the custom-format dump the restore consumes.
func TestPostgresDumpCommand(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "pg_dump")
	writeBackupTestFile(t, client, "#!/bin/sh\n", 0o755)
	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	backupLookPath = func(name string) (string, error) {
		if name == "pg_dump" {
			return client, nil
		}
		return "", fmt.Errorf("unexpected lookup %q", name)
	}
	cfg := &config.Config{Postgresql: config.Postgresql{Dbname: "deskforge", Host: "db.example.com"}}
	command, err := postgresDumpCommand(cfg)
	if err != nil {
		t.Fatalf("postgresDumpCommand: %v", err)
	}
	joined := strings.Join(command.args, " ")
	if !strings.Contains(joined, "--format=custom") || !strings.Contains(joined, "--dbname=deskforge") {
		t.Fatalf("pg_dump args = %v", command.args)
	}
}

// TestMySQLRestoreCommandClientResolution keeps dump and restore symmetric: a
// MariaDB-only installation resolves its client instead of failing.
func TestMySQLRestoreCommandClientResolution(t *testing.T) {
	dir := t.TempDir()
	mariadb := filepath.Join(dir, "mariadb")
	writeBackupTestFile(t, mariadb, "#!/bin/sh\n", 0o755)
	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	backupLookPath = func(name string) (string, error) {
		if name == "mariadb" {
			return mariadb, nil
		}
		return "", errors.New("not found")
	}
	command, err := mysqlRestoreCommand(&config.Config{Mysql: config.Mysql{Dbname: "deskforge"}})
	if err != nil {
		t.Fatalf("mysqlRestoreCommand: %v", err)
	}
	if command.path != mariadb {
		t.Fatalf("client path = %q, want %q", command.path, mariadb)
	}
}

// mysqlTestConfig parses the repository's MySQL test DSN
// (user:password@tcp(host:port)/dbname?params) into API configuration.
func mysqlTestConfig(t *testing.T, dsn string) *config.Config {
	t.Helper()
	pattern := regexp.MustCompile(`^(?:(?P<user>[^:@/]*)(?::(?P<password>[^@]*))?@)?(?:tcp\((?P<addr>[^)]*)\))?/(?P<dbname>[^?]*)(?:\?.*)?$`)
	match := pattern.FindStringSubmatch(dsn)
	if match == nil {
		t.Fatalf("cannot parse MySQL test DSN into connection settings")
	}
	groups := make(map[string]string)
	for i, name := range pattern.SubexpNames() {
		if name != "" {
			groups[name] = match[i]
		}
	}
	if groups["dbname"] == "" {
		t.Fatalf("MySQL test DSN has no database name")
	}
	return &config.Config{Mysql: config.Mysql{
		Addr: groups["addr"], Username: groups["user"], Password: groups["password"], Dbname: groups["dbname"],
	}}
}

// postgresTestConfig parses a URL or keyword PostgreSQL DSN into API
// configuration.
func postgresTestConfig(t *testing.T, dsn string) *config.Config {
	t.Helper()
	pg := config.Postgresql{}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		parsed, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse PostgreSQL test DSN: %v", err)
		}
		if parsed.User != nil {
			pg.User = parsed.User.Username()
			pg.Password, _ = parsed.User.Password()
		}
		pg.Host = parsed.Hostname()
		pg.Port = parsed.Port()
		pg.Dbname = strings.TrimPrefix(parsed.Path, "/")
		pg.Sslmode = parsed.Query().Get("sslmode")
	} else {
		for _, field := range strings.Fields(dsn) {
			key, value, ok := strings.Cut(field, "=")
			if !ok {
				continue
			}
			switch key {
			case "host":
				pg.Host = value
			case "port":
				pg.Port = value
			case "user":
				pg.User = value
			case "password":
				pg.Password = value
			case "dbname":
				pg.Dbname = value
			case "sslmode":
				pg.Sslmode = value
			}
		}
	}
	if pg.Dbname == "" {
		t.Fatalf("PostgreSQL test DSN has no database name")
	}
	return &config.Config{Postgresql: pg}
}

// TestMySQLDumpRestoreIntegration exercises the real client pair when a test
// database is configured. It scopes the dump to one disposable table so it
// cannot disturb other suites sharing the database.
func TestMySQLDumpRestoreIntegration(t *testing.T) {
	dsn := os.Getenv("DESKFORGE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("external test database not configured")
	}
	for _, client := range []string{"mysqldump", "mysql"} {
		if _, err := exec.LookPath(client); err != nil {
			t.Skipf("%s is not installed", client)
		}
	}
	cfg := mysqlTestConfig(t, dsn)
	db, err := gorm.Open(mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256}), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	table := fmt.Sprintf("deskforge_backup_test_%d", time.Now().UnixNano())
	if err := db.Exec("CREATE TABLE " + table + " (value TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec("DROP TABLE IF EXISTS " + table).Error })
	if err := db.Exec("INSERT INTO " + table + " (value) VALUES ('kept')").Error; err != nil {
		t.Fatalf("insert: %v", err)
	}

	dumpCommand, err := mysqlDumpCommand(cfg)
	if err != nil {
		t.Fatalf("mysqlDumpCommand: %v", err)
	}
	dumpCommand.args = append(dumpCommand.args, table)
	var dump bytes.Buffer
	if err := runBackupDatabaseCommand(dumpCommand, nil, &dump); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if dump.Len() == 0 {
		t.Fatal("dump is empty")
	}
	if err := db.Exec("DROP TABLE " + table).Error; err != nil {
		t.Fatalf("drop before restore: %v", err)
	}

	restoreCommand, err := mysqlRestoreCommand(cfg)
	if err != nil {
		t.Fatalf("mysqlRestoreCommand: %v", err)
	}
	if err := runBackupDatabaseCommand(restoreCommand, &dump, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var values []string
	if err := db.Raw("SELECT value FROM " + table).Scan(&values).Error; err != nil {
		t.Fatalf("read restored table: %v", err)
	}
	if len(values) != 1 || values[0] != "kept" {
		t.Fatalf("restored rows = %v", values)
	}
}

// TestPostgresDumpRestoreIntegration exercises pg_dump and pg_restore when a
// test database is configured, scoped to one disposable table.
func TestPostgresDumpRestoreIntegration(t *testing.T) {
	dsn := os.Getenv("DESKFORGE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("external test database not configured")
	}
	for _, client := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(client); err != nil {
			t.Skipf("%s is not installed", client)
		}
	}
	cfg := postgresTestConfig(t, dsn)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	table := fmt.Sprintf("deskforge_backup_test_%d", time.Now().UnixNano())
	if err := db.Exec("CREATE TABLE " + table + " (value TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec("DROP TABLE IF EXISTS " + table).Error })
	if err := db.Exec("INSERT INTO " + table + " (value) VALUES ('kept')").Error; err != nil {
		t.Fatalf("insert: %v", err)
	}

	dumpCommand, err := postgresDumpCommand(cfg)
	if err != nil {
		t.Fatalf("postgresDumpCommand: %v", err)
	}
	dumpCommand.args = append(dumpCommand.args, "--table="+table)
	var dump bytes.Buffer
	if err := runBackupDatabaseCommand(dumpCommand, nil, &dump); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if dump.Len() == 0 {
		t.Fatal("dump is empty")
	}
	if err := db.Exec("DROP TABLE " + table).Error; err != nil {
		t.Fatalf("drop before restore: %v", err)
	}

	restoreCommand, err := postgresRestoreCommand(cfg)
	if err != nil {
		t.Fatalf("postgresRestoreCommand: %v", err)
	}
	if err := runBackupDatabaseCommand(restoreCommand, &dump, nil); err != nil {
		t.Fatalf("restore over an existing database: %v", err)
	}
	var values []string
	if err := db.Raw("SELECT value FROM " + table).Scan(&values).Error; err != nil {
		t.Fatalf("read restored table: %v", err)
	}
	if len(values) != 1 || values[0] != "kept" {
		t.Fatalf("restored rows = %v", values)
	}
}
