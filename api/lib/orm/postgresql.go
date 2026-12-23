package orm

import (
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type PostgresqlConfig struct {
	Dsn             string
	MaxIdleConns    int
	MaxOpenConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

func NewPostgresql(conf *PostgresqlConfig, logwriter logger.Writer) (*gorm.DB, error) {
	if conf == nil {
		return nil, errNilConfig
	}
	db, err := openWithPool(postgres.Open(conf.Dsn), logwriter, poolConfig{
		maxIdle:         conf.MaxIdleConns,
		maxOpen:         conf.MaxOpenConns,
		connMaxLifetime: conf.ConnMaxLifetime,
		connMaxIdleTime: conf.ConnMaxIdleTime,
	}, "postgresql")
	if err != nil {
		var parseErr *pgconn.ParseConfigError
		if errors.As(err, &parseErr) {
			// pgx redaction is best effort; never echo a DSN parse failure.
			return nil, errors.New("open postgresql database: invalid connection settings")
		}
		return nil, err
	}
	return db, nil
}
