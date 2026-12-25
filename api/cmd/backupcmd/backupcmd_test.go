package backupcmd

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/service"
)

const backupTestPublicKey = "AwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwM="

func writeTestFile(t *testing.T, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func openTestDB(t *testing.T, path string) *gorm.DB {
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

type testFixture struct {
	root       string
	configPath string
	paths      service.BackupPaths
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()
	root := t.TempDir()
	apiData := filepath.Join(root, "data")
	nativeData := filepath.Join(root, "server")
	resources := filepath.Join(root, "resources")
	uploads := filepath.Join(resources, "public", "upload")
	artifacts := filepath.Join(root, "rdgen-data")
	deployment := filepath.Join(root, "deployment")
	configFile := filepath.Join(root, "conf", "config.yaml")
	for _, dir := range []string{apiData, nativeData, uploads, artifacts, deployment, filepath.Dir(configFile)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	apiDBPath := filepath.Join(apiData, "rustdeskapi.db")
	db := openTestDB(t, apiDBPath)
	if err := db.Exec("CREATE TABLE sample (value TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO sample (value) VALUES ('api-row')").Error; err != nil {
		t.Fatal(err)
	}
	nativeDBPath := filepath.Join(nativeData, "db_v2.sqlite3")
	native := openTestDB(t, nativeDBPath)
	if err := native.Exec("CREATE TABLE peer (id TEXT)").Error; err != nil {
		t.Fatal(err)
	}
	if err := native.Exec("INSERT INTO peer (id) VALUES ('native-row')").Error; err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(nativeData, "id_ed25519"), "PRIVATE-KEY", 0o600)
	writeTestFile(t, filepath.Join(nativeData, "id_ed25519.pub"), backupTestPublicKey, 0o644)
	writeTestFile(t, filepath.Join(uploads, "logo.png"), "png-bytes", 0o644)
	writeTestFile(t, filepath.Join(deployment, ".env"), "DEPLOY=1\n", 0o600)
	writeTestFile(t, filepath.Join(deployment, "compose.yaml"), "services: {}\n", 0o644)
	configPath := filepath.Join(root, "config.yaml")
	writeTestFile(t, configPath, "gorm:\n  type: sqlite\n", 0o600)
	return &testFixture{
		root:       root,
		configPath: configPath,
		paths: service.BackupPaths{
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
			DatabaseEngine: "sqlite",
		},
	}
}

func (f *testFixture) options(out string) options {
	return options{
		out:         out,
		configPath:  f.configPath,
		paths:       &f.paths,
		stdout:      io.Discard,
		stderr:      io.Discard,
		environment: []string{"SECRET_ENCRYPTION_KEY=super-secret-value"},
	}
}

func readZipNames(t *testing.T, data []byte) map[string]string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("the archive is not a valid ZIP: %v", err)
	}
	entries := map[string]string{}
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
		entries[file.Name] = string(content)
	}
	return entries
}

func TestRunWritesAPrivateCompleteArchive(t *testing.T) {
	f := newTestFixture(t)
	out := filepath.Join(f.root, "backups", "backup.zip")
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	opts := f.options(out)
	opts.stdout = &stdout
	opts.stderr = &stderr
	if err := run(opts); err != nil {
		t.Fatalf("backup: %v", err)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	entries := readZipNames(t, data)
	for _, name := range []string{
		service.BackupRestoreDocName,
		service.BackupEnvSnapshotName,
		service.BackupEnvJSONName,
		service.BackupAPIDatabaseName,
		service.BackupNativeDatabaseName,
		service.BackupPrivateKeyName,
		service.BackupPublicKeyName,
		service.BackupManifestName,
	} {
		if _, ok := entries[name]; !ok {
			t.Fatalf("archive has no %s entry", name)
		}
	}
	if !strings.Contains(entries["deployment/.env"], "DEPLOY=1") {
		t.Fatal("deployment .env was not archived")
	}
	var manifest service.BackupManifest
	if err := json.Unmarshal([]byte(entries[service.BackupManifestName]), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.SchemaVersion != service.BackupSchemaVersion {
		t.Fatalf("manifest schema = %d", manifest.SchemaVersion)
	}
	if !strings.Contains(stdout.String(), "Backup complete:") {
		t.Fatalf("status output = %q", stdout.String())
	}
	if strings.Contains(stdout.String(), "super-secret-value") || strings.Contains(stderr.String(), "super-secret-value") {
		t.Fatal("command output leaked an environment value")
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(out), ".deskforge-backup-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temporary files were left behind: %v", leftovers)
	}
}

func TestRunUsesCustomLocalArtifactRootFromEnvironment(t *testing.T) {
	f := newTestFixture(t)
	t.Chdir(f.root)
	configContent := "gorm:\n  type: sqlite\n" +
		"rustdesk:\n  key-file: " + filepath.Join(f.paths.NativeDataDir, "id_ed25519.pub") + "\n" +
		"gin:\n  resources-path: " + filepath.Join(f.root, "resources") + "\n" +
		"logger:\n  path: " + f.paths.LoggerPath + "\n"
	writeTestFile(t, f.configPath, configContent, 0o600)
	customRoot := filepath.Join(f.root, "custom-artifacts")
	writeTestFile(t, filepath.Join(customRoot, "output", "1", "custom.zip"), "custom-env-build", 0o644)
	t.Setenv("RUSTDESK_API_STORAGE_LOCAL_ROOT", customRoot)
	t.Setenv("RUSTDESK_API_STORAGE_TYPE", "")
	t.Setenv("RUSTDESK_API_STORAGE_S3_BUCKET", "")
	out := filepath.Join(f.root, "env-backup.zip")
	opts := f.options(out)
	opts.configPath = f.configPath
	opts.paths = nil
	if err := run(opts); err != nil {
		t.Fatalf("backup: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	entries := readZipNames(t, data)
	if got := entries["files/rdgen-data/output/1/custom.zip"]; got != "custom-env-build" {
		t.Fatalf("custom root artifact = %q", got)
	}
	var manifest service.BackupManifest
	if err := json.Unmarshal([]byte(entries[service.BackupManifestName]), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ArtifactStorage != "local" || manifest.ArtifactRoot != customRoot {
		t.Fatalf("manifest artifact = %q at %q, want local at %q", manifest.ArtifactStorage, manifest.ArtifactRoot, customRoot)
	}
}

func TestRunStreamsArchiveToStandardOutput(t *testing.T) {
	f := newTestFixture(t)
	var stdout, stderr bytes.Buffer
	opts := f.options("-")
	opts.stdout = &stdout
	opts.stderr = &stderr
	if err := run(opts); err != nil {
		t.Fatalf("backup: %v", err)
	}
	entries := readZipNames(t, stdout.Bytes())
	if _, ok := entries[service.BackupManifestName]; !ok {
		t.Fatal("streamed archive has no manifest")
	}
	if !strings.Contains(stderr.String(), "Backup complete:") {
		t.Fatalf("status output = %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "super-secret-value") {
		t.Fatal("status output leaked an environment value")
	}
}

func TestRunRefusesAnExistingOutputWithoutReplacingIt(t *testing.T) {
	f := newTestFixture(t)
	out := filepath.Join(f.root, "existing.zip")
	writeTestFile(t, out, "keep", 0o600)
	var stdout bytes.Buffer
	opts := f.options(out)
	opts.stdout = &stdout
	err := run(opts)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v", err)
	}
	content, readErr := os.ReadFile(out)
	if readErr != nil || string(content) != "keep" {
		t.Fatalf("existing output = %q (%v)", content, readErr)
	}
	if stdout.Len() != 0 {
		t.Fatalf("failed backup wrote status: %q", stdout.String())
	}
}

func TestRunFailsClosedOnAMissingDatabase(t *testing.T) {
	f := newTestFixture(t)
	missing := filepath.Join(f.root, "missing.db")
	f.paths.APIDBPath = missing
	out := filepath.Join(f.root, "backup.zip")
	err := run(f.options(out))
	if err == nil || !strings.Contains(err.Error(), "API database") {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(missing); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("backup created the missing database: %v", statErr)
	}
	if _, statErr := os.Stat(out); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("backup created an output file on failure: %v", statErr)
	}
}

func TestRunEncryptsWithPasswordFromFileOrStdin(t *testing.T) {
	f := newTestFixture(t)
	password := "correct horse battery staple"
	passwordFile := filepath.Join(f.root, "password.txt")
	writeTestFile(t, passwordFile, password+"\n", 0o600)
	for _, testCase := range []struct {
		name  string
		file  string
		stdin io.Reader
	}{
		{"password file", passwordFile, nil},
		{"password stdin", "", strings.NewReader(password + "\n")},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var stdout bytes.Buffer
			opts := f.options("-")
			opts.stdout = &stdout
			opts.passwordFile = testCase.file
			opts.passwordStdin = testCase.stdin != nil
			opts.stdin = testCase.stdin
			if err := run(opts); err != nil {
				t.Fatalf("backup: %v", err)
			}
			if bytes.HasPrefix(stdout.Bytes(), []byte("PK")) {
				t.Fatal("password-protected backup is a plain ZIP")
			}
			if !bytes.Contains(stdout.Bytes(), []byte("age-encryption.org/v1")) {
				t.Fatal("password-protected backup is not an age archive")
			}
		})
	}
	t.Run("both sources", func(t *testing.T) {
		opts := f.options("-")
		opts.passwordFile = passwordFile
		opts.passwordStdin = true
		opts.stdin = strings.NewReader(password + "\n")
		if err := run(opts); err == nil {
			t.Fatal("backup accepted both password sources")
		}
	})
}

func TestRunRejectsInvalidPasswordInput(t *testing.T) {
	f := newTestFixture(t)
	passwordFile := filepath.Join(f.root, "short.txt")
	writeTestFile(t, passwordFile, "short\n", 0o600)
	opts := f.options("-")
	opts.passwordFile = passwordFile
	if err := run(opts); !errors.Is(err, service.ErrBackupPasswordInvalid) {
		t.Fatalf("error = %v, want %v", err, service.ErrBackupPasswordInvalid)
	}
}
