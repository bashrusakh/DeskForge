package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"filippo.io/age"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
)

// Archive entry names. They are the restore contract: a restore tool resolves
// each component from these fixed locations, independent of the deployment's
// own directory names.
const (
	BackupRestoreDocName     = "RESTORE.md"
	BackupEnvSnapshotName    = "config/env.snapshot"
	BackupEnvJSONName        = "config/env.json"
	BackupConfigName         = "config/config.yaml"
	BackupAPIDatabaseName    = "database/api.sqlite3"
	BackupNativeDatabaseName = "database/native.sqlite3"
	BackupPrivateKeyName     = "keys/id_ed25519"
	BackupPublicKeyName      = "keys/id_ed25519.pub"

	BackupFilesNativePrefix  = "files/data"
	BackupFilesAPIPrefix     = "files/app-data"
	BackupFilesUploadsPrefix = "files/uploads"
	// BackupFilesArtifactsPrefix is the stable archive entry prefix for the
	// local artifact root, named after the default /rdgen-data volume and kept
	// for archive compatibility.
	BackupFilesArtifactsPrefix = "files/rdgen-data"
	BackupDeploymentPrefix     = "deployment"
	// Top-level entry prefixes shared by the archive writer and the restore
	// plan.
	BackupDatabasePrefix = "database"
	BackupKeysPrefix     = "keys"
	BackupFilesPrefix    = "files"
)

// Included-component tokens reported in the manifest.
const (
	BackupComponentRestoreDoc  = "restore_doc"
	BackupComponentEnvironment = "environment"
	BackupComponentConfig      = "config"
	BackupComponentDatabase    = "database"
	BackupComponentKeys        = "keys"
	BackupComponentFiles       = "files"
	BackupComponentDeployment  = "deployment"
)

// Fixed exclusion reason tokens. The manifest names a path and one of these
// classes; it never carries free text or a secret.
const (
	BackupExclusionLiveDatabase    = "live_database"
	BackupExclusionDatabaseJournal = "database_journal"
	BackupExclusionLogger          = "logger"
	BackupExclusionBackupTemp      = "backup_temp"
	BackupExclusionRestoreDir      = "restore_dir"
	BackupExclusionSymlink         = "symlink"
	BackupExclusionSpecialFile     = "special_file"
	BackupExclusionKeyMaterial     = "key_material"
	BackupExclusionDeploymentLimit = "deployment_limit"
	// BackupExclusionVanished marks a path the walk listed but that was gone
	// by the time it was opened; it is optional tree content, not an error.
	BackupExclusionVanished = "vanished"
	// BackupExclusionUnsafeName marks a filesystem name the archive format
	// cannot carry safely (for example a backslash); it is one excluded path,
	// not a failed export.
	BackupExclusionUnsafeName = "unsafe_name"
	// BackupExclusionExternalStorage marks artifact entries not archived
	// because the canonical artifacts live in external (S3) storage.
	BackupExclusionExternalStorage = "external_storage"
)

// Archive permission modes. Anything derived from a secret gets 0600.
const (
	BackupModePublic  fs.FileMode = 0o644
	BackupModePrivate fs.FileMode = 0o600
)

// Deployment files archived from the read-only /deployment mount, in a fixed
// order, and the bounds protecting the export from an unexpected mount.
var BackupDeploymentFiles = []string{
	".env",
	"compose.yaml",
	"compose.yml",
	"compose.standalone.yaml",
	"compose.override.yaml",
	"docker-compose.yaml",
	"docker-compose.yml",
	"docker-compose.override.yml",
}

// isBackupDeploymentFile reports whether name is one of the canonical
// deployment files. A restore re-validates against this set: the archive is
// untrusted, so a deployment entry it invents is refused.
func isBackupDeploymentFile(name string) bool {
	for _, candidate := range BackupDeploymentFiles {
		if candidate == name {
			return true
		}
	}
	return false
}

const (
	BackupDeploymentMaxFiles     = 8
	BackupDeploymentMaxFileBytes = 1 << 20
)

// Reserved staging directory names under a data root. A backup or restore
// keeps intermediate state there; archiving it would nest an export in itself
// or capture half-restored data.
const (
	BackupStagingDirName = ".deskforge-backup"
	BackupRestoreDirName = "restore"
)

// Password bounds for the optional archive encryption: at least
// BackupPasswordMinCharacters Unicode code points and at most
// BackupPasswordMaxBytes UTF-8 bytes.
const (
	BackupPasswordMinCharacters = 12
	BackupPasswordMaxBytes      = 1024
)

// ErrBackupPasswordInvalid is returned for a password outside the bounds or
// not valid UTF-8. It never contains the submitted value.
var ErrBackupPasswordInvalid = errors.New("backup: password must be valid UTF-8, at least 12 characters and at most 1024 bytes")

// ValidateBackupPassword checks the optional encryption password. The empty
// password is valid and selects a plain ZIP. The minimum is counted in Unicode
// code points (characters); the maximum in UTF-8 bytes.
func ValidateBackupPassword(password string) error {
	if password == "" {
		return nil
	}
	if !utf8.ValidString(password) || utf8.RuneCountInString(password) < BackupPasswordMinCharacters || len(password) > BackupPasswordMaxBytes {
		return ErrBackupPasswordInvalid
	}
	return nil
}

// BackupRequest is one export's complete input. Paths are resolved by the
// caller; the service never reads process configuration directly, so tests
// construct the same request without mutating globals.
type BackupRequest struct {
	Writer io.Writer
	// Context bounds the export: a canceled request stops the work instead of
	// generating an archive nobody receives. Nil means no caller cancellation.
	Context context.Context
	Paths   BackupPaths
	DB      *gorm.DB
	// Config supplies external database connection settings; it is unused for
	// SQLite deployments.
	Config      *config.Config
	Environment []string
	Password    string
	AppVersion  string
	AppCommit   string
	// Now overrides the archive timestamp in tests.
	Now func() time.Time
}

// BackupResult reports what one export streamed. Bytes counts the bytes
// actually written to the output (compressed ZIP, or the age container).
type BackupResult struct {
	Bytes     int64
	Entries   int
	Encrypted bool
}

// BackupService owns the administrator backup export.
type BackupService struct{}

// backupExportMu serializes exports: two concurrent exports would read the
// same live database and multiply the memory and disk cost without producing a
// better archive.
var backupExportMu sync.Mutex

// ErrBackupBusy reports that another export holds the lock. The HTTP layer
// answers it with a bounded 409 instead of blocking indefinitely.
var ErrBackupBusy = errors.New("backup: another export is in progress")

// backupSnapshot is one database snapshot staged for the archive.
type backupSnapshot struct {
	name   string
	source string
	mode   fs.FileMode
}

// BackupExport is one prepared export: every fallible step that must complete
// before the first archive byte (path and key validation, database snapshots,
// external dump setup, temporary resources, the export lock) has already run,
// so Stream only writes. Close releases the lock and the temporary files.
type BackupExport struct {
	req       BackupRequest
	created   time.Time
	recipient *age.ScryptRecipient
	tempDir   string
	snapshots []backupSnapshot
	external  string
	release   func()
	closed    bool
}

// backupExportTempPrefix names the snapshot staging directories.
const backupExportTempPrefix = "export-"

// backupExportTempDir stages database snapshots on the API data volume: the
// controller's free-space check for the archive then covers them, and nothing
// is left in the system temporary directory. The export lock is held, so
// directories from an unclean stop are stale and removed first.
func backupExportTempDir(apiDataDir string) (string, error) {
	if apiDataDir == "" {
		return "", errors.New("backup: API data directory is unavailable")
	}
	parent := filepath.Join(apiDataDir, BackupStagingDirName)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", fmt.Errorf("backup: prepare snapshot directory: %w", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return "", fmt.Errorf("backup: inspect snapshot directory: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), backupExportTempPrefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(parent, entry.Name())); err != nil {
			return "", fmt.Errorf("backup: remove stale snapshot directory: %w", err)
		}
	}
	dir, err := os.MkdirTemp(parent, backupExportTempPrefix)
	if err != nil {
		return "", fmt.Errorf("backup: create snapshot directory: %w", err)
	}
	return dir, nil
}

// Prepare performs the fallible work of an export without writing anything to
// the output. It returns ErrBackupBusy when another export is in progress.
func (s *BackupService) Prepare(req BackupRequest) (*BackupExport, error) {
	if req.Context != nil {
		if err := req.Context.Err(); err != nil {
			return nil, err
		}
	}
	if err := ValidateBackupPassword(req.Password); err != nil {
		return nil, err
	}
	if !backupExportMu.TryLock() {
		return nil, ErrBackupBusy
	}
	now := time.Now
	if req.Now != nil {
		now = req.Now
	}
	export := &BackupExport{req: req, created: now().UTC(), release: backupExportMu.Unlock}
	fail := func(err error) (*BackupExport, error) {
		export.Close()
		return nil, err
	}
	if req.Password != "" {
		recipient, err := age.NewScryptRecipient(req.Password)
		if err != nil {
			return fail(fmt.Errorf("backup: initialize archive encryption: %w", err))
		}
		export.recipient = recipient
	}
	tempDir, err := backupExportTempDir(req.Paths.APIDataDir)
	if err != nil {
		return fail(err)
	}
	export.tempDir = tempDir
	if err := req.Paths.validateRequiredKeys(); err != nil {
		return fail(err)
	}
	// Fail before VACUUM INTO if the data volume cannot hold both snapshots and
	// the archive: it is shared with the live database and logs.
	if err := checkSnapshotSpace(req.Paths); err != nil {
		return fail(err)
	}
	if req.Paths.APIDBPath == "" {
		engine := backupEngineName(req.Paths.DatabaseEngine)
		name, err := BackupExternalDatabaseEntryName(engine)
		if err != nil {
			return fail(err)
		}
		if req.Config == nil {
			return fail(errors.New("backup: configuration is required for an external database"))
		}
		if _, err := externalDatabaseDumpCommand(engine, req.Config); err != nil {
			return fail(err)
		}
		export.external = name
	} else {
		destination := filepath.Join(tempDir, "api.sqlite3")
		if err := snapshotAPIDatabase(req.Context, req.DB, destination); err != nil {
			return fail(err)
		}
		export.snapshots = append(export.snapshots, backupSnapshot{name: BackupAPIDatabaseName, source: destination, mode: BackupModePrivate})
	}
	destination := filepath.Join(tempDir, "native.sqlite3")
	if err := snapshotNativeDatabase(req.Context, req.Paths.NativeDBPath, destination); err != nil {
		return fail(err)
	}
	export.snapshots = append(export.snapshots, backupSnapshot{name: BackupNativeDatabaseName, source: destination, mode: BackupModePrivate})
	return export, nil
}

// Close releases the export lock and removes the temporary staging. It is
// idempotent.
func (e *BackupExport) Close() {
	if e == nil || e.closed {
		return
	}
	e.closed = true
	if e.tempDir != "" {
		_ = os.RemoveAll(e.tempDir)
	}
	if e.release != nil {
		e.release()
	}
}

// Stream writes the prepared archive to w. Once it starts writing, a failure
// leaves a deliberately incomplete stream (the manifest is written last), so a
// truncated archive can never look complete.
func (e *BackupExport) Stream(w io.Writer) (BackupResult, error) {
	result := BackupResult{Encrypted: e.req.Password != ""}
	if w == nil {
		return result, errors.New("backup: output writer is required")
	}
	counter := &countingWriter{writer: w}
	var out io.Writer = counter
	var encryptor io.WriteCloser
	if e.recipient != nil {
		var err error
		encryptor, err = age.Encrypt(counter, e.recipient)
		if err != nil {
			return result, fmt.Errorf("backup: start archive encryption: %w", err)
		}
		out = encryptor
	}
	zw := zip.NewWriter(out)
	ctx := e.req.Context
	if ctx == nil {
		ctx = context.Background()
	}
	archive := &backupArchive{
		zw:         zw,
		ctx:        ctx,
		created:    e.created,
		components: make(map[string]bool),
	}
	buildErr := archive.build(e)
	// Close the ZIP even after a build error so the writer's own failure (for
	// example a disconnected client) is observed, then finish the age stream.
	if err := zw.Close(); buildErr == nil {
		buildErr = err
	}
	if encryptor != nil {
		if err := encryptor.Close(); buildErr == nil {
			buildErr = err
		}
	}
	result.Bytes = counter.written
	result.Entries = len(archive.entries)
	return result, buildErr
}

// Export prepares and streams one archive. It is the single-call form of
// Prepare plus Stream for callers that own their writer.
func (s *BackupService) Export(req BackupRequest) (BackupResult, error) {
	result := BackupResult{Encrypted: req.Password != ""}
	if req.Writer == nil {
		return result, errors.New("backup: output writer is required")
	}
	export, err := s.Prepare(req)
	if err != nil {
		return result, err
	}
	defer export.Close()
	return export.Stream(req.Writer)
}

// countingWriter counts successful bytes on the real output.
type countingWriter struct {
	writer  io.Writer
	written int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.writer.Write(p)
	c.written += int64(n)
	return n, err
}

// contextWriter stops a producer once the request context is canceled.
type contextWriter struct {
	ctx    context.Context
	writer io.Writer
}

func (w *contextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.writer.Write(p)
}

// BackupFilename is the attachment name: a UTC timestamp and the optional
// encryption suffix. It carries no user or deployment data.
func BackupFilename(now time.Time, encrypted bool) string {
	name := "deskforge-backup-" + now.UTC().Format("20060102T150405Z") + ".zip"
	if encrypted {
		name += ".age"
	}
	return name
}

// backupArchive is one in-progress ZIP: the manifest is accumulated while
// entries are written and emitted last.
type backupArchive struct {
	zw         *zip.Writer
	ctx        context.Context
	created    time.Time
	entries    []BackupManifestEntry
	exclusions []BackupExclusion
	components map[string]bool
}

// build writes every component in a fixed order and the manifest last. The
// request context is checked between components: a disconnected client stops
// the export instead of generating an archive nobody receives.
func (a *backupArchive) build(export *BackupExport) error {
	req := export.req
	steps := []func() error{
		func() error { return a.addRestoreDoc(req.Paths) },
		func() error { return a.addEnvironment(req.Environment) },
		func() error { return a.addConfigFile(req.Paths.ConfigFile) },
	}
	for _, snapshot := range export.snapshots {
		snapshot := snapshot
		steps = append(steps, func() error { return a.addFile(snapshot.name, snapshot.source, snapshot.mode) })
	}
	if export.external != "" {
		engine := backupEngineName(req.Paths.DatabaseEngine)
		steps = append(steps, func() error {
			return a.addStream(export.external, BackupModePrivate, a.created, func(w io.Writer) error {
				return backupExternalDump(a.ctx, engine, req.Config, w)
			})
		})
	}
	steps = append(steps,
		func() error { return a.addKeyPair(req.Paths) },
		func() error { return a.addDataTrees(req.Paths, export.tempDir) },
		func() error { return a.addDeployment(req.Paths.DeploymentDir) },
	)
	for _, step := range steps {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		if err := step(); err != nil {
			return err
		}
	}
	return a.writeManifest(req)
}

// addStream writes one ZIP entry from a producer and records the manifest entry
// from the bytes actually written. A producer error aborts the export.
func (a *backupArchive) addStream(name string, mode fs.FileMode, modTime time.Time, write func(io.Writer) error) error {
	if _, err := safeArchiveName(name); err != nil {
		return err
	}
	header := &zip.FileHeader{
		Name:     name,
		Method:   zip.Deflate,
		Modified: zipModified(modTime, a.created),
	}
	header.SetMode(mode.Perm())
	w, err := a.zw.CreateHeader(header)
	if err != nil {
		return fmt.Errorf("backup: create archive entry %q: %w", name, err)
	}
	hash := sha256.New()
	entry := &countingWriter{writer: io.MultiWriter(w, hash)}
	if err := write(&contextWriter{ctx: a.ctx, writer: entry}); err != nil {
		return err
	}
	manifestEntry := BackupManifestEntry{
		Size:   entry.written,
		SHA256: hex.EncodeToString(hash.Sum(nil)),
		Mode:   fmt.Sprintf("%04o", mode.Perm()),
	}
	if utf8.ValidString(name) {
		manifestEntry.Name = name
	} else {
		manifestEntry.NameBase64 = base64.StdEncoding.EncodeToString([]byte(name))
	}
	a.entries = append(a.entries, manifestEntry)
	if component := backupComponentForEntry(name); component != "" {
		a.components[component] = true
	}
	return nil
}

// addEntry archives one reader through addStream.
func (a *backupArchive) addEntry(name string, mode fs.FileMode, modTime time.Time, r io.Reader) error {
	return a.addStream(name, mode, modTime, func(w io.Writer) error {
		if _, err := io.Copy(w, r); err != nil {
			return fmt.Errorf("backup: write archive entry %q: %w", name, err)
		}
		return nil
	})
}

func (a *backupArchive) addBytes(name string, mode fs.FileMode, data []byte) error {
	return a.addEntry(name, mode, a.created, bytes.NewReader(data))
}

// addFile archives one generated file (a database snapshot). The archive
// timestamp, not the temporary copy's mtime, keeps the stream reproducible.
func (a *backupArchive) addFile(name, source string, mode fs.FileMode) error {
	file, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("backup: read %q: %w", source, err)
	}
	defer func() { _ = file.Close() }()
	return a.addEntry(name, mode, a.created, file)
}

// exclude records one skipped path with a fixed reason class.
func (a *backupArchive) exclude(name, reason string) {
	a.exclusions = append(a.exclusions, newBackupExclusion(name, reason))
}

// writeManifest emits the manifest as the final entry, so a truncated stream
// never ends in a complete manifest.
func (a *backupArchive) writeManifest(req BackupRequest) error {
	entries := make([]BackupManifestEntry, len(a.entries))
	copy(entries, a.entries)
	components := make([]string, 0, len(a.components))
	for component := range a.components {
		components = append(components, component)
	}
	sort.Strings(components)
	exclusions := make([]BackupExclusion, len(a.exclusions))
	copy(exclusions, a.exclusions)
	sort.Slice(exclusions, func(i, j int) bool {
		if exclusions[i].Path != exclusions[j].Path {
			return exclusions[i].Path < exclusions[j].Path
		}
		if exclusions[i].PathBase64 != exclusions[j].PathBase64 {
			return exclusions[i].PathBase64 < exclusions[j].PathBase64
		}
		return exclusions[i].Reason < exclusions[j].Reason
	})
	manifest := BackupManifest{
		SchemaVersion:      BackupSchemaVersion,
		AppVersion:         req.AppVersion,
		AppCommit:          req.AppCommit,
		CreatedAt:          a.created.Format(time.RFC3339),
		DatabaseEngine:     backupEngineName(req.Paths.DatabaseEngine),
		ArtifactStorage:    req.Paths.artifactStorage(),
		ArtifactRoot:       req.Paths.ArtifactsDir,
		Entries:            entries,
		IncludedComponents: components,
		Exclusions:         exclusions,
	}
	data, err := manifest.encode()
	if err != nil {
		return fmt.Errorf("backup: encode manifest: %w", err)
	}
	header := &zip.FileHeader{
		Name:     BackupManifestName,
		Method:   zip.Deflate,
		Modified: a.created,
	}
	header.SetMode(BackupModePublic.Perm())
	w, err := a.zw.CreateHeader(header)
	if err != nil {
		return fmt.Errorf("backup: create manifest entry: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("backup: write manifest: %w", err)
	}
	return nil
}

// backupEngineName normalizes the configured engine for the manifest.
func backupEngineName(engine string) string {
	if engine == "" {
		return config.TypeSqlite
	}
	return engine
}

// zipModified keeps ZIP timestamps representable (the format starts in 1980).
func zipModified(modTime, fallback time.Time) time.Time {
	earliest := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	if modTime.IsZero() || modTime.Before(earliest) {
		return fallback
	}
	return modTime.UTC()
}

// safeArchiveName rejects entry names a restore tool could interpret outside
// its destination: absolute paths, parent references and backslash separators.
func safeArchiveName(name string) (string, error) {
	invalid := name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) ||
		strings.Contains(name, "\x00")
	if !invalid {
		for _, segment := range strings.Split(name, "/") {
			if segment == "" || segment == "." || segment == ".." {
				invalid = true
				break
			}
		}
	}
	if invalid {
		return "", fmt.Errorf("backup: unsafe archive entry name %q", name)
	}
	return name, nil
}

// backupComponentForEntry maps a written entry to its manifest component.
func backupComponentForEntry(name string) string {
	switch {
	case name == BackupRestoreDocName:
		return BackupComponentRestoreDoc
	case name == BackupEnvSnapshotName, name == BackupEnvJSONName:
		return BackupComponentEnvironment
	case name == BackupConfigName:
		return BackupComponentConfig
	case strings.HasPrefix(name, BackupDatabasePrefix+"/"):
		return BackupComponentDatabase
	case strings.HasPrefix(name, BackupKeysPrefix+"/"):
		return BackupComponentKeys
	case strings.HasPrefix(name, BackupFilesPrefix+"/"):
		return BackupComponentFiles
	case strings.HasPrefix(name, BackupDeploymentPrefix+"/"):
		return BackupComponentDeployment
	default:
		return ""
	}
}
