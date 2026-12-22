package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"rustdesk-server/api/config"
)

// External database dump entry names. The manifest's database_engine selects
// which one a restore expects.
const (
	BackupAPIMySQLDumpName       = "database/api.mysql.sql"
	BackupAPIPostgresDumpName    = "database/api.postgresql.dump"
	backupDatabaseConnectTimeout = "10"
	// backupDatabaseLockTimeout bounds waiting for a table lock in pg_dump so
	// a stuck child cannot hold the export lock forever.
	backupDatabaseLockTimeout = "30s"
)

// backupDatabaseCommand is one client invocation. Credentials live only in env.
type backupDatabaseCommand struct {
	// client is the display name used in errors ("mysqldump"), never a DSN.
	client string
	path   string
	args   []string
	env    []string
}

// Test seams: the unit tests exercise argument and environment construction
// without installed client binaries or reachable database servers.
var (
	backupLookPath        = exec.LookPath
	backupRunCommand      = func(cmd *exec.Cmd) error { return cmd.Run() }
	backupExternalDump    = dumpExternalDatabase
	backupExternalRestore = restoreExternalDatabase
)

// backupCommandWaitDelay bounds how long Wait may keep reading a killed
// child's pipes.
const backupCommandWaitDelay = 5 * time.Second

// BackupExternalDatabaseEntryName maps an external engine to its dump entry.
func BackupExternalDatabaseEntryName(engine string) (string, error) {
	switch engine {
	case config.TypeMysql:
		return BackupAPIMySQLDumpName, nil
	case config.TypePostgresql:
		return BackupAPIPostgresDumpName, nil
	default:
		return "", fmt.Errorf("backup: unsupported external database engine %q", engine)
	}
}

// dumpExternalDatabase streams a logical dump of the configured external
// database to w. The child is tied to ctx: a canceled request kills it (and
// its process group) instead of holding the export lock forever.
func dumpExternalDatabase(ctx context.Context, engine string, cfg *config.Config, w io.Writer) error {
	command, err := externalDatabaseDumpCommand(engine, cfg)
	if err != nil {
		return err
	}
	return runBackupDatabaseCommand(ctx, command, nil, w)
}

// restoreExternalDatabase applies a dump from r to the configured external
// database with the same credential discipline as the export. PostgreSQL input
// passes through the client/server skew filter first.
func restoreExternalDatabase(engine string, cfg *config.Config, r io.Reader) error {
	command, err := externalDatabaseRestoreCommand(engine, cfg)
	if err != nil {
		return err
	}
	if engine == config.TypePostgresql {
		r = newPostgresRestoreReader(r)
	}
	return runBackupDatabaseCommand(context.Background(), command, r, nil)
}

func externalDatabaseDumpCommand(engine string, cfg *config.Config) (backupDatabaseCommand, error) {
	switch engine {
	case config.TypeMysql:
		return mysqlDumpCommand(cfg)
	case config.TypePostgresql:
		return postgresDumpCommand(cfg)
	default:
		return backupDatabaseCommand{}, fmt.Errorf("backup: unsupported external database engine %q", engine)
	}
}

func externalDatabaseRestoreCommand(engine string, cfg *config.Config) (backupDatabaseCommand, error) {
	switch engine {
	case config.TypeMysql:
		return mysqlRestoreCommand(cfg)
	case config.TypePostgresql:
		return postgresRestoreCommand(cfg)
	default:
		return backupDatabaseCommand{}, fmt.Errorf("backup: unsupported external database engine %q", engine)
	}
}

// runBackupDatabaseCommand executes one client tied to ctx with a bounded
// stderr capture. Any credential value that a client might echo is redacted
// from the error.
func runBackupDatabaseCommand(ctx context.Context, command backupDatabaseCommand, stdin io.Reader, stdout io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, command.path, command.args...)
	configureBackupProcess(cmd)
	cmd.WaitDelay = backupCommandWaitDelay
	cmd.Env = command.env
	if cmd.Env == nil {
		// A nil Env would inherit the parent environment; an explicit empty
		// slice keeps the child minimal.
		cmd.Env = []string{}
	}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	stderr := &boundedBackupBuffer{limit: 2048}
	cmd.Stderr = stderr
	if err := backupRunCommand(cmd); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("backup: %s canceled: %w", command.client, ctxErr)
		}
		// Redact the full diagnostics first: truncating before redaction could
		// keep only a credential prefix and leak it.
		detail := oneLine(redactBackupCredentials(stderr.String(), command.env))
		if detail != "" {
			return fmt.Errorf("backup: %s failed: %w: %s", command.client, err, detail)
		}
		return fmt.Errorf("backup: %s failed: %w", command.client, err)
	}
	return nil
}

// mysqlDumpCommand builds the MySQL logical dump. The database is selected
// explicitly and the flags keep the dump consistent without locking tables for
// ordinary writes. Tablespace definitions are omitted (--no-tablespaces):
// dumping them needs the PROCESS privilege and emits CREATE TABLESPACE
// statements the restore cannot reconcile, so restored tables use the target's
// default tablespace.
func mysqlDumpCommand(cfg *config.Config) (backupDatabaseCommand, error) {
	if cfg == nil {
		return backupDatabaseCommand{}, errors.New("backup: configuration is unavailable")
	}
	if cfg.Mysql.Dbname == "" {
		return backupDatabaseCommand{}, errors.New("backup: mysql database name is not configured")
	}
	connection, err := mysqlConnectionArgs(cfg)
	if err != nil {
		return backupDatabaseCommand{}, err
	}
	clientPath, mariaDB, err := lookupMySQLDumpClient()
	if err != nil {
		return backupDatabaseCommand{}, err
	}
	args := []string{
		"--single-transaction",
		"--quick",
		"--lock-tables=false",
		"--no-tablespaces",
		"--routines",
		"--triggers",
		"--events",
		"--default-character-set=utf8mb4",
	}
	if !mariaDB {
		// MySQL-only: MariaDB's dump client rejects it, and it emits no GTID
		// statements by default anyway.
		args = append(args, "--set-gtid-purged=OFF")
	}
	args = append(args, connection...)
	args = append(args, cfg.Mysql.Dbname)
	return backupDatabaseCommand{
		client: "mysqldump",
		path:   clientPath,
		args:   args,
		env:    mysqlCredentialEnv(cfg),
	}, nil
}

// lookupMySQLDumpClient resolves the dump program and whether it is MariaDB's.
// Alpine ships mysqldump as a symlink to mariadb-dump, so the symlink target
// decides which option set is safe.
func lookupMySQLDumpClient() (path string, mariaDB bool, err error) {
	for _, name := range []string{"mysqldump", "mariadb-dump"} {
		resolved, lookErr := backupLookPath(name)
		if lookErr != nil {
			continue
		}
		base := filepath.Base(resolved)
		if target, evalErr := filepath.EvalSymlinks(resolved); evalErr == nil {
			base = filepath.Base(target)
		}
		return resolved, strings.HasPrefix(base, "mariadb"), nil
	}
	return "", false, errors.New("backup: neither mysqldump nor mariadb-dump is installed")
}

// mysqlRestoreCommand builds the matching restore invocation. The dump does
// not create the database, so it must already exist.
func mysqlRestoreCommand(cfg *config.Config) (backupDatabaseCommand, error) {
	if cfg == nil {
		return backupDatabaseCommand{}, errors.New("backup: configuration is unavailable")
	}
	if cfg.Mysql.Dbname == "" {
		return backupDatabaseCommand{}, errors.New("backup: mysql database name is not configured")
	}
	connection, err := mysqlConnectionArgs(cfg)
	if err != nil {
		return backupDatabaseCommand{}, err
	}
	clientPath, err := lookupMySQLClient()
	if err != nil {
		return backupDatabaseCommand{}, err
	}
	args := []string{"--default-character-set=utf8mb4", "--connect-timeout=" + backupDatabaseConnectTimeout}
	args = append(args, connection...)
	args = append(args, "--database="+cfg.Mysql.Dbname)
	return backupDatabaseCommand{
		client: "mysql",
		path:   clientPath,
		args:   args,
		env:    mysqlCredentialEnv(cfg),
	}, nil
}

// lookupMySQLClient resolves the restore client with the same naming policy as
// the dump: Oracle's mysql first, then MariaDB's mariadb.
func lookupMySQLClient() (string, error) {
	for _, name := range []string{"mysql", "mariadb"} {
		if resolved, err := backupLookPath(name); err == nil {
			return resolved, nil
		}
	}
	return "", errors.New("backup: neither mysql nor mariadb client is installed")
}

func mysqlConnectionArgs(cfg *config.Config) ([]string, error) {
	args := make([]string, 0, 5)
	host, port := mysqlHostPort(cfg.Mysql.Addr)
	if host != "" {
		args = append(args, "--host="+host)
	}
	if port != "" {
		args = append(args, "--port="+port)
	}
	if cfg.Mysql.Username != "" {
		args = append(args, "--user="+cfg.Mysql.Username)
	}
	tlsArgs, err := mysqlTLSArgs(cfg.Mysql.Tls)
	if err != nil {
		return nil, err
	}
	return append(args, tlsArgs...), nil
}

// mysqlHostPort splits the configured address. A bare host keeps the client's
// default port.
func mysqlHostPort(addr string) (host, port string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", ""
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr, ""
	}
	return host, port
}

// mysqlTLSArgs maps the Go driver's TLS setting to portable client flags
// (mysql and mariadb clients both support these):
//
//	""/"false"/"disable" -> plaintext
//	"skip-verify"       -> TLS without certificate verification
//	"preferred"         -> TLS when available, otherwise plaintext
//	"true"              -> TLS with server certificate verification
//
// Verification requires a CA bundle: without one the clients would silently
// accept any certificate, so that case fails closed instead.
func mysqlTLSArgs(mode string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "false", "disable":
		return nil, nil
	case "skip-verify":
		// --ssl alone is the explicit encrypt-without-verify mode of both
		// clients.
		return []string{"--ssl"}, nil
	case "preferred":
		return []string{"--ssl"}, nil
	case "true":
		ca, err := mysqlCABundle()
		if err != nil {
			return nil, err
		}
		return []string{"--ssl", "--ssl-verify-server-cert", "--ssl-ca=" + ca}, nil
	default:
		return nil, fmt.Errorf("backup: mysql TLS mode %q has no client mapping (use false, true, skip-verify or preferred)", mode)
	}
}

// mysqlCABundleCandidates are the distribution CA bundles, most common first.
var mysqlCABundleCandidates = []string{
	"/etc/ssl/certs/ca-certificates.crt", // Debian, Ubuntu, Alpine
	"/etc/pki/tls/certs/ca-bundle.crt",   // RHEL, Fedora
	"/etc/ssl/ca-bundle.pem",             // SUSE
}

// mysqlCABundle is the verification CA resolver; tests replace it.
var mysqlCABundle = resolveMySQLCABundle

// resolveMySQLCABundle picks the system trust bundle or fails closed.
func resolveMySQLCABundle() (string, error) {
	for _, path := range mysqlCABundleCandidates {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, nil
		}
	}
	return "", fmt.Errorf("backup: mysql TLS verification needs a CA bundle; none of %s exists (use tls: skip-verify to accept any certificate deliberately)",
		strings.Join(mysqlCABundleCandidates, ", "))
}

// mysqlCredentialEnv carries the password outside argv. No parent environment
// is inherited, so unrelated secrets cannot reach the client.
func mysqlCredentialEnv(cfg *config.Config) []string {
	if cfg.Mysql.Password == "" {
		return nil
	}
	return []string{"MYSQL_PWD=" + cfg.Mysql.Password}
}

// postgresDumpCommand builds the plain-SQL PostgreSQL dump. Plain SQL is
// restored through psql, whose input can be filtered for client/server skew (a
// custom-format archive cannot). --clean --if-exists keeps the defined
// restore-over-existing behavior. Connection settings come from PG*
// environment variables; only the database name is in argv.
func postgresDumpCommand(cfg *config.Config) (backupDatabaseCommand, error) {
	if cfg == nil {
		return backupDatabaseCommand{}, errors.New("backup: configuration is unavailable")
	}
	if cfg.Postgresql.Dbname == "" {
		return backupDatabaseCommand{}, errors.New("backup: postgresql database name is not configured")
	}
	clientPath, err := backupLookPath("pg_dump")
	if err != nil {
		return backupDatabaseCommand{}, fmt.Errorf("backup: pg_dump client is not installed: %w", err)
	}
	return backupDatabaseCommand{
		client: "pg_dump",
		path:   clientPath,
		args:   []string{"--format=plain", "--clean", "--if-exists", "--lock-wait-timeout=" + backupDatabaseLockTimeout, "--dbname=" + cfg.Postgresql.Dbname},
		env:    postgresConnectionEnv(cfg),
	}, nil
}

// postgresRestoreCommand builds psql reading the plain dump from stdin. The
// target database must already exist; the dump's own DROP ... IF EXISTS
// statements make restoring over an existing one defined, and
// --single-transaction plus ON_ERROR_STOP=1 makes it atomic: the first error
// rolls the whole restore back instead of leaving a partial state.
func postgresRestoreCommand(cfg *config.Config) (backupDatabaseCommand, error) {
	if cfg == nil {
		return backupDatabaseCommand{}, errors.New("backup: configuration is unavailable")
	}
	if cfg.Postgresql.Dbname == "" {
		return backupDatabaseCommand{}, errors.New("backup: postgresql database name is not configured")
	}
	clientPath, err := backupLookPath("psql")
	if err != nil {
		return backupDatabaseCommand{}, fmt.Errorf("backup: psql client is not installed: %w", err)
	}
	return backupDatabaseCommand{
		client: "psql",
		path:   clientPath,
		args:   []string{"--no-psqlrc", "--single-transaction", "--set=ON_ERROR_STOP=1", "--dbname=" + cfg.Postgresql.Dbname},
		env:    postgresConnectionEnv(cfg),
	}, nil
}

// postgresRestoreReader drops the statements a newer pg_dump writes that an
// older server cannot execute. transaction_timeout is a PostgreSQL 17 GUC, so
// the dump header's SET fails on a supported PostgreSQL 16 server when the
// image's client is newer. Only that known client/server skew is removed:
// COPY data passes through untouched so user rows are never filtered, and
// every other statement still reaches psql's ON_ERROR_STOP handling.
func newPostgresRestoreReader(r io.Reader) io.Reader {
	return &postgresRestoreReader{reader: bufio.NewReader(r)}
}

type postgresRestoreReader struct {
	reader *bufio.Reader
	buffer []byte
	inCopy bool
	eof    bool
}

func (f *postgresRestoreReader) Read(p []byte) (int, error) {
	for len(f.buffer) == 0 {
		if f.eof {
			return 0, io.EOF
		}
		line, err := f.reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		f.eof = errors.Is(err, io.EOF)
		f.buffer = f.filterLine(line)
	}
	n := copy(p, f.buffer)
	f.buffer = f.buffer[n:]
	return n, nil
}

// filterLine tracks COPY ... FROM stdin sections so a data row that happens to
// look like the GUC statement is preserved.
func (f *postgresRestoreReader) filterLine(line string) []byte {
	trimmed := strings.TrimSpace(line)
	if f.inCopy {
		if trimmed == `\.` {
			f.inCopy = false
		}
		return []byte(line)
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "COPY ") && strings.HasSuffix(trimmed, "FROM stdin;") {
		f.inCopy = true
		return []byte(line)
	}
	if isPostgresTransactionTimeout(trimmed) {
		return nil
	}
	return []byte(line)
}

// isPostgresTransactionTimeout matches only the one known incompatible GUC
// statement the newer client emits.
func isPostgresTransactionTimeout(line string) bool {
	upper := strings.ToUpper(line)
	return strings.HasPrefix(upper, "SET TRANSACTION_TIMEOUT") && strings.HasSuffix(line, ";")
}

// postgresConnectionEnv is the minimal libpq environment: no HOME means no
// ~/.pgpass or service file can override the explicit settings.
func postgresConnectionEnv(cfg *config.Config) []string {
	env := []string{"PGPASSWORD=" + cfg.Postgresql.Password, "PGCONNECT_TIMEOUT=" + backupDatabaseConnectTimeout}
	if cfg.Postgresql.Host != "" {
		env = append(env, "PGHOST="+cfg.Postgresql.Host)
	}
	if cfg.Postgresql.Port != "" {
		env = append(env, "PGPORT="+cfg.Postgresql.Port)
	}
	if cfg.Postgresql.User != "" {
		env = append(env, "PGUSER="+cfg.Postgresql.User)
	}
	if cfg.Postgresql.Dbname != "" {
		env = append(env, "PGDATABASE="+cfg.Postgresql.Dbname)
	}
	if cfg.Postgresql.Sslmode != "" {
		env = append(env, "PGSSLMODE="+cfg.Postgresql.Sslmode)
	}
	return env
}

// boundedBackupBuffer keeps at most limit bytes of client diagnostics.
type boundedBackupBuffer struct {
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBackupBuffer) Write(p []byte) (int, error) {
	written := len(p)
	if remaining := b.limit - b.buffer.Len(); remaining > 0 {
		if len(p) > remaining {
			b.truncated = true
			p = p[:remaining]
		}
		_, _ = b.buffer.Write(p)
	} else {
		b.truncated = true
	}
	return written, nil
}

func (b *boundedBackupBuffer) String() string {
	value := strings.TrimSpace(b.buffer.String())
	if b.truncated {
		value += " [truncated]"
	}
	return value
}

// oneLine collapses client diagnostics to one bounded printable line.
func oneLine(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	if len(value) > 300 {
		value = value[:300] + "..."
	}
	return strings.TrimSpace(value)
}

// redactBackupCredentials removes every credential value from diagnostics.
func redactBackupCredentials(detail string, env []string) string {
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || value == "" {
			continue
		}
		switch name {
		case "MYSQL_PWD", "PGPASSWORD":
			detail = strings.ReplaceAll(detail, value, "[redacted]")
		}
	}
	return detail
}
