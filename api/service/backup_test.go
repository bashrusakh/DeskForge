package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/config"
)

const backupTestPassword = "correct horse battery staple"

// backupTestPublicKey is canonical base64 for a 32-byte Ed25519 public key.
const backupTestPublicKey = "AwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwM="

type backupTestFixture struct {
	paths       BackupPaths
	db          *gorm.DB
	environment []string
	now         time.Time
}

func openBackupTestDB(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func createBackupTestSQLite(t *testing.T, dbPath, table, value string) *gorm.DB {
	t.Helper()
	db := openBackupTestDB(t, dbPath+"?_journal_mode=WAL&_busy_timeout=5000")
	if err := db.Exec("CREATE TABLE " + table + " (value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO "+table+" (value) VALUES (?)", value).Error; err != nil {
		t.Fatal(err)
	}
	return db
}

func newBackupTestFixture(t *testing.T) *backupTestFixture {
	t.Helper()
	root := t.TempDir()
	apiData := filepath.Join(root, "api-data")
	nativeData := filepath.Join(root, "native-data")
	resources := filepath.Join(root, "resources")
	uploads := filepath.Join(resources, "public", "upload")
	artifacts := filepath.Join(root, "rdgen-data")
	deployment := filepath.Join(root, "deployment")
	configFile := filepath.Join(root, "config.yaml")
	for _, dir := range []string{
		apiData, nativeData, uploads, artifacts, deployment,
		filepath.Join(apiData, "log"),
		filepath.Join(artifacts, "output", "1"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	apiDBPath := filepath.Join(apiData, "rustdeskapi.db")
	db := createBackupTestSQLite(t, apiDBPath, "sample", "api")

	nativeDBPath := filepath.Join(nativeData, "db_v2.sqlite3")
	// Keep the native connection open so its -wal/-shm files exist during the
	// export, exactly like a running hbbs.
	_ = createBackupTestSQLite(t, nativeDBPath, "peer", "native")

	writeBackupTestFile(t, filepath.Join(nativeData, "id_ed25519"), "PRIVATE-KEY", 0o600)
	writeBackupTestFile(t, filepath.Join(nativeData, "id_ed25519.pub"), backupTestPublicKey, 0o644)
	writeBackupTestFile(t, filepath.Join(nativeData, "extra.txt"), "native-extra", 0o644)
	writeBackupTestFile(t, filepath.Join(apiData, "note.txt"), "api-extra", 0o644)
	writeBackupTestFile(t, filepath.Join(apiData, "log", "api.log"), "log line", 0o640)
	writeBackupTestFile(t, filepath.Join(uploads, "logo.png"), "png-bytes", 0o644)
	writeBackupTestFile(t, filepath.Join(artifacts, "output", "1", "build.zip"), "build-bytes", 0o644)
	writeBackupTestFile(t, configFile, "lang: en\n", 0o600)
	writeBackupTestFile(t, filepath.Join(deployment, ".env"), "DEPLOY=1\n", 0o600)
	writeBackupTestFile(t, filepath.Join(deployment, "compose.yaml"), "services: {}\n", 0o644)
	writeBackupTestFile(t, filepath.Join(deployment, "docker-compose.yml"), "services: {}\n", 0o644)

	if err := os.Symlink("/etc/passwd", filepath.Join(nativeData, "outside-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(deployment, "compose.override.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(deployment, "compose.yml"), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(nativeData, "hbbs.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	writeBackupTestFile(t, filepath.Join(nativeData, BackupRestoreDirName, "staged.db"), "staged", 0o600)
	writeBackupTestFile(t, filepath.Join(apiData, BackupStagingDirName, "snapshot.db"), "staged", 0o600)

	return &backupTestFixture{
		paths: BackupPaths{
			APIDataDir:     apiData,
			APIDBPath:      apiDBPath,
			NativeDataDir:  nativeData,
			NativeDBPath:   nativeDBPath,
			UploadsDir:     uploads,
			ArtifactsDir:   artifacts,
			DeploymentDir:  deployment,
			ConfigFile:     configFile,
			PublicKeyFile:  filepath.Join(nativeData, "id_ed25519.pub"),
			PrivateKeyFile: filepath.Join(nativeData, "id_ed25519"),
			LoggerPath:     filepath.Join(apiData, "log", "api.log"),
			DatabaseEngine: "sqlite",
		},
		db:          db,
		environment: []string{"ALPHA=one", "EMPTY=", "MULTI=line1\nline2", "QUOTE=it's here", "SECRET=top secret", "BAD=\xff\xfe"},
		now:         time.Date(2026, 12, 22, 10, 11, 12, 0, time.UTC),
	}
}

func writeBackupTestFile(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (f *backupTestFixture) export(t *testing.T, mutate func(*BackupRequest)) ([]byte, BackupResult, error) {
	t.Helper()
	var buf bytes.Buffer
	request := BackupRequest{
		Writer:      &buf,
		Paths:       f.paths,
		DB:          f.db,
		Environment: f.environment,
		AppVersion:  "v9.9.9",
		AppCommit:   "abcdef0",
		Now:         func() time.Time { return f.now },
	}
	if mutate != nil {
		mutate(&request)
	}
	result, err := (&BackupService{}).Export(request)
	return buf.Bytes(), result, err
}

func openBackupTestZip(t *testing.T, data []byte) *zip.Reader {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("archive is not a readable ZIP: %v", err)
	}
	return reader
}

func readBackupTestEntry(t *testing.T, reader *zip.Reader, name string) []byte {
	t.Helper()
	for _, file := range reader.File {
		if file.Name != name {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	t.Fatalf("archive has no entry %q", name)
	return nil
}

func decodeBackupTestManifest(t *testing.T, reader *zip.Reader) BackupManifest {
	t.Helper()
	var manifest BackupManifest
	if err := json.Unmarshal(readBackupTestEntry(t, reader, BackupManifestName), &manifest); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	return manifest
}

func assertSafeBackupNames(t *testing.T, reader *zip.Reader) {
	t.Helper()
	for _, file := range reader.File {
		name := file.Name
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) {
			t.Fatalf("unsafe archive entry name %q", name)
		}
		for _, segment := range strings.Split(name, "/") {
			if segment == "" || segment == "." || segment == ".." {
				t.Fatalf("unsafe archive entry name %q", name)
			}
		}
	}
}

func TestBackupArchiveContents(t *testing.T) {
	fixture := newBackupTestFixture(t)
	data, result, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if result.Encrypted {
		t.Fatal("empty password must produce a plain ZIP")
	}
	if result.Bytes != int64(len(data)) || result.Bytes == 0 {
		t.Fatalf("result bytes = %d, archive = %d", result.Bytes, len(data))
	}

	reader := openBackupTestZip(t, data)
	if got := reader.File[len(reader.File)-1].Name; got != BackupManifestName {
		t.Fatalf("last entry = %q, want the manifest", got)
	}
	assertSafeBackupNames(t, reader)
	manifest := decodeBackupTestManifest(t, reader)

	if manifest.SchemaVersion != BackupSchemaVersion {
		t.Fatalf("schema = %d", manifest.SchemaVersion)
	}
	if manifest.AppVersion != "v9.9.9" || manifest.AppCommit != "abcdef0" {
		t.Fatalf("app identity = %q/%q", manifest.AppVersion, manifest.AppCommit)
	}
	if manifest.DatabaseEngine != "sqlite" {
		t.Fatalf("engine = %q", manifest.DatabaseEngine)
	}
	if manifest.ArtifactStorage != config.StorageTypeLocal || manifest.ArtifactRoot != fixture.paths.ArtifactsDir {
		t.Fatalf("artifact storage = %q root = %q, want local at %q", manifest.ArtifactStorage, manifest.ArtifactRoot, fixture.paths.ArtifactsDir)
	}
	created, err := time.Parse(time.RFC3339, manifest.CreatedAt)
	if err != nil || !created.Equal(fixture.now) || created.Location() != time.UTC {
		t.Fatalf("created_at = %q (%v), want the UTC export instant", manifest.CreatedAt, err)
	}
	if result.Entries != len(manifest.Entries) {
		t.Fatalf("result entries = %d, manifest entries = %d", result.Entries, len(manifest.Entries))
	}
	if len(reader.File) != len(manifest.Entries)+1 {
		t.Fatalf("archive has %d entries, manifest lists %d", len(reader.File), len(manifest.Entries))
	}

	byName := make(map[string]BackupManifestEntry, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		byName[entry.Name] = entry
	}
	for _, file := range reader.File {
		if file.Name == BackupManifestName {
			continue
		}
		entry, ok := byName[file.Name]
		if !ok {
			t.Fatalf("archive entry %q is missing from the manifest", file.Name)
		}
		content := readBackupTestEntry(t, reader, file.Name)
		digest := sha256.Sum256(content)
		if entry.Size != int64(len(content)) || entry.SHA256 != hex.EncodeToString(digest[:]) {
			t.Fatalf("manifest identity mismatch for %q", file.Name)
		}
		if want := file.Mode().Perm(); entry.Mode != modeString(want) {
			t.Fatalf("%q mode = %q, want %q", file.Name, entry.Mode, modeString(want))
		}
	}

	for _, name := range []string{
		BackupRestoreDocName, BackupEnvSnapshotName, BackupEnvJSONName, BackupConfigName,
		BackupAPIDatabaseName, BackupNativeDatabaseName,
		BackupPrivateKeyName, BackupPublicKeyName,
		"files/data/extra.txt",
		"files/app-data/note.txt", "files/uploads/logo.png",
		"files/rdgen-data/output/1/build.zip",
		"deployment/.env", "deployment/compose.yaml", "deployment/docker-compose.yml",
	} {
		if _, ok := byName[name]; !ok {
			t.Fatalf("archive is missing %q", name)
		}
	}
	for _, name := range []string{
		"files/data/db_v2.sqlite3", "files/data/db_v2.sqlite3-wal", "files/data/db_v2.sqlite3-shm",
		"files/app-data/rustdeskapi.db", "files/app-data/rustdeskapi.db-wal", "files/app-data/rustdeskapi.db-shm",
		"files/app-data/log", "files/data/outside-link", "files/data/hbbs.sock",
		"files/data/restore", "files/app-data/.deskforge-backup",
		"deployment/compose.override.yaml", "deployment/compose.yml",
	} {
		if _, ok := byName[name]; ok {
			t.Fatalf("archive must exclude %q", name)
		}
	}

	exclusions := make(map[string]string, len(manifest.Exclusions))
	for _, exclusion := range manifest.Exclusions {
		exclusions[exclusion.Path] = exclusion.Reason
	}
	for name, reason := range map[string]string{
		"files/app-data/rustdeskapi.db":     BackupExclusionLiveDatabase,
		"files/app-data/rustdeskapi.db-wal": BackupExclusionDatabaseJournal,
		"files/app-data/rustdeskapi.db-shm": BackupExclusionDatabaseJournal,
		"files/data/id_ed25519":             BackupExclusionKeyMaterial,
		"files/data/id_ed25519.pub":         BackupExclusionKeyMaterial,
		"files/data/outside-link":           BackupExclusionSymlink,
		"files/data/hbbs.sock":              BackupExclusionSpecialFile,
		"files/data/restore":                BackupExclusionRestoreDir,
		"files/app-data/.deskforge-backup":  BackupExclusionBackupTemp,
		"files/app-data/log":                BackupExclusionLogger,
	} {
		if exclusions[name] != reason {
			t.Fatalf("exclusion %q = %q, want %q", name, exclusions[name], reason)
		}
	}
	components := strings.Join(manifest.IncludedComponents, ",")
	for _, component := range []string{
		BackupComponentRestoreDoc, BackupComponentEnvironment, BackupComponentConfig,
		BackupComponentDatabase, BackupComponentKeys, BackupComponentFiles, BackupComponentDeployment,
	} {
		if !strings.Contains(components, component) {
			t.Fatalf("manifest components %q are missing %q", components, component)
		}
	}

	if got := backupEntryMode(t, reader, BackupPrivateKeyName); got != 0o600 {
		t.Fatalf("private key mode = %04o", got)
	}
	if got := backupEntryMode(t, reader, BackupPublicKeyName); got != 0o644 {
		t.Fatalf("public key mode = %04o", got)
	}
	if got := backupEntryMode(t, reader, BackupAPIDatabaseName); got != 0o600 {
		t.Fatalf("API database mode = %04o", got)
	}

	apiSnapshot := readBackupTestEntry(t, reader, BackupAPIDatabaseName)
	assertSQLiteSnapshot(t, apiSnapshot, "sample", "api")
	nativeSnapshot := readBackupTestEntry(t, reader, BackupNativeDatabaseName)
	assertSQLiteSnapshot(t, nativeSnapshot, "peer", "native")

	snapshot := string(readBackupTestEntry(t, reader, BackupEnvSnapshotName))
	if !strings.Contains(snapshot, "SECRET='top secret'\n") {
		t.Fatalf("dotenv snapshot does not preserve the secret value: %q", snapshot)
	}
	if !strings.Contains(snapshot, "QUOTE='it'\\''s here'\n") {
		t.Fatalf("dotenv snapshot does not escape quotes: %q", snapshot)
	}
	var envEntries []backupEnvJSONEntry
	if err := json.Unmarshal(readBackupTestEntry(t, reader, BackupEnvJSONName), &envEntries); err != nil {
		t.Fatal(err)
	}
	envValues := make(map[string]backupEnvJSONEntry, len(envEntries))
	for _, entry := range envEntries {
		envValues[entry.Name] = entry
	}
	if envValues["SECRET"].Value != "top secret" || envValues["MULTI"].Value != "line1\nline2" {
		t.Fatalf("lossless JSON lost a value: %+v", envValues)
	}
	decodedBad, err := base64.StdEncoding.DecodeString(envValues["BAD"].ValueBase64)
	if err != nil || string(decodedBad) != "\xff\xfe" {
		t.Fatalf("invalid UTF-8 value was not preserved: %q (%v)", envValues["BAD"].ValueBase64, err)
	}
	restoreDoc := string(readBackupTestEntry(t, reader, BackupRestoreDocName))
	if !strings.Contains(restoreDoc, "DeskForge restore") || !strings.Contains(restoreDoc, "sqlite") {
		t.Fatalf("restore document is incomplete: %q", restoreDoc)
	}
	if !strings.Contains(restoreDoc, fixture.paths.ArtifactsDir) || !strings.Contains(restoreDoc, "files/rdgen-data") {
		t.Fatalf("restore document does not describe the local artifact root: %q", restoreDoc)
	}
}

// TestBackupCustomLocalArtifactRootRoundTrip archives a non-default local
// artifact root under the stable files/rdgen-data prefix and restores it to
// the configured root on a fresh host.
func TestBackupCustomLocalArtifactRootRoundTrip(t *testing.T) {
	fixture := newBackupTestFixture(t)
	customRoot := filepath.Join(t.TempDir(), "custom-artifacts")
	writeBackupTestFile(t, filepath.Join(customRoot, "output", "7", "client.zip"), "custom-build", 0o644)
	fixture.paths.ArtifactsDir = customRoot
	fixture.paths.ArtifactStorageType = config.StorageTypeLocal

	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	reader := openBackupTestZip(t, data)
	manifest := decodeBackupTestManifest(t, reader)
	if manifest.ArtifactStorage != config.StorageTypeLocal || manifest.ArtifactRoot != customRoot {
		t.Fatalf("manifest artifact = %q at %q, want local at %q", manifest.ArtifactStorage, manifest.ArtifactRoot, customRoot)
	}
	if got := string(readBackupTestEntry(t, reader, "files/rdgen-data/output/7/client.zip")); got != "custom-build" {
		t.Fatalf("archived custom artifact = %q", got)
	}
	if doc := string(readBackupTestEntry(t, reader, BackupRestoreDocName)); !strings.Contains(doc, customRoot) || !strings.Contains(doc, "local") {
		t.Fatalf("RESTORE.md does not name the custom local root: %q", doc)
	}

	archivePath := filepath.Join(t.TempDir(), "custom.zip")
	if err := os.WriteFile(archivePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	restored := freshRestorePaths(t)
	restored.ArtifactsDir = filepath.Join(t.TempDir(), "restored-artifacts")
	restoreBackupTestArchive(t, archivePath, restored)
	if got, err := os.ReadFile(filepath.Join(restored.ArtifactsDir, "output", "7", "client.zip")); err != nil || string(got) != "custom-build" {
		t.Fatalf("restored artifact at configured root = %q (%v)", got, err)
	}
}

// TestBackupS3ArtifactStorageIsExcluded makes S3 artifact storage explicit:
// no artifact entries are archived, the manifest records the storage mode and
// external_storage exclusion, and RESTORE.md states the bucket is not included.
func TestBackupS3ArtifactStorageIsExcluded(t *testing.T) {
	fixture := newBackupTestFixture(t)
	fixture.paths.ArtifactStorageType = config.StorageTypeS3

	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	reader := openBackupTestZip(t, data)
	manifest := decodeBackupTestManifest(t, reader)
	if manifest.ArtifactStorage != config.StorageTypeS3 || manifest.ArtifactRoot != fixture.paths.ArtifactsDir {
		t.Fatalf("manifest artifact = %q at %q, want s3 at %q", manifest.ArtifactStorage, manifest.ArtifactRoot, fixture.paths.ArtifactsDir)
	}
	for _, entry := range manifest.Entries {
		if strings.HasPrefix(entry.Name, BackupFilesArtifactsPrefix+"/") {
			t.Fatalf("S3 archive contains local scratch entry %q", entry.Name)
		}
	}
	found := false
	for _, exclusion := range manifest.Exclusions {
		if exclusion.Path == BackupFilesArtifactsPrefix && exclusion.Reason == BackupExclusionExternalStorage {
			found = true
		}
	}
	if !found {
		t.Fatalf("manifest has no %s exclusion for %q: %+v", BackupExclusionExternalStorage, BackupFilesArtifactsPrefix, manifest.Exclusions)
	}
	doc := string(readBackupTestEntry(t, reader, BackupRestoreDocName))
	if !strings.Contains(doc, "S3") || !strings.Contains(doc, "not in this archive") || !strings.Contains(doc, "scratch") {
		t.Fatalf("RESTORE.md does not explain the S3 exclusion: %q", doc)
	}

	archivePath := filepath.Join(t.TempDir(), "s3.zip")
	if err := os.WriteFile(archivePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	restored := freshRestorePaths(t)
	restoreBackupTestArchive(t, archivePath, restored)
	if _, err := os.Stat(filepath.Join(restored.ArtifactsDir, "output", "1", "build.zip")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore wrote an excluded S3 scratch artifact: %v", err)
	}
}

// TestResolveBackupAndRestorePathsStorage pins the effective artifact root and
// backend derivation, including custom roots and restore tolerance of an
// unrelated invalid backend.
func TestResolveBackupAndRestorePathsStorage(t *testing.T) {
	base := config.Config{
		Rustdesk: config.Rustdesk{KeyFile: "/data/id_ed25519.pub"},
		Gorm:     config.Gorm{Type: config.TypeSqlite},
	}
	cases := []struct {
		name      string
		storage   config.Storage
		restore   bool
		wantRoot  string
		wantType  string
		wantError string
	}{
		{"default local root", config.Storage{}, false, config.DefaultStorageLocalRoot, config.StorageTypeLocal, ""},
		{"custom local root", config.Storage{Type: config.StorageTypeLocal, Local: config.StorageLocal{Root: "/srv/artifacts"}}, false, "/srv/artifacts", config.StorageTypeLocal, ""},
		{"equivalent local root normalizes", config.Storage{Type: config.StorageTypeLocal, Local: config.StorageLocal{Root: "/srv//./artifacts/"}}, false, "/srv/artifacts", config.StorageTypeLocal, ""},
		{"bucket selects s3", config.Storage{S3: config.StorageS3{Bucket: "artifacts"}}, false, config.DefaultStorageLocalRoot, config.StorageTypeS3, ""},
		{"relative root rejected", config.Storage{Type: config.StorageTypeLocal, Local: config.StorageLocal{Root: "artifacts"}}, false, "", "", "absolute"},
		{"unknown backup type rejected", config.Storage{Type: "ftp"}, false, "", "", "storage.type"},
		{"restore tolerates unknown type", config.Storage{Type: "ftp", Local: config.StorageLocal{Root: "/srv/restore-artifacts"}}, true, "/srv/restore-artifacts", "ftp", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.Storage = tc.storage
			var (
				paths BackupPaths
				err   error
			)
			if tc.restore {
				paths, err = ResolveRestorePaths(&cfg, "", func(string) string { return "" })
			} else {
				paths, err = ResolveBackupPaths(&cfg, "", func(string) string { return "" })
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want containing %q", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if paths.ArtifactsDir != tc.wantRoot || paths.ArtifactStorageType != tc.wantType {
				t.Fatalf("artifacts = %q type = %q, want %q %q", paths.ArtifactsDir, paths.ArtifactStorageType, tc.wantRoot, tc.wantType)
			}
		})
	}
}

// TestValidateRestoreDestinationsArtifactRootSafety covers the configurable
// local artifact root: normalized custom paths are allowed on their own, while
// unsafe paths, symlinks, non-directories and overlaps with any other
// destination are refused before any write.
func TestValidateRestoreDestinationsArtifactRootSafety(t *testing.T) {
	base := t.TempDir()
	newPaths := func(artifacts string) BackupPaths {
		return BackupPaths{
			APIDataDir:     filepath.Join(base, "api-data"),
			APIDBPath:      filepath.Join(base, "api-data", "rustdeskapi.db"),
			NativeDataDir:  filepath.Join(base, "native-data"),
			NativeDBPath:   filepath.Join(base, "native-data", "db_v2.sqlite3"),
			PublicKeyFile:  filepath.Join(base, "native-data", "id_ed25519.pub"),
			PrivateKeyFile: filepath.Join(base, "native-data", "id_ed25519"),
			UploadsDir:     filepath.Join(base, "uploads"),
			ArtifactsDir:   artifacts,
			DeploymentDir:  filepath.Join(base, "deployment"),
			DatabaseEngine: config.TypeSqlite,
		}
	}
	customOutside := filepath.Join(t.TempDir(), "custom-artifacts")
	if err := ValidateRestoreDestinations(newPaths(customOutside), []string{base}); err != nil {
		t.Fatalf("custom artifact root outside fixed roots: %v", err)
	}
	for _, equivalent := range []string{
		customOutside + "/",
		filepath.Dir(customOutside) + "//./" + filepath.Base(customOutside),
	} {
		if err := ValidateRestoreDestinations(newPaths(equivalent), []string{base}); err != nil {
			t.Fatalf("equivalent artifact root %q: %v", equivalent, err)
		}
	}

	linkRoot := filepath.Join(base, "linked-artifacts")
	if err := os.Symlink(t.TempDir(), linkRoot); err != nil {
		t.Fatal(err)
	}
	rootFile := filepath.Join(base, "artifact-file")
	if err := os.WriteFile(rootFile, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	blockerFile := filepath.Join(base, "blocker")
	if err := os.WriteFile(blockerFile, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	parentTraversal := base + "/../outside-artifacts"
	cases := []struct {
		name      string
		root      string
		wantError string
	}{
		{"relative root", "relative/artifacts", "absolute"},
		{"filesystem root", "/", "filesystem root"},
		{"parent traversal root", parentTraversal, "parent traversal"},
		{"symlink root", linkRoot, "symlink"},
		{"regular file root", rootFile, "non-directory"},
		{"non-directory ancestor", filepath.Join(blockerFile, "artifacts"), "non-directory"},
		{"equal API data directory", filepath.Join(base, "api-data"), "overlaps"},
		{"inside API data directory", filepath.Join(base, "api-data", "artifacts"), "overlaps"},
		{"equal native data directory", filepath.Join(base, "native-data"), "overlaps"},
		{"inside native data directory", filepath.Join(base, "native-data", "artifacts"), "overlaps"},
		{"inside uploads directory", filepath.Join(base, "uploads", "artifacts"), "overlaps"},
		{"inside restore staging directory", filepath.Join(base, "api-data", BackupRestoreDirName, "artifacts"), "overlaps"},
		{"inside deployment directory", filepath.Join(base, "deployment", "artifacts"), "overlaps"},
		{"ancestor of all data directories", base, "overlaps"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRestoreDestinations(newPaths(tc.root), []string{base})
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want containing %q", err, tc.wantError)
			}
		})
	}

	appPaths := newPaths("/app/data/artifacts")
	appPaths.APIDataDir = "/app/data"
	appPaths.APIDBPath = "/app/data/rustdeskapi.db"
	if err := ValidateRestoreDestinations(appPaths, []string{base}); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("artifact root inside /app/data error = %v", err)
	}
	dataPaths := newPaths("/data/artifacts")
	dataPaths.NativeDataDir = "/data"
	dataPaths.NativeDBPath = "/data/db_v2.sqlite3"
	dataPaths.PublicKeyFile = "/data/id_ed25519.pub"
	dataPaths.PrivateKeyFile = "/data/id_ed25519"
	if err := ValidateRestoreDestinations(dataPaths, []string{base}); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("artifact root inside /data error = %v", err)
	}
	if _, err := restoreDestination(base, "../escape.txt"); !errors.Is(err, ErrBackupRestoreInvalid) {
		t.Fatalf("restoreDestination escape error = %v", err)
	}
}

func backupEntryMode(t *testing.T, reader *zip.Reader, name string) os.FileMode {
	t.Helper()
	for _, file := range reader.File {
		if file.Name == name {
			return file.Mode().Perm()
		}
	}
	t.Fatalf("archive has no entry %q", name)
	return 0
}

func modeString(mode os.FileMode) string {
	return fmt.Sprintf("%04o", mode.Perm())
}

func assertSQLiteSnapshot(t *testing.T, data []byte, table, want string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "snapshot.db")
	if err := os.WriteFile(dbPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	db := openBackupTestDB(t, dbPath)
	var integrity string
	if err := db.Raw("PRAGMA integrity_check").Scan(&integrity).Error; err != nil || integrity != "ok" {
		t.Fatalf("snapshot integrity = %q (%v)", integrity, err)
	}
	var values []string
	if err := db.Raw("SELECT value FROM " + table).Scan(&values).Error; err != nil {
		t.Fatal(err)
	}
	if len(values) != 1 || values[0] != want {
		t.Fatalf("snapshot rows = %v, want %q", values, want)
	}
}

func TestBackupPasswordValidation(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		password string
		wantErr  bool
	}{
		{"empty selects plain ZIP", "", false},
		{"eleven code points", strings.Repeat("a", 11), true},
		{"twelve code points", strings.Repeat("a", 12), false},
		{"eleven multi-byte code points", strings.Repeat("é", 11), true},
		{"twelve multi-byte code points", strings.Repeat("é", 12), false},
		{"twelve astral code points", strings.Repeat("😀", 12), false},
		{"maximum bytes", strings.Repeat("b", BackupPasswordMaxBytes), false},
		{"over maximum bytes", strings.Repeat("c", BackupPasswordMaxBytes+1), true},
		{"invalid UTF-8", strings.Repeat("\xff", 12), true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := ValidateBackupPassword(testCase.password)
			if testCase.wantErr != (err != nil) {
				t.Fatalf("ValidateBackupPassword error = %v, wantErr %v", err, testCase.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), testCase.password) {
				t.Fatal("validation error contains the submitted password")
			}
		})
	}
}

func TestBackupEncryptedArchiveRoundTrips(t *testing.T) {
	fixture := newBackupTestFixture(t)
	plain, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, result, err := fixture.export(t, func(request *BackupRequest) {
		request.Password = backupTestPassword
	})
	if err != nil {
		t.Fatalf("encrypted export: %v", err)
	}
	if !result.Encrypted || len(encrypted) == 0 || bytes.Equal(plain, encrypted) {
		t.Fatal("encrypted export did not produce a distinct encrypted stream")
	}
	if bytes.Contains(encrypted, []byte(BackupManifestName)) {
		t.Fatal("encrypted stream exposes archive entry names")
	}
	identity, err := age.NewScryptIdentity(backupTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	decryptedReader, err := age.Decrypt(bytes.NewReader(encrypted), identity)
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := io.ReadAll(decryptedReader)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decrypted, plain) {
		t.Fatal("decrypted archive differs from the plain ZIP of the same state")
	}

	wrongIdentity, err := age.NewScryptIdentity("not the right password")
	if err != nil {
		t.Fatal(err)
	}
	if wrongReader, err := age.Decrypt(bytes.NewReader(encrypted), wrongIdentity); err == nil {
		if _, err := io.ReadAll(wrongReader); err == nil {
			t.Fatal("wrong password decrypted the archive")
		}
	}
}

func TestBackupMissingKeyPairAbortsExport(t *testing.T) {
	fixture := newBackupTestFixture(t)
	if err := os.Remove(fixture.paths.PrivateKeyFile); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixture.export(t, nil); err == nil {
		t.Fatal("export succeeded without the private key")
	}
}

func TestBackupTempDirCleanedAfterError(t *testing.T) {
	fixture := newBackupTestFixture(t)
	_, _, err := fixture.export(t, func(request *BackupRequest) {
		request.Writer = failingBackupWriter{}
	})
	if err == nil {
		t.Fatal("export succeeded with a failing writer")
	}
	entries, readErr := os.ReadDir(filepath.Join(fixture.paths.APIDataDir, BackupStagingDirName))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), backupExportTempPrefix) {
			t.Fatalf("snapshot directory was not removed: %v", entries)
		}
	}
}

// TestCheckSnapshotSpaceFailsBeforeSnapshot keeps the data volume shared with
// the live database from filling: too little space is refused before VACUUM.
func TestCheckSnapshotSpaceFailsBeforeSnapshot(t *testing.T) {
	previous := backupSpaceProbe
	t.Cleanup(func() { backupSpaceProbe = previous })
	fixture := newBackupTestFixture(t)
	backupSpaceProbe = func(string) (int64, error) { return int64(BackupSpoolReserveBytes), nil }
	if _, _, err := fixture.export(t, nil); err == nil || !strings.Contains(err.Error(), "not enough free space") {
		t.Fatalf("export with too little space = %v", err)
	}
	backupSpaceProbe = func(string) (int64, error) { return 1 << 40, nil }
	if _, _, err := fixture.export(t, nil); err != nil {
		t.Fatalf("export with enough space: %v", err)
	}
}

// TestBackupRemovesStaleSnapshotDirs covers an unclean stop: snapshot staging
// left on the data volume is removed at the next export start.
func TestBackupRemovesStaleSnapshotDirs(t *testing.T) {
	fixture := newBackupTestFixture(t)
	stale := filepath.Join(fixture.paths.APIDataDir, BackupStagingDirName, backupExportTempPrefix+"stale", "api.sqlite3")
	writeBackupTestFile(t, stale, "stale", 0o600)
	if _, _, err := fixture.export(t, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(stale)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale snapshot directory survived: %v", err)
	}
}

type failingBackupWriter struct{}

func (failingBackupWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestNativeDatabasePath(t *testing.T) {
	const dataDir = "/data"
	for _, testCase := range []struct {
		name string
		raw  string
		want string
	}{
		{"unset uses the default", "", "/data/db_v2.sqlite3"},
		{"relative path resolves against the data directory", "db.sqlite3", "/data/db.sqlite3"},
		{"absolute path is kept", "/var/lib/native.db", "/var/lib/native.db"},
		{"sqlite URL", "sqlite:///var/lib/native.db", "/var/lib/native.db"},
		{"file URL with parameters", "file:/var/lib/native.db?mode=ro&_busy_timeout=5000", "/var/lib/native.db"},
		{"file URL relative", "file:relative.db", "/data/relative.db"},
		{"plain path with parameters", "db.sqlite3?_busy_timeout=5000", "/data/db.sqlite3"},
		{"in-memory file URL", "file::memory:", ""},
		{"in-memory mode", "file:anything?mode=memory", ""},
		{"memory token", ":memory:", ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := nativeDatabasePath(dataDir, testCase.raw); got != testCase.want {
				t.Fatalf("nativeDatabasePath(%q) = %q, want %q", testCase.raw, got, testCase.want)
			}
		})
	}
}

func TestBackupArchiveOptionalSourcesAbsent(t *testing.T) {
	fixture := newBackupTestFixture(t)
	for _, source := range []string{
		fixture.paths.DeploymentDir, fixture.paths.ArtifactsDir, fixture.paths.UploadsDir,
	} {
		if err := os.RemoveAll(source); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(fixture.paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export without optional sources: %v", err)
	}
	manifest := decodeBackupTestManifest(t, openBackupTestZip(t, data))
	byName := make(map[string]bool, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		byName[entry.Name] = true
	}
	if byName[BackupConfigName] {
		t.Fatal("absent configuration file was archived")
	}
	components := strings.Join(manifest.IncludedComponents, ",")
	if strings.Contains(components, BackupComponentConfig) || strings.Contains(components, BackupComponentDeployment) {
		t.Fatalf("components = %q, want no absent sources", components)
	}
	if !strings.Contains(components, BackupComponentEnvironment) || !strings.Contains(components, BackupComponentDatabase) {
		t.Fatalf("components = %q, want required sources", components)
	}
}

func TestBackupArchiveExternalDatabase(t *testing.T) {
	fixture := newBackupTestFixture(t)
	// An external engine has no local API database file: the API data
	// directory holds ordinary files only.
	fixture.paths.APIDBPath = ""
	fixture.paths.APIDataDir = t.TempDir()
	fixture.paths.DatabaseEngine = "mysql"
	previousDump := backupExternalDump
	t.Cleanup(func() { backupExternalDump = previousDump })
	dump := "-- deskforge test dump\nCREATE TABLE sample (id INT);\n"
	backupExternalDump = func(ctx context.Context, engine string, cfg *config.Config, w io.Writer) error {
		if engine != config.TypeMysql {
			return fmt.Errorf("dump engine = %q", engine)
		}
		_, err := io.WriteString(w, dump)
		return err
	}
	// The dump client command is constructed before streaming starts, so the
	// test provides both the client and the settings it needs.
	previousLookPath := backupLookPath
	t.Cleanup(func() { backupLookPath = previousLookPath })
	backupLookPath = func(name string) (string, error) {
		if name == "mysqldump" {
			return "/usr/bin/mysqldump", nil
		}
		return "", errors.New("not found")
	}
	cfg := config.Config{
		Gorm:  config.Gorm{Type: config.TypeMysql},
		Mysql: config.Mysql{Dbname: "deskforge"},
	}
	data, _, err := fixture.export(t, func(request *BackupRequest) {
		request.DB = nil
		request.Config = &cfg
	})
	if err != nil {
		t.Fatalf("export with an external API database: %v", err)
	}
	reader := openBackupTestZip(t, data)
	manifest := decodeBackupTestManifest(t, reader)
	if manifest.DatabaseEngine != config.TypeMysql {
		t.Fatalf("engine = %q", manifest.DatabaseEngine)
	}
	if got := string(readBackupTestEntry(t, reader, BackupAPIMySQLDumpName)); got != dump {
		t.Fatalf("external dump entry = %q, want the streamed dump", got)
	}
	for _, entry := range manifest.Entries {
		if entry.Name == BackupAPIDatabaseName {
			t.Fatal("external engine archived a local API database")
		}
	}
	if !strings.Contains(string(readBackupTestEntry(t, reader, BackupRestoreDocName)), "mysql") {
		t.Fatal("restore document does not name the external engine")
	}
}

func TestMySQLDumpCommandClientFlags(t *testing.T) {
	cfg := &config.Config{Mysql: config.Mysql{
		Dbname: "deskforge", Addr: "db.example.com:3306", Username: "operator", Password: "dump-secret",
	}}
	dir := t.TempDir()
	mysqlDump := filepath.Join(dir, "mysqldump")
	writeBackupTestFile(t, mysqlDump, "#!/bin/sh\n", 0o755)
	mariadbDump := filepath.Join(dir, "mariadb-dump")
	writeBackupTestFile(t, mariadbDump, "#!/bin/sh\n", 0o755)
	mariaLink := filepath.Join(dir, "mysqldump-mariadb")
	if err := os.Symlink(mariadbDump, mariaLink); err != nil {
		t.Fatal(err)
	}

	previous := backupLookPath
	t.Cleanup(func() { backupLookPath = previous })
	for _, testCase := range []struct {
		name       string
		client     string
		gtidOption bool
	}{
		{"MySQL client keeps the GTID option", mysqlDump, true},
		{"MariaDB client rejects the GTID option", mariaLink, false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			backupLookPath = func(name string) (string, error) {
				if name == "mysqldump" {
					return testCase.client, nil
				}
				return "", errors.New("not found")
			}
			command, err := mysqlDumpCommand(cfg)
			if err != nil {
				t.Fatalf("mysqlDumpCommand: %v", err)
			}
			found := false
			for _, arg := range command.args {
				if arg == "--set-gtid-purged=OFF" {
					found = true
				}
				if strings.Contains(arg, "dump-secret") {
					t.Fatalf("password leaked into argv: %q", arg)
				}
			}
			if found != testCase.gtidOption {
				t.Fatalf("--set-gtid-purged present = %v, want %v (args %v)", found, testCase.gtidOption, command.args)
			}
			if len(command.env) != 1 || command.env[0] != "MYSQL_PWD=dump-secret" {
				t.Fatalf("credential env = %v", command.env)
			}
		})
	}
}

func TestBackupManifestKeepsNonUTF8EntryNames(t *testing.T) {
	fixture := newBackupTestFixture(t)
	rawName := "odd-\xff-name.txt"
	if err := os.WriteFile(filepath.Join(fixture.paths.UploadsDir, rawName), []byte("odd"), 0o644); err != nil {
		t.Fatal(err)
	}
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	reader := openBackupTestZip(t, data)
	manifest := decodeBackupTestManifest(t, reader)
	want := BackupFilesUploadsPrefix + "/" + rawName
	found := false
	for _, entry := range manifest.Entries {
		if entry.NameBase64 == "" {
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(entry.NameBase64)
		if err != nil {
			t.Fatal(err)
		}
		if string(decoded) == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("manifest lost the non-UTF-8 entry name %q", want)
	}
	if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
}

// TestBackupExcludesEverySQLiteSidecar is the export half of the canonical
// sidecar model: a rollback journal, a WAL, shared memory and a master journal
// are never archived next to a live database.
func TestBackupExcludesEverySQLiteSidecar(t *testing.T) {
	fixture := newBackupTestFixture(t)
	masterJournal := fixture.paths.NativeDBPath + "-mj H9X2Z4"
	for _, name := range []string{
		fixture.paths.APIDBPath + "-journal",
		fixture.paths.APIDBPath + "-wal",
		fixture.paths.APIDBPath + "-shm",
		masterJournal,
	} {
		writeBackupTestFile(t, name, "sidecar", 0o600)
	}
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	reader := openBackupTestZip(t, data)
	manifest := decodeBackupTestManifest(t, reader)
	archived := make(map[string]bool, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		archived[entry.Name] = true
	}
	exclusions := make(map[string]string, len(manifest.Exclusions))
	for _, exclusion := range manifest.Exclusions {
		exclusions[exclusion.Path] = exclusion.Reason
	}
	for name, archiveName := range map[string]string{
		fixture.paths.APIDBPath + "-journal": "files/app-data/rustdeskapi.db-journal",
		fixture.paths.APIDBPath + "-wal":     "files/app-data/rustdeskapi.db-wal",
		fixture.paths.APIDBPath + "-shm":     "files/app-data/rustdeskapi.db-shm",
		masterJournal:                        "files/data/db_v2.sqlite3-mj H9X2Z4",
	} {
		if archived[archiveName] {
			t.Fatalf("sidecar %q was archived", name)
		}
		if exclusions[archiveName] != BackupExclusionDatabaseJournal {
			t.Fatalf("exclusion %q = %q, want %q", archiveName, exclusions[archiveName], BackupExclusionDatabaseJournal)
		}
	}
}

// TestBackupSkipsVanishedTreeFile covers the walk/open race: an optional tree
// file that disappears is recorded and skipped, not an export abort.
func TestBackupSkipsVanishedTreeFile(t *testing.T) {
	fixture := newBackupTestFixture(t)
	target := filepath.Join(fixture.paths.NativeDataDir, "extra.txt")
	previous := backupWalkDir
	t.Cleanup(func() { backupWalkDir = previous })
	backupWalkDir = func(root string, fn fs.WalkDirFunc) error {
		return filepath.WalkDir(root, func(current string, entry fs.DirEntry, err error) error {
			if err == nil && current == target {
				if removeErr := os.Remove(current); removeErr != nil {
					return removeErr
				}
			}
			return fn(current, entry, err)
		})
	}
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export with a vanished tree file: %v", err)
	}
	manifest := decodeBackupTestManifest(t, openBackupTestZip(t, data))
	for _, entry := range manifest.Entries {
		if entry.Name == "files/data/extra.txt" {
			t.Fatal("vanished file was archived")
		}
	}
	found := false
	for _, exclusion := range manifest.Exclusions {
		if exclusion.Path == "files/data/extra.txt" && exclusion.Reason == BackupExclusionVanished {
			found = true
		}
	}
	if !found {
		t.Fatalf("vanished file has no bounded manifest note: %+v", manifest.Exclusions)
	}
}

// TestBackupLoggerAtDataRootKeepsTree is the regression for a log file placed
// directly in a data root: only the log files are excluded, never the root.
func TestBackupLoggerAtDataRootKeepsTree(t *testing.T) {
	fixture := newBackupTestFixture(t)
	fixture.paths.LoggerPath = filepath.Join(fixture.paths.NativeDataDir, "hbbs.log")
	writeBackupTestFile(t, fixture.paths.LoggerPath, "log line", 0o640)
	writeBackupTestFile(t, fixture.paths.LoggerPath+".1", "rotated", 0o640)
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := decodeBackupTestManifest(t, openBackupTestZip(t, data))
	archived := make(map[string]bool, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		archived[entry.Name] = true
	}
	if !archived["files/data/extra.txt"] {
		t.Fatal("a logger at a data root excluded the whole tree")
	}
	for _, name := range []string{"files/data/hbbs.log", "files/data/hbbs.log.1"} {
		if archived[name] {
			t.Fatalf("log file %q was archived", name)
		}
	}
}

func TestShellQuote(t *testing.T) {
	for _, testCase := range []struct{ in, want string }{
		{"plain", "'plain'"},
		{"with space", "'with space'"},
		{"it's", `'it'\''s'`},
		{"", "''"},
	} {
		if got := shellQuote(testCase.in); got != testCase.want {
			t.Fatalf("shellQuote(%q) = %q, want %q", testCase.in, got, testCase.want)
		}
	}
}

func TestParseDotenv(t *testing.T) {
	values := parseDotenv([]byte("A=1\nexport B=two\nC='three four'\nD=\"five # six\"\nE=seven # comment\n# skipped\nBAD-NAME=x\n"))
	want := map[string]string{"A": "1", "B": "two", "C": "three four", "D": "five # six", "E": "seven"}
	if len(values) != len(want) {
		t.Fatalf("values = %v, want %v", values, want)
	}
	for name, value := range want {
		if values[name] != value {
			t.Fatalf("%s = %q, want %q", name, values[name], value)
		}
	}
}

// TestBackupCommandErrorRedactsBeforeTruncating is the regression for
// redaction after truncation: a credential that straddles the 300-byte
// diagnostics limit must be redacted while it is still whole.
func TestBackupCommandErrorRedactsBeforeTruncating(t *testing.T) {
	secret := strings.Repeat("s", 400)
	previous := backupRunCommand
	t.Cleanup(func() { backupRunCommand = previous })
	backupRunCommand = func(cmd *exec.Cmd) error {
		_, _ = io.WriteString(cmd.Stderr, strings.Repeat("x", 290)+secret)
		return errors.New("exit status 1")
	}
	command := backupDatabaseCommand{client: "mysqldump", path: "/bin/true", env: []string{"MYSQL_PWD=" + secret}}
	err := runBackupDatabaseCommand(context.Background(), command, nil, io.Discard)
	if err == nil {
		t.Fatal("command failure was not reported")
	}
	// Truncating first would keep only a 10-byte prefix of the secret, which
	// redaction can no longer match.
	if strings.Contains(err.Error(), strings.Repeat("s", 10)) {
		t.Fatalf("error leaks a credential prefix: %q", err)
	}
	if !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("error does not mark the redacted credential: %q", err)
	}
}

// exportBackupTestArchive exports the fixture once and returns the archive path.
func exportBackupTestArchive(t *testing.T, fixture *backupTestFixture) string {
	t.Helper()
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "archive.zip")
	if err := os.WriteFile(archivePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

// freshRestorePaths is an empty deployment layout under a new temporary root.
func freshRestorePaths(t *testing.T) BackupPaths {
	t.Helper()
	base := t.TempDir()
	return BackupPaths{
		APIDataDir:     filepath.Join(base, "api-data"),
		APIDBPath:      filepath.Join(base, "api-data", "rustdeskapi.db"),
		NativeDataDir:  filepath.Join(base, "native-data"),
		NativeDBPath:   filepath.Join(base, "native-data", "db_v2.sqlite3"),
		UploadsDir:     filepath.Join(base, "uploads"),
		ArtifactsDir:   filepath.Join(base, "rdgen-data"),
		DeploymentDir:  filepath.Join(base, "deployment"),
		ConfigFile:     filepath.Join(base, "config.yaml"),
		PublicKeyFile:  filepath.Join(base, "native-data", "id_ed25519.pub"),
		PrivateKeyFile: filepath.Join(base, "native-data", "id_ed25519"),
		LoggerPath:     filepath.Join(base, "api.log"),
		DatabaseEngine: "sqlite",
	}
}

// restoreBackupTestArchive restores one archive into paths.
func restoreBackupTestArchive(t *testing.T, archivePath string, paths BackupPaths) BackupRestoreResult {
	t.Helper()
	result, err := (&BackupService{}).Restore(BackupRestoreOptions{
		ArchivePath:    archivePath,
		Paths:          paths,
		Config:         &config.Config{Gorm: config.Gorm{Type: config.TypeSqlite}},
		ConfigFile:     paths.ConfigFile,
		CurrentVersion: "v9.9.9",
		CurrentCommit:  "abcdef0",
		Stdout:         io.Discard,
	})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	return result
}

// TestBackupStopsWhenContextIsCanceled proves a disconnected client stops the
// walk instead of generating an archive nobody receives.
func TestBackupStopsWhenContextIsCanceled(t *testing.T) {
	fixture := newBackupTestFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	previous := backupWalkDir
	t.Cleanup(func() { backupWalkDir = previous })
	files := 0
	backupWalkDir = func(root string, fn fs.WalkDirFunc) error {
		return filepath.WalkDir(root, func(current string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				files++
				if files == 2 {
					cancel()
				}
			}
			return fn(current, entry, err)
		})
	}
	_, _, err := fixture.export(t, func(request *BackupRequest) { request.Context = ctx })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("export with a canceled context = %v, want context.Canceled", err)
	}
}

// TestRestoreKeepsNonUTF8NamesAndArtifactFiles restores into fresh roots and
// checks a raw (non-UTF-8) upload name and a non-empty artifact file survive.
func TestRestoreKeepsNonUTF8NamesAndArtifactFiles(t *testing.T) {
	fixture := newBackupTestFixture(t)
	rawName := "odd-\xff-name.txt"
	writeBackupTestFile(t, filepath.Join(fixture.paths.UploadsDir, rawName), "odd-bytes", 0o644)
	restored := freshRestorePaths(t)
	restoreBackupTestArchive(t, exportBackupTestArchive(t, fixture), restored)
	if got, err := os.ReadFile(filepath.Join(restored.UploadsDir, rawName)); err != nil || string(got) != "odd-bytes" {
		t.Fatalf("non-UTF-8 upload = %q (%v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(restored.ArtifactsDir, "output", "1", "build.zip")); err != nil || string(got) != "build-bytes" {
		t.Fatalf("artifact file = %q (%v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(restored.UploadsDir, "logo.png")); err != nil || string(got) != "png-bytes" {
		t.Fatalf("upload = %q (%v)", got, err)
	}
}

// TestRestoreReportsStagingAndAppliedCounts covers the summary contract:
// staging is reported only when entries were staged, and reference or staged
// entries are never counted as applied.
func TestRestoreReportsStagingAndAppliedCounts(t *testing.T) {
	fixture := newBackupTestFixture(t)
	fixture.paths.DeploymentDir = "" // nothing to stage
	restored := freshRestorePaths(t)
	result := restoreBackupTestArchive(t, exportBackupTestArchive(t, fixture), restored)
	if result.StagedDeploymentDir != "" {
		t.Fatalf("deployment staging reported without staged entries: %q", result.StagedDeploymentDir)
	}
	if result.StagedConfigPath == "" {
		t.Fatal("configuration staging was not reported")
	}
	if result.AppliedEntries >= result.Entries {
		t.Fatalf("applied = %d, validated = %d: reference or staged entries counted as applied", result.AppliedEntries, result.Entries)
	}
}

// TestRestoreSyncsParentDirectoryAfterRename proves the durability step runs on
// the renamed file's directory.
func TestRestoreSyncsParentDirectoryAfterRename(t *testing.T) {
	if err := syncDirectory(t.TempDir()); err != nil {
		t.Fatalf("directory sync is not supported here: %v", err)
	}
	previous := restoreSyncDir
	t.Cleanup(func() { restoreSyncDir = previous })
	var synced []string
	restoreSyncDir = func(dir string) error {
		synced = append(synced, dir)
		return nil
	}
	destination := filepath.Join(t.TempDir(), "nested", "file.txt")
	if err := writeRestoreStream(destination, 0o600, strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0] != filepath.Dir(destination) {
		t.Fatalf("synced directories = %v, want %q", synced, filepath.Dir(destination))
	}
	if data, err := os.ReadFile(destination); err != nil || string(data) != "data" {
		t.Fatalf("restored file = %q (%v)", data, err)
	}
}

// TestValidateRequiredRestoreDestinations requires every destination the
// restore always writes, before the first write.
func TestValidateRequiredRestoreDestinations(t *testing.T) {
	paths := BackupPaths{
		APIDataDir: "/data", APIDBPath: "/app/data/rustdeskapi.db",
		NativeDataDir: "/data", NativeDBPath: "/data/db_v2.sqlite3",
		PublicKeyFile: "/data/id_ed25519.pub", PrivateKeyFile: "/data/id_ed25519",
		UploadsDir: "/app/resources/public/upload", ArtifactsDir: "/rdgen-data",
	}
	if err := ValidateRequiredRestoreDestinations(paths, config.TypeSqlite); err != nil {
		t.Fatalf("complete destinations: %v", err)
	}
	if err := ValidateRequiredRestoreDestinations(paths, config.TypeMysql); err != nil {
		t.Fatalf("external engine does not need a local API database: %v", err)
	}
	paths.NativeDBPath = "" // DB_URL=:memory:
	if err := ValidateRequiredRestoreDestinations(paths, config.TypeMysql); err == nil || !strings.Contains(err.Error(), "native database") {
		t.Fatalf("missing native database = %v", err)
	}
	paths.NativeDBPath = "/data/db_v2.sqlite3"
	paths.APIDBPath = ""
	if err := ValidateRequiredRestoreDestinations(paths, config.TypeSqlite); err == nil || !strings.Contains(err.Error(), "API database") {
		t.Fatalf("missing API database = %v", err)
	}
}

// TestBackupExcludesUnsafeTreeNames is the regression for a backslash in an
// upload basename: it is one bounded manifest exclusion, not a failed export.
func TestBackupExcludesUnsafeTreeNames(t *testing.T) {
	fixture := newBackupTestFixture(t)
	unsafeName := "odd\\name.txt"
	writeBackupTestFile(t, filepath.Join(fixture.paths.UploadsDir, unsafeName), "unsafe", 0o644)
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export aborted on an unsafe tree name: %v", err)
	}
	manifest := decodeBackupTestManifest(t, openBackupTestZip(t, data))
	entryName := BackupFilesUploadsPrefix + "/" + unsafeName
	for _, entry := range manifest.Entries {
		if entry.Name == entryName {
			t.Fatalf("unsafe name %q was archived", entryName)
		}
	}
	exclusions := make(map[string]string, len(manifest.Exclusions))
	for _, exclusion := range manifest.Exclusions {
		exclusions[exclusion.Path] = exclusion.Reason
	}
	if exclusions[entryName] != BackupExclusionUnsafeName {
		t.Fatalf("exclusion %q = %q, want %q", entryName, exclusions[entryName], BackupExclusionUnsafeName)
	}
	if !strings.Contains(fmt.Sprint(manifest.Entries), BackupFilesUploadsPrefix+"/logo.png") {
		t.Fatal("the export did not continue with the other uploads")
	}
}

// TestBackupExclusionKeepsNonUTF8Name keeps an excluded path lossless: a name
// that is not valid UTF-8 moves to path_base64 instead of being replaced.
func TestBackupExclusionKeepsNonUTF8Name(t *testing.T) {
	fixture := newBackupTestFixture(t)
	rawName := "odd-\xff-link"
	if err := os.Symlink("/etc/passwd", filepath.Join(fixture.paths.NativeDataDir, rawName)); err != nil {
		t.Fatal(err)
	}
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	manifest := decodeBackupTestManifest(t, openBackupTestZip(t, data))
	want := BackupFilesNativePrefix + "/" + rawName
	for _, exclusion := range manifest.Exclusions {
		if exclusion.PathBase64 == "" {
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(exclusion.PathBase64)
		if err != nil {
			t.Fatal(err)
		}
		if string(decoded) == want {
			if exclusion.Path != "" {
				t.Fatalf("exclusion kept both representations: %+v", exclusion)
			}
			return
		}
	}
	t.Fatalf("manifest lost the non-UTF-8 exclusion %q", want)
}

// TestBackupDeploymentSymlinkPolicy covers both sides: a symlink to a regular
// file inside the deployment root is archived, anything else is excluded.
func TestBackupDeploymentSymlinkPolicy(t *testing.T) {
	fixture := newBackupTestFixture(t)
	envSource := filepath.Join(fixture.paths.DeploymentDir, "env-source")
	writeBackupTestFile(t, envSource, "INNER=1\n", 0o600)
	envPath := filepath.Join(fixture.paths.DeploymentDir, ".env")
	if err := os.Remove(envPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("env-source", envPath); err != nil {
		t.Fatal(err)
	}
	data, _, err := fixture.export(t, nil)
	if err != nil {
		t.Fatalf("export with a deployment symlink: %v", err)
	}
	reader := openBackupTestZip(t, data)
	if got := string(readBackupTestEntry(t, reader, BackupDeploymentPrefix+"/.env")); got != "INNER=1\n" {
		t.Fatalf("deployment .env = %q, want the resolved target", got)
	}

	// An outside target is excluded, and the export still succeeds.
	outside := newBackupTestFixture(t)
	outsideEnv := filepath.Join(outside.paths.DeploymentDir, ".env")
	if err := os.Remove(outsideEnv); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", outsideEnv); err != nil {
		t.Fatal(err)
	}
	data, _, err = outside.export(t, nil)
	if err != nil {
		t.Fatalf("export with an outside deployment symlink: %v", err)
	}
	manifest := decodeBackupTestManifest(t, openBackupTestZip(t, data))
	for _, entry := range manifest.Entries {
		if entry.Name == BackupDeploymentPrefix+"/.env" {
			t.Fatal("outside symlink target was archived")
		}
	}
	found := false
	for _, exclusion := range manifest.Exclusions {
		if exclusion.Path == BackupDeploymentPrefix+"/.env" && exclusion.Reason == BackupExclusionSymlink {
			found = true
		}
	}
	if !found {
		t.Fatal("outside deployment symlink was not recorded as an exclusion")
	}
}

// TestBackupEnvSnapshotOmitsNonIdentifierNames keeps the sourceable snapshot
// safe: a name that is not a shell identifier cannot break or inject syntax.
func TestBackupEnvSnapshotOmitsNonIdentifierNames(t *testing.T) {
	snapshot := string(renderEnvSnapshot([]backupEnvVar{
		{Name: "SAFE", Value: "value"},
		{Name: "EVIL;rm -rf /", Value: "value"},
		{Name: "MULTI\nLINE", Value: "value"},
	}))
	if !strings.Contains(snapshot, "SAFE=value\n") {
		t.Fatalf("snapshot dropped the valid entry: %q", snapshot)
	}
	for _, unsafe := range []string{"EVIL", "MULTI"} {
		if strings.Contains(snapshot, unsafe) {
			t.Fatalf("snapshot contains unsafe name %q: %q", unsafe, snapshot)
		}
	}
	if !strings.Contains(snapshot, "config/env.json only") {
		t.Fatalf("snapshot does not explain the omission: %q", snapshot)
	}
}
