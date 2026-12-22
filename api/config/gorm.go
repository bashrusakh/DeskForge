package config

import (
	"fmt"
	"time"
)

const (
	TypeSqlite     = "sqlite"
	TypeMysql      = "mysql"
	TypePostgresql = "postgresql"
)

const (
	DefaultMaxIdleConns    = 10
	DefaultMaxOpenConns    = 100
	DefaultConnMaxLifetime = 30 * time.Minute
	DefaultConnMaxIdleTime = 10 * time.Minute
	DefaultConnectTimeout  = 10 * time.Second
)

type Gorm struct {
	Type            string        `mapstructure:"type"`
	MaxIdleConns    int           `mapstructure:"max-idle-conns"`
	MaxOpenConns    int           `mapstructure:"max-open-conns"`
	ConnMaxLifetime time.Duration `mapstructure:"conn-max-lifetime"`
	ConnMaxIdleTime time.Duration `mapstructure:"conn-max-idle-time"`
	ConnectTimeout  time.Duration `mapstructure:"connect-timeout"`
}

// Validate rejects unknown engines and invalid connection pool or timeout
// bounds before any database connection is opened.
func (g Gorm) Validate() error {
	switch g.Type {
	case TypeSqlite, TypeMysql, TypePostgresql:
	default:
		return fmt.Errorf("gorm.type must be one of %q, %q or %q, got %q",
			TypeSqlite, TypeMysql, TypePostgresql, g.Type)
	}
	if g.MaxOpenConns < 1 {
		return fmt.Errorf("gorm.max-open-conns must be at least 1, got %d", g.MaxOpenConns)
	}
	if g.MaxIdleConns < 0 {
		return fmt.Errorf("gorm.max-idle-conns must be non-negative, got %d", g.MaxIdleConns)
	}
	if g.MaxIdleConns > g.MaxOpenConns {
		return fmt.Errorf("gorm.max-idle-conns (%d) must not exceed gorm.max-open-conns (%d)",
			g.MaxIdleConns, g.MaxOpenConns)
	}
	if g.ConnMaxLifetime < 0 {
		return fmt.Errorf("gorm.conn-max-lifetime must be non-negative, got %s", g.ConnMaxLifetime)
	}
	if g.ConnMaxIdleTime < 0 {
		return fmt.Errorf("gorm.conn-max-idle-time must be non-negative, got %s", g.ConnMaxIdleTime)
	}
	if g.ConnectTimeout < time.Second {
		return fmt.Errorf("gorm.connect-timeout must be at least 1s, got %s", g.ConnectTimeout)
	}
	return nil
}

type Mysql struct {
	Addr     string `mapstructure:"addr"`
	Username string `mapstructure:"username"`
	Password string `mapstructure:"password"`
	Dbname   string `mapstructure:"dbname"`
	Tls      string `mapstructure:"tls"` // true / false / skip-verify / preferred
}

type Postgresql struct {
	Host     string `mapstructure:"host"`
	Port     string `mapstructure:"port"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	Dbname   string `mapstructure:"dbname"`
	Sslmode  string `mapstructure:"sslmode"`   // "disable", "require", "verify-ca", "verify-full"
	TimeZone string `mapstructure:"time-zone"` // e.g., "Asia/Shanghai"
}
