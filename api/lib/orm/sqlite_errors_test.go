package orm

import (
	"io"
	"log"
	"os"
	"strings"
	"testing"

	"gorm.io/gorm"
)

func TestNewSqliteReturnsDirectoryError(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("data", []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("create blocking data file: %v", err)
	}

	db, err := NewSqlite(&SqliteConfig{MaxIdleConns: 1, MaxOpenConns: 1}, log.New(io.Discard, "", 0))
	if err == nil || db != nil {
		t.Fatalf("NewSqlite() = (%v, %v), want nil database and error", db, err)
	}
	if !strings.Contains(err.Error(), "create sqlite data directory") {
		t.Fatalf("error = %q, want data directory context", err)
	}
}

func TestDatabaseConstructorsReturnOpenErrors(t *testing.T) {
	logwriter := log.New(io.Discard, "", 0)
	for _, tc := range []struct {
		name string
		open func() (*gorm.DB, error)
	}{
		{"mysql invalid dsn", func() (*gorm.DB, error) {
			return NewMysql(&MysqlConfig{Dsn: "not-a-dsn"}, logwriter)
		}},
		{"postgresql invalid dsn", func() (*gorm.DB, error) {
			return NewPostgresql(&PostgresqlConfig{Dsn: "host='unterminated"}, logwriter)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := tc.open()
			if err == nil || db != nil {
				t.Fatalf("%s: got (%v, %v), want nil database and error", tc.name, db, err)
			}
		})
	}
}
