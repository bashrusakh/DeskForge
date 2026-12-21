package main

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// TestLicenseTablesMigrateThroughStartupGate runs the production startup
// migration gate on a SQLite installation that predates the license tables. It
// proves the license and activation tables are part of the real startup
// migration, that the gate records the current version, and that an applied
// license row round-trips.
func TestLicenseTablesMigrateThroughStartupGate(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "migration.db")),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()

	// An installation one schema version behind: the version table records an
	// older migration and the license tables do not exist yet.
	if err := db.AutoMigrate(&model.Version{}, &model.User{}); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	if err := db.Create(&model.Version{Version: DatabaseVersion - 1}).Error; err != nil {
		t.Fatalf("seed legacy version: %v", err)
	}
	for _, licenseModel := range []any{&model.License{}, &model.LicenseActivation{}} {
		if db.Migrator().HasTable(licenseModel) {
			t.Fatalf("license table exists before the startup gate")
		}
	}

	if err := runDatabaseAutoUpdateOn(t, db); err != nil {
		t.Fatalf("startup migration: %v", err)
	}

	for _, licenseModel := range []any{&model.License{}, &model.LicenseActivation{}} {
		if !db.Migrator().HasTable(licenseModel) {
			t.Fatalf("license table missing after the startup gate")
		}
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
	}

	// The migrated tables are usable: one applied license round-trips.
	row := &model.License{
		LicenseId: "lic-migration", ScopeType: model.LicenseScopeSelfHosted,
		ScopeIdentifier: "install-migration", Features: `["sso"]`,
		Quotas: `{"users":5}`, State: model.LicenseStateValid,
		IssuedAt: 1, NotBefore: 1, ExpiresAt: 2, PolicyVersion: "2026.1",
		Source: model.LicenseSourceOfflineFile, ArtifactHash: "hash",
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("insert license after migration: %v", err)
	}
	var saved model.License
	if err := db.First(&saved, row.Id).Error; err != nil {
		t.Fatalf("read license after migration: %v", err)
	}
	quotas, err := saved.QuotaValues()
	if err != nil || saved.LicenseId != row.LicenseId || quotas[model.LicenseQuotaUsers] != 5 {
		t.Fatalf("license row after migration = %+v (%v)", saved, err)
	}
	if err := db.Create(&model.LicenseActivation{Profile: model.LicenseProfileSelfHosted}).Error; err != nil {
		t.Fatalf("insert activation after migration: %v", err)
	}
}
