package orm

import (
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type MysqlConfig struct {
	Dsn             string
	MaxIdleConns    int
	MaxOpenConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

func NewMysql(mysqlConf *MysqlConfig, logwriter logger.Writer) (*gorm.DB, error) {
	if mysqlConf == nil {
		return nil, errNilConfig
	}
	return openWithPool(mysql.New(mysql.Config{
		DSN:               mysqlConf.Dsn, // DSN data source name
		DefaultStringSize: 256,           // string
		//DisableDatetimePrecision:  true,                    //  datetime ，MySQL 5.6
		//DontSupportRenameIndex:    true,                    // ，MySQL 5.7  MariaDB
		//DontSupportRenameColumn:   true,                    //  `change` ，MySQL 8  MariaDB
		//SkipInitializeWithVersion: false,                   //  MySQL
	}), logwriter, poolConfig{
		maxIdle:         mysqlConf.MaxIdleConns,
		maxOpen:         mysqlConf.MaxOpenConns,
		connMaxLifetime: mysqlConf.ConnMaxLifetime,
		connMaxIdleTime: mysqlConf.ConnMaxIdleTime,
	}, "mysql")
}
