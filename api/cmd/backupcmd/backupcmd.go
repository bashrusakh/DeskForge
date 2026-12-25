// Package backupcmd implements the local `apimain backup` command. It is a
// separate package because the API image builds cmd/apimain.go as a single
// file: a sibling file in package main would not be linked into that binary.
package backupcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/cmd/cliutil"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/service"
)

// backupSQLiteBusyTimeout bounds waiting for the live server's lock while the
// API database is opened for its consistent snapshot.
const backupSQLiteBusyTimeout = 5000

// options is one backup invocation. It is a plain value so tests exercise the
// real path without mutating flag state.
type options struct {
	out           string
	passwordFile  string
	passwordStdin bool
	configPath    string
	stdin         io.Reader
	stdout        io.Writer
	stderr        io.Writer
	environment   []string
	// paths overrides ResolveBackupPaths in tests; nil resolves from config.
	paths *service.BackupPaths
	// openDB overrides the SQLite database opener in tests; nil opens the
	// configured database normally.
	openDB func(string) (*gorm.DB, func(), error)
}

// NewCommand returns the `backup` subcommand. The caller registers it on the
// root command.
func NewCommand() *cobra.Command {
	var flags options
	cmd := &cobra.Command{
		Use:   "backup --out <path|->",
		Short: "Create a local server backup archive without an admin session",
		Long: `Create a complete DeskForge backup archive locally.

The archive is the same validated archive as the administrator backup export:
the process environment, configuration, consistent database snapshots or
logical dumps, the server key pair including its private key, local data
volumes, the configured local artifact root (storage.local.root, default
/rdgen-data), deployment .env/Compose files when /deployment is mounted, and a
trailing manifest.json with entry sizes and SHA-256 digests. S3 artifact
storage is external: the bucket contents and its local scratch directory are
excluded and must be backed up separately.

--out PATH writes the archive to a new private file (mode 0600), refusing an
existing path and publishing only a complete file. --out - streams the archive
to standard output for the caller to capture; diagnostics go to standard
error. The optional password is read only from --password-file or
--password-stdin, never from an argument, and is never printed.`,
		Args: cobra.NoArgs,
		// The local backup must work without server startup initialization and
		// without applying migrations: load configuration only.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return nil },
		RunE: func(cmd *cobra.Command, args []string) error {
			flags.configPath = global.ConfigPath
			flags.stdin = cmd.InOrStdin()
			flags.stdout = cmd.OutOrStdout()
			flags.stderr = cmd.ErrOrStderr()
			return run(flags)
		},
		// A backup failure does not need the usage text.
		SilenceUsage: true,
	}
	cmd.Flags().StringVar(&flags.out, "out", "", "write the archive to this path (0600, must not exist) or '-' for standard output (required)")
	cmd.Flags().StringVar(&flags.passwordFile, "password-file", "", "read the archive password from this file (never from an argument)")
	cmd.Flags().BoolVar(&flags.passwordStdin, "password-stdin", false, "read the archive password from standard input")
	_ = cmd.MarkFlagRequired("out")
	return cmd
}

// run loads deployment configuration and writes one complete backup archive.
func run(opts options) error {
	if opts.out == "" {
		return errors.New("backup: --out is required")
	}
	if opts.stdout == nil {
		opts.stdout = io.Discard
	}
	if opts.stderr == nil {
		opts.stderr = io.Discard
	}
	password, err := cliutil.ReadBackupPassword("backup", opts.passwordFile, opts.passwordStdin, opts.stdin)
	if err != nil {
		return err
	}
	// Ctrl-C cancels the snapshot/dump client instead of orphaning it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// LoadForBackup never opens a database or applies migrations.
	if _, err := config.LoadForBackup(&global.Config, opts.configPath); err != nil {
		return fmt.Errorf("backup: read deployment configuration: %w", err)
	}
	paths := service.BackupPaths{}
	if opts.paths != nil {
		paths = *opts.paths
	} else {
		paths, err = service.ResolveBackupPaths(&global.Config, opts.configPath, os.Getenv)
		if err != nil {
			return err
		}
	}
	open := opts.openDB
	if open == nil {
		open = openBackupDatabase
	}
	db, closeDB, err := open(paths.APIDBPath)
	if err != nil {
		return err
	}
	defer closeDB()
	environment := opts.environment
	if environment == nil {
		environment = os.Environ()
	}
	app := &service.AppService{}
	base := service.BackupRequest{
		Context:     ctx,
		Paths:       paths,
		DB:          db,
		Config:      &global.Config,
		Environment: environment,
		Password:    password,
		AppVersion:  app.GetAppVersion(),
		AppCommit:   app.GetAppCommit(),
	}
	if opts.out == "-" {
		req := base
		req.Writer = opts.stdout
		result, err := (&service.BackupService{}).Export(req)
		if err != nil {
			return err
		}
		fmt.Fprintf(opts.stderr, "Backup complete: %d bytes written to standard output\n", result.Bytes)
		return nil
	}
	return writeBackupFile(opts, base)
}

// openBackupDatabase opens the configured SQLite API database read-write
// without creating a missing file or running migrations. An empty path means
// an external database: no local handle is opened.
func openBackupDatabase(databasePath string) (*gorm.DB, func(), error) {
	if databasePath == "" {
		return nil, func() {}, nil
	}
	abs, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, nil, fmt.Errorf("backup: resolve API database path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, nil, fmt.Errorf("backup: API database %q is unavailable: %w", databasePath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("backup: API database %q is not a regular file", databasePath)
	}
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(abs),
		RawQuery: fmt.Sprintf("mode=rw&_busy_timeout=%d", backupSQLiteBusyTimeout),
	}).String()
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("backup: open API database: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, nil, fmt.Errorf("backup: open API database handle: %w", err)
	}
	return db, func() { _ = sqlDB.Close() }, nil
}

// writeBackupFile streams the archive into a private temporary file in the
// output directory, verifies its size, then links it into place without
// replacing an existing path. A failure never leaves a partial output file.
func writeBackupFile(opts options, base service.BackupRequest) (err error) {
	out := opts.out
	dir := filepath.Dir(out)
	if info, statErr := os.Stat(dir); statErr != nil {
		return fmt.Errorf("backup: output directory %q is unavailable: %w", dir, statErr)
	} else if !info.IsDir() {
		return fmt.Errorf("backup: output directory %q is not a directory", dir)
	}
	if _, statErr := os.Lstat(out); statErr == nil {
		return fmt.Errorf("backup: output path %q already exists", out)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("backup: inspect output path %q: %w", out, statErr)
	}
	file, err := os.CreateTemp(dir, ".deskforge-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("backup: create temporary archive: %w", err)
	}
	tempPath := file.Name()
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
		_ = os.Remove(tempPath)
	}()
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("backup: set archive permissions: %w", err)
	}
	req := base
	req.Writer = file
	result, err := (&service.BackupService{}).Export(req)
	if err != nil {
		return err
	}
	if result.Bytes <= 0 {
		return errors.New("backup: the archive is empty")
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("backup: sync temporary archive: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("backup: inspect temporary archive: %w", err)
	}
	if info.Size() != result.Bytes {
		return fmt.Errorf("backup: temporary archive size %d does not match %d bytes written", info.Size(), result.Bytes)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("backup: close temporary archive: %w", err)
	}
	closed = true
	// A hard link publishes the complete file only when the destination does
	// not exist; a concurrent writer cannot be overwritten.
	if err := os.Link(tempPath, out); err != nil {
		return fmt.Errorf("backup: create output archive %q: %w", out, err)
	}
	_ = os.Remove(tempPath)
	fmt.Fprintf(opts.stdout, "Backup complete: %d bytes written to %s\n", info.Size(), out)
	return nil
}
