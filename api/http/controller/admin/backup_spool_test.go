package admin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rustdesk-server/api/service"
)

// TestBackupSpoolBoundsAndCleanup covers the staging contract: a private file
// under the API data directory, bounded by the verified free space, removed
// afterwards.
func TestBackupSpoolBoundsAndCleanup(t *testing.T) {
	apiData := t.TempDir()
	spool, err := newBackupSpool(apiData)
	if err != nil {
		t.Fatalf("newBackupSpool: %v", err)
	}
	staging := filepath.Join(apiData, service.BackupStagingDirName)
	if !strings.HasPrefix(spool.dir, staging+string(filepath.Separator)) {
		t.Fatalf("spool dir %q is not under %q", spool.dir, staging)
	}
	info, err := spool.file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("spool mode = %04o, want 0600", perm)
	}
	if _, err := spool.Write([]byte("archive-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := spool.Seal(); err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(spool.file.Name())
	if err != nil || string(staged) != "archive-bytes" {
		t.Fatalf("staged archive = %q (%v)", staged, err)
	}
	dir := spool.dir
	spool.Close()
	spool.Close() // idempotent
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("spool directory was not removed: %v", err)
	}
}

// TestBackupSpoolWriteLimit refuses an archive larger than the verified space
// instead of filling the disk.
func TestBackupSpoolWriteLimit(t *testing.T) {
	dir := t.TempDir()
	file, err := os.CreateTemp(dir, "archive-*")
	if err != nil {
		t.Fatal(err)
	}
	spool := &backupSpool{dir: dir, file: file, limit: 4}
	if _, err := spool.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := spool.Write([]byte("de")); !errors.Is(err, errBackupSpoolFull) {
		t.Fatalf("write over the limit = %v, want %v", err, errBackupSpoolFull)
	}
	if _, err := spool.Write([]byte("d")); err != nil {
		t.Fatalf("write within the limit: %v", err)
	}
	spool.Close()
}

// TestBackupSpoolTooLittleSpace is a clear error, never a panic.
func TestBackupSpoolTooLittleSpace(t *testing.T) {
	apiData := t.TempDir()
	previous := backupSpaceAvailable
	t.Cleanup(func() { backupSpaceAvailable = previous })
	backupSpaceAvailable = func(string) (int64, error) { return backupSpoolReserveBytes, nil }
	if _, err := newBackupSpool(apiData); err == nil || !strings.Contains(err.Error(), "not enough free disk space") {
		t.Fatalf("error = %v", err)
	}
}

// TestBackupSpoolReadError reports a failed space check clearly.
func TestBackupSpoolReadError(t *testing.T) {
	apiData := t.TempDir()
	previous := backupSpaceAvailable
	t.Cleanup(func() { backupSpaceAvailable = previous })
	backupSpaceAvailable = func(string) (int64, error) { return 0, errors.New("statfs failed") }
	if _, err := newBackupSpool(apiData); err == nil || !strings.Contains(err.Error(), "check free disk space") {
		t.Fatalf("error = %v", err)
	}
}
