package orm

import (
	"fmt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"time"
)

// DefaultSqlitePath is the API's SQLite database file. Backup export resolves
// this same constant, so the live DSN and the archived file cannot drift.
const DefaultSqlitePath = "./data/rustdeskapi.db"

type SqliteConfig struct {
	MaxIdleConns int
	MaxOpenConns int
}

func NewSqlite(sqliteConf *SqliteConfig, logwriter logger.Writer) *gorm.DB {
	// _txlock=immediate: begin every transaction with BEGIN IMMEDIATE so writers
	// serialize at BEGIN — serializes account availability and role changes (see lockAccountMutation),
	// since SQLite ignores the FOR UPDATE row hint.
	// _busy_timeout=5000: wait up to 5s for the write lock instead of erroring SQLITE_BUSY.
	db, err := gorm.Open(sqlite.Open(DefaultSqlitePath+"?_txlock=immediate&_busy_timeout=5000"), &gorm.Config{
		DisableForeignKeyConstraintWhenMigrating: true,
		Logger: logger.New(
			logwriter, // io writer
			logger.Config{
				SlowThreshold:             time.Second, // Slow SQL threshold
				LogLevel:                  logger.Warn, // Log level
				IgnoreRecordNotFoundError: true,        // Ignore ErrRecordNotFound error for logger
				ParameterizedQueries:      true,        // Don't include params in the SQL log
				Colorful:                  true,
			},
		),
	})
	if err != nil {
		fmt.Println(err)
	}
	sqlDB, err2 := db.DB()
	if err2 != nil {
		fmt.Println(err2)
	}
	// SetMaxIdleConns 
	sqlDB.SetMaxIdleConns(sqliteConf.MaxIdleConns)

	// SetMaxOpenConns 。
	sqlDB.SetMaxOpenConns(sqliteConf.MaxOpenConns)

	return db
}
