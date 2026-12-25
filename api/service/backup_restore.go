package service

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"filippo.io/age"

	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/orm"
)

// Restore errors. They are sentinels so callers can distinguish an invalid or
// incompatible archive from an I/O failure without parsing messages.
var (
	ErrBackupRestoreInvalid  = errors.New("backup restore: invalid archive")
	ErrBackupRestorePassword = errors.New("backup restore: a password is required for this archive")
	ErrBackupRestoreVersion  = errors.New("backup restore: version mismatch")
	ErrBackupRestoreEngine   = errors.New("backup restore: database engine mismatch")
)

const (
	// BackupRestoreManifestMaxBytes bounds the manifest read before any of its
	// content is trusted.
	BackupRestoreManifestMaxBytes = 64 << 20
	// backupAgeHeader identifies an age-encrypted stream.
	backupAgeHeader = "age-encryption.org/v1"
)

// BackupRestoreOptions is one offline restore's complete input. Paths are
// resolved by the caller from deployment configuration; Config supplies the
// external database settings, never a DSN for logging.
type BackupRestoreOptions struct {
	ArchivePath string
	Password    string
	Paths       BackupPaths
	// ResolvePaths, when set, replaces Paths: it runs with the deployment
	// environment archived in the backup (deployment/.env) after the archive
	// is indexed and before identity validation or any write. The caller owns
	// constraining the destinations it returns. The archived environment is
	// never used to choose the artifact root destination.
	ResolvePaths func(archivedEnv map[string]string) (BackupPaths, error)
	// RestoreRoots, when set, are the fixed mounted roots the non-artifact
	// restore destinations must resolve inside. Empty keeps the service-level
	// preflight without the mounted-root allowlist (the CLI supplies them).
	RestoreRoots []string
	// Context bounds external database child processes. The restore CLI ties
	// it to interrupt signals so Ctrl-C kills the client's process group.
	Context        context.Context
	Config         *config.Config
	ConfigFile     string
	CurrentVersion string
	CurrentCommit  string
	// Force accepts a different app version/commit. A database-engine
	// mismatch is always an error, never forced.
	Force  bool
	DryRun bool
	// WorkDir stages the decrypted archive. Empty selects a private temporary
	// directory removed at the end.
	WorkDir string
	Stdout  io.Writer
	// Now overrides the safety-directory timestamp in tests.
	Now func() time.Time
}

// BackupRestoreResult reports what one restore validated or applied.
type BackupRestoreResult struct {
	SchemaVersion  int
	AppVersion     string
	AppCommit      string
	DatabaseEngine string
	// Entries is the number of validated archive entries. AppliedEntries
	// counts only entries written to their runtime destination: reference
	// files and staged configuration/deployment files are not applied.
	Entries             int
	AppliedEntries      int
	SafetyDir           string
	StagedDeploymentDir string
	StagedConfigPath    string
}

// restoreArchiveIndex is the validated view of one archive: the manifest plus
// the ZIP entries addressed by their raw (possibly non-UTF-8) names.
type restoreArchiveIndex struct {
	manifest BackupManifest
	files    map[string]*zip.File
	entries  map[string]BackupManifestEntry
}

// Restore validates and applies one backup archive while the services are
// stopped. Every entry name and checksum is verified before the first
// destination is written.
func (s *BackupService) Restore(opts BackupRestoreOptions) (result BackupRestoreResult, err error) {
	if opts.ArchivePath == "" {
		return result, errors.New("backup restore: archive path is required")
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}

	workDir, cleanupWorkDir, err := prepareRestoreWorkDir(opts.WorkDir)
	if err != nil {
		return result, err
	}
	defer cleanupWorkDir()

	zipPath, cleanupZip, err := prepareRestoreArchive(opts.ArchivePath, opts.Password, workDir)
	if err != nil {
		return result, err
	}
	defer cleanupZip()

	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return result, fmt.Errorf("%w: cannot read ZIP: %v", ErrBackupRestoreInvalid, err)
	}
	defer func() { _ = reader.Close() }()

	index, err := indexRestoreArchive(&reader.Reader)
	if err != nil {
		return result, err
	}
	result.SchemaVersion = index.manifest.SchemaVersion
	result.AppVersion = index.manifest.AppVersion
	result.AppCommit = index.manifest.AppCommit
	result.DatabaseEngine = index.manifest.DatabaseEngine
	result.Entries = len(index.entries)

	var archivedEnv map[string]string
	if opts.ResolvePaths != nil || index.hasArtifactEntries() {
		archivedEnv, err = index.deploymentEnvironment()
		if err != nil {
			return result, err
		}
		if opts.ResolvePaths != nil {
			resolved, resolveErr := opts.ResolvePaths(archivedEnv)
			if resolveErr != nil {
				return result, resolveErr
			}
			opts.Paths = resolved
		}
	}
	if opts.Paths.ArtifactsDir != "" {
		if root, err := config.NormalizeLocalArtifactRoot(opts.Paths.ArtifactsDir); err == nil {
			opts.Paths.ArtifactsDir = root
		}
	}
	if err := validateRestoreArchivedArtifactRoot(index, archivedEnv, opts.Paths.ArtifactsDir); err != nil {
		return result, err
	}
	// Identity validation runs after path resolution: the archived deployment
	// environment may be the only surviving source of the database engine.
	if err := validateRestoreIdentity(index.manifest, opts); err != nil {
		return result, err
	}
	// Validate every destination before the first write so a missing,
	// overlapping, unsafe or non-directory artifact root cannot leave partial
	// restored state.
	if len(opts.RestoreRoots) > 0 {
		if err := ValidateRestoreDestinations(opts.Paths, opts.RestoreRoots); err != nil {
			return result, err
		}
	} else if err := validateRestorePreflight(opts.Paths); err != nil {
		return result, err
	}
	if err := validateRestoreLayout(index, opts); err != nil {
		return result, err
	}
	if err := validateRestoreEntries(index); err != nil {
		return result, err
	}

	if opts.DryRun {
		printRestorePlan(stdout, opts, index)
		return result, nil
	}

	safety, err := openRestoreSafety(opts, now())
	if err != nil {
		return result, err
	}
	defer safety.close()
	result.SafetyDir = safety.root
	safety.logf("restore start archive=%s schema=%d engine=%s version=%s commit=%s",
		opts.ArchivePath, index.manifest.SchemaVersion, index.manifest.DatabaseEngine,
		displayRestoreVersion(index.manifest.AppVersion), displayRestoreVersion(index.manifest.AppCommit))
	safety.logf("safety directory %s", safety.root)

	stagedConfig, err := applyRestore(opts, index, safety)
	if err != nil {
		safety.logf("restore failed: %v", err)
		return result, err
	}
	if safety.deploymentStaged {
		result.StagedDeploymentDir = safety.deploymentDir
	}
	result.StagedConfigPath = stagedConfig
	result.AppliedEntries = appliedRestoreEntries(index)
	safety.logf("restore complete; restart the DeskForge services")
	return result, nil
}

// appliedRestoreEntries counts entries written to their runtime destination.
// Reference files and staged configuration/deployment files are reported
// separately, so a summary cannot claim they were applied.
func appliedRestoreEntries(index *restoreArchiveIndex) int {
	applied := 0
	for name := range index.entries {
		switch {
		case isRestoreReferenceEntry(name), name == BackupConfigName:
			continue
		case strings.HasPrefix(name, BackupDeploymentPrefix+"/"):
			continue
		default:
			applied++
		}
	}
	return applied
}

// prepareRestoreWorkDir creates or reuses the staging directory.
func prepareRestoreWorkDir(dir string) (string, func(), error) {
	if dir == "" {
		temp, err := os.MkdirTemp("", "deskforge-restore-")
		if err != nil {
			return "", nil, fmt.Errorf("backup restore: create private temporary directory: %w", err)
		}
		return temp, func() { _ = os.RemoveAll(temp) }, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("backup restore: prepare work directory: %w", err)
	}
	return dir, func() {}, nil
}

// prepareRestoreArchive returns a plain ZIP path. An age stream is decrypted
// into a private temporary file first because ZIP validation needs random
// access; the file is removed by the returned cleanup.
func prepareRestoreArchive(archivePath, password, workDir string) (string, func(), error) {
	source, err := os.Open(archivePath)
	if err != nil {
		return "", nil, fmt.Errorf("backup restore: open archive: %w", err)
	}
	defer func() { _ = source.Close() }()
	header := make([]byte, len(backupAgeHeader))
	n, _ := io.ReadFull(source, header)
	if n != len(backupAgeHeader) || string(header) != backupAgeHeader {
		return archivePath, func() {}, nil
	}
	if password == "" {
		return "", nil, ErrBackupRestorePassword
	}
	identity, err := age.NewScryptIdentity(password)
	if err != nil {
		return "", nil, fmt.Errorf("backup restore: initialize decryption: %w", err)
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return "", nil, fmt.Errorf("backup restore: rewind archive: %w", err)
	}
	decrypted, err := age.Decrypt(bufio.NewReader(source), identity)
	if err != nil {
		return "", nil, fmt.Errorf("%w: cannot decrypt archive (wrong password or corrupted file)", ErrBackupRestoreInvalid)
	}
	temp, err := os.CreateTemp(workDir, "archive-*.zip")
	if err != nil {
		return "", nil, fmt.Errorf("backup restore: stage decrypted archive: %w", err)
	}
	cleanup := func() { _ = os.Remove(temp.Name()) }
	if _, err := io.Copy(temp, decrypted); err != nil {
		_ = temp.Close()
		cleanup()
		return "", nil, fmt.Errorf("%w: cannot decrypt archive (wrong password or corrupted file)", ErrBackupRestoreInvalid)
	}
	if err := temp.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("backup restore: stage decrypted archive: %w", err)
	}
	return temp.Name(), cleanup, nil
}

// indexRestoreArchive requires a final manifest, validates its schema and
// proves that it describes exactly the archive's entries.
func indexRestoreArchive(reader *zip.Reader) (*restoreArchiveIndex, error) {
	files := reader.File
	if len(files) == 0 {
		return nil, fmt.Errorf("%w: empty archive", ErrBackupRestoreInvalid)
	}
	if last := files[len(files)-1]; last.Name != BackupManifestName {
		return nil, fmt.Errorf("%w: archive is truncated or does not end with %s", ErrBackupRestoreInvalid, BackupManifestName)
	}
	byName := make(map[string]*zip.File, len(files))
	for _, file := range files {
		if _, exists := byName[file.Name]; exists {
			return nil, fmt.Errorf("%w: duplicate archive entry %q", ErrBackupRestoreInvalid, file.Name)
		}
		byName[file.Name] = file
	}
	data, err := readRestoreEntry(byName[BackupManifestName], BackupRestoreManifestMaxBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: read manifest: %v", ErrBackupRestoreInvalid, err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("%w: manifest is not valid JSON", ErrBackupRestoreInvalid)
	}
	if manifest.SchemaVersion != BackupSchemaVersion {
		return nil, fmt.Errorf("%w: unsupported schema version %d", ErrBackupRestoreInvalid, manifest.SchemaVersion)
	}
	// Archives created before artifact coverage became explicit have no
	// artifact_storage field; those values stay accepted.
	switch manifest.ArtifactStorage {
	case "", config.StorageTypeLocal, config.StorageTypeS3:
	default:
		return nil, fmt.Errorf("%w: unsupported artifact storage %q", ErrBackupRestoreInvalid, manifest.ArtifactStorage)
	}
	entries := make(map[string]BackupManifestEntry, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		name, err := backupManifestRawName(entry)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBackupRestoreInvalid, err)
		}
		if name == BackupManifestName {
			return nil, fmt.Errorf("%w: manifest lists itself as an entry", ErrBackupRestoreInvalid)
		}
		if _, err := safeArchiveName(name); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBackupRestoreInvalid, err)
		}
		if _, exists := entries[name]; exists {
			return nil, fmt.Errorf("%w: duplicate manifest entry", ErrBackupRestoreInvalid)
		}
		entries[name] = entry
	}
	for name := range byName {
		if name == BackupManifestName {
			continue
		}
		if _, ok := entries[name]; !ok {
			return nil, fmt.Errorf("%w: archive entry %q is not in the manifest", ErrBackupRestoreInvalid, name)
		}
	}
	for name := range entries {
		if _, ok := byName[name]; !ok {
			return nil, fmt.Errorf("%w: manifest entry %q is missing from the archive", ErrBackupRestoreInvalid, name)
		}
	}
	return &restoreArchiveIndex{manifest: manifest, files: byName, entries: entries}, nil
}

// hasArtifactEntries reports whether the archive holds local artifact tree
// entries that restore into the configured artifact root.
func (i *restoreArchiveIndex) hasArtifactEntries() bool {
	for name := range i.entries {
		if strings.HasPrefix(name, BackupFilesArtifactsPrefix+"/") {
			return true
		}
	}
	return false
}

// validateRestoreArchivedArtifactRoot keeps an archived deployment .env from
// choosing the artifact write destination. When the archive carries artifact
// entries and its .env names a different root than the operator-trusted
// effective root, the restore fails before any write and asks for explicit
// operator input.
func validateRestoreArchivedArtifactRoot(index *restoreArchiveIndex, archivedEnv map[string]string, effectiveRoot string) error {
	if len(archivedEnv) == 0 || !index.hasArtifactEntries() {
		return nil
	}
	archivedRoot := strings.TrimSpace(archivedEnv["RUSTDESK_API_STORAGE_LOCAL_ROOT"])
	if archivedRoot == "" || sameArtifactRoot(archivedRoot, effectiveRoot) {
		return nil
	}
	return fmt.Errorf("backup restore: archive contains artifact entries from %q, but the effective local artifact root is %q; archived .env cannot choose the destination root: pass it explicitly with RUSTDESK_API_STORAGE_LOCAL_ROOT=%s or storage.local.root in the configuration",
		archivedRoot, effectiveRoot, archivedRoot)
}

func sameArtifactRoot(a, b string) bool {
	normA, errA := config.NormalizeLocalArtifactRoot(a)
	normB, errB := config.NormalizeLocalArtifactRoot(b)
	if errA == nil && errB == nil {
		return normA == normB
	}
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// deploymentEnvironment parses the archived deployment/.env, when present.
// The entry is checksum-validated like every other one but remains untrusted:
// callers must constrain any path they derive from it.
func (i *restoreArchiveIndex) deploymentEnvironment() (map[string]string, error) {
	name := BackupDeploymentPrefix + "/.env"
	file, ok := i.files[name]
	if !ok {
		return nil, nil
	}
	data, err := readRestoreEntry(file, BackupDeploymentMaxFileBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: read %s: %v", ErrBackupRestoreInvalid, name, err)
	}
	return parseDotenv(data), nil
}

// readRestoreEntry reads one entry with an enforced bound.
func readRestoreEntry(file *zip.File, limit int64) ([]byte, error) {
	if file.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("entry exceeds %d bytes", limit)
	}
	rc, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("entry exceeds %d bytes", limit)
	}
	return data, nil
}

// backupManifestRawName recovers the exact entry name from the manifest.
func backupManifestRawName(entry BackupManifestEntry) (string, error) {
	if entry.NameBase64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(entry.NameBase64)
		if err != nil {
			return "", errors.New("manifest entry has invalid name_base64")
		}
		return string(decoded), nil
	}
	if entry.Name == "" {
		return "", errors.New("manifest entry has an empty name")
	}
	return entry.Name, nil
}

// validateRestoreIdentity rejects an archive from another binary or engine.
// The engine check is never forced: a cross-engine restore would write files
// and keys before the database step fails. --force only accepts a different
// app version/commit after the operator checked schema compatibility.
func validateRestoreIdentity(manifest BackupManifest, opts BackupRestoreOptions) error {
	configured := backupEngineName(configuredEngine(opts.Config))
	if manifest.DatabaseEngine != configured {
		return fmt.Errorf("%w: archive contains %s data, configuration uses %s; restore it on a host configured for the archive's engine",
			ErrBackupRestoreEngine, manifest.DatabaseEngine, configured)
	}
	if opts.Force {
		return nil
	}
	if manifest.AppVersion != opts.CurrentVersion || manifest.AppCommit != opts.CurrentCommit {
		return fmt.Errorf("%w: archive was created by %s (%s), this binary is %s (%s); use --force only after checking schema compatibility",
			ErrBackupRestoreVersion,
			displayRestoreVersion(manifest.AppVersion), displayRestoreVersion(manifest.AppCommit),
			displayRestoreVersion(opts.CurrentVersion), displayRestoreVersion(opts.CurrentCommit))
	}
	return nil
}

func configuredEngine(cfg *config.Config) string {
	if cfg == nil {
		return config.TypeSqlite
	}
	return cfg.Gorm.Type
}

func displayRestoreVersion(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}

// validateRestoreLayout proves that every entry has a known restore owner, so
// a future or malformed component cannot be silently ignored.
func validateRestoreLayout(index *restoreArchiveIndex, opts BackupRestoreOptions) error {
	engine := index.manifest.DatabaseEngine
	apiDatabaseEntry, err := backupAPIDatabaseEntryName(engine)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBackupRestoreInvalid, err)
	}
	required := map[string]bool{
		BackupPrivateKeyName:     false,
		BackupPublicKeyName:      false,
		BackupNativeDatabaseName: false,
		apiDatabaseEntry:         false,
	}
	for name := range index.entries {
		if _, ok := required[name]; ok {
			required[name] = true
			continue
		}
		if isRestoreReferenceEntry(name) {
			continue
		}
		if _, _, ok := restoreTreeRoot(opts.Paths, name); ok {
			continue
		}
		if name == BackupConfigName {
			continue
		}
		if strings.HasPrefix(name, BackupDeploymentPrefix+"/") {
			rel := strings.TrimPrefix(name, BackupDeploymentPrefix+"/")
			if !isBackupDeploymentFile(rel) {
				return fmt.Errorf("%w: unsupported deployment entry %q", ErrBackupRestoreInvalid, name)
			}
			continue
		}
		return fmt.Errorf("%w: unsupported archive entry %q", ErrBackupRestoreInvalid, name)
	}
	for name, found := range required {
		if !found {
			return fmt.Errorf("%w: required entry %q is missing", ErrBackupRestoreInvalid, name)
		}
	}
	return nil
}

// isRestoreReferenceEntry reports entries archived for the operator rather
// than applied by the restore tool: the restore document and the environment
// snapshots. They are still checksum-validated like every other entry; the
// deployment/.env file is the applied environment source.
func isRestoreReferenceEntry(name string) bool {
	switch name {
	case BackupRestoreDocName, BackupEnvSnapshotName, BackupEnvJSONName:
		return true
	}
	return false
}

// backupAPIDatabaseEntryName maps the manifest's engine to its API database
// entry.
func backupAPIDatabaseEntryName(engine string) (string, error) {
	if engine == config.TypeSqlite {
		return BackupAPIDatabaseName, nil
	}
	return BackupExternalDatabaseEntryName(engine)
}

// validateRestoreEntries reads every entry and compares size and SHA-256 with
// the manifest before any destination is touched.
func validateRestoreEntries(index *restoreArchiveIndex) error {
	for _, name := range sortedRestoreNames(index.entries) {
		entry := index.entries[name]
		file := index.files[name]
		rc, err := file.Open()
		if err != nil {
			return fmt.Errorf("%w: cannot open %q", ErrBackupRestoreInvalid, name)
		}
		hash := sha256.New()
		size, copyErr := io.Copy(hash, rc)
		closeErr := rc.Close()
		if copyErr != nil {
			return fmt.Errorf("%w: cannot read %q: %v", ErrBackupRestoreInvalid, name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("%w: cannot read %q: %v", ErrBackupRestoreInvalid, name, closeErr)
		}
		if size != entry.Size || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
			return fmt.Errorf("%w: checksum mismatch for %q", ErrBackupRestoreInvalid, name)
		}
	}
	return nil
}

func sortedRestoreNames(entries map[string]BackupManifestEntry) []string {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// printRestorePlan summarizes a validated archive without writing anything.
func printRestorePlan(w io.Writer, opts BackupRestoreOptions, index *restoreArchiveIndex) {
	fmt.Fprintf(w, "Dry run: %s\n", opts.ArchivePath)
	fmt.Fprintf(w, "  schema:   %d\n", index.manifest.SchemaVersion)
	fmt.Fprintf(w, "  version:  %s (%s)\n", displayRestoreVersion(index.manifest.AppVersion), displayRestoreVersion(index.manifest.AppCommit))
	fmt.Fprintf(w, "  engine:   %s\n", index.manifest.DatabaseEngine)
	fmt.Fprintf(w, "  entries:  %d (all checksums verified)\n", len(index.entries))
	counts := make(map[string]int)
	for name := range index.entries {
		switch {
		case strings.HasPrefix(name, BackupFilesPrefix+"/"):
			counts["file trees"]++
		case strings.HasPrefix(name, BackupKeysPrefix+"/"):
			counts["server keys"]++
		case strings.HasPrefix(name, BackupDatabasePrefix+"/"):
			counts["databases"]++
		case strings.HasPrefix(name, BackupDeploymentPrefix+"/"):
			counts["deployment files (staged)"]++
		case isRestoreReferenceEntry(name):
			counts["reference files (not applied)"]++
		case name == BackupConfigName:
			counts["configuration"]++
		}
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(w, "  would restore %d %s\n", counts[key], key)
	}
	fmt.Fprintln(w, "No files were written.")
}

// restoreSafety owns the pre-restore copies, the restore log and the staged
// deployment files. Everything lives under the API data directory so it
// survives the process.
type restoreSafety struct {
	root             string
	deploymentDir    string
	deploymentStaged bool
	logFile          *os.File
	stdout           io.Writer
}

func openRestoreSafety(opts BackupRestoreOptions, now time.Time) (*restoreSafety, error) {
	if opts.Paths.APIDataDir == "" {
		return nil, errors.New("backup restore: API data directory is unavailable")
	}
	base := filepath.Join(opts.Paths.APIDataDir, BackupRestoreDirName)
	if err := validateRestorePath(base); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, fmt.Errorf("backup restore: prepare restore directory: %w", err)
	}
	stamp := now.UTC().Format("20060102T150405Z")
	var root string
	for suffix := 1; ; suffix++ {
		name := "safety-" + stamp
		if suffix > 1 {
			name = fmt.Sprintf("safety-%s-%d", stamp, suffix)
		}
		candidate := filepath.Join(base, name)
		err := os.Mkdir(candidate, 0o700)
		if err == nil {
			root = candidate
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("backup restore: create safety directory: %w", err)
		}
	}
	logFile, err := os.OpenFile(filepath.Join(root, "restore.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("backup restore: create restore log: %w", err)
	}
	return &restoreSafety{
		root:          root,
		deploymentDir: filepath.Join(root, BackupDeploymentPrefix),
		logFile:       logFile,
		stdout:        opts.Stdout,
	}, nil
}

func (s *restoreSafety) close() {
	if s.logFile != nil {
		_ = s.logFile.Close()
	}
}

// logf records one non-secret line in restore.log and on the terminal.
func (s *restoreSafety) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if s.stdout != nil {
		fmt.Fprintln(s.stdout, line)
	}
	if s.logFile != nil {
		fmt.Fprintf(s.logFile, "%s %s\n", time.Now().UTC().Format(time.RFC3339), line)
	}
}

// preserve copies a destination that will be replaced into the safety
// directory under its archive name.
func (s *restoreSafety) preserve(destination, archiveName string) error {
	if err := validateRestorePath(destination); err != nil {
		return err
	}
	info, err := os.Lstat(destination)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("backup restore: inspect existing %s: %w", destination, err)
	}
	if !info.Mode().IsRegular() {
		s.logf("safety: %s is not a regular file; not copied", destination)
		return nil
	}
	target := filepath.Join(s.root, filepath.FromSlash(archiveName))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return fmt.Errorf("backup restore: prepare safety copy: %w", err)
	}
	if err := copyRestoreFile(destination, target, info.Mode().Perm()); err != nil {
		return err
	}
	s.logf("safety copy: %s -> %s", destination, target)
	return nil
}

func copyRestoreFile(source, destination string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("backup restore: read existing %s: %w", source, err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode&0o777)
	if err != nil {
		return fmt.Errorf("backup restore: write safety copy %s: %w", destination, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("backup restore: write safety copy %s: %w", destination, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("backup restore: write safety copy %s: %w", destination, err)
	}
	return nil
}

// applyRestore writes the validated archive: overlays file trees, replaces the
// key pair and databases, applies an external dump, stages the configuration
// and deployment files, and returns the staged configuration path.
func applyRestore(opts BackupRestoreOptions, index *restoreArchiveIndex, safety *restoreSafety) (string, error) {
	for _, name := range sortedRestoreNames(index.entries) {
		root, rel, ok := restoreTreeRoot(opts.Paths, name)
		if !ok {
			continue
		}
		destination, err := restoreDestination(root, rel)
		if err != nil {
			return "", err
		}
		if err := restoreOverlayFile(index, name, destination, safety); err != nil {
			return "", err
		}
	}
	if err := restoreKeyPair(opts, index, safety); err != nil {
		return "", err
	}
	stagedConfig, err := restoreConfiguration(opts, index, safety)
	if err != nil {
		return "", err
	}
	// Stage the deployment files before the database step: a database restore
	// failure then still leaves the operator the .env/Compose settings needed
	// to retry or roll back.
	if err := stageRestoreDeployment(index, safety); err != nil {
		return "", err
	}
	if err := restoreDatabases(opts, index, safety); err != nil {
		return "", err
	}
	return stagedConfig, nil
}

// restoreTreeRoot maps an archive file-tree entry to its destination root and
// archive-relative remainder. The files/rdgen-data prefix is the historical
// archive name for the local artifact root and maps to the configured root.
func restoreTreeRoot(paths BackupPaths, name string) (root, rel string, ok bool) {
	for _, tree := range []struct {
		prefix string
		root   string
	}{
		{BackupFilesNativePrefix, paths.NativeDataDir},
		{BackupFilesAPIPrefix, paths.APIDataDir},
		{BackupFilesUploadsPrefix, paths.UploadsDir},
		{BackupFilesArtifactsPrefix, paths.ArtifactsDir},
	} {
		if tree.root == "" {
			// An unconfigured root cannot own entries: layout validation
			// rejects them before anything is written.
			continue
		}
		if strings.HasPrefix(name, tree.prefix+"/") {
			return tree.root, strings.TrimPrefix(name, tree.prefix+"/"), true
		}
	}
	return "", "", false
}

// restoreDestination joins a validated relative name below its root and proves
// the result cannot escape.
func restoreDestination(root, rel string) (string, error) {
	if root == "" {
		return "", errors.New("backup restore: a destination root is not configured")
	}
	destination := filepath.Join(root, filepath.FromSlash(rel))
	check, err := filepath.Rel(root, destination)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: entry escapes its destination root", ErrBackupRestoreInvalid)
	}
	return destination, nil
}

// restoreOverlayFile preserves an existing destination and writes the entry
// over it. Unrelated files are never removed.
func restoreOverlayFile(index *restoreArchiveIndex, name, destination string, safety *restoreSafety) error {
	if err := safety.preserve(destination, name); err != nil {
		return err
	}
	if err := writeRestoreEntry(index, name, destination, index.files[name].Mode()); err != nil {
		return err
	}
	safety.logf("restored %s -> %s", name, destination)
	return nil
}

// writeRestoreEntry streams one archive entry into an atomically replaced
// destination with a caller-chosen mode.
func writeRestoreEntry(index *restoreArchiveIndex, name, destination string, mode fs.FileMode) error {
	file := index.files[name]
	rc, err := file.Open()
	if err != nil {
		return fmt.Errorf("backup restore: open entry %q: %w", name, err)
	}
	defer func() { _ = rc.Close() }()
	return writeRestoreStream(destination, mode, rc)
}

func writeRestoreStream(destination string, mode fs.FileMode, r io.Reader) error {
	if err := validateRestorePath(destination); err != nil {
		return err
	}
	dir := filepath.Dir(destination)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("backup restore: create %s: %w", dir, err)
	}
	temp, err := os.CreateTemp(dir, ".deskforge-restore-*")
	if err != nil {
		return fmt.Errorf("backup restore: stage %s: %w", destination, err)
	}
	tempName := temp.Name()
	cleanup := func() { _ = os.Remove(tempName) }
	if _, err := io.Copy(temp, r); err != nil {
		_ = temp.Close()
		cleanup()
		return fmt.Errorf("backup restore: write %s: %w", destination, err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		cleanup()
		return fmt.Errorf("backup restore: write %s: %w", destination, err)
	}
	if err := temp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("backup restore: write %s: %w", destination, err)
	}
	if err := os.Chmod(tempName, restoreFileMode(mode)); err != nil {
		cleanup()
		return fmt.Errorf("backup restore: set mode on %s: %w", destination, err)
	}
	if err := os.Rename(tempName, destination); err != nil {
		cleanup()
		return fmt.Errorf("backup restore: replace %s: %w", destination, err)
	}
	// The rename is only durable once the parent directory entry is synced.
	if err := restoreSyncDir(dir); err != nil {
		return fmt.Errorf("backup restore: sync %s: %w", dir, err)
	}
	return nil
}

// restoreSyncDir flushes a directory after a rename; tests replace it to prove
// the call happens.
var restoreSyncDir = syncDirectory

// syncDirectory makes a completed rename in dir survive a crash.
func syncDirectory(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Close() }()
	return handle.Sync()
}

// validateRestorePath refuses a destination that traverses a symlink. Every
// existing component from the filesystem root is inspected with Lstat: a
// restored or preserved write must never follow one, and a missing component
// ends the check because the remaining directories are created by the restore.
func validateRestorePath(destination string) error {
	abs, err := filepath.Abs(destination)
	if err != nil {
		return fmt.Errorf("backup restore: resolve %s: %w", destination, err)
	}
	current := filepath.VolumeName(abs) + string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(abs, current), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("backup restore: inspect %s: %w", current, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: destination %q traverses symlink %q", ErrBackupRestoreInvalid, destination, current)
		}
	}
	return nil
}

// restoreFileMode keeps only ordinary permission bits: a backup must never
// install setuid/setgid files.
func restoreFileMode(mode fs.FileMode) fs.FileMode {
	perm := mode.Perm() & 0o777
	if perm == 0 {
		return BackupModePublic
	}
	return perm
}

func restoreKeyPair(opts BackupRestoreOptions, index *restoreArchiveIndex, safety *restoreSafety) error {
	for _, key := range []struct {
		name        string
		destination string
		mode        fs.FileMode
	}{
		{BackupPrivateKeyName, opts.Paths.PrivateKeyFile, BackupModePrivate},
		{BackupPublicKeyName, opts.Paths.PublicKeyFile, BackupModePublic},
	} {
		if key.destination == "" {
			return fmt.Errorf("backup restore: destination for %s is not configured", key.name)
		}
		if err := safety.preserve(key.destination, key.name); err != nil {
			return err
		}
		if err := writeRestoreEntry(index, key.name, key.destination, key.mode); err != nil {
			return err
		}
		safety.logf("restored %s -> %s (%04o)", key.name, key.destination, key.mode.Perm())
	}
	return nil
}

// restoreConfiguration stages the archived API configuration under the safety
// directory instead of writing it to the running configuration path: in the
// container flow that path is baked into the image and is not a volume, so a
// write there would be discarded while the restore reported success.
func restoreConfiguration(opts BackupRestoreOptions, index *restoreArchiveIndex, safety *restoreSafety) (string, error) {
	if _, ok := index.entries[BackupConfigName]; !ok {
		return "", nil
	}
	destination := filepath.Join(safety.root, "config", "config.yaml")
	if err := writeRestoreEntry(index, BackupConfigName, destination, BackupModePrivate); err != nil {
		return "", err
	}
	safety.logf("staged %s at %s (not applied)", BackupConfigName, destination)
	if opts.ConfigFile != "" {
		safety.logf("  for a non-container deployment, install it at the API configuration path, for example:")
		safety.logf("  install -m 0600 %s %s", shellQuote(destination), shellQuote(opts.ConfigFile))
	}
	return destination, nil
}

// shellQuote renders one argument safe for a POSIX shell.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func restoreDatabases(opts BackupRestoreOptions, index *restoreArchiveIndex, safety *restoreSafety) error {
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	engine := index.manifest.DatabaseEngine
	apiEntry, err := backupAPIDatabaseEntryName(engine)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBackupRestoreInvalid, err)
	}
	if engine == config.TypeSqlite {
		destination := opts.Paths.APIDBPath
		if destination == "" {
			// A caller may omit the live path; keep the packaged file name in
			// the data directory.
			destination = filepath.Join(opts.Paths.APIDataDir, filepath.Base(orm.DefaultSqlitePath))
		}
		if err := restoreSQLiteDatabase(index, apiEntry, destination, safety); err != nil {
			return err
		}
	} else {
		if opts.Config == nil {
			return errors.New("backup restore: configuration is required to restore an external database")
		}
		if err := preserveExternalDatabase(ctx, opts, index, safety); err != nil {
			// The database may be the broken thing being recovered: a failed
			// safety dump must not block the restore, but it is recorded.
			safety.logf("warning: pre-restore %s dump failed: %v", engine, err)
		}
		rc, err := index.files[apiEntry].Open()
		if err != nil {
			return fmt.Errorf("backup restore: open %q: %w", apiEntry, err)
		}
		restoreErr := restoreExternalDatabase(ctx, engine, opts.Config, rc)
		closeErr := rc.Close()
		if restoreErr != nil {
			return restoreErr
		}
		if closeErr != nil {
			return fmt.Errorf("backup restore: close %q: %w", apiEntry, closeErr)
		}
		safety.logf("restored external database from %s", apiEntry)
	}
	return restoreSQLiteDatabase(index, BackupNativeDatabaseName, opts.Paths.NativeDBPath, safety)
}

// preserveExternalDatabase dumps the current external database into the
// safety directory before the archive is applied.
func preserveExternalDatabase(ctx context.Context, opts BackupRestoreOptions, index *restoreArchiveIndex, safety *restoreSafety) error {
	target := filepath.Join(safety.root, "database", "pre-restore."+index.manifest.DatabaseEngine+".dump")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	dumpErr := backupExternalDump(ctx, index.manifest.DatabaseEngine, opts.Config, file)
	closeErr := file.Close()
	if dumpErr != nil {
		_ = os.Remove(target)
		return dumpErr
	}
	if closeErr != nil {
		return closeErr
	}
	safety.logf("safety copy: external database -> %s", target)
	return nil
}

// restoreSQLiteDatabase replaces one SQLite file. Its sidecars (the canonical
// sqliteSidecarSuffixes model: rollback journal, WAL and shared memory) are
// preserved and removed first, so a stale journal can never be replayed over
// the restored snapshot on the next open.
func restoreSQLiteDatabase(index *restoreArchiveIndex, name, destination string, safety *restoreSafety) error {
	if destination == "" {
		return fmt.Errorf("backup restore: destination for %s is not configured", name)
	}
	if err := safety.preserve(destination, name); err != nil {
		return err
	}
	sidecars, err := sqliteSidecars(destination)
	if err != nil {
		return fmt.Errorf("backup restore: inspect sidecars of %s: %w", destination, err)
	}
	for _, sidecar := range sidecars {
		archiveName := name + strings.TrimPrefix(sidecar, destination)
		if err := safety.preserve(sidecar, archiveName); err != nil {
			return err
		}
		if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("backup restore: remove stale sidecar %s: %w", sidecar, err)
		}
	}
	if err := writeRestoreEntry(index, name, destination, BackupModePrivate); err != nil {
		return err
	}
	safety.logf("restored %s -> %s", name, destination)
	return nil
}

// stageRestoreDeployment writes deployment/ files into the safety directory
// because the host mount is read-only, then prints the exact copy commands.
func stageRestoreDeployment(index *restoreArchiveIndex, safety *restoreSafety) error {
	names := make([]string, 0)
	for name := range index.entries {
		if strings.HasPrefix(name, BackupDeploymentPrefix+"/") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	for _, name := range names {
		rel := strings.TrimPrefix(name, BackupDeploymentPrefix+"/")
		destination := filepath.Join(safety.deploymentDir, rel)
		if err := writeRestoreEntry(index, name, destination, index.files[name].Mode()); err != nil {
			return err
		}
	}
	safety.logf("deployment files staged at %s (/deployment is read-only)", safety.deploymentDir)
	safety.deploymentStaged = true
	safety.logf("copy them to the host Compose project directory (the directory containing .env), for example:")
	for _, name := range names {
		rel := strings.TrimPrefix(name, BackupDeploymentPrefix+"/")
		safety.logf("  install -m %04o %s %s",
			restoreFileMode(index.files[name].Mode()),
			shellQuote(filepath.Join(safety.deploymentDir, rel)),
			shellQuote("<compose-project-dir>/"+rel))
	}
	return nil
}
