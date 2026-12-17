package main

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// TestDatabaseAutoUpdateDeviceDeploymentMigration runs the real startup gate on
// an install at 297: schema 298 adds the device_deployments table and the
// require_deployment policy column with its false default, keeping the
// existing policy row. The deployment table keys its surrogate RowId and keeps
// the peer id as one unique `id` column (no embedded IdModel shadowing).
func TestDatabaseAutoUpdateDeviceDeploymentMigration(t *testing.T) {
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

	if err := db.AutoMigrate(&model.Version{}, &model.AccessPolicy{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedLoggedIn,
	}).Error; err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	if err := db.Create(&model.Version{Version: 297}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}

	if err := runDatabaseAutoUpdateOn(t, db); err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v", err)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
	}
	if !db.Migrator().HasTable(&model.DeviceDeployment{}) {
		t.Fatal("device_deployments table was not created")
	}
	for _, column := range []string{
		"row_id", "id", "uuid_hex", "pk_hex", "token_id", "expires_at", "consumed_at", "created_at", "updated_at",
	} {
		if !db.Migrator().HasColumn(&model.DeviceDeployment{}, column) {
			t.Fatalf("device_deployments is missing column %q", column)
		}
	}
	if !db.Migrator().HasIndex(&model.DeviceDeployment{}, "TokenId") {
		t.Fatal("device_deployments is missing the token index")
	}
	// The peer id is the unique external identity and RowId the surrogate
	// primary key: exactly one `id` column, outside the primary key.
	type columnInfo struct {
		Name string `gorm:"column:name"`
		Pk   int    `gorm:"column:pk"`
	}
	var columns []columnInfo
	if err := db.Raw("PRAGMA table_info(device_deployments)").Scan(&columns).Error; err != nil {
		t.Fatalf("inspect device_deployments columns: %v", err)
	}
	idColumns, primaryKeys := 0, 0
	for _, column := range columns {
		if column.Name == "id" {
			idColumns++
			if column.Pk != 0 {
				t.Fatalf("peer id column is part of the primary key: %+v", columns)
			}
		}
		if column.Pk != 0 {
			primaryKeys++
			if column.Name != "row_id" {
				t.Fatalf("primary key column = %q, want row_id", column.Name)
			}
		}
	}
	if idColumns != 1 || primaryKeys != 1 {
		t.Fatalf("device_deployments has %d id columns and %d primary key columns, want 1 and 1", idColumns, primaryKeys)
	}
	if !db.Migrator().HasIndex(&model.DeviceDeployment{}, "Id") {
		t.Fatal("device_deployments is missing the unique peer id index")
	}
	// The peer id index is unique, not merely present.
	if err := db.Create(&model.DeviceDeployment{Id: "peer-schema", ExpiresAt: 1}).Error; err != nil {
		t.Fatalf("insert deployment: %v", err)
	}
	if err := db.Create(&model.DeviceDeployment{Id: "peer-schema", ExpiresAt: 2}).Error; err == nil {
		t.Fatal("a second row for the same peer id was accepted")
	}
	if !db.Migrator().HasColumn(&model.AccessPolicy{}, "require_deployment") {
		t.Fatal("access_policies is missing require_deployment")
	}
	var policy model.AccessPolicy
	if err := db.Where("id = ?", model.AccessPolicyID).First(&policy).Error; err != nil {
		t.Fatalf("load policy: %v", err)
	}
	if policy.Unassigned != model.AccessUnassignedLoggedIn || policy.RequireDeployment {
		t.Fatalf("policy = %+v, want the seeded mode with the gate off", policy)
	}
}
