package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

// TestPostgresRestoreCommandUsesAtomicPsql pins the restore contract: the
// plain dump is replayed by psql in one transaction with errors fatal, and no
// credential reaches argv.
func TestPostgresRestoreCommandUsesAtomicPsql(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "psql")
	writeBackupTestFile(t, client, "#!/bin/sh\n", 0o755)
	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	backupLookPath = func(name string) (string, error) {
		if name == "psql" {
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
	for _, want := range []string{"--no-psqlrc", "--single-transaction", "--set=ON_ERROR_STOP=1", "--dbname=deskforge"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("psql args %v are missing %q", command.args, want)
		}
	}
	if strings.Contains(joined, "dump-secret") {
		t.Fatalf("password leaked into argv: %v", command.args)
	}
	if !strings.Contains(strings.Join(command.env, " "), "PGPASSWORD=dump-secret") {
		t.Fatalf("credential env = %v", command.env)
	}
}

// TestPostgresDumpCommand pins the plain-SQL dump, including the --clean
// statements the restore relies on, that psql consumes.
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
	for _, want := range []string{"--format=plain", "--clean", "--if-exists", "--dbname=deskforge"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("pg_dump args %v are missing %q", command.args, want)
		}
	}
}

// TestPostgresRestoreReaderDropsTransactionTimeout reproduces the client/server
// skew: a PG17+ pg_dump header sets transaction_timeout, which a PG16 server
// rejects. Only that statement is dropped, and COPY data that looks like it is
// preserved. Small reads exercise the buffering.
func TestPostgresRestoreReaderDropsTransactionTimeout(t *testing.T) {
	input := "SET statement_timeout = 0;\n" +
		"SET transaction_timeout = 0;\n" +
		"COPY public.sample (value) FROM stdin;\n" +
		"SET transaction_timeout = 0;\n" +
		"\\.\n" +
		"SET transaction_timeout = 0;\n"
	want := "SET statement_timeout = 0;\n" +
		"COPY public.sample (value) FROM stdin;\n" +
		"SET transaction_timeout = 0;\n" +
		"\\.\n"
	var got bytes.Buffer
	buffer := make([]byte, 7)
	if _, err := io.CopyBuffer(&got, newPostgresRestoreReader(strings.NewReader(input)), buffer); err != nil {
		t.Fatalf("read filtered dump: %v", err)
	}
	if got.String() != want {
		t.Fatalf("filtered dump = %q, want %q", got.String(), want)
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
// database is configured. It creates one dedicated database, dumps it whole
// and restores it over itself, and treats unexpected client stderr as a
// failure: the dump passes --no-tablespaces, so the PROCESS-privilege tablespace
// warning must not appear.
func TestMySQLDumpRestoreIntegration(t *testing.T) {
	dsn := os.Getenv("DESKFORGE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("external test database not configured")
	}
	hasClient := func(names ...string) bool {
		for _, name := range names {
			if _, err := exec.LookPath(name); err == nil {
				return true
			}
		}
		return false
	}
	if !hasClient("mysqldump", "mariadb-dump") {
		t.Skip("neither mysqldump nor mariadb-dump is installed")
	}
	if !hasClient("mysql", "mariadb") {
		t.Skip("neither mysql nor mariadb client is installed")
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
	name := fmt.Sprintf("deskforge_backup_test_%d", time.Now().UnixNano())
	if err := db.Exec("CREATE DATABASE `" + name + "`").Error; err != nil {
		t.Skipf("cannot create a dedicated test database: %v", err)
	}
	t.Cleanup(func() { _ = db.Exec("DROP DATABASE IF EXISTS `" + name + "`").Error })
	if err := db.Exec("CREATE TABLE `" + name + "`.sample (value TEXT)").Error; err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := db.Exec("INSERT INTO `" + name + "`.sample (value) VALUES ('kept')").Error; err != nil {
		t.Fatalf("insert: %v", err)
	}

	cfg.Mysql.Dbname = name
	dumpCommand, err := mysqlDumpCommand(cfg)
	if err != nil {
		t.Fatalf("mysqlDumpCommand: %v", err)
	}
	cmd := exec.Command(dumpCommand.path, dumpCommand.args...)
	cmd.Env = dumpCommand.env
	var dump, stderr bytes.Buffer
	cmd.Stdout = &dump
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("dump: %v: %s", err, stderr.String())
	}
	if dump.Len() == 0 {
		t.Fatal("dump is empty")
	}
	if unexpected := unexpectedMySQLDumpStderr(stderr.String()); len(unexpected) != 0 {
		t.Fatalf("dump wrote unexpected stderr: %v", unexpected)
	}
	if err := db.Exec("DROP TABLE `" + name + "`.sample").Error; err != nil {
		t.Fatalf("drop before restore: %v", err)
	}

	if err := restoreExternalDatabase(config.TypeMysql, cfg, bytes.NewReader(dump.Bytes())); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var values []string
	if err := db.Raw("SELECT value FROM `" + name + "`.sample").Scan(&values).Error; err != nil {
		t.Fatalf("read restored table: %v", err)
	}
	if len(values) != 1 || values[0] != "kept" {
		t.Fatalf("restored rows = %v", values)
	}
}

// TestPostgresDumpRestoreIntegration exercises pg_dump and psql when a test
// database is configured, scoped to one disposable table. It runs the real
// restore path, including the client/server skew filter.
func TestPostgresDumpRestoreIntegration(t *testing.T) {
	dsn := os.Getenv("DESKFORGE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("external test database not configured")
	}
	for _, client := range []string{"pg_dump", "psql"} {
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
	if err := runBackupDatabaseCommand(context.Background(), dumpCommand, nil, &dump); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if dump.Len() == 0 {
		t.Fatal("dump is empty")
	}
	if err := db.Exec("DROP TABLE " + table).Error; err != nil {
		t.Fatalf("drop before restore: %v", err)
	}

	if err := restoreExternalDatabase(config.TypePostgresql, cfg, bytes.NewReader(dump.Bytes())); err != nil {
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

// unexpectedMySQLDumpStderr returns dump diagnostics that are not a
// documented non-fatal notice: the MariaDB deprecation notice for the old
// client name, or its TLS advisory when the deployment did not request TLS.
func unexpectedMySQLDumpStderr(stderr string) []string {
	unexpected := make([]string, 0)
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" ||
			strings.Contains(line, "Deprecated program name") ||
			strings.Contains(line, "ssl-verify-server-cert is disabled") {
			continue
		}
		unexpected = append(unexpected, line)
	}
	return unexpected
}

// TestMySQLTLSArgs pins the verification contract: true needs a CA bundle and
// fails closed without one, while skip-verify never claims verification.
func TestMySQLTLSArgs(t *testing.T) {
	previous := mysqlCABundle
	t.Cleanup(func() { mysqlCABundle = previous })

	mysqlCABundle = func() (string, error) { return "/test/ca.pem", nil }
	args, err := mysqlTLSArgs("true")
	if err != nil {
		t.Fatalf("tls=true with a CA: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--ssl-verify-server-cert") || !strings.Contains(joined, "--ssl-ca=/test/ca.pem") {
		t.Fatalf("tls=true args = %v", args)
	}

	mysqlCABundle = func() (string, error) { return "", errors.New("no CA bundle") }
	if _, err := mysqlTLSArgs("true"); err == nil {
		t.Fatal("tls=true without a CA bundle did not fail closed")
	}

	args, err = mysqlTLSArgs("skip-verify")
	if err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(args, " "); strings.Contains(joined, "--ssl-verify-server-cert") || strings.Contains(joined, "--ssl-ca") {
		t.Fatalf("tls=skip-verify args = %v", args)
	}
}

// TestBackupExternalDumpStopsOnCancel proves a canceled request kills a blocked
// dump child and releases the export lock.
func TestBackupExternalDumpStopsOnCancel(t *testing.T) {
	fixture := newBackupTestFixture(t)
	fixture.paths.APIDBPath = ""
	fixture.paths.APIDataDir = t.TempDir()
	fixture.paths.DatabaseEngine = "mysql"
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	writeBackupTestFile(t, filepath.Join(dir, "mysqldump"),
		fmt.Sprintf("#!/bin/sh\n: > '%s'\n/bin/sleep 30\n", started), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := fixture.export(t, func(request *BackupRequest) {
			request.Context = ctx
			request.DB = nil
			request.Config = &config.Config{
				Gorm:  config.Gorm{Type: config.TypeMysql},
				Mysql: config.Mysql{Dbname: "deskforge"},
			}
		})
		done <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("dump child did not start")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("export error = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("export did not stop after cancel")
	}
	if !backupExportMu.TryLock() {
		t.Fatal("export lock was not released")
	}
	backupExportMu.Unlock()
}
