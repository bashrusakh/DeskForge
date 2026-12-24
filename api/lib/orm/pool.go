package orm

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const gormSlowThreshold = time.Second

// newGormLogger keeps ORM logging consistent across engines: warnings only,
// parameterized SQL, no ANSI escapes for file/slog output, and no record-not-
// found noise. Writer severity remains owned by the application logger.
func newGormLogger(logwriter logger.Writer) logger.Interface {
	return logger.New(logwriter, logger.Config{
		SlowThreshold:             gormSlowThreshold,
		LogLevel:                  logger.Warn,
		IgnoreRecordNotFoundError: true,
		ParameterizedQueries:      true,
		Colorful:                  false,
	})
}

type poolConfig struct {
	maxIdle         int
	maxOpen         int
	connMaxLifetime time.Duration
	connMaxIdleTime time.Duration
}

func openWithPool(dialector gorm.Dialector, logwriter logger.Writer, pool poolConfig, engine string) (*gorm.DB, error) {
	db, err := gorm.Open(dialector, &gorm.Config{
		DisableForeignKeyConstraintWhenMigrating: true,
		Logger:                                   newGormLogger(logwriter),
		NowFunc:                                  func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return nil, fmt.Errorf("open %s database: %w", engine, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("get %s connection pool: %w", engine, err)
	}
	if sqlDB == nil {
		return nil, fmt.Errorf("get %s connection pool: nil database handle", engine)
	}
	setPool(sqlDB, pool)
	return db, nil
}

func setPool(sqlDB *sql.DB, pool poolConfig) {
	sqlDB.SetMaxIdleConns(pool.maxIdle)
	sqlDB.SetMaxOpenConns(pool.maxOpen)
	sqlDB.SetConnMaxLifetime(pool.connMaxLifetime)
	sqlDB.SetConnMaxIdleTime(pool.connMaxIdleTime)
}

var errNilConfig = errors.New("database configuration is nil")
