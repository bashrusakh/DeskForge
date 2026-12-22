package admin

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"rustdesk-server/api/service"
)

// backupSpoolReserveBytes is the free-space headroom kept on the volume after
// a spooled archive, shared with the snapshot pre-check.
const backupSpoolReserveBytes = service.BackupSpoolReserveBytes

// errBackupSpoolFull reports that the archive outgrew the space verified when
// the spool was created.
var errBackupSpoolFull = errors.New("backup: not enough temporary disk space for the archive")

// backupSpool is the complete archive staged in a private temporary directory
// under the API data directory (inside the tree-walk exclusion). Nothing is
// sent until the export wrote and sealed it, so a failure can never deliver a
// partial archive and the response headers are committed only for a complete
// file.
type backupSpool struct {
	dir   string
	file  *os.File
	limit int64 // remaining bytes, -1 when the platform cannot report space
}

// backupSpaceAvailable is the free-space probe; tests replace it.
var backupSpaceAvailable = service.BackupAvailableSpace

// backupSpoolDirPrefix names the staging directories this controller owns.
const backupSpoolDirPrefix = "serve-"

// backupSpoolLive tracks spool directories this process still serves. The
// export lock is released before a download, so a new export can overlap an
// older download and must not remove its archive.
var backupSpoolLive = struct {
	sync.Mutex
	dirs map[string]bool
}{dirs: make(map[string]bool)}

func markBackupSpoolLive(dir string, live bool) {
	backupSpoolLive.Lock()
	defer backupSpoolLive.Unlock()
	if live {
		backupSpoolLive.dirs[dir] = true
	} else {
		delete(backupSpoolLive.dirs, dir)
	}
}

func backupSpoolDirLive(dir string) bool {
	backupSpoolLive.Lock()
	defer backupSpoolLive.Unlock()
	return backupSpoolLive.dirs[dir]
}

// removeStaleBackupSpools deletes leftovers of an unclean stop: only
// directories under the owned staging root with our prefix that this process
// does not serve. Anything else is untouched.
func removeStaleBackupSpools(parent string) error {
	entries, err := os.ReadDir(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup: inspect temporary archive directory: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), backupSpoolDirPrefix) {
			continue
		}
		candidate := filepath.Join(parent, entry.Name())
		if backupSpoolDirLive(candidate) {
			continue
		}
		if err := os.RemoveAll(candidate); err != nil {
			return fmt.Errorf("backup: remove stale temporary archive %s: %w", candidate, err)
		}
	}
	return nil
}

// newBackupSpool creates the staging file and bounds it by the free space
// verified on the volume. A lack of space is a clear error, never a panic.
func newBackupSpool(apiDataDir string) (*backupSpool, error) {
	if apiDataDir == "" {
		return nil, errors.New("backup: API data directory is unavailable")
	}
	parent := filepath.Join(apiDataDir, service.BackupStagingDirName)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("backup: prepare temporary archive directory: %w", err)
	}
	if err := removeStaleBackupSpools(parent); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, backupSpoolDirPrefix)
	if err != nil {
		return nil, fmt.Errorf("backup: create temporary archive directory: %w", err)
	}
	markBackupSpoolLive(dir, true)
	spool := &backupSpool{dir: dir, limit: -1}
	fail := func(err error) (*backupSpool, error) {
		spool.Close()
		return nil, err
	}
	available, err := backupSpaceAvailable(dir)
	if err != nil {
		return fail(fmt.Errorf("backup: check free disk space: %w", err))
	}
	if available >= 0 {
		if available <= backupSpoolReserveBytes {
			return fail(fmt.Errorf("backup: not enough free disk space: %d bytes available, at least %d required", available, backupSpoolReserveBytes))
		}
		spool.limit = available - backupSpoolReserveBytes
	}
	file, err := os.CreateTemp(dir, "archive-*.zip")
	if err != nil {
		return fail(fmt.Errorf("backup: create temporary archive: %w", err))
	}
	spool.file = file
	return spool, nil
}

// Write bounds the archive by the verified free space.
func (s *backupSpool) Write(p []byte) (int, error) {
	if s.limit >= 0 && int64(len(p)) > s.limit {
		return 0, errBackupSpoolFull
	}
	n, err := s.file.Write(p)
	if s.limit >= 0 {
		s.limit -= int64(n)
	}
	if err != nil {
		return n, fmt.Errorf("backup: write temporary archive: %w", err)
	}
	return n, nil
}

// Seal flushes the archive and rewinds it for serving.
func (s *backupSpool) Seal() error {
	if err := s.file.Sync(); err != nil {
		return fmt.Errorf("backup: flush temporary archive: %w", err)
	}
	if _, err := s.file.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("backup: rewind temporary archive: %w", err)
	}
	return nil
}

// Size reports the sealed archive size.
func (s *backupSpool) Size() (int64, error) {
	info, err := s.file.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// Close removes the staged archive. It is safe to call more than once.
func (s *backupSpool) Close() {
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	if s.dir != "" {
		markBackupSpoolLive(s.dir, false)
		_ = os.RemoveAll(s.dir)
		s.dir = ""
	}
}
