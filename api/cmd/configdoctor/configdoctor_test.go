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

// testOptions builds one doctor invocation with injected dependencies. The
// environment fixture replaces the process environment: the doctor reads only
// what it is given.
func testOptions(t *testing.T, stdout *bytes.Buffer, env map[string]string) options {
	t.Helper()
	return testOptionsWithConfig(t, stdout, env, testConfig)
}

// testOptionsWithConfig builds one doctor invocation over a specific
// deployment configuration.
func testOptionsWithConfig(t *testing.T, stdout *bytes.Buffer, env map[string]string, content string) options {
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
		getenv:     func(name string) string { return env[name] },
		stat:       func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
	}
}

// decodeReport reads the JSON report from one run.
func decodeReport(t *testing.T, stdout *bytes.Buffer) service.DoctorReport {
	t.Helper()
	var report service.DoctorReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("the JSON report is invalid: %v", err)
	}
	return report
}

func hasFinding(report service.DoctorReport, id string) bool {
	for _, check := range append(append([]service.DoctorCheck{}, report.Features...), report.Deployment...) {
		if check.ID == id {
			return true
		}
	}
	return false
}

// The human-readable report names the build identity, the tracked settings
// and the findings, and never prints an environment value.
func TestRunPrintsTheHumanReadableReport(t *testing.T) {
	const secretValue = "an-environment-value-that-must-not-leak"
	env := map[string]string{
		"RUSTDESK_API_JWT_KEY":  secretValue,
		"SECRET_ENCRYPTION_KEY": secretValue,
	}

	var stdout bytes.Buffer
	if err := Run(testOptions(t, &stdout, env)); err != nil {
		t.Fatalf("the doctor failed: %v", err)
	}
	output := stdout.String()
	if strings.Contains(output, secretValue) {
		t.Fatalf("the report leaked an environment value: %s", output)
	}
	for _, want := range []string{
		"DeskForge upgrade and configuration report",
		"RUSTDESK_API_JWT_KEY",
		"RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA",
		"Summary:",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("the report does not contain %q: %s", want, output)
		}
	}
}

// The JSON output is the machine-readable report with stable field names.
func TestRunPrintsTheJSONReport(t *testing.T) {
	env := map[string]string{
		"RUSTDESK_API_JWT_KEY":  "signing-key",
		"SECRET_ENCRYPTION_KEY": "encryption-key",
	}

	var stdout bytes.Buffer
	options := testOptions(t, &stdout, env)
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
	env := map[string]string{"SECRET_ENCRYPTION_KEY": "encryption-key"}

	var stdout bytes.Buffer
	err := Run(testOptionsWithConfig(t, &stdout, env, "app:\n  web-client: 1\n"))
	if !errors.Is(err, ErrFindings) {
		t.Fatalf("error = %v, want %v", err, ErrFindings)
	}
	if !strings.Contains(stdout.String(), "jwt_key.missing") {
		t.Fatalf("the report does not name the failing finding: %s", stdout.String())
	}
}

// A warning-level finding leaves the exit status alone.
func TestRunSucceedsWithWarningsOnly(t *testing.T) {
	env := map[string]string{
		"SECRET_ENCRYPTION_KEY": "encryption-key",
		"RUSTDESK_API_JWT_KEY":  "signing-key",
	}

	var stdout bytes.Buffer
	if err := Run(testOptions(t, &stdout, env)); err != nil {
		t.Fatalf("a warning failed the command: %v", err)
	}
}

// The doctor never opens a database, so it works without one and says that the
// schema was not read instead of implying a read failure.
func TestRunWorksWithoutADatabase(t *testing.T) {
	env := map[string]string{
		"RUSTDESK_API_JWT_KEY":  "signing-key",
		"SECRET_ENCRYPTION_KEY": "encryption-key",
	}

	var stdout bytes.Buffer
	options := testOptions(t, &stdout, env)
	options.jsonOutput = true
	if err := Run(options); err != nil {
		t.Fatalf("the doctor failed without a database: %v", err)
	}
	report := decodeReport(t, &stdout)
	if report.Schema.Known {
		t.Fatal("the schema is reported as known without a database reader")
	}
	found := false
	for _, check := range report.Deployment {
		if check.ID != "schema.unknown" {
			continue
		}
		found = true
		if !strings.Contains(check.Detail, "not read by this command") {
			t.Fatalf("schema.unknown detail = %q, want the honest text", check.Detail)
		}
	}
	if !found {
		t.Fatalf("no schema.unknown finding: %+v", report.Deployment)
	}
}

// On a host checkout the deployment directory is the project directory, and
// its .env supplies the presence of a setting the process environment lacks.
func TestRunHostModeReadsTheDeploymentEnvFile(t *testing.T) {
	deploymentDir := t.TempDir()
	const secretValue = "a-value-from-the-deployment-file"
	envFile := "SECRET_ENCRYPTION_KEY=" + secretValue + "\nHBBS_METRICS_PORT=21116\n"
	if err := os.WriteFile(filepath.Join(deploymentDir, ".env"), []byte(envFile), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	options := testOptions(t, &stdout, map[string]string{"RUSTDESK_API_JWT_KEY": "signing-key"})
	options.deploymentDir = deploymentDir
	options.stat = os.Stat
	options.jsonOutput = true
	if err := Run(options); err != nil {
		t.Fatalf("the doctor failed: %v", err)
	}
	if strings.Contains(stdout.String(), secretValue) {
		t.Fatalf("the report leaked a deployment value: %s", stdout.String())
	}
	report := decodeReport(t, &stdout)
	set := false
	for _, entry := range report.Environment {
		if entry.Name == "SECRET_ENCRYPTION_KEY" {
			set = entry.Set
		}
	}
	if !set {
		t.Fatal("SECRET_ENCRYPTION_KEY from the deployment .env was not reported as set")
	}
	// HBBS_METRICS_PORT from the file is the default HBBS port, so the
	// effective-port check sees the collision.
	if !hasFinding(report, "deployment.metrics_port_collision.hbbs_metrics_port") {
		t.Fatalf("the deployment .env metrics port was ignored: %+v", report.Deployment)
	}
	if hasFinding(report, "deployment.mount_missing") {
		t.Fatalf("an existing deployment directory was reported as missing: %+v", report.Deployment)
	}
}

// The process environment wins over the deployment .env file.
func TestRunHostModePrefersTheProcessEnvironment(t *testing.T) {
	deploymentDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(deploymentDir, ".env"), []byte("HBBS_METRICS_PORT=21116\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout bytes.Buffer
	options := testOptions(t, &stdout, map[string]string{"HBBS_METRICS_PORT": "21130"})
	options.deploymentDir = deploymentDir
	options.stat = os.Stat
	options.jsonOutput = true
	if err := Run(options); err != nil {
		t.Fatalf("the doctor failed: %v", err)
	}
	report := decodeReport(t, &stdout)
	if hasFinding(report, "deployment.metrics_port_collision.hbbs_metrics_port") {
		t.Fatalf("the deployment .env overrode the process environment: %+v", report.Deployment)
	}
}

// A deployment directory that does not exist is reported, whether it is the
// container mount or an explicit flag.
func TestRunFlagsAMissingDeploymentDirectory(t *testing.T) {
	var stdout bytes.Buffer
	options := testOptions(t, &stdout, nil)
	options.deploymentDir = filepath.Join(t.TempDir(), "missing")
	options.jsonOutput = true
	if err := Run(options); err != nil {
		t.Fatalf("the doctor failed: %v", err)
	}
	if !hasFinding(decodeReport(t, &stdout), "deployment.mount_missing") {
		t.Fatal("a missing deployment directory was not reported")
	}
}

// resolveDeploymentDir prefers the explicit flag, then the container mount,
// then the invocation directory.
func TestResolveDeploymentDir(t *testing.T) {
	exists := func(path string) func(string) (os.FileInfo, error) {
		return func(candidate string) (os.FileInfo, error) {
			if candidate == path {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		explicit string
		stat     func(string) (os.FileInfo, error)
		want     string
	}{
		{"explicit flag wins", "/srv/deployment", exists("/deployment"), "/srv/deployment"},
		{"container mount", "", exists("/deployment"), "/deployment"},
		{"host checkout", "", exists(""), cwd},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveDeploymentDir(tc.explicit, tc.stat); got != tc.want {
				t.Fatalf("resolveDeploymentDir = %q, want %q", got, tc.want)
			}
		})
	}
}

// The update check uses the injected fetcher and, as the documented contract
// says, prints only the release check instead of the report.
func TestRunChecksThePublishedReleaseWithTheInjectedFetcher(t *testing.T) {
	var stdout bytes.Buffer
	options := testOptions(t, &stdout, map[string]string{
		"RUSTDESK_API_JWT_KEY":  "signing-key",
		"SECRET_ENCRYPTION_KEY": "encryption-key",
	})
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
			"database": {"schema_version": 312, "irreversible_migrations": []},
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
	if strings.Contains(stdout.String(), "DeskForge upgrade and configuration report") {
		t.Fatalf("--check-update printed the report too: %s", stdout.String())
	}
}

// An unreachable manifest is an unavailable result, not a failed command.
func TestRunCheckUpdateReportsAnUnavailableManifest(t *testing.T) {
	var stdout bytes.Buffer
	options := testOptions(t, &stdout, nil)
	options.checkUpdate = true
	options.fetcher = func(context.Context, string) ([]byte, error) {
		return nil, errors.New("dial tcp: network is unreachable")
	}
	if err := Run(options); err != nil {
		t.Fatalf("an unreachable manifest failed the command: %v", err)
	}
	if !strings.Contains(stdout.String(), service.UpdateCheckUnavailable) {
		t.Fatalf("output = %q, want an unavailable check", stdout.String())
	}
}
