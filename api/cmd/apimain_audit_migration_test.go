package main

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// TestDatabaseAutoUpdateAuditCorrelationMigrationKeepsLegacyRows runs the real
// startup gate on an install at 289 that already has audit rows in the old
// shape. Schema 290 must add the correlation columns to both audit tables and
// must not rewrite, backfill or drop the old rows.
func TestDatabaseAutoUpdateAuditCorrelationMigrationKeepsLegacyRows(t *testing.T) {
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
	if err := db.Exec(`CREATE TABLE audit_conns (
		id integer PRIMARY KEY AUTOINCREMENT,
		action text NOT NULL DEFAULT '',
		conn_id integer NOT NULL DEFAULT 0,
		peer_id text NOT NULL DEFAULT '',
		from_peer text NOT NULL DEFAULT '',
		from_name text NOT NULL DEFAULT '',
		ip text NOT NULL DEFAULT '',
		session_id text NOT NULL DEFAULT '',
		type integer NOT NULL DEFAULT 0,
		uuid text NOT NULL DEFAULT '',
		close_time integer NOT NULL DEFAULT 0,
		created_at datetime,
		updated_at datetime
	)`).Error; err != nil {
		t.Fatalf("create legacy audit table: %v", err)
	}
	if err := db.Exec(`INSERT INTO audit_conns
		(action, conn_id, peer_id, from_peer, from_name, uuid, close_time)
		VALUES ('new', 7, '100', 'legacy-from', 'legacy-name', 'legacy-uuid', 123)`).Error; err != nil {
		t.Fatalf("seed legacy audit row: %v", err)
	}
	if err := db.Exec(`CREATE TABLE audit_files (
		id integer PRIMARY KEY AUTOINCREMENT,
		from_peer text NOT NULL DEFAULT '',
		info text NOT NULL DEFAULT '',
		is_file numeric NOT NULL DEFAULT 0,
		path text NOT NULL DEFAULT '',
		peer_id text NOT NULL DEFAULT '',
		type integer NOT NULL DEFAULT 0,
		uuid text NOT NULL DEFAULT '',
		ip text NOT NULL DEFAULT '',
		num integer NOT NULL DEFAULT 0,
		from_name text NOT NULL DEFAULT '',
		created_at datetime,
		updated_at datetime
	)`).Error; err != nil {
		t.Fatalf("create legacy audit file table: %v", err)
	}
	if err := db.Exec(`INSERT INTO audit_files
		(from_peer, info, is_file, path, peer_id, type, uuid, ip, num, from_name)
		VALUES ('legacy-file-from', 'legacy-info', 1, '/legacy/file', '200', 2,
			'legacy-file-uuid', '192.0.2.4', 5, 'legacy-file-name')`).Error; err != nil {
		t.Fatalf("seed legacy audit file row: %v", err)
	}
	if err := db.Create(&model.Version{Version: 289}).Error; err != nil {
		t.Fatalf("seed version: %v", err)
	}

	if err := runDatabaseAutoUpdateOn(t, db); err != nil {
		t.Fatalf("DatabaseAutoUpdate() error = %v", err)
	}
	if got := latestVersion(t, db); got != DatabaseVersion {
		t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
	}

	var row struct {
		RegistrationGuid *string
		Source           string
		Nonce            string
		ConnAuditRef     string
		DedupKey         *string
		FromPeer         string
		FromName         string
		PeerId           string
		CloseTime        int64
	}
	if err := db.Raw(`SELECT registration_guid, source, nonce, conn_audit_ref, dedup_key,
		from_peer, from_name, peer_id, close_time FROM audit_conns WHERE id = 1`).Scan(&row).Error; err != nil {
		t.Fatalf("read migrated audit row: %v", err)
	}
	if row.RegistrationGuid != nil || row.DedupKey != nil {
		t.Fatalf("legacy row gained correlation: guid=%v dedup=%v", row.RegistrationGuid, row.DedupKey)
	}
	if row.Source != model.AuditSourceClient || row.Nonce != "" || row.ConnAuditRef != "" {
		t.Fatalf("legacy row new columns = %+v", row)
	}
	if row.FromPeer != "legacy-from" || row.FromName != "legacy-name" ||
		row.PeerId != "100" || row.CloseTime != 123 {
		t.Fatalf("legacy row was rewritten: %+v", row)
	}

	var fileRow struct {
		RegistrationGuid *string
		Source           string
		Nonce            string
		ConnAuditRef     string
		DedupKey         *string
		ConnId           int64
		FromPeer         string
		FromName         string
		PeerId           string
		Path             string
		Num              int
	}
	if err := db.Raw(`SELECT registration_guid, source, nonce, conn_audit_ref, dedup_key,
		conn_id, from_peer, from_name, peer_id, path, num FROM audit_files WHERE id = 1`).Scan(&fileRow).Error; err != nil {
		t.Fatalf("read migrated audit file row: %v", err)
	}
	if fileRow.RegistrationGuid != nil || fileRow.DedupKey != nil || fileRow.ConnId != 0 {
		t.Fatalf("legacy file row gained correlation: guid=%v dedup=%v conn=%d",
			fileRow.RegistrationGuid, fileRow.DedupKey, fileRow.ConnId)
	}
	if fileRow.Source != model.AuditSourceClient || fileRow.Nonce != "" || fileRow.ConnAuditRef != "" {
		t.Fatalf("legacy file row new columns = %+v", fileRow)
	}
	if fileRow.FromPeer != "legacy-file-from" || fileRow.FromName != "legacy-file-name" ||
		fileRow.PeerId != "200" || fileRow.Path != "/legacy/file" || fileRow.Num != 5 {
		t.Fatalf("legacy file row was rewritten: %+v", fileRow)
	}
}
