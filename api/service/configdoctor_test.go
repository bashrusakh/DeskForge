package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

// doctorTestOptions builds a doctor with injected dependencies so the report
// never depends on the process environment or the filesystem.
func doctorTestOptions(t *testing.T, env map[string]string, cfg config.Config) DoctorOptions {
	t.Helper()
	if cfg.Rustdesk.WsProxy == nil {
		disabled := false
		cfg.Rustdesk.WsProxy = &disabled
	}
	// The build identity is read from the resources directory. The service
	// package's tests run one directory below it.
	previousResources := global.Config.Gin.ResourcesPath
	global.Config.Gin.ResourcesPath = "../resources"
	t.Cleanup(func() { global.Config.Gin.ResourcesPath = previousResources })
	return DoctorOptions{
		Config:                        &cfg,
		Getenv:                        func(name string) string { return env[name] },
		Stat:                          func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
		InternalPort:                  func() (int, error) { return config.DefaultInternalPort, nil },
		RelayPort:                     func(int) (int, error) { return 21117, nil },
		SecretEncryptionKeyConfigured: func() bool { return true },
	}
}

// doctorFinding finds one finding by its stable identifier.
func doctorFinding(report *DoctorReport, id string) (DoctorCheck, bool) {
	for _, check := range append(append([]DoctorCheck{}, report.Features...), report.Deployment...) {
		if check.ID == id {
			return check, true
		}
	}
	return DoctorCheck{}, false
}

// A healthy deployment still reports the informational findings, but no
// error-level one.
func TestDoctorReportHasNoErrorFindingOnAHealthyDeployment(t *testing.T) {
	cfg := config.Config{
		App:     config.App{WebClient: 1, RequireAdminMFA: true},
		Admin:   config.Admin{IdServerPort: 21116, RelayServerPort: 21117},
		Jwt:     config.Jwt{Key: "a-signing-key"},
		Backup:  config.Backup{Enabled: true},
		Storage: config.Storage{Type: config.StorageTypeLocal, Local: config.StorageLocal{Root: config.DefaultStorageLocalRoot}},
	}
	env := map[string]string{
		"HBBR_PORT":         "21117",
		"HBBS_METRICS_PORT": "21130",
		"STUN":              "Y",
	}
	doctor := NewDoctor(doctorTestOptions(t, env, cfg))
	report := doctor.Report()

	if report.Summary.Errors != 0 {
		t.Fatalf("errors = %d, want 0: %+v", report.Summary.Errors, report.Features)
	}
	if report.Build.Version == "" {
		t.Fatal("build.version is empty")
	}
	if report.Schema.Expected != CompiledSchemaVersion() {
		t.Fatalf("schema.expected = %d, want %d", report.Schema.Expected, CompiledSchemaVersion())
	}
	if report.Schema.Known {
		t.Fatal("schema.current_known = true without a database reader")
	}
}

// The report never carries an environment value: only the presence of a
// setting is reported.
func TestDoctorReportNeverExposesEnvironmentValues(t *testing.T) {
	const secretValue = "super-secret-value"
	env := map[string]string{
		"SECRET_ENCRYPTION_KEY":              secretValue,
		"RUSTDESK_API_JWT_KEY":               secretValue,
		"RUSTDESK_API_STORAGE_S3_SECRET_KEY": secretValue,
	}
	cfg := config.Config{
		App: config.App{WebClient: 1, RequireAdminMFA: true},
		Jwt: config.Jwt{Key: "a-signing-key"},
	}
	doctor := NewDoctor(doctorTestOptions(t, env, cfg))
	report := doctor.Report()

	rendered, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rendered), secretValue) {
		t.Fatalf("report leaked an environment value: %s", rendered)
	}
	for _, entry := range report.Environment {
		if !entry.Set && env[entry.Name] != "" {
			t.Fatalf("environment entry %s was not reported as set", entry.Name)
		}
	}
}

// A missing JWT key is an error-level finding: HBBS refuses every session
// token without it.
func TestDoctorReportFlagsAnEmptyJWTSigningKey(t *testing.T) {
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}}
	doctor := NewDoctor(doctorTestOptions(t, nil, cfg))
	report := doctor.Report()

	check, ok := doctorFinding(report, "jwt_key.missing")
	if !ok {
		t.Fatal("jwt_key.missing finding is missing")
	}
	if check.Severity != DoctorSeverityError {
		t.Fatalf("severity = %q, want %q", check.Severity, DoctorSeverityError)
	}
	if report.Summary.Errors != 1 {
		t.Fatalf("errors = %d, want 1", report.Summary.Errors)
	}
}

// doctorFindings returns every finding with the given identifier.
func doctorFindings(report *DoctorReport, id string) []DoctorCheck {
	var found []DoctorCheck
	for _, check := range append(append([]DoctorCheck{}, report.Features...), report.Deployment...) {
		if check.ID == id {
			found = append(found, check)
		}
	}
	return found
}

// doctorCollisions returns the metrics-port collision findings: a listener
// collision or a shared exporter port.
func doctorCollisions(report *DoctorReport) []DoctorCheck {
	var found []DoctorCheck
	for _, check := range append(append([]DoctorCheck{}, report.Features...), report.Deployment...) {
		if strings.HasPrefix(check.ID, "deployment.metrics_port_collision") || check.ID == "deployment.metrics_port_shared" {
			found = append(found, check)
		}
	}
	return found
}

// A metrics exporter must not reuse a listener port of the deployment or the
// other exporter's port. The listener set is resolved from the effective
// configuration, so moving a default port frees it and moving a listener
// reserves its new port.
func TestDoctorReportPortCollisions(t *testing.T) {
	cases := []struct {
		name         string
		hbbsMetrics  string
		hbbrMetrics  string
		hbbsPort     string
		relayPort    int
		relayInvalid bool
		domain       string
		apiAddr      string
		internalPort int
		want         bool
		wantTitle    string
	}{
		// Default listener ports.
		{name: "default HBBS ID port", hbbsMetrics: "21116", want: true, wantTitle: "listener"},
		{name: "default HBBS NAT-test port", hbbsMetrics: "21115", want: true, wantTitle: "listener"},
		{name: "default HBBS WebSocket port", hbbsMetrics: "21118", want: true, wantTitle: "listener"},
		{name: "default HBBR relay port", hbbrMetrics: "21117", want: true, wantTitle: "listener"},
		{name: "default HBBR WebSocket port", hbbrMetrics: "21119", want: true, wantTitle: "listener"},
		{name: "default API HTTP port", hbbsMetrics: "21114", want: true, wantTitle: "listener"},
		{name: "default internal policy port", hbbsMetrics: "21120", want: true, wantTitle: "listener"},
		{name: "unused port", hbbsMetrics: "21130", want: false},
		// Moved listener ports.
		{name: "moved HBBS port collides", hbbsPort: "21130", hbbsMetrics: "21130", want: true, wantTitle: "listener"},
		{name: "moved HBBS port frees the default", hbbsPort: "21130", hbbsMetrics: "21116", want: false},
		{name: "moved HBBS NAT-test port", hbbsPort: "21130", hbbsMetrics: "21129", want: true, wantTitle: "listener"},
		{name: "moved HBBS WebSocket port", hbbsPort: "21130", hbbsMetrics: "21132", want: true, wantTitle: "listener"},
		{name: "moved HBBR port collides", relayPort: 21131, hbbrMetrics: "21131", want: true, wantTitle: "listener"},
		{name: "moved HBBR port frees the default", relayPort: 21131, hbbrMetrics: "21117", want: false},
		{name: "moved HBBR WebSocket port", relayPort: 21131, hbbrMetrics: "21133", want: true, wantTitle: "listener"},
		{name: "moved API HTTP port collides", apiAddr: "127.0.0.1:21140", hbbsMetrics: "21140", want: true, wantTitle: "listener"},
		{name: "moved API HTTP port frees the default", apiAddr: "127.0.0.1:21140", hbbsMetrics: "21114", want: false},
		{name: "moved internal policy port collides", internalPort: 21141, hbbsMetrics: "21141", want: true, wantTitle: "listener"},
		{name: "moved internal policy port frees the default", internalPort: 21141, hbbsMetrics: "21120", want: false},
		{name: "invalid HBBS port contributes no listener", hbbsPort: "not-a-port", hbbsMetrics: "21116", want: false},
		{name: "invalid HBBR port contributes no listener", relayInvalid: true, hbbrMetrics: "21117", want: false},
		{name: "standalone HTTPS listens on 443", domain: "desk.example.org", hbbsMetrics: "443", want: true, wantTitle: "listener"},
		{name: "standalone HTTPS frees gin.api-addr", domain: "desk.example.org", hbbsMetrics: "21114", want: false},
		// Metrics exporters against each other.
		{name: "both exporters share a port", hbbsMetrics: "21130", hbbrMetrics: "21130", want: true, wantTitle: "same port"},
		{name: "invalid equal metrics ports do not collide", hbbsMetrics: "not-a-port", hbbrMetrics: "not-a-port", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{}
			if tc.hbbsMetrics != "" {
				env["HBBS_METRICS_PORT"] = tc.hbbsMetrics
			}
			if tc.hbbrMetrics != "" {
				env["HBBR_METRICS_PORT"] = tc.hbbrMetrics
			}
			if tc.hbbsPort != "" {
				env["HBBS_PORT"] = tc.hbbsPort
			}
			if tc.domain != "" {
				env["DESKFORGE_DOMAIN"] = tc.domain
			}
			cfg := config.Config{
				App:   config.App{WebClient: 1, RequireAdminMFA: true},
				Admin: config.Admin{IdServerPort: 21116, RelayServerPort: 21117},
				Gin:   config.Gin{ApiAddr: "0.0.0.0:21114"},
				Jwt:   config.Jwt{Key: "k"},
			}
			if tc.apiAddr != "" {
				cfg.Gin.ApiAddr = tc.apiAddr
			}
			options := doctorTestOptions(t, env, cfg)
			relayPort := tc.relayPort
			if relayPort == 0 {
				relayPort = 21117
			}
			options.RelayPort = func(int) (int, error) {
				if tc.relayInvalid {
					return relayPort, errors.New("HBBR_PORT must be a TCP port in 1..65535")
				}
				return relayPort, nil
			}
			if tc.internalPort != 0 {
				port := tc.internalPort
				options.InternalPort = func() (int, error) { return port, nil }
			}
			collisions := doctorCollisions(NewDoctor(options).Report())
			if !tc.want {
				if len(collisions) != 0 {
					t.Fatalf("unexpected collision findings: %+v", collisions)
				}
				return
			}
			if len(collisions) == 0 {
				t.Fatal("no collision finding")
			}
			if tc.wantTitle == "" {
				return
			}
			for _, check := range collisions {
				if strings.Contains(check.Title, tc.wantTitle) {
					return
				}
			}
			t.Fatalf("no collision title contains %q: %+v", tc.wantTitle, collisions)
		})
	}
}

// An invalid internal policy port is a startup error for the API and a
// fail-closed condition for HBBS.
func TestDoctorReportFlagsAnInvalidInternalPort(t *testing.T) {
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	options := doctorTestOptions(t, nil, cfg)
	options.InternalPort = func() (int, error) {
		return 0, errors.New("RUSTDESK_API_ADMIN_INTERNAL_PORT must be a TCP port in 1..65535")
	}
	report := NewDoctor(options).Report()

	check, ok := doctorFinding(report, "deployment.internal_port_invalid")
	if !ok {
		t.Fatalf("no internal port finding: %+v", report.Deployment)
	}
	if check.Severity != DoctorSeverityError {
		t.Fatalf("severity = %q, want %q", check.Severity, DoctorSeverityError)
	}
}

// Without the deployment mount the backup archive contains neither .env nor
// the Compose files.
func TestDoctorReportFlagsTheMissingDeploymentMount(t *testing.T) {
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	report := NewDoctor(doctorTestOptions(t, nil, cfg)).Report()

	check, ok := doctorFinding(report, "deployment.mount_missing")
	if !ok {
		t.Fatalf("no deployment mount finding: %+v", report.Deployment)
	}
	if check.Severity != DoctorSeverityWarning {
		t.Fatalf("severity = %q, want %q", check.Severity, DoctorSeverityWarning)
	}
}

// The local artifact root is covered by the archive, including a custom
// path; S3 remains external and is reported with its explicit backup advice.
func TestDoctorReportArtifactStorageBackupCoverage(t *testing.T) {
	cfg := config.Config{
		App:     config.App{WebClient: 1, RequireAdminMFA: true},
		Jwt:     config.Jwt{Key: "k"},
		Storage: config.Storage{S3: config.StorageS3{Bucket: "artifacts"}},
	}
	s3Report := NewDoctor(doctorTestOptions(t, nil, cfg)).Report()
	s3, ok := doctorFinding(s3Report, "storage.s3")
	if !ok {
		t.Fatalf("no S3 storage finding: %+v", s3Report.Features)
	}
	if !strings.Contains(s3.Hint, "separately") || !strings.Contains(s3.Hint, "scratch") {
		t.Fatalf("S3 finding does not state the external-storage exclusion: %+v", s3)
	}
	if _, ok := doctorFinding(s3Report, "storage.backup_coverage"); ok {
		t.Fatalf("the S3 backup advice is duplicated: %+v", s3Report.Features)
	}

	cfg.Storage = config.Storage{Type: config.StorageTypeLocal, Local: config.StorageLocal{Root: "/srv/custom-artifacts"}}
	localReport := NewDoctor(doctorTestOptions(t, nil, cfg)).Report()
	local, ok := doctorFinding(localReport, "storage.local")
	if !ok {
		t.Fatalf("no local storage finding: %+v", localReport.Features)
	}
	if !strings.Contains(local.Detail, "/srv/custom-artifacts") || !strings.Contains(local.Hint, "archive includes it") {
		t.Fatalf("local storage finding does not state custom-root archive coverage: %+v", local)
	}
	if _, ok := doctorFinding(localReport, "storage.backup_coverage"); ok {
		t.Fatalf("a custom local root is still reported as uncovered: %+v", localReport.Features)
	}
}

// A database behind the expected schema means the next startup migrates it.
func TestDoctorReportFlagsAPendingSchemaMigration(t *testing.T) {
	previous := CompiledSchemaVersion()
	SetCompiledSchemaVersion(312)
	t.Cleanup(func() { SetCompiledSchemaVersion(previous) })

	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	options := doctorTestOptions(t, nil, cfg)
	options.SchemaVersion = func() (int, error) { return 1, nil }
	report := NewDoctor(options).Report()

	check, ok := doctorFinding(report, "schema.pending")
	if !ok {
		t.Fatalf("no pending schema finding: %+v", report.Deployment)
	}
	if !strings.Contains(check.Detail, "records schema 1") {
		t.Fatalf("detail = %q, want the recorded version", check.Detail)
	}
}

// A database ahead of the build means an older binary would run against a
// schema it does not know.
func TestDoctorReportFlagsADatabaseAheadOfTheBuild(t *testing.T) {
	previous := CompiledSchemaVersion()
	SetCompiledSchemaVersion(312)
	t.Cleanup(func() { SetCompiledSchemaVersion(previous) })

	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	options := doctorTestOptions(t, nil, cfg)
	options.SchemaVersion = func() (int, error) { return 313, nil }
	report := NewDoctor(options).Report()

	check, ok := doctorFinding(report, "schema.ahead")
	if !ok {
		t.Fatalf("no ahead schema finding: %+v", report.Deployment)
	}
	if check.Severity != DoctorSeverityError {
		t.Fatalf("severity = %q, want %q", check.Severity, DoctorSeverityError)
	}
	if _, ok := doctorFinding(report, "schema.pending"); ok {
		t.Fatal("an ahead database was reported as pending")
	}
}

// The STUN setting follows the native parser: Y enables, N/empty disables and
// any other value stops the server.
func TestDoctorReportClassifiesSTUNLikeTheServer(t *testing.T) {
	cases := []struct {
		value   string
		enabled bool
		invalid bool
	}{
		{"", false, false},
		{"N", false, false},
		{"n", false, false},
		{"Y", true, false},
		{"y", true, false},
		{"true", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			env := map[string]string{}
			if tc.value != "" {
				env["STUN"] = tc.value
			}
			cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
			report := NewDoctor(doctorTestOptions(t, env, cfg)).Report()
			_, disabled := doctorFinding(report, "stun.disabled")
			_, invalid := doctorFinding(report, "stun.invalid")
			switch {
			case tc.invalid:
				if !invalid || disabled {
					t.Fatalf("STUN=%q: invalid = %v, disabled = %v", tc.value, invalid, disabled)
				}
			case tc.enabled:
				if invalid || disabled {
					t.Fatalf("STUN=%q: invalid = %v, disabled = %v", tc.value, invalid, disabled)
				}
			default:
				if invalid || !disabled {
					t.Fatalf("STUN=%q: invalid = %v, disabled = %v", tc.value, invalid, disabled)
				}
			}
		})
	}
}

// Two findings never share an id: the id carries the setting or subject it is
// about.
func TestDoctorReportKeepsFindingIDsUnique(t *testing.T) {
	env := map[string]string{
		"HBBS_METRICS_PORT": "21116",
		"HBBR_METRICS_PORT": "21116",
	}
	cfg := config.Config{
		App:   config.App{WebClient: 1, RequireAdminMFA: true},
		Admin: config.Admin{IdServerPort: 70000, RelayServerPort: 70001},
		Gin:   config.Gin{ApiAddr: "0.0.0.0:21114"},
		Jwt:   config.Jwt{Key: "k"},
	}
	report := NewDoctor(doctorTestOptions(t, env, cfg)).Report()
	seen := map[string]bool{}
	for _, check := range append(append([]DoctorCheck{}, report.Features...), report.Deployment...) {
		if seen[check.ID] {
			t.Fatalf("duplicate finding id %q: %+v", check.ID, report.Deployment)
		}
		seen[check.ID] = true
	}
	if len(doctorFindings(report, "deployment.metrics_port_shared")) != 1 {
		t.Fatalf("shared metrics port not reported: %+v", report.Deployment)
	}
}

// An unusable HBBS port or API address is an error finding, not a silently
// dropped listener.
func TestDoctorReportFlagsInvalidListenerSettings(t *testing.T) {
	env := map[string]string{"HBBS_PORT": "not-a-port"}
	cfg := config.Config{
		App: config.App{WebClient: 1, RequireAdminMFA: true},
		Gin: config.Gin{ApiAddr: "not-an-address"},
		Jwt: config.Jwt{Key: "k"},
	}
	report := NewDoctor(doctorTestOptions(t, env, cfg)).Report()

	for _, id := range []string{"deployment.hbbs_port_invalid", "deployment.api_addr_invalid"} {
		check, ok := doctorFinding(report, id)
		if !ok {
			t.Fatalf("missing finding %s: %+v", id, report.Deployment)
		}
		if check.Severity != DoctorSeverityError {
			t.Fatalf("finding %s severity = %q, want %q", id, check.Severity, DoctorSeverityError)
		}
	}
}

// The warning codes of the license owner drive the rendered detail.
func TestLicenseWarningDetailUsesTheProducerCodes(t *testing.T) {
	if got := licenseWarningDetail(LicenseWarning{Code: "license_expiring", DaysLeft: 7}); got != "the license expires in 7 day(s)" {
		t.Fatalf("expiring detail = %q", got)
	}
	if got := licenseWarningDetail(LicenseWarning{Code: "license_grace", DaysLeft: 3}); got != "the license is in its grace period with 3 day(s) left" {
		t.Fatalf("grace detail = %q", got)
	}
}

// Every tracked setting must stay a real template setting, so a rename cannot
// leave the doctor stale.
func TestDoctorTrackedSettingsExistInTheTemplate(t *testing.T) {
	template, err := os.ReadFile("../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, line := range strings.Split(string(template), "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "#")
		if name, _, ok := strings.Cut(line, "="); ok {
			declared[name] = true
		}
	}
	for _, setting := range doctorEnvSettings {
		if !declared[setting.Name] {
			t.Fatalf("doctor tracks %s, which .env.example does not declare", setting.Name)
		}
	}
}

// Only the irreversible migrations this server has not applied are listed;
// without a schema reader every migration of the release is listed with a note.
func TestDoctorUpdateCheckListsOnlyUnappliedIrreversibleMigrations(t *testing.T) {
	const manifest = `{
		"manifest_version": 1,
		"release": {"tag": "v9.9.9", "version": "9.9.9", "commit": "1111111111111111111111111111111111111111", "channel": "stable"},
		"database": {"schema_version": 312, "irreversible_migrations": [
			{"version": 309, "summary": "applied"},
			{"version": 311, "summary": "pending"},
			{"version": 312, "summary": "pending too"}
		]},
		"env_schema": [], "compose": {}, "advisories": []
	}`
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	fetcher := func(context.Context, string) ([]byte, error) { return []byte(manifest), nil }

	known := doctorTestOptions(t, nil, cfg)
	known.Fetcher = fetcher
	known.SchemaVersion = func() (int, error) { return 310, nil }
	result, err := NewDoctor(known).CheckUpdate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.IrreversibleMigrations) != 2 ||
		result.IrreversibleMigrations[0].Version != 311 || result.IrreversibleMigrations[1].Version != 312 {
		t.Fatalf("migrations = %+v, want only 311 and 312", result.IrreversibleMigrations)
	}
	if result.Message != "" {
		t.Fatalf("unexpected note: %q", result.Message)
	}

	unknown := doctorTestOptions(t, nil, cfg)
	unknown.Fetcher = fetcher
	result, err = NewDoctor(unknown).CheckUpdate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.IrreversibleMigrations) != 3 {
		t.Fatalf("migrations = %+v, want every migration when the schema is unknown", result.IrreversibleMigrations)
	}
	if result.Message == "" {
		t.Fatal("no note for an unknown schema version")
	}
}

func TestDoctorReportOrgAdminMFAPolicy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		orgEnabled   bool
		policy       bool
		key          bool
		wantDisabled bool
		wantKey      bool
	}{
		{"flag off", false, false, true, false, false},
		{"enabled policy off", true, false, true, true, false},
		{"enabled policy on", true, true, true, false, false},
		{"enabled key missing", true, true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{
				App: config.App{WebClient: 1, RequireAdminMFA: true, OrganizationsEnabled: tc.orgEnabled, RequireOrgAdminMFA: tc.policy},
				Jwt: config.Jwt{Key: "k"},
			}
			options := doctorTestOptions(t, nil, cfg)
			options.SecretEncryptionKeyConfigured = func() bool { return tc.key }
			report := NewDoctor(options).Report()
			disabled, hasDisabled := doctorFinding(report, "org_mfa.disabled")
			keyFinding, hasKey := doctorFinding(report, "org_mfa.encryption_key_missing")
			if hasDisabled != tc.wantDisabled || hasKey != tc.wantKey {
				t.Fatalf("org MFA findings disabled=%v key=%v, want %v/%v: %+v",
					hasDisabled, hasKey, tc.wantDisabled, tc.wantKey, report.Features)
			}
			if hasDisabled {
				if disabled.Severity != DoctorSeverityWarning || !strings.Contains(disabled.Hint, "RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA=true") {
					t.Fatalf("org MFA disabled finding = %+v", disabled)
				}
			}
			if hasKey && keyFinding.Severity != DoctorSeverityWarning {
				t.Fatalf("org MFA key finding = %+v", keyFinding)
			}
			foundEnv := false
			for _, entry := range report.Environment {
				if entry.Name == "RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA" {
					foundEnv = true
				}
			}
			if !foundEnv {
				t.Fatal("doctor environment report omitted RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA")
			}
		})
	}

	cfg := config.Config{
		App: config.App{WebClient: 1, RequireAdminMFA: true, OrganizationsEnabled: true},
		Jwt: config.Jwt{Key: "k"},
	}
	options := doctorTestOptions(t, nil, cfg)
	previousConfig, previousGlobal := Config, global.Config
	t.Cleanup(func() { Config, global.Config = previousConfig, previousGlobal })
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.ProductSetting{}); err != nil {
		t.Fatal(err)
	}
	baseline := config.Config{App: config.App{OrganizationsEnabled: true}}
	settings := NewProductSettings(db, baseline, func(string) string { return "" })
	applied := baseline
	if err := settings.Apply(&applied); err != nil {
		t.Fatal(err)
	}
	global.Config = cfg
	global.Config.Gin.ResourcesPath = previousGlobal.Gin.ResourcesPath
	Config = &global.Config
	options.ProductSettings = settings
	report := NewDoctor(options).Report()
	check, ok := doctorFinding(report, "org_mfa.disabled")
	if !ok || check.Source != "default" {
		t.Fatalf("org MFA finding source = %+v ok=%v", check, ok)
	}
}

// The disabled optional features report the environment hint.
func TestDoctorReportDescribesDisabledFeatures(t *testing.T) {
	cfg := config.Config{
		App: config.App{WebClient: 0, RequireAdminMFA: false},
		Jwt: config.Jwt{Key: "k"},
	}
	report := NewDoctor(doctorTestOptions(t, nil, cfg)).Report()

	for id, hint := range map[string]string{
		"backup.disabled":     "RUSTDESK_API_BACKUP_ENABLED=true",
		"web_client.disabled": "RUSTDESK_API_APP_WEB_CLIENT=1",
		"gateway.disabled":    "DESKFORGE_WS_PROXY=1",
		"mfa.disabled":        "RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true",
		"metrics.disabled":    "HBBS_METRICS_PORT",
		"stun.disabled":       "STUN=Y",
	} {
		check, ok := doctorFinding(report, id)
		if !ok {
			t.Fatalf("missing finding %s: %+v", id, report.Features)
		}
		if !strings.Contains(check.Hint, hint) {
			t.Fatalf("finding %s hint = %q, want it to name %q", id, check.Hint, hint)
		}
	}
}

// An invalid metrics port is a startup error for the native server. The
// report names the setting without echoing the value.
func TestDoctorReportFlagsAnInvalidMetricsPort(t *testing.T) {
	const invalidValue = "not-a-port"
	env := map[string]string{"HBBS_METRICS_PORT": invalidValue}
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	report := NewDoctor(doctorTestOptions(t, env, cfg)).Report()

	check, ok := doctorFinding(report, "deployment.metrics_port_invalid.hbbs_metrics_port")
	if !ok {
		t.Fatalf("no metrics port finding: %+v", report.Deployment)
	}
	if check.Severity != DoctorSeverityError {
		t.Fatalf("severity = %q, want %q", check.Severity, DoctorSeverityError)
	}
	rendered, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rendered), invalidValue) {
		t.Fatalf("the report echoed the invalid setting value: %s", rendered)
	}
}

// The doctor is offline unless a manifest fetcher is injected, and the update
// check is the only path that would reach the network.
func TestDoctorUpdateCheckRequiresAnInjectedFetcher(t *testing.T) {
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	doctor := NewDoctor(doctorTestOptions(t, nil, cfg))

	if _, err := doctor.CheckUpdate(context.Background()); err == nil {
		t.Fatal("the update check ran without a manifest fetcher")
	}
}

// The update check reports the published release and never the manifest body.
func TestDoctorUpdateCheckUsesTheInjectedFetcher(t *testing.T) {
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	options := doctorTestOptions(t, nil, cfg)
	options.Fetcher = func(context.Context, string) ([]byte, error) {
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
	result, err := NewDoctor(options).CheckUpdate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != UpdateCheckAvailable || !result.Available {
		t.Fatalf("result = %+v, want an available update", result)
	}
	if result.ReleaseNotesURL != "https://github.com/bashrusakh/DeskForge/releases/tag/v9.9.9" {
		t.Fatalf("release notes url = %q", result.ReleaseNotesURL)
	}
}

// An unreachable manifest is an unavailable check, not a failure.
func TestDoctorUpdateCheckReportsAnUnavailableManifest(t *testing.T) {
	cfg := config.Config{App: config.App{WebClient: 1, RequireAdminMFA: true}, Jwt: config.Jwt{Key: "k"}}
	options := doctorTestOptions(t, nil, cfg)
	options.Fetcher = func(context.Context, string) ([]byte, error) {
		return nil, errors.New("dial tcp: network is unreachable")
	}
	result, err := NewDoctor(options).CheckUpdate(context.Background())
	if err != nil {
		t.Fatalf("an unreachable manifest must not fail the check: %v", err)
	}
	if result.Status != UpdateCheckUnavailable {
		t.Fatalf("status = %q, want %q", result.Status, UpdateCheckUnavailable)
	}
	if result.Available {
		t.Fatal("an unavailable manifest must not report an available update")
	}
}
