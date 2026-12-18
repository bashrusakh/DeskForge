package main

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// TestDatabaseAutoUpdateDeviceTokenMigration runs the real startup gate on an
// install at 303: schema 304 adds the device_api_tokens table with its hash
// uniqueness and creator index.
func TestDatabaseAutoUpdateDeviceTokenMigration(t *testing.T) {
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
	if err := db.Create(&model.Version{Version: 303}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}

	if err := runDatabaseAutoUpdateOn(t, db); err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v", err)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
	}
	if !db.Migrator().HasTable(&model.DeviceApiToken{}) {
		t.Fatal("device_api_tokens table was not created")
	}
	for _, column := range []string{
		"name", "token_hash", "scopes", "created_by_user_id",
		"expires_at", "revoked_at", "last_used_at", "created_at", "updated_at",
	} {
		if !db.Migrator().HasColumn(&model.DeviceApiToken{}, column) {
			t.Fatalf("device_api_tokens is missing column %q", column)
		}
	}
	for _, index := range []string{"TokenHash", "CreatedByUserId"} {
		if !db.Migrator().HasIndex(&model.DeviceApiToken{}, index) {
			t.Fatalf("device_api_tokens is missing index %q", index)
		}
	}
}
