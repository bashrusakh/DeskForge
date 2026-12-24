package restorecmd

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/service"
)

const restoreTestPassword = "correct horse battery staple"

func clearStorageEnv(t *testing.T) {
	t.Helper()
	t.Setenv("RUSTDESK_API_STORAGE_LOCAL_ROOT", "")
	t.Setenv("RUSTDESK_API_STORAGE_TYPE", "")
	t.Setenv("RUSTDESK_API_STORAGE_S3_BUCKET", "")
}

// backupTestPublicKey is canonical base64 for a 32-byte Ed25519 public key.
const backupTestPublicKey = "AwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwM="

// restoreTestEnv is a disposable deployment whose archive was exported and
// whose destination trees were then wiped: a restore must recreate them.
type restoreTestEnv struct {
	root       string
	archive    string
	archiveRaw []byte
	password   string
	paths      service.BackupPaths
	configPath string
}

func openRestoreTestDB(t *testing.T, path string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func closeRestoreTestDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeRestoreTestFile(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// restoreTestVariant configures the disposable deployment one test builds.
type restoreTestVariant struct {
	password   string
	appVersion string
	appCommit  string
	// deploymentEnv is the archived deployment/.env content; nil keeps the
	// plain default.
	deploymentEnv func(root string, paths service.BackupPaths) string
	// uploads are extra upload files keyed by their raw (possibly non-UTF-8)
	// name.
	uploads map[string]string
	// configContent is the restore-side configuration file; nil keeps the
	// full default that mirrors the deployment.
	configContent func(root string, paths service.BackupPaths) string
	// artifactsRoot overrides the fixture artifact root; empty keeps
	// <root>/rdgen-data.
	artifactsRoot string
	// artifacts are files written under the fixture artifact root.
	artifacts map[string]string
	// artifactStorageType sets the exported artifact storage type; empty keeps
	// the historical local default.
	artifactStorageType string
	// externalEngine exports the API database as an external engine dump.
	externalEngine string
	// exportConfig is the BackupRequest configuration for that export.
	exportConfig *config.Config
}

func newRestoreTestEnv(t *testing.T, password string) *restoreTestEnv {
	return newRestoreTestEnvVariant(t, restoreTestVariant{password: password})
}

func newRestoreTestEnvVersion(t *testing.T, password, appVersion, appCommit string) *restoreTestEnv {
	return newRestoreTestEnvVariant(t, restoreTestVariant{password: password, appVersion: appVersion, appCommit: appCommit})
}

func newRestoreTestEnvVariant(t *testing.T, variant restoreTestVariant) *restoreTestEnv {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	apiData := filepath.Join(root, "data")
	nativeData := filepath.Join(root, "server")
	resources := filepath.Join(root, "resources")
	uploads := filepath.Join(resources, "public", "upload")
	artifacts := variant.artifactsRoot
	if artifacts == "" {
		artifacts = filepath.Join(root, "rdgen-data")
	}
	deployment := filepath.Join(root, "deployment")
	configFile := filepath.Join(root, "deployment-config.yaml")
	for _, dir := range []string{apiData, nativeData, uploads, artifacts, deployment} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	apiDBPath := filepath.Join(apiData, "rustdeskapi.db")
	db := openRestoreTestDB(t, apiDBPath)
	if err := db.Exec("CREATE TABLE sample (value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO sample (value) VALUES ('api-row')").Error; err != nil {
		t.Fatal(err)
	}
	nativeDBPath := filepath.Join(nativeData, "db_v2.sqlite3")
	native := openRestoreTestDB(t, nativeDBPath)
	if err := native.Exec("CREATE TABLE peer (id TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := native.Exec("INSERT INTO peer (id) VALUES ('native-row')").Error; err != nil {
		t.Fatal(err)
	}
	closeRestoreTestDB(t, native)

	writeRestoreTestFile(t, filepath.Join(nativeData, "id_ed25519"), "PRIVATE-KEY", 0o600)
	writeRestoreTestFile(t, filepath.Join(nativeData, "id_ed25519.pub"), backupTestPublicKey, 0o644)
	writeRestoreTestFile(t, filepath.Join(uploads, "logo.png"), "png-bytes", 0o644)
	for name, content := range variant.uploads {
		writeRestoreTestFile(t, filepath.Join(uploads, name), content, 0o644)
	}
	for name, content := range variant.artifacts {
		writeRestoreTestFile(t, filepath.Join(artifacts, name), content, 0o644)
	}
	deploymentEnv := "DEPLOY=1\n"
	if variant.deploymentEnv != nil {
		deploymentEnv = variant.deploymentEnv(root, service.BackupPaths{UploadsDir: uploads, NativeDataDir: nativeData})
	}
	writeRestoreTestFile(t, filepath.Join(deployment, ".env"), deploymentEnv, 0o600)
	writeRestoreTestFile(t, filepath.Join(deployment, "compose.yaml"), "services: {}\n", 0o644)
	writeRestoreTestFile(t, configFile, "lang: en\n", 0o600)

	paths := service.BackupPaths{
		APIDataDir:          apiData,
		APIDBPath:           apiDBPath,
		NativeDataDir:       nativeData,
		NativeDBPath:        nativeDBPath,
		UploadsDir:          uploads,
		ArtifactsDir:        artifacts,
		ArtifactStorageType: variant.artifactStorageType,
		DeploymentDir:       deployment,
		ConfigFile:          configFile,
		PublicKeyFile:       filepath.Join(nativeData, "id_ed25519.pub"),
		PrivateKeyFile:      filepath.Join(nativeData, "id_ed25519"),
		LoggerPath:          filepath.Join(apiData, "api.log"),
		DatabaseEngine:      config.TypeSqlite,
	}
	if variant.externalEngine != "" {
		paths.APIDBPath = ""
		paths.DatabaseEngine = variant.externalEngine
	}
	var buffer bytes.Buffer
	if _, err := (&service.BackupService{}).Export(service.BackupRequest{
		Writer:      &buffer,
		Paths:       paths,
		DB:          db,
		Config:      variant.exportConfig,
		Environment: []string{"SECRET=value"},
		Password:    variant.password,
		AppVersion:  variant.appVersion,
		AppCommit:   variant.appCommit,
	}); err != nil {
		t.Fatalf("export: %v", err)
	}
	// The live connection must be closed before its files are wiped.
	closeRestoreTestDB(t, db)
	archivePath := filepath.Join(root, "backup-archive")
	if err := os.WriteFile(archivePath, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{apiData, nativeData, resources, artifacts, deployment} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(configFile); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "restore-config.yaml")
	configContent := ""
	if variant.configContent != nil {
		configContent = variant.configContent(root, paths)
	} else {
		configContent = fmt.Sprintf(
			"gorm:\n  type: sqlite\nrustdesk:\n  key-file: %s\ngin:\n  resources-path: %s\nlogger:\n  path: %s\n",
			filepath.Join(nativeData, "id_ed25519.pub"), resources, filepath.Join(apiData, "api.log"),
		)
	}
	writeRestoreTestFile(t, configPath, configContent, 0o600)
	return &restoreTestEnv{
		root:       root,
		archive:    archivePath,
		archiveRaw: buffer.Bytes(),
		password:   variant.password,
		paths:      paths,
		configPath: configPath,
	}
}

// run executes the command path with explicit sources and restores the global
// configuration afterwards.
func (e *restoreTestEnv) run(opts options) (string, error) {
	previous := global.Config
	defer func() { global.Config = previous }()
	var out bytes.Buffer
	opts.archivePath = e.archive
	opts.configPath = e.configPath
	opts.stdout = &out
	if opts.getenv == nil {
		opts.getenv = func(string) string { return "" }
	}
	if opts.restoreRoots == nil {
		// Mirror the production mount layout: artifacts always resolve to the
		// fixed /rdgen-data root, which the fixture never writes to because
		// it archives no artifact entries.
		opts.restoreRoots = []string{e.root, "/rdgen-data"}
	}
	err := Run(opts)
	return out.String(), err
}

func TestRestoreRoundTrip(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	out, err := env.run(options{})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if !strings.Contains(out, "Restore complete") {
		t.Fatalf("output = %q", out)
	}

	db := openRestoreTestDB(t, env.paths.APIDBPath)
	var values []string
	if err := db.Raw("SELECT value FROM sample").Scan(&values).Error; err != nil {
		t.Fatal(err)
	}
	if len(values) != 1 || values[0] != "api-row" {
		t.Fatalf("API database rows = %v", values)
	}
	native := openRestoreTestDB(t, env.paths.NativeDBPath)
	var ids []string
	if err := native.Raw("SELECT id FROM peer").Scan(&ids).Error; err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "native-row" {
		t.Fatalf("native database rows = %v", ids)
	}

	private, err := os.ReadFile(env.paths.PrivateKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(private) != "PRIVATE-KEY" {
		t.Fatalf("private key = %q", private)
	}
	if info, err := os.Stat(env.paths.PrivateKeyFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private key mode = %v (%v)", info.Mode().Perm(), err)
	}
	for name, want := range map[string]string{
		filepath.Join(env.paths.UploadsDir, "logo.png"): "png-bytes",
		filepath.Join(env.paths.PublicKeyFile):          backupTestPublicKey,
	} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v), want %q", name, got, err, want)
		}
	}
	// The configuration is staged, never written to the running path: in the
	// container flow that path is baked into the image.
	if running, err := os.ReadFile(env.configPath); err != nil || strings.Contains(string(running), "lang: en") {
		t.Fatalf("restore overwrote the running configuration path: %q (%v)", running, err)
	}
	stagedConfig, err := filepath.Glob(filepath.Join(env.paths.APIDataDir, service.BackupRestoreDirName, "safety-*", "config", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(stagedConfig) != 1 {
		t.Fatalf("staged configuration files = %v", stagedConfig)
	}
	if got, err := os.ReadFile(stagedConfig[0]); err != nil || string(got) != "lang: en\n" {
		t.Fatalf("staged configuration = %q (%v)", got, err)
	}

	staged, err := filepath.Glob(filepath.Join(env.paths.APIDataDir, service.BackupRestoreDirName, "safety-*", "deployment", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(staged) != 2 {
		t.Fatalf("staged deployment files = %v", staged)
	}
}

func TestRestoreDryRunWritesNothing(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	out, err := env.run(options{dryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !strings.Contains(out, "Dry run:") || !strings.Contains(out, "No files were written.") {
		t.Fatalf("output = %q", out)
	}
	if _, err := os.Stat(env.paths.APIDBPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run wrote the API database: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.paths.APIDataDir, service.BackupRestoreDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run created the safety directory: %v", err)
	}
}

func TestRestoreRejectsUnsafeEntryNames(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	for _, name := range []string{"../escape.txt", "/absolute.txt", `back\slash.txt`, "files/rdgen-data/../escape.txt"} {
		t.Run(name, func(t *testing.T) {
			tampered := craftRestoreArchive(t, name)
			if err := os.WriteFile(env.archive, tampered, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := env.run(options{dryRun: true})
			if !errors.Is(err, service.ErrBackupRestoreInvalid) || !strings.Contains(err.Error(), "unsafe archive entry name") {
				t.Fatalf("error = %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(env.root, "escape.txt")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("entry escaped its destination: %v", statErr)
			}
		})
	}
}

func TestRestoreRejectsHashMismatch(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	tampered := rewriteRestoreArchive(t, env.archiveRaw, service.BackupPrivateKeyName, "TAMPERED")
	if err := os.WriteFile(env.archive, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := env.run(options{dryRun: true})
	if !errors.Is(err, service.ErrBackupRestoreInvalid) || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("error = %v", err)
	}
}

func TestRestorePasswordErrors(t *testing.T) {
	env := newRestoreTestEnv(t, restoreTestPassword)

	t.Run("missing password", func(t *testing.T) {
		_, err := env.run(options{dryRun: true})
		if !errors.Is(err, service.ErrBackupRestorePassword) {
			t.Fatalf("error = %v", err)
		}
		if !strings.Contains(err.Error(), "--password-file") || !strings.Contains(err.Error(), "--password-stdin") {
			t.Fatalf("error does not name the password sources: %v", err)
		}
	})

	t.Run("wrong password", func(t *testing.T) {
		_, err := env.run(options{dryRun: true, passwordStdin: true, stdin: strings.NewReader("not the right password")})
		if err == nil || !strings.Contains(err.Error(), "cannot decrypt archive") {
			t.Fatalf("error = %v", err)
		}
		if strings.Contains(err.Error(), restoreTestPassword) {
			t.Fatal("error contains the password")
		}
	})

	t.Run("right password from stdin", func(t *testing.T) {
		_, err := env.run(options{dryRun: true, passwordStdin: true, stdin: strings.NewReader(restoreTestPassword + "\n")})
		if err != nil {
			t.Fatalf("restore with the correct password: %v", err)
		}
	})
}

func TestRestoreVersionCheck(t *testing.T) {
	env := newRestoreTestEnvVersion(t, "", "v9.9.9", "abcdef0")
	if _, err := env.run(options{dryRun: true}); !errors.Is(err, service.ErrBackupRestoreVersion) {
		t.Fatalf("version mismatch error = %v", err)
	}
	if _, err := env.run(options{dryRun: true, force: true}); err != nil {
		t.Fatalf("forced restore: %v", err)
	}
}

func TestRestoreEngineCheck(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	writeRestoreTestFile(t, env.configPath, fmt.Sprintf(
		"gorm:\n  type: mysql\nrustdesk:\n  key-file: %s\ngin:\n  resources-path: %s\n",
		filepath.Join(env.paths.NativeDataDir, "id_ed25519.pub"), env.paths.UploadsDir,
	), 0o600)
	// An external engine keeps its data under the packaged /app/data root.
	roots := []string{env.root, "/app/data", "/rdgen-data"}
	if _, err := env.run(options{dryRun: true, restoreRoots: roots}); !errors.Is(err, service.ErrBackupRestoreEngine) {
		t.Fatalf("engine mismatch error = %v", err)
	}
	// --force accepts a different app version only: a cross-engine restore
	// could write files and keys before the database step fails.
	if _, err := env.run(options{dryRun: true, force: true, restoreRoots: roots}); !errors.Is(err, service.ErrBackupRestoreEngine) {
		t.Fatalf("forced engine mismatch error = %v", err)
	}
}

func TestRestoreTruncatedArchive(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	if err := os.WriteFile(env.archive, env.archiveRaw[:len(env.archiveRaw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := env.run(options{dryRun: true})
	if !errors.Is(err, service.ErrBackupRestoreInvalid) {
		t.Fatalf("error = %v", err)
	}
}

func TestReadRestorePassword(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	writeRestoreTestFile(t, good, restoreTestPassword+"\n", 0o600)
	short := filepath.Join(dir, "short")
	writeRestoreTestFile(t, short, "short\n", 0o600)
	long := filepath.Join(dir, "long")
	writeRestoreTestFile(t, long, strings.Repeat("a", service.BackupPasswordMaxBytes+3), 0o600)
	empty := filepath.Join(dir, "empty")
	writeRestoreTestFile(t, empty, "\n", 0o600)

	for _, testCase := range []struct {
		name string
		opts options
		want string
	}{
		{"no source", options{}, ""},
		{"file with a trailing newline", options{passwordFile: good}, restoreTestPassword},
		{"stdin", options{passwordStdin: true, stdin: strings.NewReader("another password\n")}, "another password"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := readPassword(testCase.opts)
			if err != nil || got != testCase.want {
				t.Fatalf("readPassword = %q, %v, want %q", got, err, testCase.want)
			}
		})
	}
	for name, opts := range map[string]options{
		"both sources": {passwordFile: good, passwordStdin: true},
		"too short":    {passwordFile: short},
		"too long":     {passwordFile: long},
		"empty":        {passwordFile: empty},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readPassword(opts); err == nil {
				t.Fatal("readPassword accepted invalid input")
			}
		})
	}
}

// craftRestoreArchive builds a minimal archive whose manifest lists one unsafe
// entry name, so validation (not a checksum) must reject it.
func craftRestoreArchive(t *testing.T, name string) []byte {
	t.Helper()
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	entry, err := writer.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	manifest := service.BackupManifest{
		SchemaVersion:  service.BackupSchemaVersion,
		DatabaseEngine: config.TypeSqlite,
		Entries:        []service.BackupManifestEntry{{Name: name, Size: 1, SHA256: strings.Repeat("0", 64)}},
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	manifestEntry, err := writer.Create(service.BackupManifestName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manifestEntry.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// rewriteRestoreArchive replaces one entry's content while keeping the original
// manifest, so only the checksum can detect the change.
func rewriteRestoreArchive(t *testing.T, raw []byte, name, replacement string) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	replaced := false
	for _, file := range reader.File {
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: file.Name, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if file.Name == name {
			content = []byte(replacement)
			replaced = true
		}
		if _, err := entry.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if !replaced {
		t.Fatalf("archive has no entry %q", name)
	}
	return out.Bytes()
}

// rewriteRestoreManifest rewrites manifest.json inside an archive so tests can
// simulate older archives or invalid manifest metadata; other entries and
// their checksums stay untouched.
func rewriteRestoreManifest(t *testing.T, raw []byte, mutate func(map[string]any)) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if file.Name == service.BackupManifestName {
			var manifest map[string]any
			if err := json.Unmarshal(content, &manifest); err != nil {
				t.Fatal(err)
			}
			mutate(manifest)
			content, err = json.MarshalIndent(manifest, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
		}
		header := &zip.FileHeader{Name: file.Name, Method: zip.Deflate}
		header.SetMode(file.Mode().Perm())
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// createHotRollbackJournal leaves a genuinely hot rollback journal next to
// dbPath, as a crash during a large write transaction would: a small page
// cache forces SQLite to spill the transaction to disk, so the journal carries
// a real header and page records. It returns the journal bytes.
func createHotRollbackJournal(t *testing.T, dbPath string) []byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// Ten pages of cache: a few hundred updated rows cannot stay in memory,
	// so the pager spills them into the on-disk journal.
	db := openRestoreTestDB(t, dbPath+"?_cache_size=10&_journal_mode=DELETE")
	if err := db.Exec("CREATE TABLE later_state (id INTEGER PRIMARY KEY, value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		if err := db.Exec("INSERT INTO later_state (value) VALUES (?)", strings.Repeat("v", 200)).Error; err != nil {
			t.Fatal(err)
		}
	}
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	// Dirt page 1 (the schema page) as well: a replay then installs this
	// database's header over the snapshot instead of only extending it.
	if err := tx.Exec("CREATE INDEX later_state_crash ON later_state(value)").Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		if err := tx.Exec("UPDATE later_state SET value = ? WHERE id = ?", strings.Repeat("u", 200), i+1).Error; err != nil {
			t.Fatal(err)
		}
	}
	journal, err := os.ReadFile(dbPath + "-journal")
	if err != nil {
		t.Fatalf("read rollback journal: %v", err)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	// A cold journal (header not yet written, no records) proves nothing: the
	// next open ignores it. Require the on-disk header and record count.
	if len(journal) < 28 {
		t.Fatalf("rollback journal is too short to be hot: %d bytes", len(journal))
	}
	magic := binary.BigEndian.Uint64(journal[:8])
	records := binary.BigEndian.Uint32(journal[8:12])
	if magic == 0 || records == 0 {
		t.Fatalf("rollback journal is not hot: magic %#x, records %d", magic, records)
	}
	// Rollback deletes the journal; the spilled copy is put back so the next
	// open sees exactly the crash state.
	if err := os.WriteFile(dbPath+"-journal", journal, 0o600); err != nil {
		t.Fatal(err)
	}
	closeRestoreTestDB(t, db)
	return journal
}

// copyRestoreTestFile copies one file for a scratch control database.
func copyRestoreTestFile(t *testing.T, source, destination string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// rollbackJournalReplays opens a database with a hot journal next to it and
// reports whether the journal visibly replayed: a failed open, a failed
// integrity check, the journal's table, or lost snapshot rows.
func rollbackJournalReplays(t *testing.T, dbPath string) bool {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return true
	}
	sqlDB, err := db.DB()
	if err != nil {
		return true
	}
	defer func() { _ = sqlDB.Close() }()
	var integrity string
	if err := db.Raw("PRAGMA integrity_check").Scan(&integrity).Error; err != nil || integrity != "ok" {
		return true
	}
	var tables []string
	if err := db.Raw("SELECT name FROM sqlite_master WHERE name = 'later_state'").Scan(&tables).Error; err != nil || len(tables) > 0 {
		return true
	}
	var values []string
	if err := db.Raw("SELECT value FROM sample").Scan(&values).Error; err != nil {
		return true
	}
	return len(values) != 1 || values[0] != "api-row"
}

// TestRestoreRemovesHotRollbackJournal is the replay regression: a hot
// rollback journal spilled by a crash-time transaction must never survive next
// to the restored snapshot, or the next open replays it into the restored
// file. The control proves this exact journal does replay.
func TestRestoreRemovesHotRollbackJournal(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	journal := createHotRollbackJournal(t, env.paths.APIDBPath)
	if _, err := env.run(options{}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(env.paths.APIDBPath + "-journal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hot rollback journal survived the restore: %v", err)
	}
	// Copy the restored snapshot before opening it: the control needs the
	// same bytes the fix produced.
	controlDB := filepath.Join(t.TempDir(), "rustdeskapi.db")
	copyRestoreTestFile(t, env.paths.APIDBPath, controlDB)

	db := openRestoreTestDB(t, env.paths.APIDBPath)
	var integrity string
	if err := db.Raw("PRAGMA integrity_check").Scan(&integrity).Error; err != nil || integrity != "ok" {
		t.Fatalf("restored database integrity = %q (%v)", integrity, err)
	}
	var replayed []string
	if err := db.Raw("SELECT name FROM sqlite_master WHERE name = 'later_state'").Scan(&replayed).Error; err != nil {
		t.Fatal(err)
	}
	if len(replayed) != 0 {
		t.Fatalf("restored database kept the journal's state: %v", replayed)
	}
	var values []string
	if err := db.Raw("SELECT value FROM sample").Scan(&values).Error; err != nil || len(values) != 1 || values[0] != "api-row" {
		t.Fatalf("restored rows = %v (%v)", values, err)
	}
	closeRestoreTestDB(t, db)

	// Control: without the sidecar removal, the same journal replays over the
	// snapshot. Production code is not changed; the journal is placed by hand
	// next to a copy.
	if err := os.WriteFile(controlDB+"-journal", journal, 0o600); err != nil {
		t.Fatal(err)
	}
	if !rollbackJournalReplays(t, controlDB) {
		t.Fatal("control: the hot journal did not replay over the snapshot, so the regression proves nothing")
	}
}

func TestRestoreRefusesSymlinkedIntermediateDirectory(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	target := filepath.Join(env.root, "elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(env.paths.NativeDataDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, env.paths.NativeDataDir); err != nil {
		t.Fatal(err)
	}
	_, err := env.run(options{})
	if !errors.Is(err, service.ErrBackupRestoreInvalid) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(target, "id_ed25519")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("restore wrote through the symlink: %v", statErr)
	}
}

// TestRestoreUsesArchivedDeploymentEnvForPaths covers the full-loss flow: the
// running .env is a placeholder, so the archived deployment/.env decides where
// the restarted server will look for its keys.
func TestRestoreUsesArchivedDeploymentEnvForPaths(t *testing.T) {
	t.Setenv("RUSTDESK_API_RUSTDESK_KEY_FILE", "")
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		deploymentEnv: func(root string, paths service.BackupPaths) string {
			return "RUSTDESK_API_RUSTDESK_KEY_FILE=" + filepath.Join(root, "archived-server", "id_ed25519.pub") + "\n"
		},
		configContent: func(root string, paths service.BackupPaths) string {
			return "gorm:\n  type: sqlite\n"
		},
	})
	if _, err := env.run(options{}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	private := filepath.Join(env.root, "archived-server", "id_ed25519")
	if got, err := os.ReadFile(private); err != nil || string(got) != "PRIVATE-KEY" {
		t.Fatalf("archived key path = %q (%v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "server", "id_ed25519")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore used the placeholder path: %v", err)
	}
}

// TestRestoreCurrentEnvironmentWinsOverArchivedEnv pins the precedence: the
// current environment is authoritative and the archived .env only fills
// absence.
func TestRestoreCurrentEnvironmentWinsOverArchivedEnv(t *testing.T) {
	t.Setenv("RUSTDESK_API_RUSTDESK_KEY_FILE", "")
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		deploymentEnv: func(root string, paths service.BackupPaths) string {
			return "RUSTDESK_API_RUSTDESK_KEY_FILE=" + filepath.Join(root, "archived", "id_ed25519.pub") + "\n"
		},
		configContent: func(root string, paths service.BackupPaths) string {
			return "gorm:\n  type: sqlite\n"
		},
	})
	current := filepath.Join(env.root, "current", "id_ed25519.pub")
	if _, err := env.run(options{getenv: func(key string) string {
		if key == "RUSTDESK_API_RUSTDESK_KEY_FILE" {
			return current
		}
		return ""
	}}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(env.root, "current", "id_ed25519")); err != nil || string(got) != "PRIVATE-KEY" {
		t.Fatalf("current key path = %q (%v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(env.root, "archived", "id_ed25519")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archived path was used despite the current environment: %v", err)
	}
}

func TestRestoreRejectsArchivePathOutsideMountedRoots(t *testing.T) {
	t.Setenv("RUSTDESK_API_RUSTDESK_KEY_FILE", "")
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		deploymentEnv: func(root string, paths service.BackupPaths) string {
			return "RUSTDESK_API_RUSTDESK_KEY_FILE=" + filepath.Join(root, "..", "escape", "id_ed25519.pub") + "\n"
		},
		configContent: func(root string, paths service.BackupPaths) string {
			return "gorm:\n  type: sqlite\n"
		},
	})
	_, err := env.run(options{})
	if err == nil || !strings.Contains(err.Error(), "outside the mounted roots") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(env.root), "escape", "id_ed25519")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("restore wrote outside its roots: %v", statErr)
	}
}

// TestRestoreRejectsArchivedArtifactRootWithoutOperatorInput covers the trust
// boundary: the archived deployment .env cannot choose the local artifact
// write destination. The restore fails before any write and tells the operator
// how to pass the root explicitly.
func TestRestoreRejectsArchivedArtifactRootWithoutOperatorInput(t *testing.T) {
	clearStorageEnv(t)
	archivedRoot := filepath.Join(t.TempDir(), "archived-artifacts")
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		artifactsRoot:       archivedRoot,
		artifacts:           map[string]string{"output/9/client.zip": "custom-bytes"},
		artifactStorageType: config.StorageTypeLocal,
		deploymentEnv: func(root string, paths service.BackupPaths) string {
			return "RUSTDESK_API_STORAGE_LOCAL_ROOT=" + archivedRoot + "\n"
		},
	})
	_, err := env.run(options{})
	if err == nil || !strings.Contains(err.Error(), archivedRoot) || !strings.Contains(err.Error(), "RUSTDESK_API_STORAGE_LOCAL_ROOT") {
		t.Fatalf("error = %v, want the archived root and the explicit operator-root hint", err)
	}
	if _, statErr := os.Stat(filepath.Join(archivedRoot, "output", "9", "client.zip")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("restore wrote to the archived-only artifact root: %v", statErr)
	}
	if _, statErr := os.Stat(env.paths.PrivateKeyFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("restore wrote files despite rejecting the archived artifact root: %v", statErr)
	}
}

// TestRestoreCustomLocalArtifactRootFromOperatorEnv covers a fresh host where
// the operator supplies the archived custom root explicitly in the current
// environment; equivalent root forms normalize to the same destination.
func TestRestoreCustomLocalArtifactRootFromOperatorEnv(t *testing.T) {
	clearStorageEnv(t)
	customRoot := filepath.Join(t.TempDir(), "archived-artifacts")
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		artifactsRoot:       customRoot,
		artifacts:           map[string]string{"output/9/client.zip": "custom-bytes"},
		artifactStorageType: config.StorageTypeLocal,
		deploymentEnv: func(root string, paths service.BackupPaths) string {
			return "RUSTDESK_API_STORAGE_LOCAL_ROOT=" + customRoot + "\n"
		},
	})
	if _, err := env.run(options{getenv: func(key string) string {
		if key == "RUSTDESK_API_STORAGE_LOCAL_ROOT" {
			return customRoot + "/"
		}
		return ""
	}}); err != nil {
		t.Fatalf("restore with explicit operator root: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(customRoot, "output", "9", "client.zip")); err != nil || string(got) != "custom-bytes" {
		t.Fatalf("restored artifact at explicit root = %q (%v)", got, err)
	}
}

// TestRestoreCustomLocalArtifactRootFromConfig covers a custom artifact root
// configured in the API YAML file rather than the environment.
func TestRestoreCustomLocalArtifactRootFromConfig(t *testing.T) {
	clearStorageEnv(t)
	customRoot := filepath.Join(t.TempDir(), "configured-artifacts")
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		artifactsRoot:       customRoot,
		artifacts:           map[string]string{"output/5/client.zip": "config-bytes"},
		artifactStorageType: config.StorageTypeLocal,
		configContent: func(root string, paths service.BackupPaths) string {
			resources := filepath.Dir(filepath.Dir(paths.UploadsDir))
			return fmt.Sprintf(
				"gorm:\n  type: sqlite\nrustdesk:\n  key-file: %s\ngin:\n  resources-path: %s\nlogger:\n  path: %s\nstorage:\n  type: local\n  local:\n    root: %s\n",
				filepath.Join(paths.NativeDataDir, "id_ed25519.pub"), resources,
				filepath.Join(root, "data", "api.log"), customRoot,
			)
		},
	})
	if _, err := env.run(options{}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(customRoot, "output", "5", "client.zip")); err != nil || string(got) != "config-bytes" {
		t.Fatalf("restored artifact at configured root = %q (%v)", got, err)
	}
}

// TestRestoreRejectsArchivedArtifactRootConflict pins the precedence when the
// operator supplies a root that differs from the archived .env root: the
// restore refuses before writing instead of silently redirecting the archive.
func TestRestoreRejectsArchivedArtifactRootConflict(t *testing.T) {
	clearStorageEnv(t)
	archivedRoot := filepath.Join(t.TempDir(), "archived-artifacts")
	currentRoot := filepath.Join(t.TempDir(), "current-artifacts")
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		artifactsRoot: archivedRoot,
		artifacts:     map[string]string{"output/9/client.zip": "custom-bytes"},
		deploymentEnv: func(root string, paths service.BackupPaths) string {
			return "RUSTDESK_API_STORAGE_LOCAL_ROOT=" + archivedRoot + "\n"
		},
	})
	_, err := env.run(options{getenv: func(key string) string {
		if key == "RUSTDESK_API_STORAGE_LOCAL_ROOT" {
			return currentRoot
		}
		return ""
	}})
	if err == nil || !strings.Contains(err.Error(), archivedRoot) || !strings.Contains(err.Error(), currentRoot) {
		t.Fatalf("error = %v, want archived and effective root", err)
	}
	for _, root := range []string{archivedRoot, currentRoot} {
		if _, statErr := os.Stat(filepath.Join(root, "output", "9", "client.zip")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("conflicting artifact roots wrote %q: %v", root, statErr)
		}
	}
	if _, statErr := os.Stat(env.paths.PrivateKeyFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("restore wrote files despite the root conflict: %v", statErr)
	}
}

// TestRestoreRejectsUnsafeArtifactRoot verifies root validation before any
// write: relative paths, the filesystem root, parent references and symlink
// roots are refused when explicitly supplied by the operator, and no archive
// destination is written.
func TestRestoreRejectsUnsafeArtifactRoot(t *testing.T) {
	clearStorageEnv(t)
	cases := []struct {
		name      string
		root      func(root string) string
		wantError string
	}{
		{"relative", func(string) string { return "relative/artifacts" }, "absolute"},
		{"filesystem root", func(string) string { return "/" }, "filesystem root"},
		{"parent traversal", func(root string) string { return root + "/../escape-artifacts" }, "parent traversal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newRestoreTestEnvVariant(t, restoreTestVariant{
				artifacts: map[string]string{"output/1/client.zip": "artifact"},
			})
			badRoot := tc.root(env.root)
			_, err := env.run(options{getenv: func(key string) string {
				if key == "RUSTDESK_API_STORAGE_LOCAL_ROOT" {
					return badRoot
				}
				return ""
			}})
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want containing %q", err, tc.wantError)
			}
			if _, statErr := os.Stat(env.paths.PrivateKeyFile); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("restore wrote a key despite an unsafe artifact root: %v", statErr)
			}
			if badRoot != "" && badRoot != "/" {
				if _, statErr := os.Stat(filepath.Join(badRoot, "output", "1", "client.zip")); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("restore wrote outside its artifact root: %v", statErr)
				}
			}
		})
	}

	t.Run("symlink root", func(t *testing.T) {
		target := t.TempDir()
		env := newRestoreTestEnvVariant(t, restoreTestVariant{
			artifacts: map[string]string{"output/1/client.zip": "artifact"},
		})
		linkRoot := filepath.Join(env.root, "linked-artifacts")
		if err := os.Symlink(target, linkRoot); err != nil {
			t.Fatal(err)
		}
		_, err := env.run(options{getenv: func(key string) string {
			if key == "RUSTDESK_API_STORAGE_LOCAL_ROOT" {
				return linkRoot
			}
			return ""
		}})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("error = %v, want a symlink rejection", err)
		}
		if entries, readErr := os.ReadDir(target); readErr != nil || len(entries) != 0 {
			t.Fatalf("restore wrote through the symlink root: %v (%v)", entries, readErr)
		}
	})
}

// TestRestoreRejectsArtifactRootOverlapAndNonDirectory verifies the restore
// command rejects an operator-supplied artifact root that overlaps another
// restore destination or is not a directory before writing anything.
func TestRestoreRejectsArtifactRootOverlapAndNonDirectory(t *testing.T) {
	clearStorageEnv(t)
	cases := []struct {
		name      string
		prepare   func(t *testing.T, env *restoreTestEnv) string
		wantError string
	}{
		{
			name: "equal API data directory",
			prepare: func(_ *testing.T, env *restoreTestEnv) string {
				return env.paths.APIDataDir
			},
			wantError: "overlaps",
		},
		{
			name: "inside API data directory",
			prepare: func(_ *testing.T, env *restoreTestEnv) string {
				return filepath.Join(env.paths.APIDataDir, "artifacts")
			},
			wantError: "overlaps",
		},
		{
			name: "equal native data directory",
			prepare: func(_ *testing.T, env *restoreTestEnv) string {
				return env.paths.NativeDataDir
			},
			wantError: "overlaps",
		},
		{
			name: "inside restore staging directory",
			prepare: func(_ *testing.T, env *restoreTestEnv) string {
				return filepath.Join(env.paths.APIDataDir, service.BackupRestoreDirName, "artifacts")
			},
			wantError: "overlaps",
		},
		{
			name: "ancestor of data directories",
			prepare: func(_ *testing.T, env *restoreTestEnv) string {
				return env.root
			},
			wantError: "overlaps",
		},
		{
			name: "regular file root",
			prepare: func(t *testing.T, env *restoreTestEnv) string {
				blocker := filepath.Join(env.root, "blocker")
				if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
					t.Fatal(err)
				}
				return blocker
			},
			wantError: "non-directory",
		},
		{
			name: "non-directory ancestor",
			prepare: func(t *testing.T, env *restoreTestEnv) string {
				blocker := filepath.Join(env.root, "blocker")
				if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
					t.Fatal(err)
				}
				return filepath.Join(blocker, "artifacts")
			},
			wantError: "non-directory",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newRestoreTestEnvVariant(t, restoreTestVariant{
				artifacts: map[string]string{"output/1/client.zip": "artifact"},
			})
			badRoot := tc.prepare(t, env)
			_, err := env.run(options{getenv: func(key string) string {
				if key == "RUSTDESK_API_STORAGE_LOCAL_ROOT" {
					return badRoot
				}
				return ""
			}})
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want containing %q", err, tc.wantError)
			}
			if _, statErr := os.Stat(env.paths.PrivateKeyFile); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("restore wrote a key despite an invalid artifact root: %v", statErr)
			}
			if _, statErr := os.Stat(filepath.Join(badRoot, "output", "1", "client.zip")); statErr == nil {
				t.Fatalf("restore wrote into the invalid artifact root: %v", statErr)
			}
		})
	}
}

// TestRestoreLegacyArchiveWithoutArtifactStorageFields keeps archives made
// before artifact storage became explicit restorable and rejects an unknown
// artifact storage token.
func TestRestoreLegacyArchiveWithoutArtifactStorageFields(t *testing.T) {
	clearStorageEnv(t)
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		artifacts:           map[string]string{"output/4/app.exe": "artifact-bytes"},
		artifactStorageType: config.StorageTypeLocal,
	})
	operatorRoot := filepath.Join(env.root, "rdgen-data")
	opts := options{getenv: func(key string) string {
		if key == "RUSTDESK_API_STORAGE_LOCAL_ROOT" {
			return operatorRoot
		}
		return ""
	}}
	legacy := rewriteRestoreManifest(t, env.archiveRaw, func(manifest map[string]any) {
		delete(manifest, "artifact_storage")
		delete(manifest, "artifact_root")
	})
	if err := os.WriteFile(env.archive, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	dryRun := opts
	dryRun.dryRun = true
	if _, err := env.run(dryRun); err != nil {
		t.Fatalf("dry run of a legacy archive: %v", err)
	}
	if _, err := env.run(opts); err != nil {
		t.Fatalf("restore of a legacy archive: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(env.paths.ArtifactsDir, "output", "4", "app.exe")); err != nil || string(got) != "artifact-bytes" {
		t.Fatalf("legacy archive artifact = %q (%v)", got, err)
	}

	invalid := rewriteRestoreManifest(t, env.archiveRaw, func(manifest map[string]any) {
		manifest["artifact_storage"] = "ftp"
	})
	if err := os.WriteFile(env.archive, invalid, 0o600); err != nil {
		t.Fatal(err)
	}
	invalidRun := opts
	invalidRun.dryRun = true
	_, err := env.run(invalidRun)
	if !errors.Is(err, service.ErrBackupRestoreInvalid) || !strings.Contains(err.Error(), "unsupported artifact storage") {
		t.Fatalf("invalid artifact storage error = %v", err)
	}
}

func TestRestoreRejectsNonCanonicalDeploymentEntries(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	for _, name := range []string{
		"deployment/evil.sh",
		"deployment/.env\nX=1",
		"deployment/.e'v",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(env.archive, craftRestoreArchive(t, name), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := env.run(options{dryRun: true})
			if !errors.Is(err, service.ErrBackupRestoreInvalid) || !strings.Contains(err.Error(), "unsupported deployment entry") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestRestoreRejectsUnsupportedEntry(t *testing.T) {
	env := newRestoreTestEnv(t, "")
	if err := os.WriteFile(env.archive, craftRestoreArchive(t, "unexpected/entry.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := env.run(options{dryRun: true})
	if !errors.Is(err, service.ErrBackupRestoreInvalid) || !strings.Contains(err.Error(), "unsupported archive entry") {
		t.Fatalf("error = %v", err)
	}
}

// externalRestoreFixture prepares fake MySQL clients and a placeholder process
// environment for the archive-only external restore tests.
func externalRestoreFixture(t *testing.T, mysqlExit int) (*restoreTestEnv, string) {
	t.Helper()
	bin := t.TempDir()
	record := filepath.Join(t.TempDir(), "mysql.invocation")
	writeRestoreTestFile(t, filepath.Join(bin, "mysqldump"), "#!/bin/sh\nprintf '%s\\n' '-- archived dump' 'CREATE TABLE sample (value TEXT);'\n", 0o755)
	writeRestoreTestFile(t, filepath.Join(bin, "mysql"), fmt.Sprintf(`#!/bin/sh
{
  printf 'args=%%s\n' "$*"
  printf 'pwd=%%s\n' "$MYSQL_PWD"
  while IFS= read -r line; do printf 'in=%%s\n' "$line"; done
} > '%s'
exit %d
`, record, mysqlExit), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := newRestoreTestEnvVariant(t, restoreTestVariant{
		externalEngine: "mysql",
		exportConfig: &config.Config{
			Gorm:  config.Gorm{Type: config.TypeMysql},
			Mysql: config.Mysql{Dbname: "deskforge"},
		},
		deploymentEnv: func(root string, paths service.BackupPaths) string {
			return "RUSTDESK_API_RUSTDESK_KEY_FILE=" + filepath.Join(root, "server", "id_ed25519.pub") + "\n" +
				"RUSTDESK_API_GORM_TYPE=mysql\n" +
				"RUSTDESK_API_MYSQL_ADDR=db.example.com:3306\n" +
				"RUSTDESK_API_MYSQL_USERNAME=operator\n" +
				"RUSTDESK_API_MYSQL_PASSWORD=archived-secret\n" +
				"RUSTDESK_API_MYSQL_DBNAME=deskforge\n"
		},
		configContent: func(root string, paths service.BackupPaths) string {
			return "gorm:\n  type: sqlite\n" // placeholder deployment
		},
	})
	return env, record
}

// TestRestoreExternalDatabaseFromArchivedEnv is the archive-only full-loss
// flow: placeholder configuration and empty process environment, with the
// archived deployment/.env supplying the engine and credentials.
func TestRestoreExternalDatabaseFromArchivedEnv(t *testing.T) {
	t.Setenv("RUSTDESK_API_MYSQL_DBNAME", "")
	previousAPIDataDir := service.BackupExternalAPIDataDir
	service.BackupExternalAPIDataDir = t.TempDir()
	t.Cleanup(func() { service.BackupExternalAPIDataDir = previousAPIDataDir })
	env, record := externalRestoreFixture(t, 0)
	roots := []string{env.root, service.BackupExternalAPIDataDir, "/rdgen-data"}
	if _, err := env.run(options{restoreRoots: roots}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	recorded, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("mysql was not invoked: %v", err)
	}
	text := string(recorded)
	for _, want := range []string{
		"pwd=archived-secret",
		"--host=db.example.com",
		"--port=3306",
		"--user=operator",
		"--database=deskforge",
		"in=-- archived dump",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("mysql invocation %q is missing %q", text, want)
		}
	}
}

// TestRestoreStagesSettingsBeforeDatabaseFailure keeps the archived settings
// recoverable when the database step fails.
func TestRestoreStagesSettingsBeforeDatabaseFailure(t *testing.T) {
	t.Setenv("RUSTDESK_API_MYSQL_DBNAME", "")
	previousAPIDataDir := service.BackupExternalAPIDataDir
	service.BackupExternalAPIDataDir = t.TempDir()
	t.Cleanup(func() { service.BackupExternalAPIDataDir = previousAPIDataDir })
	env, _ := externalRestoreFixture(t, 1)
	roots := []string{env.root, service.BackupExternalAPIDataDir, "/rdgen-data"}
	_, err := env.run(options{restoreRoots: roots})
	if err == nil || !strings.Contains(err.Error(), "mysql failed") {
		t.Fatalf("error = %v", err)
	}
	stagedEnv, globErr := filepath.Glob(filepath.Join(service.BackupExternalAPIDataDir, service.BackupRestoreDirName, "safety-*", "deployment", ".env"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(stagedEnv) != 1 {
		t.Fatalf("deployment settings were not staged before the database step: %v", stagedEnv)
	}
	if got, err := os.ReadFile(stagedEnv[0]); err != nil || !strings.Contains(string(got), "RUSTDESK_API_MYSQL_DBNAME") {
		t.Fatalf("staged .env = %q (%v)", got, err)
	}
	stagedConfig, globErr := filepath.Glob(filepath.Join(service.BackupExternalAPIDataDir, service.BackupRestoreDirName, "safety-*", "config", "config.yaml"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(stagedConfig) != 1 {
		t.Fatalf("configuration was not staged before the database step: %v", stagedConfig)
	}
}
