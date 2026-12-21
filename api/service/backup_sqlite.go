package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// backupSQLiteBusyTimeout bounds waiting for a lock held by the live server,
// in milliseconds (the go-sqlite3 DSN unit).
const backupSQLiteBusyTimeout = 5000

// sqliteSidecarSuffixes is the one canonical SQLite sidecar model: the files
// SQLite may keep beside a database and replay over it on the next open. The
// export walk never archives them and the restore removes them before it
// installs a snapshot, so a stale sidecar can never be combined with a
// replaced database. Extend this list when SQLite adds a sidecar.
var sqliteSidecarSuffixes = []string{"-journal", "-wal", "-shm"}

// sqliteMasterJournalPrefix marks a multi-database master journal
// ("<db>-mj HHHHHHHH9"): its random suffix cannot be an exact name, so it is
// matched by prefix.
const sqliteMasterJournalPrefix = "-mj"

// isSQLiteSidecar reports whether candidate is a sidecar of databasePath.
func isSQLiteSidecar(databasePath, candidate string) bool {
	if databasePath == "" {
		return false
	}
	suffix, ok := strings.CutPrefix(candidate, databasePath)
	if !ok || suffix == "" {
		return false
	}
	for _, known := range sqliteSidecarSuffixes {
		if suffix == known {
			return true
		}
	}
	return strings.HasPrefix(suffix, sqliteMasterJournalPrefix)
}

// sqliteSidecars lists the existing sidecars of one database, sorted. A
// missing database directory has no sidecars.
func sqliteSidecars(databasePath string) ([]string, error) {
	if databasePath == "" {
		return nil, nil
	}
	dir := filepath.Dir(databasePath)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sidecars := make([]string, 0, len(entries))
	for _, entry := range entries {
		candidate := filepath.Join(dir, entry.Name())
		if isSQLiteSidecar(databasePath, candidate) {
			sidecars = append(sidecars, candidate)
		}
	}
	sort.Strings(sidecars)
	return sidecars, nil
}

// snapshotAPIDatabase copies the live API database with VACUUM INTO, which
// reads one consistent snapshot without blocking ordinary readers, then
// verifies the copy. db is the API connection (global.DB in production). A
// canceled context interrupts the statement.
func snapshotAPIDatabase(ctx context.Context, db *gorm.DB, destination string) error {
	if db == nil {
		return errors.New("backup: API database connection is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := db.WithContext(ctx).Exec("VACUUM INTO ?", destination).Error; err != nil {
		return fmt.Errorf("backup: snapshot API database: %w", err)
	}
	return verifySQLiteSnapshot(destination)
}

// snapshotNativeDatabase reads the hbbs database through its own connection,
// never through the API pool, and verifies the copy. A canceled context
// interrupts the statement.
func snapshotNativeDatabase(ctx context.Context, source, destination string) error {
	if source == "" {
		return errors.New("backup: native database path is unavailable")
	}
	if _, err := os.Stat(source); err != nil {
		return fmt.Errorf("backup: native database %q is unavailable: %w", source, err)
	}
	db, err := gorm.Open(
		sqlite.Open(nativeReadDSN(source)),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)},
	)
	if err != nil {
		return fmt.Errorf("backup: open native database: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("backup: open native database handle: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := db.WithContext(ctx).Exec("VACUUM INTO ?", destination).Error; err != nil {
		return fmt.Errorf("backup: snapshot native database: %w", err)
	}
	return verifySQLiteSnapshot(destination)
}

// nativeReadDSN opens the file read-only with a busy timeout. Absolute paths
// become a file: URI so SQLite, not the driver, parses the parameters.
func nativeReadDSN(path string) string {
	return (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(path),
		RawQuery: fmt.Sprintf("mode=ro&_busy_timeout=%d", backupSQLiteBusyTimeout),
	}).String()
}

// verifySQLiteSnapshot reopens a snapshot read-only and requires
// PRAGMA integrity_check to answer "ok": a corrupt copy aborts the export.
func verifySQLiteSnapshot(path string) error {
	db, err := gorm.Open(
		sqlite.Open(nativeReadDSN(path)),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)},
	)
	if err != nil {
		return fmt.Errorf("backup: open database snapshot: %w", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("backup: open database snapshot handle: %w", err)
	}
	defer func() { _ = sqlDB.Close() }()
	var result string
	if err := sqlDB.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("backup: check database snapshot: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("backup: database snapshot failed integrity check: %s", result)
	}
	return nil
}
