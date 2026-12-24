package orm

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// DefaultSqlitePath is the API's SQLite database file. Backup export resolves
// this same constant, so the live DSN and the archived file cannot drift.
const DefaultSqlitePath = "./data/rustdeskapi.db"

// sqliteDSN derives the live DSN from DefaultSqlitePath so the database and
// backup export always target the same file.
// _txlock=immediate: begin every transaction with BEGIN IMMEDIATE so writers
// serialize at BEGIN — serializes account availability and role changes (see lockAccountMutation),
// since SQLite ignores the FOR UPDATE row hint.
// _busy_timeout=5000: wait up to 5s for the write lock instead of erroring SQLITE_BUSY.
// _journal_mode=WAL + _synchronous=FULL: concurrent readers; explicit FULL
// durability at a per-commit fsync cost. mattn/go-sqlite3 defaults every
// connection to synchronous=NORMAL (and keeps NORMAL for WAL unless overridden),
// so this raises durability above the previous default.
const sqliteDSN = DefaultSqlitePath + "?_txlock=immediate&_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL"

type SqliteConfig struct {
	MaxIdleConns    int
	MaxOpenConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

func NewSqlite(sqliteConf *SqliteConfig, logwriter logger.Writer) (*gorm.DB, error) {
	if sqliteConf == nil {
		return nil, errNilConfig
	}
	dataDir := filepath.Dir(DefaultSqlitePath)
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create sqlite data directory %q: %w", dataDir, err)
	}
	return openWithPool(sqlite.Open(sqliteDSN), logwriter, poolConfig{
		maxIdle:         sqliteConf.MaxIdleConns,
		maxOpen:         sqliteConf.MaxOpenConns,
		connMaxLifetime: sqliteConf.ConnMaxLifetime,
		connMaxIdleTime: sqliteConf.ConnMaxIdleTime,
	}, "sqlite")
}
