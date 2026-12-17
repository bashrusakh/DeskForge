package main

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// TestDatabaseAutoUpdateServerAuditMigration runs the real startup gate on an
// install at 290: schema 291 adds the server_audits table and its columns.
func TestDatabaseAutoUpdateServerAuditMigration(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "migration.db")),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	if err := db.AutoMigrate(&model.Version{}); err != nil {
		t.Fatalf("create version table: %v", err)
	}
	if err := db.Create(&model.Version{Version: 290}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}

	if err := runDatabaseAutoUpdateOn(t, db); err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v", err)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
	}
	if !db.Migrator().HasTable(&model.ServerAudit{}) {
		t.Fatal("server_audits table was not created")
	}
	for _, column := range []string{
		"operator_user_id", "operator_name", "action", "object_guid",
		"object_id", "result", "context", "created_at", "updated_at",
	} {
		if !db.Migrator().HasColumn(&model.ServerAudit{}, column) {
			t.Fatalf("server_audits is missing column %q", column)
		}
	}
	if !db.Migrator().HasIndex(&model.ServerAudit{}, "CreatedAt") {
		t.Fatal("server_audits.created_at is not indexed")
	}
}
