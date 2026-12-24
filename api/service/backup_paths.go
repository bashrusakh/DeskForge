package service

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/orm"
)

// Fixed deployment roots read by one backup export. They are deployment
// conventions, not operator settings: /data is the native server directory,
// /deployment the read-only deployment mount, and the local artifact root
// defaults to /rdgen-data (configured by storage.local.root).
const (
	// BackupNativeDBFileName is hbbs's SQLite database when DB_URL is unset.
	BackupNativeDBFileName = "db_v2.sqlite3"
	// BackupNativeDBURLEnv overrides the native database path. hbbs runs with
	// the native data directory as its working directory, so a relative value
	// resolves against it.
	BackupNativeDBURLEnv = "DB_URL"
	// BackupNativeDataDir is the packaged native server data directory, used by
	// an offline restore when no key file is configured yet.
	BackupNativeDataDir = "/data"
	// BackupDeploymentDir is the read-only deployment mount.
	BackupDeploymentDir = "/deployment"
)

// BackupExternalAPIDataDir is the packaged API data directory used when the
// database engine is external and has no local database file. It is a variable
// only so tests can relocate it to a temporary root.
var BackupExternalAPIDataDir = "/app/data"

// BackupPaths is the resolved filesystem view of one export. Every field is a
// root or a required file; tests construct it directly instead of mutating the
// process configuration.
type BackupPaths struct {
	// APIDataDir holds the API's data files and, for SQLite, its database.
	APIDataDir string
	// APIDBPath is the live API SQLite database, empty for an external engine.
	APIDBPath string
	// NativeDataDir is the hbbs/hbbr data directory holding the key pair.
	NativeDataDir string
	// NativeDBPath is the hbbs SQLite database (DB_URL or db_v2.sqlite3).
	NativeDBPath string
	// UploadsDir is the admin-uploaded file tree.
	UploadsDir string
	// ArtifactsDir is the effective local artifact root (storage.local.root,
	// default /rdgen-data). With S3 it is scratch space only and is not archived.
	ArtifactsDir string
	// ArtifactStorageType is the effective artifact backend (local or s3).
	// Empty keeps the historical local contract for directly constructed paths.
	ArtifactStorageType string
	// DeploymentDir is the read-only deployment mount, if present.
	DeploymentDir string
	// ConfigFile is the configured API YAML file, archived when it exists.
	ConfigFile string
	// PublicKeyFile and PrivateKeyFile are the native server key pair.
	PublicKeyFile  string
	PrivateKeyFile string
	// LoggerPath is the API log file; its directory is excluded from walks.
	LoggerPath string
	// DatabaseEngine is the configured GORM engine name.
	DatabaseEngine string
}

// artifactStorage returns the effective artifact backend for archive coverage.
// Directly constructed paths without a resolved type keep the historical local
// contract.
func (p BackupPaths) artifactStorage() string {
	if p.ArtifactStorageType != "" {
		return p.ArtifactStorageType
	}
	return config.StorageTypeLocal
}

// ResolveBackupPaths derives the export roots from deployment configuration.
// configFile is the API's configured YAML path (global.ConfigPath in
// production); getenv is os.Getenv in production and a fixed environment in
// tests.
func ResolveBackupPaths(cfg *config.Config, configFile string, getenv func(string) string) (BackupPaths, error) {
	return resolveBackupPaths(cfg, configFile, getenv, true)
}

// ResolveRestorePaths resolves restore destinations. Unlike the export it
// tolerates a missing key-file setting: a fresh host restoring its only
// surviving copy may not have its .env yet, so the packaged /data layout is
// used when no key file is configured.
func ResolveRestorePaths(cfg *config.Config, configFile string, getenv func(string) string) (BackupPaths, error) {
	return resolveBackupPaths(cfg, configFile, getenv, false)
}

func resolveBackupPaths(cfg *config.Config, configFile string, getenv func(string) string, requireKeyFile bool) (BackupPaths, error) {
	if cfg == nil {
		return BackupPaths{}, errors.New("backup: configuration is unavailable")
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	artifactRoot := cfg.Storage.EffectiveLocalRoot()
	if requireKeyFile {
		normalized, err := config.NormalizeLocalArtifactRoot(artifactRoot)
		if err != nil {
			return BackupPaths{}, fmt.Errorf("backup: %w", err)
		}
		artifactRoot = normalized
	}
	artifactStorage := cfg.Storage.EffectiveType()
	if requireKeyFile && artifactStorage != config.StorageTypeLocal && artifactStorage != config.StorageTypeS3 {
		return BackupPaths{}, fmt.Errorf("backup: storage.type must be %q or %q, got %q",
			config.StorageTypeLocal, config.StorageTypeS3, artifactStorage)
	}
	paths := BackupPaths{
		ArtifactsDir:        artifactRoot,
		ArtifactStorageType: artifactStorage,
		DeploymentDir:       BackupDeploymentDir,
		ConfigFile:          configFile,
		LoggerPath:          cfg.Logger.Path,
		DatabaseEngine:      cfg.Gorm.Type,
	}
	if paths.DatabaseEngine == "" {
		paths.DatabaseEngine = config.TypeSqlite
	}
	if paths.DatabaseEngine == config.TypeSqlite {
		apiDB, err := filepath.Abs(orm.DefaultSqlitePath)
		if err != nil {
			return BackupPaths{}, fmt.Errorf("backup: resolve API database path: %w", err)
		}
		paths.APIDBPath = apiDB
		paths.APIDataDir = filepath.Dir(apiDB)
	} else {
		// An external engine has no local database file; its data directory
		// keeps the packaged convention.
		paths.APIDataDir = BackupExternalAPIDataDir
	}
	if cfg.Rustdesk.KeyFile == "" {
		if requireKeyFile {
			return BackupPaths{}, errors.New("backup: rustdesk.key-file is not configured; the server key pair is required")
		}
		paths.NativeDataDir = BackupNativeDataDir
		paths.PublicKeyFile = filepath.Join(paths.NativeDataDir, "id_ed25519.pub")
		paths.PrivateKeyFile = filepath.Join(paths.NativeDataDir, "id_ed25519")
	} else {
		keyFile, err := filepath.Abs(cfg.Rustdesk.KeyFile)
		if err != nil {
			return BackupPaths{}, fmt.Errorf("backup: resolve rustdesk.key-file: %w", err)
		}
		paths.PublicKeyFile = keyFile
		paths.PrivateKeyFile = nativePrivateKeyPath(keyFile)
		paths.NativeDataDir = filepath.Dir(keyFile)
	}
	paths.NativeDBPath = nativeDatabasePath(paths.NativeDataDir, getenv(BackupNativeDBURLEnv))
	resources := cfg.Gin.ResourcesPath
	if resources == "" {
		resources = defaultResourcesPath
	}
	paths.UploadsDir = filepath.Join(resources, "public", "upload")
	return paths, nil
}

// nativePrivateKeyPath pairs the configured public key file with its private
// key: id_ed25519.pub -> id_ed25519. Any other name keeps the conventional
// private key name in the same directory.
func nativePrivateKeyPath(publicKeyFile string) string {
	if strings.HasSuffix(publicKeyFile, ".pub") {
		return strings.TrimSuffix(publicKeyFile, ".pub")
	}
	return filepath.Join(filepath.Dir(publicKeyFile), "id_ed25519")
}

// nativeDatabasePath resolves DB_URL, hbbs's sqlx SQLite connection string, to
// the database file. The documented form is a plain path, relative to the
// native data directory (hbbs's working directory); sqlite:/file: forms and
// query parameters are accepted too. An in-memory database yields "", so the
// export fails instead of silently archiving nothing.
func nativeDatabasePath(dataDir, raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return filepath.Join(dataDir, BackupNativeDBFileName)
	}
	if strings.HasPrefix(value, "sqlite:") {
		value = strings.TrimPrefix(value, "sqlite:")
		value = strings.TrimPrefix(value, "//")
	}
	if strings.HasPrefix(value, "file:") {
		if parsed, err := url.Parse(value); err == nil {
			if parsed.Query().Get("mode") == "memory" {
				return ""
			}
			switch {
			case parsed.Path != "":
				value = parsed.Path
			case parsed.Opaque != "":
				value = parsed.Opaque
			}
			if unescaped, err := url.PathUnescape(value); err == nil {
				value = unescaped
			}
		}
	}
	if index := strings.IndexByte(value, '?'); index >= 0 {
		value = value[:index]
	}
	if value == "" || value == ":memory:" {
		return ""
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(dataDir, value)
	}
	return filepath.Clean(value)
}

// validateRequiredKeys fails before streaming starts when either half of the
// server key pair is missing or unreadable: a backup without it is not
// restorable, so it must not be silently incomplete. It also proves the
// public half is actually public-key material: it is restored with 0644, so
// archiving the private key under the .pub name would expose it.
func (p BackupPaths) validateRequiredKeys() error {
	if p.PublicKeyFile != "" && absoluteClean(p.PublicKeyFile) == absoluteClean(p.PrivateKeyFile) {
		return fmt.Errorf("backup: public and private key files are the same path %q", p.PublicKeyFile)
	}
	for _, file := range []struct {
		label string
		path  string
	}{
		{"public key", p.PublicKeyFile},
		{"private key", p.PrivateKeyFile},
	} {
		if file.path == "" {
			return fmt.Errorf("backup: %s is not configured", file.label)
		}
		info, err := os.Stat(file.path)
		if err != nil {
			return fmt.Errorf("backup: %s %q is unavailable: %w", file.label, file.path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("backup: %s %q is not a regular file", file.label, file.path)
		}
		source, err := os.Open(file.path)
		if err != nil {
			return fmt.Errorf("backup: %s %q cannot be read: %w", file.label, file.path, err)
		}
		_ = source.Close()
	}
	public, err := os.ReadFile(p.PublicKeyFile)
	if err != nil {
		return fmt.Errorf("backup: public key %q cannot be read: %w", p.PublicKeyFile, err)
	}
	if err := config.ValidatePublicKeyMaterial(string(public)); err != nil {
		return fmt.Errorf("backup: public key %q is invalid: %w", p.PublicKeyFile, err)
	}
	return nil
}

// restoreDestinationPath is one path a restore writes, with its report label.
type restoreDestinationPath struct {
	label string
	path  string
}

// fixedRestoreDestinations lists the destinations constrained to the fixed
// mounted roots. The local artifact root is configurable and validated on its
// own instead.
func fixedRestoreDestinations(paths BackupPaths) []restoreDestinationPath {
	return []restoreDestinationPath{
		{"API data directory", paths.APIDataDir},
		{"API database", paths.APIDBPath},
		{"native data directory", paths.NativeDataDir},
		{"native database", paths.NativeDBPath},
		{"server public key", paths.PublicKeyFile},
		{"server private key", paths.PrivateKeyFile},
		{"uploads directory", paths.UploadsDir},
	}
}

// restoreArtifactProtectedDestinations lists every non-artifact path the
// restore can write, including staging under the API data directory and the
// deployment mount.
func restoreArtifactProtectedDestinations(paths BackupPaths) []restoreDestinationPath {
	destinations := fixedRestoreDestinations(paths)
	if paths.DeploymentDir != "" {
		destinations = append(destinations, restoreDestinationPath{"deployment directory", paths.DeploymentDir})
	}
	if paths.APIDataDir != "" {
		destinations = append(destinations, restoreDestinationPath{
			"restore staging directory", filepath.Join(paths.APIDataDir, BackupRestoreDirName),
		})
	}
	return destinations
}

// ValidateRequiredRestoreDestinations fails before the first write when a
// destination the restore always writes is missing (for example DB_URL
// resolves to an in-memory database). APIDBPath is required only for the
// SQLite engine: an external engine has no local API database file.
func ValidateRequiredRestoreDestinations(paths BackupPaths, engine string) error {
	required := []restoreDestinationPath{
		{"API data directory", paths.APIDataDir},
		{"native data directory", paths.NativeDataDir},
		{"native database", paths.NativeDBPath},
		{"server public key", paths.PublicKeyFile},
		{"server private key", paths.PrivateKeyFile},
		{"uploads directory", paths.UploadsDir},
		{"artifacts directory", paths.ArtifactsDir},
	}
	if engine == "" || engine == config.TypeSqlite {
		required = append(required, restoreDestinationPath{"API database", paths.APIDBPath})
	}
	for _, destination := range required {
		if destination.path == "" {
			return fmt.Errorf("backup restore: %s is not configured; check the restored .env (for example DB_URL)", destination.label)
		}
	}
	return nil
}

// ValidateRestoreDestinations validates every restore destination in one
// preflight: required destinations, fixed destinations inside the mounted
// roots, and the configurable local artifact root. The artifact root comes
// only from operator-trusted input and must be a clean absolute non-root path
// without symlink or non-directory components, and must not overlap any other
// restore destination. The archive already contains the server keys and
// secrets; these checks keep an archived path from redirecting writes outside
// its owning root.
func ValidateRestoreDestinations(paths BackupPaths, roots []string) error {
	if err := validateRestorePreflight(paths); err != nil {
		return err
	}
	cleaned := make([]string, 0, len(roots))
	for _, root := range roots {
		if root != "" {
			cleaned = append(cleaned, absoluteClean(root))
		}
	}
	if len(cleaned) == 0 {
		return errors.New("backup restore: no destination roots are configured")
	}
	for _, destination := range fixedRestoreDestinations(paths) {
		if destination.path == "" {
			continue
		}
		if !pathWithinAny(absoluteClean(destination.path), cleaned) {
			return fmt.Errorf("backup restore: %s %q is outside the mounted roots %s",
				destination.label, destination.path, strings.Join(cleaned, ", "))
		}
	}
	return nil
}

// validateRestorePreflight checks the required destinations and the artifact
// root without requiring the caller's mounted-root allowlist.
func validateRestorePreflight(paths BackupPaths) error {
	engine := paths.DatabaseEngine
	if engine == "" {
		engine = config.TypeSqlite
	}
	if err := ValidateRequiredRestoreDestinations(paths, engine); err != nil {
		return err
	}
	return validateRestoreArtifactRoot(paths)
}

// validateRestoreArtifactRoot validates the configurable local artifact root:
// path normalization, symlink-free existing components, directory-only
// existing components, and no overlap with any other restore destination.
func validateRestoreArtifactRoot(paths BackupPaths) error {
	root, err := config.NormalizeLocalArtifactRoot(paths.ArtifactsDir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBackupRestoreInvalid, err)
	}
	if err := validateRestoreArtifactFilesystem(root); err != nil {
		return err
	}
	for _, destination := range restoreArtifactProtectedDestinations(paths) {
		if destination.path == "" {
			continue
		}
		other := absoluteClean(destination.path)
		if pathsOverlap(root, other) {
			return fmt.Errorf("%w: artifacts directory %q overlaps %s %q",
				ErrBackupRestoreInvalid, root, destination.label, destination.path)
		}
	}
	return nil
}

// validateRestoreArtifactFilesystem rejects existing symlink or
// non-directory components of the artifact root path.
func validateRestoreArtifactFilesystem(root string) error {
	abs := absoluteClean(root)
	volume := filepath.VolumeName(abs)
	current := volume + string(filepath.Separator)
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
			return fmt.Errorf("%w: artifacts directory %q has invalid component %q: %v",
				ErrBackupRestoreInvalid, root, current, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: destination %q traverses symlink %q", ErrBackupRestoreInvalid, root, current)
		}
		if !info.IsDir() {
			return fmt.Errorf("%w: artifacts directory %q has non-directory component %q",
				ErrBackupRestoreInvalid, root, current)
		}
	}
	return nil
}

// pathWithin reports whether candidate equals or is below root.
func pathWithin(candidate, root string) bool {
	return candidate == root || strings.HasPrefix(candidate, root+string(filepath.Separator))
}

// pathsOverlap reports whether one path contains the other.
func pathsOverlap(a, b string) bool {
	return pathWithin(a, b) || pathWithin(b, a)
}

// pathWithinAny reports whether candidate equals or is below one of roots.
func pathWithinAny(candidate string, roots []string) bool {
	for _, root := range roots {
		if pathWithin(candidate, root) {
			return true
		}
	}
	return false
}

// BackupSpoolReserveBytes is the free-space headroom kept on the API data
// volume after the archive is staged.
const BackupSpoolReserveBytes = 64 << 20

// backupSpaceProbe is the free-space probe; tests replace it.
var backupSpaceProbe = availableBackupSpace

// BackupAvailableSpace reports the bytes available to this process in dir.
func BackupAvailableSpace(dir string) (int64, error) {
	return backupSpaceProbe(dir)
}

// checkSnapshotSpace fails before VACUUM INTO when the API data volume cannot
// hold the database snapshots plus the archive reserve: that volume is shared
// with the live database and logs.
func checkSnapshotSpace(paths BackupPaths) error {
	if paths.APIDataDir == "" {
		return errors.New("backup: API data directory is unavailable")
	}
	available, err := backupSpaceProbe(paths.APIDataDir)
	if err != nil {
		return fmt.Errorf("backup: check free space: %w", err)
	}
	if available < 0 {
		// The platform cannot report free space; the write itself still
		// reports a full disk.
		return nil
	}
	required := int64(BackupSpoolReserveBytes)
	for _, databasePath := range []string{paths.APIDBPath, paths.NativeDBPath} {
		size, err := databaseFootprint(databasePath)
		if err != nil {
			return err
		}
		required += size
	}
	if available < required {
		return fmt.Errorf("backup: not enough free space on the API data volume: %d bytes available, %d required for the database snapshots and archive", available, required)
	}
	return nil
}

// databaseFootprint sums a database file and its sidecars.
func databaseFootprint(databasePath string) (int64, error) {
	if databasePath == "" {
		return 0, nil
	}
	info, err := os.Stat(databasePath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("backup: inspect %q: %w", databasePath, err)
	}
	total := info.Size()
	sidecars, err := sqliteSidecars(databasePath)
	if err != nil {
		return 0, fmt.Errorf("backup: inspect sidecars of %q: %w", databasePath, err)
	}
	for _, sidecar := range sidecars {
		if sidecarInfo, err := os.Stat(sidecar); err == nil {
			total += sidecarInfo.Size()
		}
	}
	return total, nil
}
