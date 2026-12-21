package service

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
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

	BackupFilesNativePrefix    = "files/data"
	BackupFilesAPIPrefix       = "files/app-data"
	BackupFilesUploadsPrefix   = "files/uploads"
	BackupFilesArtifactsPrefix = "files/rdgen-data"
	BackupDeploymentPrefix     = "deployment"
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

// Password bounds for the optional archive encryption, in bytes.
const (
	BackupPasswordMinBytes = 12
	BackupPasswordMaxBytes = 1024
)

// ErrBackupPasswordInvalid is returned for a password outside the bounds or
// not valid UTF-8. It never contains the submitted value.
var ErrBackupPasswordInvalid = errors.New("backup: password must be 12 to 1024 bytes of valid UTF-8")

// ValidateBackupPassword checks the optional encryption password. The empty
// password is valid and selects a plain ZIP.
func ValidateBackupPassword(password string) error {
	if password == "" {
		return nil
	}
	if len(password) < BackupPasswordMinBytes || len(password) > BackupPasswordMaxBytes || !utf8.ValidString(password) {
		return ErrBackupPasswordInvalid
	}
	return nil
}

// BackupRequest is one export's complete input. Paths are resolved by the
// caller; the service never reads process configuration directly, so tests
// construct the same request without mutating globals.
type BackupRequest struct {
	Writer io.Writer
	Paths  BackupPaths
	DB     *gorm.DB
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

// Export streams one archive to req.Writer and returns its actual output size.
// A password encrypts the whole ZIP stream with age scrypt; the empty password
// leaves it a plain ZIP. The archive is never materialized as a whole.
func (s *BackupService) Export(req BackupRequest) (BackupResult, error) {
	result := BackupResult{Encrypted: req.Password != ""}
	if req.Writer == nil {
		return result, errors.New("backup: output writer is required")
	}
	if err := ValidateBackupPassword(req.Password); err != nil {
		return result, err
	}
	now := time.Now
	if req.Now != nil {
		now = req.Now
	}
	createdAt := now().UTC()

	backupExportMu.Lock()
	defer backupExportMu.Unlock()

	tempDir, err := os.MkdirTemp("", "deskforge-backup-")
	if err != nil {
		return result, fmt.Errorf("backup: create private temporary directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(tempDir) }()

	counter := &countingWriter{writer: req.Writer}
	var out io.Writer = counter
	var encryptor io.WriteCloser
	if req.Password != "" {
		recipient, err := age.NewScryptRecipient(req.Password)
		if err != nil {
			return result, fmt.Errorf("backup: initialize archive encryption: %w", err)
		}
		encryptor, err = age.Encrypt(counter, recipient)
		if err != nil {
			return result, fmt.Errorf("backup: start archive encryption: %w", err)
		}
		out = encryptor
	}

	zw := zip.NewWriter(out)
	archive := &backupArchive{
		zw:         zw,
		created:    createdAt,
		components: make(map[string]bool),
	}
	buildErr := archive.build(req, tempDir)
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
	created    time.Time
	entries    []BackupManifestEntry
	exclusions []BackupExclusion
	components map[string]bool
}

// build writes every component in a fixed order and the manifest last.
func (a *backupArchive) build(req BackupRequest, tempDir string) error {
	if err := req.Paths.validateRequiredKeys(); err != nil {
		return err
	}
	if err := a.addRestoreDoc(req.Paths); err != nil {
		return err
	}
	if err := a.addEnvironment(req.Environment); err != nil {
		return err
	}
	if err := a.addConfigFile(req.Paths.ConfigFile); err != nil {
		return err
	}
	if err := a.addDatabases(req, tempDir); err != nil {
		return err
	}
	if err := a.addKeyPair(req.Paths); err != nil {
		return err
	}
	if err := a.addDataTrees(req.Paths, tempDir); err != nil {
		return err
	}
	if err := a.addDeployment(req.Paths.DeploymentDir); err != nil {
		return err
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
	if err := write(entry); err != nil {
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
	a.exclusions = append(a.exclusions, BackupExclusion{Path: name, Reason: reason})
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
		return exclusions[i].Reason < exclusions[j].Reason
	})
	manifest := BackupManifest{
		SchemaVersion:      BackupSchemaVersion,
		AppVersion:         req.AppVersion,
		AppCommit:          req.AppCommit,
		CreatedAt:          a.created.Format(time.RFC3339),
		DatabaseEngine:     backupEngineName(req.Paths.DatabaseEngine),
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
	case strings.HasPrefix(name, "database/"):
		return BackupComponentDatabase
	case strings.HasPrefix(name, "keys/"):
		return BackupComponentKeys
	case strings.HasPrefix(name, "files/"):
		return BackupComponentFiles
	case strings.HasPrefix(name, "deployment/"):
		return BackupComponentDeployment
	default:
		return ""
	}
}
