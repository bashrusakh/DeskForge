package main

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// Migration 301 is a table addition only: an install recorded at 300 gains the
// ACL tables and keeps its rows. The singleton policy row is deliberately not
// created: an absent row means uninitialized, which the evaluator treats as
// fail-closed for unassigned devices until a later package initializes it from
// the actual MUST_LOGIN value.
func TestMigration301CreatesAccessPolicyTablesOnUpgradeFrom300(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-301.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	peer := model.Peer{Id: "100", Hostname: "kept"}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	if err := db.Create(&model.Version{Version: 300}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	for _, table := range []any{&model.AccessPolicy{}, &model.UserGroupRule{}, &model.DeviceGroupGrant{}} {
		if !db.Migrator().HasTable(table) {
			t.Fatalf("migration 301 did not create %T", table)
		}
	}
	ruleColumns, err := db.Migrator().ColumnTypes(&model.UserGroupRule{})
	if err != nil {
		t.Fatalf("read user group rule columns: %v", err)
	}
	for _, column := range ruleColumns {
		if column.Name() == "allow" {
			t.Fatal("migration 301 created the removed user_group_rules.allow column; a rule row itself is the grant")
		}
	}
	var policies int64
	if err := db.Model(&model.AccessPolicy{}).Count(&policies).Error; err != nil {
		t.Fatalf("count access policies: %v", err)
	}
	if policies != 0 {
		t.Fatalf("migration 301 created %d access policy rows; the row must stay uninitialized", policies)
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "kept" {
		t.Fatalf("peer after migration = %+v, want the existing row", saved)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}

// Migration 302 is a column addition only: an install recorded at 301 keeps
// its policy row and gains SwitchBypass defaulting to false, so no existing
// decision changes and the row stays admin-initialized only.
func TestMigration302AddsSwitchBypassOnUpgradeFrom301(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migration-302.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Version{}, &model.Peer{}); err != nil {
		t.Fatalf("create install tables: %v", err)
	}
	// The 301 shape of the singleton table: no switch_bypass column.
	if err := db.Exec("create table access_policies (id integer primary key, unassigned text not null default '')").Error; err != nil {
		t.Fatalf("create 301 access policy table: %v", err)
	}
	if err := db.Exec(
		"insert into access_policies (id, unassigned) values (?, ?)",
		model.AccessPolicyID, model.AccessUnassignedAny,
	).Error; err != nil {
		t.Fatalf("seed access policy: %v", err)
	}
	if err := db.Create(&model.Version{Version: 301}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}

	if err := runMigrateOn(t, db, DatabaseVersion); err != nil {
		t.Fatalf("Migrate(%d) error = %v", DatabaseVersion, err)
	}
	if !db.Migrator().HasColumn(&model.AccessPolicy{}, "switch_bypass") {
		t.Fatal("migration 302 did not add access_policies.switch_bypass")
	}
	var policy model.AccessPolicy
	if err := db.Where("id = ?", model.AccessPolicyID).First(&policy).Error; err != nil {
		t.Fatalf("load access policy: %v", err)
	}
	if policy.Unassigned != model.AccessUnassignedAny || policy.SwitchBypass {
		t.Fatalf("policy = %+v, want the kept mode and bypass off", policy)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", got, DatabaseVersion)
	}
}
