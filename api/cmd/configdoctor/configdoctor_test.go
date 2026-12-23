package configdoctor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/service"
)

// testConfig is the deployment configuration the doctor reads. It mirrors the
// shipped configuration file of the bundled image.
const testConfig = `jwt:
  key: configured-signing-key
app:
  web-client: 1
  require-admin-mfa: true
admin:
  id-server-port: 21116
  relay-server-port: 21117
backup:
  enabled: true
storage:
  type: local
`

// testOptions builds one doctor invocation with injected dependencies.
func testOptions(t *testing.T, stdout *bytes.Buffer) options {
	t.Helper()
	return testOptionsWithConfig(t, stdout, testConfig)
}

// testOptionsWithConfig builds one doctor invocation over a specific
// deployment configuration.
func testOptionsWithConfig(t *testing.T, stdout *bytes.Buffer, content string) options {
	t.Helper()
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return options{
		configPath: configPath,
		stdout:     stdout,
		getenv:     os.Getenv,
		stat:       func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
	}
}

// The human-readable report names the build identity, the tracked settings
// and the findings, and never prints an environment value.
func TestRunPrintsTheHumanReadableReport(t *testing.T) {
	const secretValue = "an-environment-value-that-must-not-leak"
	t.Setenv("RUSTDESK_API_JWT_KEY", secretValue)
	t.Setenv("SECRET_ENCRYPTION_KEY", secretValue)

	var stdout bytes.Buffer
	if err := Run(testOptions(t, &stdout)); err != nil {
		t.Fatalf("the doctor failed: %v", err)
	}
	output := stdout.String()
	if strings.Contains(output, secretValue) {
		t.Fatalf("the report leaked an environment value: %s", output)
	}
	for _, want := range []string{
		"DeskForge upgrade and configuration report",
		"RUSTDESK_API_JWT_KEY",
		"Summary:",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("the report does not contain %q: %s", want, output)
		}
	}
}

// The JSON output is the machine-readable report with stable field names.
func TestRunPrintsTheJSONReport(t *testing.T) {
	t.Setenv("RUSTDESK_API_JWT_KEY", "signing-key")
	t.Setenv("SECRET_ENCRYPTION_KEY", "encryption-key")

	var stdout bytes.Buffer
	options := testOptions(t, &stdout)
	options.jsonOutput = true
	if err := Run(options); err != nil {
		t.Fatalf("the doctor failed: %v", err)
	}
	var report map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("the JSON report is invalid: %v", err)
	}
	for _, key := range []string{"generated_at", "build", "schema", "environment", "features", "deployment", "summary"} {
		if _, ok := report[key]; !ok {
			t.Fatalf("the JSON report has no %q field: %s", key, stdout.String())
		}
	}
}

// An error-level finding fails the command; a warning does not.
func TestRunFailsOnlyOnErrorLevelFindings(t *testing.T) {
	t.Setenv("SECRET_ENCRYPTION_KEY", "encryption-key")
	t.Setenv("RUSTDESK_API_JWT_KEY", "")

	var stdout bytes.Buffer
	err := Run(testOptionsWithConfig(t, &stdout, "app:\n  web-client: 1\n"))
	if !errors.Is(err, ErrFindings) {
		t.Fatalf("error = %v, want %v", err, ErrFindings)
	}
	if !strings.Contains(stdout.String(), "jwt_key.missing") {
		t.Fatalf("the report does not name the failing finding: %s", stdout.String())
	}
}

// A warning-level finding leaves the exit status alone.
func TestRunSucceedsWithWarningsOnly(t *testing.T) {
	t.Setenv("SECRET_ENCRYPTION_KEY", "encryption-key")
	t.Setenv("RUSTDESK_API_JWT_KEY", "signing-key")

	var stdout bytes.Buffer
	if err := Run(testOptions(t, &stdout)); err != nil {
		t.Fatalf("a warning failed the command: %v", err)
	}
}

// The doctor never opens a database, so it works without one.
func TestRunWorksWithoutADatabase(t *testing.T) {
	t.Setenv("RUSTDESK_API_JWT_KEY", "signing-key")
	t.Setenv("SECRET_ENCRYPTION_KEY", "encryption-key")

	var stdout bytes.Buffer
	options := testOptions(t, &stdout)
	if err := Run(options); err != nil {
		t.Fatalf("the doctor failed without a database: %v", err)
	}
	if !strings.Contains(stdout.String(), "database version unknown") {
		t.Fatalf("the report does not state the unknown database version: %s", stdout.String())
	}
}

// The update check is the only outbound request and it uses the injected
// fetcher.
func TestRunChecksThePublishedReleaseWithTheInjectedFetcher(t *testing.T) {
	t.Setenv("RUSTDESK_API_JWT_KEY", "signing-key")
	t.Setenv("SECRET_ENCRYPTION_KEY", "encryption-key")

	var stdout bytes.Buffer
	options := testOptions(t, &stdout)
	options.checkUpdate = true
	options.jsonOutput = true
	options.fetcher = func(context.Context, string) ([]byte, error) {
		return []byte(`{
			"manifest_version": 1,
			"release": {
				"tag": "v9.9.9",
				"version": "9.9.9",
				"commit": "1111111111111111111111111111111111111111",
				"channel": "stable",
				"release_notes_url": "https://github.com/bashrusakh/DeskForge/releases/tag/v9.9.9"
			},
			"database": {"schema_version": 310, "irreversible_migrations": []},
			"env_schema": [],
			"compose": {},
			"advisories": []
		}`), nil
	}
	if err := Run(options); err != nil {
		t.Fatalf("the update check failed: %v", err)
	}
	var result service.UpdateCheckResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatalf("the update result is invalid: %v", err)
	}
	if result.Status != service.UpdateCheckAvailable {
		t.Fatalf("status = %q, want %q", result.Status, service.UpdateCheckAvailable)
	}
	if result.ReleaseNotesURL == "" {
		t.Fatal("the update result has no release notes link")
	}
}
