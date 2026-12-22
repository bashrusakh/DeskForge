package orm

import (
	"time"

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
	return openWithPool(postgres.Open(conf.Dsn), logwriter, poolConfig{
		maxIdle:         conf.MaxIdleConns,
		maxOpen:         conf.MaxOpenConns,
		connMaxLifetime: conf.ConnMaxLifetime,
		connMaxIdleTime: conf.ConnMaxIdleTime,
	}, "postgresql")
}
