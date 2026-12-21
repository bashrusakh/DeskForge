package restorecmd

import (
	"archive/zip"
	"bytes"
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

func newRestoreTestEnv(t *testing.T, password string) *restoreTestEnv {
	return newRestoreTestEnvVersion(t, password, "", "")
}

func newRestoreTestEnvVersion(t *testing.T, password, appVersion, appCommit string) *restoreTestEnv {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	apiData := filepath.Join(root, "data")
	nativeData := filepath.Join(root, "server")
	resources := filepath.Join(root, "resources")
	uploads := filepath.Join(resources, "public", "upload")
	artifacts := filepath.Join(root, "rdgen-data")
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
	writeRestoreTestFile(t, filepath.Join(nativeData, "id_ed25519.pub"), "PUBLIC-KEY", 0o644)
	writeRestoreTestFile(t, filepath.Join(uploads, "logo.png"), "png-bytes", 0o644)
	writeRestoreTestFile(t, filepath.Join(deployment, ".env"), "DEPLOY=1\n", 0o600)
	writeRestoreTestFile(t, filepath.Join(deployment, "compose.yaml"), "services: {}\n", 0o644)
	writeRestoreTestFile(t, configFile, "lang: en\n", 0o600)

	paths := service.BackupPaths{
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
		LoggerPath:     filepath.Join(apiData, "api.log"),
		DatabaseEngine: config.TypeSqlite,
	}
	var buffer bytes.Buffer
	if _, err := (&service.BackupService{}).Export(service.BackupRequest{
		Writer:      &buffer,
		Paths:       paths,
		DB:          db,
		Environment: []string{"SECRET=value"},
		Password:    password,
		AppVersion:  appVersion,
		AppCommit:   appCommit,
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
	writeRestoreTestFile(t, configPath, fmt.Sprintf(
		"gorm:\n  type: sqlite\nrustdesk:\n  key-file: %s\ngin:\n  resources-path: %s\nlogger:\n  path: %s\n",
		filepath.Join(nativeData, "id_ed25519.pub"), resources, filepath.Join(apiData, "api.log"),
	), 0o600)
	return &restoreTestEnv{
		root:       root,
		archive:    archivePath,
		archiveRaw: buffer.Bytes(),
		password:   password,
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
	opts.getenv = func(string) string { return "" }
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
		filepath.Join(env.paths.PublicKeyFile):          "PUBLIC-KEY",
		env.configPath:                                  "lang: en\n",
	} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q (%v), want %q", name, got, err, want)
		}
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
	for _, name := range []string{"../escape.txt", "/absolute.txt", `back\slash.txt`} {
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
	if _, err := env.run(options{dryRun: true}); !errors.Is(err, service.ErrBackupRestoreEngine) {
		t.Fatalf("engine mismatch error = %v", err)
	}
	// --force accepts a different app version only: a cross-engine restore
	// could write files and keys before the database step fails.
	if _, err := env.run(options{dryRun: true, force: true}); !errors.Is(err, service.ErrBackupRestoreEngine) {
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
