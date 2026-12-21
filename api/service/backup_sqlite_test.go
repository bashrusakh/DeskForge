package service

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSnapshotAPIDatabaseWithActiveWriter(t *testing.T) {
	dir := t.TempDir()
	livePath := filepath.Join(dir, "live.db")
	db := openBackupTestDB(t, livePath+"?_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate")
	if err := db.Exec("CREATE TABLE sample (id INTEGER PRIMARY KEY, value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO sample (value) VALUES ('committed')").Error; err != nil {
		t.Fatal(err)
	}

	writer := db.Begin()
	if writer.Error != nil {
		t.Fatal(writer.Error)
	}
	if err := writer.Exec("INSERT INTO sample (value) VALUES ('uncommitted')").Error; err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(dir, "snapshot.db")
	if err := snapshotAPIDatabase(context.Background(), db, destination); err != nil {
		_ = writer.Rollback()
		t.Fatalf("snapshot with an active writer: %v", err)
	}
	if err := writer.Commit().Error; err != nil {
		t.Fatal(err)
	}

	snapshot := openBackupTestDB(t, destination)
	var integrity string
	if err := snapshot.Raw("PRAGMA integrity_check").Scan(&integrity).Error; err != nil || integrity != "ok" {
		t.Fatalf("snapshot integrity = %q (%v)", integrity, err)
	}
	var values []string
	if err := snapshot.Raw("SELECT value FROM sample ORDER BY id").Scan(&values).Error; err != nil {
		t.Fatal(err)
	}
	if len(values) != 1 || values[0] != "committed" {
		t.Fatalf("snapshot rows = %v, want only the committed row", values)
	}
}

func TestSnapshotNativeDatabaseWithActiveWriter(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "db_v2.sqlite3")
	writerDB := openBackupTestDB(t, source+"?_journal_mode=WAL&_busy_timeout=5000&_txlock=immediate")
	if err := writerDB.Exec("CREATE TABLE peer (id TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := writerDB.Exec("INSERT INTO peer (id) VALUES ('committed')").Error; err != nil {
		t.Fatal(err)
	}
	writer := writerDB.Begin()
	if writer.Error != nil {
		t.Fatal(writer.Error)
	}
	if err := writer.Exec("INSERT INTO peer (id) VALUES ('uncommitted')").Error; err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(dir, "native-snapshot.db")
	if err := snapshotNativeDatabase(context.Background(), source, destination); err != nil {
		_ = writer.Rollback()
		t.Fatalf("native snapshot with an active writer: %v", err)
	}
	if err := writer.Commit().Error; err != nil {
		t.Fatal(err)
	}

	snapshot := openBackupTestDB(t, destination)
	var ids []string
	if err := snapshot.Raw("SELECT id FROM peer ORDER BY id").Scan(&ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "committed" {
		t.Fatalf("native snapshot rows = %v, want only the committed row", ids)
	}
}

func TestSnapshotNativeDatabaseAfterCleanClose(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "db_v2.sqlite3")
	db := openBackupTestDB(t, source+"?_journal_mode=WAL&_busy_timeout=5000")
	if err := db.Exec("CREATE TABLE peer (id TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO peer (id) VALUES ('closed-writer')").Error; err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(dir, "native-snapshot.db")
	if err := snapshotNativeDatabase(context.Background(), source, destination); err != nil {
		t.Fatalf("native snapshot after a clean close: %v", err)
	}
	snapshot := openBackupTestDB(t, destination)
	var ids []string
	if err := snapshot.Raw("SELECT id FROM peer").Scan(&ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "closed-writer" {
		t.Fatalf("native snapshot rows = %v", ids)
	}
}
