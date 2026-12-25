// Package restorecmd implements the offline `apimain restore` command. It is a
// separate package because the API image builds cmd/apimain.go as a single
// file: a sibling file in package main would not be linked into that binary.
package restorecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"rustdesk-server/api/cmd/cliutil"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/service"
)

// options is one restore invocation. It is a plain value so tests exercise the
// real path without mutating flag state.
type options struct {
	archivePath   string
	passwordFile  string
	passwordStdin bool
	dryRun        bool
	force         bool
	workDir       string
	configPath    string
	stdin         io.Reader
	stdout        io.Writer
	getenv        func(string) string
	// restoreRoots overrides the fixed mounted roots in tests.
	restoreRoots []string
}

// NewCommand returns the `restore` subcommand. The caller registers it on the
// root command.
func NewCommand() *cobra.Command {
	var flags options
	cmd := &cobra.Command{
		Use:   "restore <archive>",
		Short: "Restore a DeskForge backup archive while the services are stopped",
		Long: `Validate and restore one DeskForge backup archive.

Stop the DeskForge services first: the archive replaces the server key pair,
configuration and databases. Configuration is read, but the API database is
not opened before the restore writes it. Existing files are copied to a
safety directory under the API data directory, and deployment files are
staged there because /deployment is read-only. Archived build artifacts
restore to the configured local artifact root; the artifact root comes only
from the current environment or configuration file (never from the archived
.env), and an S3 bucket is not part of an archive.

The password is never accepted as an argument: use --password-file or
--password-stdin. One trailing newline in the password input is ignored.`,
		Args: cobra.ExactArgs(1),
		// The API database may be the thing being recovered: load
		// configuration only, like check-key-generation, instead of the root
		// command's InitGlobal.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return nil },
		RunE: func(cmd *cobra.Command, args []string) error {
			flags.archivePath = args[0]
			flags.configPath = global.ConfigPath
			flags.stdin = cmd.InOrStdin()
			flags.stdout = cmd.OutOrStdout()
			flags.getenv = os.Getenv
			return Run(flags)
		},
		// A restore failure does not need the usage text.
		SilenceUsage: true,
	}
	cmd.Flags().StringVar(&flags.passwordFile, "password-file", "", "read the archive password from this file (never from an argument)")
	cmd.Flags().BoolVar(&flags.passwordStdin, "password-stdin", false, "read the archive password from standard input")
	cmd.Flags().BoolVar(&flags.dryRun, "dry-run", false, "validate the archive and print the plan without writing anything")
	cmd.Flags().BoolVar(&flags.force, "force", false, "restore despite an app version/commit mismatch (the database engine must always match)")
	cmd.Flags().StringVar(&flags.workDir, "work-dir", "", "staging directory (default: a private temporary directory)")
	return cmd
}

// Run loads deployment configuration, resolves the restore destinations and
// applies one archive through BackupService.Restore.
func Run(opts options) error {
	password, err := readPassword(opts)
	if err != nil {
		return err
	}
	// Ctrl-C must not orphan the external database client: its process group is
	// killed through this context.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if opts.getenv == nil {
		opts.getenv = os.Getenv
	}
	if opts.stdout == nil {
		opts.stdout = io.Discard
	}
	// LoadForRestore tolerates a missing file: the archive may hold the only
	// surviving .env/configuration. It never opens a database.
	if _, err := config.LoadForRestore(&global.Config, opts.configPath); err != nil {
		return fmt.Errorf("restore: read deployment configuration: %w", err)
	}
	roots := opts.restoreRoots
	if len(roots) == 0 {
		roots = defaultRestoreRoots()
	}
	app := &service.AppService{}
	result, err := (&service.BackupService{}).Restore(service.BackupRestoreOptions{
		ArchivePath:    opts.archivePath,
		Password:       password,
		Context:        ctx,
		Config:         &global.Config,
		ConfigFile:     opts.configPath,
		CurrentVersion: app.GetAppVersion(),
		CurrentCommit:  app.GetAppCommit(),
		Force:          opts.force,
		DryRun:         opts.dryRun,
		WorkDir:        opts.workDir,
		Stdout:         opts.stdout,
		// The archive's deployment/.env decides where the restarted server
		// will look for its keys and databases, so destinations are resolved
		// only after it is read. The current environment wins; the archived
		// file fills absence for those settings. The artifact root is a write
		// destination and is resolved only from trusted operator input.
		ResolvePaths: func(archivedEnv map[string]string) (service.BackupPaths, error) {
			return resolveRestorePaths(&global.Config, opts.configPath, opts.getenv, archivedEnv)
		},
		RestoreRoots: roots,
	})
	if err != nil {
		return restoreError(err)
	}
	if opts.dryRun {
		return nil
	}
	fmt.Fprintf(opts.stdout, "Restore complete: %d archive entries applied.\n", result.AppliedEntries)
	if result.SafetyDir != "" {
		fmt.Fprintf(opts.stdout, "Previous files are preserved in %s\n", result.SafetyDir)
	}
	if result.StagedConfigPath != "" {
		fmt.Fprintf(opts.stdout, "Configuration is staged at %s; install it at the API configuration path for a non-container deployment.\n", result.StagedConfigPath)
	}
	if result.StagedDeploymentDir != "" {
		fmt.Fprintf(opts.stdout, "Deployment files are staged in %s; copy them to the Compose project directory before starting the services.\n", result.StagedDeploymentDir)
	}
	fmt.Fprintln(opts.stdout, "Start the services again (for example: docker compose up -d).")
	return nil
}

// defaultRestoreRoots are the fixed mounted roots a restore may write the
// non-artifact components to in the deployment image. The configurable local
// artifact root is validated separately by the restore preflight.
func defaultRestoreRoots() []string {
	return []string{"/data", "/app/data", "/app/resources/public/upload", "/rdgen-data"}
}

// resolveRestorePaths resolves destinations and database connection settings
// from the current environment over the archived deployment .env (which fills
// absence). The merged view is applied to the configuration fields a restore
// reads, because environment values outrank the YAML file. The local artifact
// root is a write destination and may come only from the current environment
// or current configuration file, never from the archived .env.
func resolveRestorePaths(cfg *config.Config, configFile string, getenv func(string) string, archived map[string]string) (service.BackupPaths, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	merged := func(key string) string {
		if value := getenv(key); value != "" {
			return value
		}
		return archived[key]
	}
	set := func(key string, target *string) {
		if value := merged(key); value != "" {
			*target = value
		}
	}
	set("RUSTDESK_API_RUSTDESK_KEY_FILE", &cfg.Rustdesk.KeyFile)
	set("RUSTDESK_API_GIN_RESOURCES_PATH", &cfg.Gin.ResourcesPath)
	set("RUSTDESK_API_GORM_TYPE", &cfg.Gorm.Type)
	// An archive-only restore of an external database needs the archived
	// credentials: the placeholder .env carries none.
	set("RUSTDESK_API_MYSQL_ADDR", &cfg.Mysql.Addr)
	set("RUSTDESK_API_MYSQL_USERNAME", &cfg.Mysql.Username)
	set("RUSTDESK_API_MYSQL_PASSWORD", &cfg.Mysql.Password)
	set("RUSTDESK_API_MYSQL_DBNAME", &cfg.Mysql.Dbname)
	set("RUSTDESK_API_MYSQL_TLS", &cfg.Mysql.Tls)
	set("RUSTDESK_API_POSTGRESQL_HOST", &cfg.Postgresql.Host)
	set("RUSTDESK_API_POSTGRESQL_PORT", &cfg.Postgresql.Port)
	set("RUSTDESK_API_POSTGRESQL_USER", &cfg.Postgresql.User)
	set("RUSTDESK_API_POSTGRESQL_PASSWORD", &cfg.Postgresql.Password)
	set("RUSTDESK_API_POSTGRESQL_DBNAME", &cfg.Postgresql.Dbname)
	set("RUSTDESK_API_POSTGRESQL_SSLMODE", &cfg.Postgresql.Sslmode)
	// Storage type and bucket may come from the archived .env for
	// classification; neither is a restore write destination.
	set("RUSTDESK_API_STORAGE_TYPE", &cfg.Storage.Type)
	set("RUSTDESK_API_STORAGE_S3_BUCKET", &cfg.Storage.S3.Bucket)
	// The local artifact root is operator-trusted input only: current
	// environment or current configuration file. The archived .env is never
	// applied to it.
	if value := getenv("RUSTDESK_API_STORAGE_LOCAL_ROOT"); value != "" {
		cfg.Storage.Local.Root = value
	}
	return service.ResolveRestorePaths(cfg, configFile, merged)
}

// readPassword reads the optional password from exactly one source. The value
// is bounded and never echoed; only one trailing newline is stripped so a
// password may contain any other byte sequence.
func readPassword(opts options) (string, error) {
	return cliutil.ReadBackupPassword("restore", opts.passwordFile, opts.passwordStdin, opts.stdin)
}

// restoreError adds the operator hint for an archive that needs a password.
func restoreError(err error) error {
	if errors.Is(err, service.ErrBackupRestorePassword) {
		return fmt.Errorf("%w; pass it with --password-file or --password-stdin", err)
	}
	return err
}
