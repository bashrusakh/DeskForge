package service

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mattn/go-sqlite3"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

func TestIsDuplicateKeyErrorShapes(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil},
		{name: "unrelated", err: errors.New("database is locked")},
		{name: "gorm sentinel", err: gorm.ErrDuplicatedKey, want: true},
		{name: "wrapped gorm sentinel", err: fmt.Errorf("create: %w", gorm.ErrDuplicatedKey), want: true},
		{
			name: "sqlite unique",
			err:  sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintUnique},
			want: true,
		},
		{
			name: "sqlite primary key",
			err:  sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintPrimaryKey},
			want: true,
		},
		{
			name: "sqlite not null",
			err:  sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintNotNull},
		},
		{name: "mysql duplicate", err: &mysql.MySQLError{Number: 1062}, want: true},
		{name: "mysql deadlock", err: &mysql.MySQLError{Number: 1213}},
		{name: "postgres unique", err: &pgconn.PgError{Code: "23505"}, want: true},
		{name: "postgres foreign key", err: &pgconn.PgError{Code: "23503"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isDuplicateKeyError(test.err); got != test.want {
				t.Fatalf("isDuplicateKeyError() = %v, want %v", got, test.want)
			}
		})
	}
}

// TestIsDuplicateKeyErrorFromSQLite drives a real unique-index violation
// through the SQLite driver instead of a hand-built error value.
func TestIsDuplicateKeyErrorFromSQLite(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "duplicate.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.AuditConn{}); err != nil {
		t.Fatalf("migrate audit table: %v", err)
	}
	guid := projectionGuid(0x2c)
	key := guid + ":1:nonce"
	row := &model.AuditConn{
		RegistrationGuid: auditGuidPtr(guid), DedupKey: &key,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed row: %v", err)
	}
	duplicate := &model.AuditConn{
		RegistrationGuid: auditGuidPtr(guid), DedupKey: &key,
	}
	err = db.Create(duplicate).Error
	if err == nil {
		t.Fatal("duplicate insert error = nil, want a unique violation")
	}
	if !isDuplicateKeyError(err) {
		t.Fatalf("isDuplicateKeyError(%T %v) = false, want true", err, err)
	}
}
