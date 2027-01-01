package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

// compiledSchemaVersion is the database schema version this binary expects.
// The migration owner (api/cmd/apimain.go) publishes it: the version has
// exactly one literal owner, and the doctor report reads it through this
// accessor instead of duplicating the number.
var compiledSchemaVersion atomic.Int64

// SetCompiledSchemaVersion publishes the schema version this binary expects.
func SetCompiledSchemaVersion(version int) {
	compiledSchemaVersion.Store(int64(version))
}

// CompiledSchemaVersion reports the schema version this binary expects, or 0
// when the migration owner did not publish one.
func CompiledSchemaVersion() int {
	return int(compiledSchemaVersion.Load())
}

// DoctorSeverity classifies one finding of the doctor report.
const (
	// DoctorSeverityInfo marks a state an operator may want to know about.
	DoctorSeverityInfo = "info"
	// DoctorSeverityWarning marks a state that is likely wrong or risky.
	DoctorSeverityWarning = "warning"
	// DoctorSeverityError marks a state that breaks the deployment.
	DoctorSeverityError = "error"
)

// DoctorCheck is one finding of the doctor report. The identifier is stable
// so a caller can act on a specific finding without matching its text.
type DoctorCheck struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	Hint     string `json:"hint,omitempty"`
	// Source names where the effective value came from: deployment, env,
	// override or default. It is empty for a finding that does not describe
	// a single setting.
	Source string `json:"source,omitempty"`
}

// DoctorBuild is the identity of the running build.
type DoctorBuild struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Beta    bool   `json:"beta"`
	Uptime  string `json:"uptime,omitempty"`
}

// DoctorSchema is the schema state of the running server: the version this
// build expects and the version the database records.
type DoctorSchema struct {
	Expected int  `json:"expected"`
	Current  int  `json:"current"`
	Known    bool `json:"current_known"`
}

// DoctorEnvState is the presence of one operator environment setting. Only
// presence is reported: a value is never read, logged or returned.
type DoctorEnvState struct {
	Name string `json:"name"`
	// Purpose states what the setting is for, so the report explains itself
	// without an operator opening the environment template.
	Purpose string `json:"purpose"`
	Set     bool   `json:"set"`
}

// DoctorSummary counts the findings of one report by severity.
type DoctorSummary struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
	Infos    int `json:"infos"`
}

// DoctorReport is the read-only upgrade and configuration report. It never
// contains a secret value and it never changes the configuration.
type DoctorReport struct {
	GeneratedAt string           `json:"generated_at"`
	Build       DoctorBuild      `json:"build"`
	Schema      DoctorSchema     `json:"schema"`
	Environment []DoctorEnvState `json:"environment"`
	Features    []DoctorCheck    `json:"features"`
	Deployment  []DoctorCheck    `json:"deployment"`
	Summary     DoctorSummary    `json:"summary"`
}

// doctorEnvSetting is one tracked operator environment setting.
type doctorEnvSetting struct {
	Name    string
	Purpose string
}

// doctorEnvSettings are the operator environment settings the report tracks.
// Only presence is reported. A secret setting is listed like any other: an
// operator needs to know that it is missing, never what it contains.
var doctorEnvSettings = []doctorEnvSetting{
	{Name: "SECRET_ENCRYPTION_KEY", Purpose: "encrypts stored credentials at rest"},
	{Name: "RUSTDESK_API_JWT_KEY", Purpose: "signs and verifies API sessions"},
	{Name: "RUSTDESK_API_BACKUP_ENABLED", Purpose: "enables the administrator backup export"},
	{Name: "RUSTDESK_API_STORAGE_TYPE", Purpose: "selects the artifact storage backend"},
	{Name: "RUSTDESK_API_STORAGE_LOCAL_ROOT", Purpose: "roots the local artifact storage backend"},
	{Name: "RUSTDESK_API_STORAGE_S3_BUCKET", Purpose: "names the S3 bucket for build artifacts"},
	{Name: "RUSTDESK_API_STORAGE_S3_ACCESS_KEY", Purpose: "authenticates the S3 artifact store"},
	{Name: "RUSTDESK_API_STORAGE_S3_SECRET_KEY", Purpose: "authenticates the S3 artifact store"},
	{Name: "RUSTDESK_API_LICENSE_PUBLIC_KEYS", Purpose: "verifies the offline license file"},
	{Name: "RUSTDESK_API_ADMIN_INTERNAL_PORT", Purpose: "hosts the loopback policy channel"},
	{Name: "RUSTDESK_API_ADMIN_RELAY_SERVER_PORT", Purpose: "falls back to the local relay port"},
	{Name: "HBBR_PORT", Purpose: "owns the local relay port"},
	{Name: "HBBS_PORT", Purpose: "owns the ID server port"},
	{Name: "HBBS_METRICS_PORT", Purpose: "publishes the HBBS metrics endpoint"},
	{Name: "HBBR_METRICS_PORT", Purpose: "publishes the HBBR metrics endpoint"},
	{Name: "STUN", Purpose: "enables the built-in STUN responder"},
	{Name: "MUST_LOGIN", Purpose: "requires a login for every client"},
	{Name: "DESKFORGE_DOMAIN", Purpose: "enables the standalone HTTPS deployment"},
	{Name: "DESKFORGE_WS_PROXY", Purpose: "enables the same-origin WebSocket gateway"},
	{Name: "RUSTDESK_API_APP_WEB_CLIENT", Purpose: "enables the browser client"},
	{Name: "RUSTDESK_API_APP_REQUIRE_ADMIN_MFA", Purpose: "requires two-factor authentication for administrators"},
	{Name: "RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA", Purpose: "requires two-factor authentication for organization administrators"},
}

// hbbsPortEnv is the launcher setting that owns HBBS's base port. HBBS derives
// its NAT-test/command listener and WebSocket endpoint from it.
const hbbsPortEnv = "HBBS_PORT"

// DoctorOptions are the inputs of one doctor report and update check. Every
// dependency is explicit so the same service serves the API process and the
// offline CLI.
type DoctorOptions struct {
	// Config is the effective deployment configuration.
	Config *config.Config
	// Getenv reads the operator environment. Only presence is used.
	Getenv func(string) string
	// DeploymentDir is the deployment directory whose presence the report
	// checks. An empty value selects the bundled /deployment mount.
	DeploymentDir string
	// App reports the running build identity.
	App *AppService
	// ProductSettings is the effective product configuration owner. A nil
	// owner means the effective configuration is the deployment fallback.
	ProductSettings *ProductSettings
	// License is the commercial state owner. A nil owner means the
	// commercial layer is unavailable.
	License *LicenseService
	// SchemaVersion reports the schema version recorded in the database. It
	// is optional: a run without a database reports an unknown current
	// version instead of failing.
	SchemaVersion func() (int, error)
	// Stat reports whether a filesystem path exists.
	Stat func(string) (os.FileInfo, error)
	// InternalPort resolves the loopback policy port.
	InternalPort func() (int, error)
	// RelayPort resolves the local relay port from the configured fallback.
	RelayPort func(configured int) (int, error)
	// SecretEncryptionKeyConfigured reports whether the secret encryption key
	// is configured. Only its presence is ever reported.
	SecretEncryptionKeyConfigured func() bool
	// Fetcher reads the published release manifest. A nil fetcher leaves the
	// doctor offline: the update check then reports that it is unavailable.
	Fetcher ReleaseManifestFetcher
}

// Doctor produces the read-only upgrade and configuration report. It never
// writes a file, never mutates the configuration and never contacts the
// network unless an update check is explicitly requested.
type Doctor struct {
	cfg           *config.Config
	getenv        func(string) string
	deploymentDir string
	app           *AppService
	product       *ProductSettings
	license       *LicenseService
	schema        func() (int, error)
	stat          func(string) (os.FileInfo, error)
	internal      func() (int, error)
	relay         func(int) (int, error)
	secretKey     func() bool
	fetcher       ReleaseManifestFetcher
}

// NewDoctor builds a doctor from its explicit dependencies.
func NewDoctor(opts DoctorOptions) *Doctor {
	d := &Doctor{
		cfg:           opts.Config,
		getenv:        opts.Getenv,
		deploymentDir: opts.DeploymentDir,
		app:           opts.App,
		product:       opts.ProductSettings,
		license:       opts.License,
		schema:        opts.SchemaVersion,
		stat:          opts.Stat,
		internal:      opts.InternalPort,
		relay:         opts.RelayPort,
		secretKey:     opts.SecretEncryptionKeyConfigured,
		fetcher:       opts.Fetcher,
	}
	if d.cfg == nil {
		d.cfg = &config.Config{}
	}
	if d.getenv == nil {
		d.getenv = os.Getenv
	}
	if d.deploymentDir == "" {
		d.deploymentDir = BackupDeploymentDir
	}
	if d.app == nil {
		d.app = &AppService{}
	}
	if d.stat == nil {
		d.stat = os.Stat
	}
	if d.internal == nil {
		d.internal = config.InternalPort
	}
	if d.relay == nil {
		d.relay = config.LocalRelayPort
	}
	if d.secretKey == nil {
		d.secretKey = utils.HasSecretEncryptionKey
	}
	return d
}

// Report builds the read-only report.
func (d *Doctor) Report() *DoctorReport {
	report := &DoctorReport{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Build: DoctorBuild{
			Version: d.app.GetAppVersion(),
			Commit:  d.app.GetAppCommit(),
			Beta:    d.app.IsBeta(),
			Uptime:  d.app.Uptime().Round(time.Second).String(),
		},
		Schema:      d.schemaState(),
		Environment: d.environmentState(),
	}
	report.Features = d.featureChecks()
	report.Deployment = d.deploymentChecks(report.Schema)
	report.Summary = summarizeChecks(report.Features, report.Deployment)
	return report
}

// CheckUpdate performs the explicit update check. It is the only path that
// reaches the network, and it never runs on startup or on a page load. When
// the running schema version is known, only the irreversible migrations this
// server has not applied yet are reported.
func (d *Doctor) CheckUpdate(ctx context.Context) (*UpdateCheckResult, error) {
	if d.fetcher == nil {
		return nil, errDoctorOffline
	}
	current := UpdateIdentity{
		Version: d.app.GetAppVersion(),
		Commit:  d.app.GetAppCommit(),
		Beta:    d.app.IsBeta(),
	}
	result, err := CheckReleaseUpdate(ctx, d.fetcher, current)
	if err != nil {
		return nil, err
	}
	state := d.schemaState()
	if !state.Known {
		if len(result.IrreversibleMigrations) > 0 {
			result.Message = "The running schema version is unknown, so every irreversible migration of the release is listed."
		}
		return result, nil
	}
	result.IrreversibleMigrations = irreversibleMigrationsAfter(result.IrreversibleMigrations, state.Current)
	return result, nil
}

// irreversibleMigrationsAfter keeps the irreversible migrations a server at
// schema has not applied yet.
func irreversibleMigrationsAfter(migrations []ReleaseManifestMigration, schema int) []ReleaseManifestMigration {
	pending := make([]ReleaseManifestMigration, 0, len(migrations))
	for _, migration := range migrations {
		if migration.Version > schema {
			pending = append(pending, migration)
		}
	}
	return pending
}

// errDoctorOffline reports that the doctor has no manifest fetcher, so the
// update check cannot run at all.
var errDoctorOffline = errors.New("the release update check is unavailable: no manifest source is configured")

// schemaState reads the expected and recorded schema versions.
func (d *Doctor) schemaState() DoctorSchema {
	state := DoctorSchema{Expected: CompiledSchemaVersion()}
	if d.schema == nil {
		return state
	}
	current, err := d.schema()
	if err != nil {
		return state
	}
	state.Current = current
	state.Known = true
	return state
}

// environmentState reports the presence of every tracked operator setting.
func (d *Doctor) environmentState() []DoctorEnvState {
	states := make([]DoctorEnvState, 0, len(doctorEnvSettings))
	for _, setting := range doctorEnvSettings {
		states = append(states, DoctorEnvState{
			Name:    setting.Name,
			Purpose: setting.Purpose,
			Set:     strings.TrimSpace(d.getenv(setting.Name)) != "",
		})
	}
	return states
}

// settingSource reports where an effective product setting came from.
func (d *Doctor) settingSource(name string) string {
	if d.product == nil {
		return ""
	}
	status, err := d.product.Status()
	if err != nil {
		return ""
	}
	for _, entry := range status {
		if entry.Name == name {
			return entry.Source
		}
	}
	return ""
}

// featureChecks reports the disabled optional features and the settings that
// need an operator decision.
func (d *Doctor) featureChecks() []DoctorCheck {
	checks := make([]DoctorCheck, 0, 12)

	if !d.cfg.Backup.Enabled {
		checks = append(checks, DoctorCheck{
			ID:       "backup.disabled",
			Severity: DoctorSeverityInfo,
			Title:    "The administrator backup export is disabled",
			Detail:   "Without it there is no consistent archive of the environment, keys, databases and data volumes.",
			Hint:     "Set RUSTDESK_API_BACKUP_ENABLED=true and restart the API.",
		})
	}

	checks = append(checks, d.storageChecks()...)
	checks = append(checks, d.licenseChecks()...)
	checks = append(checks, d.observabilityChecks()...)
	checks = append(checks, d.accessChecks()...)

	return checks
}

// storageChecks reports the artifact storage mode and its backup coverage.
// Local artifact storage (including a custom local root) is part of the
// server backup archive; S3 is external and explicitly reported as excluded.
func (d *Doctor) storageChecks() []DoctorCheck {
	storageType := d.cfg.Storage.EffectiveType()
	root := d.cfg.Storage.EffectiveLocalRoot()
	if storageType == config.StorageTypeS3 {
		return []DoctorCheck{{
			ID:       "storage.s3",
			Severity: DoctorSeverityInfo,
			Title:    "Artifact storage uses an S3-compatible bucket",
			Detail:   fmt.Sprintf("Client build artifacts and client update payloads live in the bucket, not on the API data volume; the local artifact root %s is scratch/staging space only.", root),
			Hint:     "Back up the bucket and its client update payloads separately: the server backup archive excludes S3 artifacts and the local scratch root.",
		}}
	}
	return []DoctorCheck{{
		ID:       "storage.local",
		Severity: DoctorSeverityInfo,
		Title:    "Artifact storage uses the local backend",
		Detail:   fmt.Sprintf("Client build artifacts and client update payloads are written to the local artifact root %s.", root),
		Hint:     "Keep the artifact root on a backed-up, persistent volume; the server backup archive includes it.",
	}}
}

// licenseChecks reports the commercial licensing state. The offline CLI has
// no licensing owner, so it reports nothing rather than a finding that would
// describe a defect that is not there; the API process owns the license
// service.
func (d *Doctor) licenseChecks() []DoctorCheck {
	if d.license == nil {
		return nil
	}
	entitlements := d.license.Entitlements()
	checks := make([]DoctorCheck, 0, 3)
	if !entitlements.Enforced {
		checks = append(checks, DoctorCheck{
			ID:       "license.off",
			Severity: DoctorSeverityInfo,
			Title:    "Commercial licensing is off",
			Detail:   "No license is applied, so every feature is available and no quota applies.",
			Hint:     "An administrator can change the activation profile in Server > Licensing.",
		})
	}
	for _, warning := range entitlements.Warnings {
		checks = append(checks, DoctorCheck{
			ID:       "license." + warning.Code,
			Severity: warning.Severity,
			Title:    "License: " + warning.Code,
			Detail:   licenseWarningDetail(warning),
		})
	}
	return checks
}

// licenseWarningDetail renders one bounded license warning. It never carries
// license content.
func licenseWarningDetail(warning LicenseWarning) string {
	switch warning.Code {
	case "license_expiring":
		return "the license expires in " + strconv.FormatInt(warning.DaysLeft, 10) + " day(s)"
	case "license_grace":
		return "the license is in its grace period with " + strconv.FormatInt(warning.DaysLeft, 10) + " day(s) left"
	default:
		return "the commercial state reports " + warning.Code
	}
}

// observabilityChecks reports the native observability features.
func (d *Doctor) observabilityChecks() []DoctorCheck {
	checks := make([]DoctorCheck, 0, 2)
	_, hbbsSet, _ := d.portSetting("HBBS_METRICS_PORT")
	_, hbbrSet, _ := d.portSetting("HBBR_METRICS_PORT")
	if !hbbsSet && !hbbrSet {
		checks = append(checks, DoctorCheck{
			ID:       "metrics.disabled",
			Severity: DoctorSeverityInfo,
			Title:    "The native metrics and health endpoints are disabled",
			Detail:   "Neither metrics exporter publishes a port, so no Prometheus endpoint is available.",
			Hint:     "Set HBBS_METRICS_PORT and/or HBBR_METRICS_PORT to a free port and recreate the container.",
		})
	}
	enabled, invalid := config.STUNState(d.getenv("STUN"))
	switch {
	case invalid:
		checks = append(checks, DoctorCheck{
			ID:       "stun.invalid",
			Severity: DoctorSeverityError,
			Title:    "The STUN setting is not Y or N",
			Detail:   "The native server refuses to start when STUN is neither Y nor N.",
			Hint:     "Set STUN=Y to enable it or STUN=N to disable it, then recreate the container.",
		})
	case !enabled:
		checks = append(checks, DoctorCheck{
			ID:       "stun.disabled",
			Severity: DoctorSeverityInfo,
			Title:    "The STUN responder is disabled",
			Detail:   "Clients behind a symmetric NAT may fail to discover the server's own address.",
			Hint:     "Set STUN=Y and recreate the container to answer STUN Binding requests on the ID port.",
		})
	}
	return checks
}

// accessChecks reports the browser client, the WebSocket gateway and the
// administrator two-factor policies.
func (d *Doctor) accessChecks() []DoctorCheck {
	checks := make([]DoctorCheck, 0, 6)
	if d.cfg.App.WebClient == 0 {
		checks = append(checks, DoctorCheck{
			ID:       "web_client.disabled",
			Severity: DoctorSeverityInfo,
			Title:    "The browser client is disabled",
			Detail:   "The web client section is hidden and the browser client endpoints are not served.",
			Hint:     "Set RUSTDESK_API_APP_WEB_CLIENT=1 and restart the API.",
			Source:   d.settingSource("app.web-client"),
		})
	}
	if !d.cfg.Rustdesk.GatewayEnabled() {
		checks = append(checks, DoctorCheck{
			ID:       "gateway.disabled",
			Severity: DoctorSeverityInfo,
			Title:    "The same-origin WebSocket gateway is disabled",
			Detail:   "Clients must reach the WebSocket endpoints directly, so their ports must be published.",
			Hint:     "Set DESKFORGE_WS_PROXY=1 and restart the API.",
			Source:   d.settingSource("rustdesk.ws-proxy"),
		})
	}
	if !d.cfg.App.RequireAdminMFA {
		checks = append(checks, DoctorCheck{
			ID:       "mfa.disabled",
			Severity: DoctorSeverityWarning,
			Title:    "Administrator two-factor authentication is not enforced",
			Detail:   "An administrator without an enrolled factor may sign in without a second factor.",
			Hint:     "Set RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true and restart the API.",
			Source:   d.settingSource("app.require-admin-mfa"),
		})
	}
	if d.cfg.App.OrganizationsEnabled {
		source := d.settingSource("app.require-org-admin-mfa")
		if !d.cfg.App.RequireOrgAdminMFA {
			checks = append(checks, DoctorCheck{
				ID:       "org_mfa.disabled",
				Severity: DoctorSeverityWarning,
				Title:    "Organization administrator two-factor authentication is not enforced",
				Detail:   "An organization administrator without an enrolled factor may sign in without a second factor.",
				Hint:     "Set RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA=true and restart the API.",
				Source:   source,
			})
		}
		if !d.secretKey() {
			checks = append(checks, DoctorCheck{
				ID:       "org_mfa.encryption_key_missing",
				Severity: DoctorSeverityWarning,
				Title:    "Organization administrator two-factor authentication cannot be enforced without the secret encryption key",
				Detail:   "Required organization administrator enrollment fails closed until SECRET_ENCRYPTION_KEY is configured.",
				Hint:     "Set SECRET_ENCRYPTION_KEY to a long random value and restart the API.",
				Source:   source,
			})
		}
	}
	if !d.secretKey() {
		checks = append(checks, DoctorCheck{
			ID:       "secret_encryption_key.missing",
			Severity: DoctorSeverityWarning,
			Title:    "The secret encryption key is not configured",
			Detail:   "Stored GitHub and OAuth credentials, LDAP bind passwords, TOTP seeds and share passwords cannot be encrypted at rest.",
			Hint:     "Set SECRET_ENCRYPTION_KEY to a long random value and restart the API. Never replace an existing key.",
		})
	}
	// The effective signing key is the configured value, and the
	// environment overrides it. An empty effective value means HBBS refuses
	// every presented session token.
	if strings.TrimSpace(d.cfg.Jwt.Key) == "" && strings.TrimSpace(d.getenv("RUSTDESK_API_JWT_KEY")) == "" {
		checks = append(checks, DoctorCheck{
			ID:       "jwt_key.missing",
			Severity: DoctorSeverityError,
			Title:    "The JWT signing key is empty",
			Detail:   "HBBS cannot verify a presented session token and refuses it, so no client can sign in.",
			Hint:     "Set RUSTDESK_API_JWT_KEY to a unique nonempty value and restart the API.",
		})
	}
	return checks
}

// deploymentChecks reports the deployment state that affects an upgrade.
func (d *Doctor) deploymentChecks(schema DoctorSchema) []DoctorCheck {
	checks := make([]DoctorCheck, 0, 8)

	if _, err := d.stat(d.deploymentDir); err != nil {
		checks = append(checks, DoctorCheck{
			ID:       "deployment.mount_missing",
			Severity: DoctorSeverityWarning,
			Title:    "The deployment directory is not mounted",
			Detail:   "Without the " + d.deploymentDir + " mount the backup archive contains neither .env nor the Compose files.",
			Hint:     "Mount the Compose project directory read-only at " + d.deploymentDir + " and recreate the container.",
		})
	}

	checks = append(checks, d.portChecks()...)

	switch {
	case !schema.Known:
		detail := "The database could not be read, so the pending migration state is unknown."
		if d.schema == nil {
			detail = "The database schema is not read by this command."
		}
		checks = append(checks, DoctorCheck{
			ID:       "schema.unknown",
			Severity: DoctorSeverityInfo,
			Title:    "The database schema version is unknown",
			Detail:   detail,
		})
	case schema.Expected > 0 && schema.Current < schema.Expected:
		checks = append(checks, DoctorCheck{
			ID:       "schema.pending",
			Severity: DoctorSeverityWarning,
			Title:    "The database is behind the schema this build expects",
			Detail: "The database records schema " + strconv.Itoa(schema.Current) +
				" while this build expects schema " + strconv.Itoa(schema.Expected) + ".",
			Hint: "The migration runs at API startup. Back up the database before the first start of the new image.",
		})
	case schema.Expected > 0 && schema.Current > schema.Expected:
		checks = append(checks, DoctorCheck{
			ID:       "schema.ahead",
			Severity: DoctorSeverityError,
			Title:    "The database is ahead of the schema this build expects",
			Detail: "The database records schema " + strconv.Itoa(schema.Current) +
				" while this build expects schema " + strconv.Itoa(schema.Expected) + ".",
			Hint: "Do not start an older binary without a matching backup: it cannot undo migrations it does not know.",
		})
	}

	return checks
}

// doctorMetricsPort is one metrics exporter's configured port.
type doctorMetricsPort struct {
	name  string
	port  int
	set   bool
	valid bool
}

// doctorListenerPort is one TCP port a bundled service listens on. The owner
// names that service in a finding.
type doctorListenerPort struct {
	owner string
	port  int
}

// portChecks reports every port finding of the deployment: a port setting
// that cannot be used, and a metrics exporter that reuses a listener port or
// the other exporter's port.
func (d *Doctor) portChecks() []DoctorCheck {
	listeners, checks := d.resolveListenerPorts()
	return append(checks, d.metricsPortChecks(listeners)...)
}

// resolveListenerPorts reports every TCP port the bundled services listen on
// and a finding for each port setting that cannot be used. It owns the port
// derivation: HBBS serves HBBS_PORT (default 21116), the NAT-test/command port
// one below it and WebSocket two above it (server/src/main.rs,
// rendezvous_server.rs); HBBR serves the local relay port (HBBR_PORT over
// admin.relay-server-port, default 21117) and WebSocket two above it
// (server/src/relay_server.rs); the API serves HTTP on gin.api-addr (or :80
// and :443 under standalone HTTPS) and the loopback policy channel on the
// internal port. WS_SOCKET and WS_ONLY are alternate native modes.
func (d *Doctor) resolveListenerPorts() ([]doctorListenerPort, []DoctorCheck) {
	listeners := make([]doctorListenerPort, 0, 8)
	findings := make([]DoctorCheck, 0, 5)

	internalPort, internalErr := d.internal()
	if internalErr != nil {
		findings = append(findings, invalidPortFinding(
			"deployment.internal_port_invalid", "The internal policy port is invalid",
			internalErr.Error(), "Set "+config.InternalPortEnv+" to a TCP port in 1..65535."))
	} else {
		listeners = append(listeners, doctorListenerPort{owner: "the loopback policy listener", port: internalPort})
	}

	relayPort, relayErr := d.relay(d.cfg.Admin.RelayServerPort)
	if relayErr != nil {
		findings = append(findings, invalidPortFinding(
			"deployment.relay_port_invalid", "The relay port is invalid",
			relayErr.Error(), "Set "+config.RelayPortEnv+" to a TCP port in 1..65535."))
	} else if relayPort > 0 {
		listeners = append(listeners, doctorListenerPort{owner: "the HBBR relay server", port: relayPort})
		if relayPort <= 65533 {
			listeners = append(listeners, doctorListenerPort{owner: "the HBBR WebSocket endpoint", port: relayPort + 2})
		}
	}

	hbbsPort, hbbsErr := d.hbbsBasePort()
	if hbbsErr != "" {
		findings = append(findings, invalidPortFinding(
			"deployment.hbbs_port_invalid", "The HBBS port is invalid",
			hbbsErr, "Set "+hbbsPortEnv+" to a TCP port in 3..65533."))
	} else {
		listeners = append(listeners,
			doctorListenerPort{owner: "the HBBS ID server", port: hbbsPort},
			doctorListenerPort{owner: "the HBBS NAT-test/command listener", port: hbbsPort - 1},
			doctorListenerPort{owner: "the HBBS WebSocket endpoint", port: hbbsPort + 2},
		)
	}

	apiPorts, apiErr := d.apiListenerPorts()
	if apiErr != "" {
		findings = append(findings, invalidPortFinding(
			"deployment.api_addr_invalid", "The API listen address is invalid",
			apiErr, "Set RUSTDESK_API_GIN_API_ADDR to host:port, for example 0.0.0.0:21114."))
	} else {
		listeners = append(listeners, apiPorts...)
	}

	for _, admin := range []struct {
		name    string
		subject string
		port    int
	}{
		{"admin.id-server-port", "id_server_port", d.cfg.Admin.IdServerPort},
		{"admin.relay-server-port", "relay_server_port", d.cfg.Admin.RelayServerPort},
	} {
		if admin.port != 0 && (admin.port < 1 || admin.port > 65535) {
			findings = append(findings, invalidPortFinding(
				"deployment.admin_port_invalid."+admin.subject, "An administrator port is out of range",
				admin.name+" is "+strconv.Itoa(admin.port)+", which is not a TCP port.",
				"Set "+admin.name+" to a TCP port in 1..65535."))
		}
	}

	return listeners, findings
}

// apiListenerPorts reports the TCP ports of the API HTTP server and a detail
// when gin.api-addr cannot be used. Standalone HTTPS serves :80 and :443
// instead of gin.api-addr (api/http/http.go, api/http/acme.go).
func (d *Doctor) apiListenerPorts() ([]doctorListenerPort, string) {
	if strings.TrimSpace(d.getenv("DESKFORGE_DOMAIN")) != "" {
		return []doctorListenerPort{
			{owner: "the standalone HTTP listener", port: 80},
			{owner: "the standalone HTTPS listener", port: 443},
		}, ""
	}
	addr := strings.TrimSpace(d.cfg.Gin.ApiAddr)
	if addr == "" {
		// net/http serves ":http" (port 80) for an empty address.
		return []doctorListenerPort{{owner: "the API HTTP server", port: 80}}, ""
	}
	_, rawPort, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, "RUSTDESK_API_GIN_API_ADDR is not a host:port address."
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return nil, "RUSTDESK_API_GIN_API_ADDR has no TCP port in 1..65535."
	}
	return []doctorListenerPort{{owner: "the API HTTP server", port: port}}, ""
}

// hbbsBasePort resolves HBBS's base port from HBBS_PORT (docker/scripts/
// hbbs-run.sh passes it to hbbs -p) and a detail when it cannot be used. hbbs
// rejects a base below 3 and cannot bind its WebSocket port above 65533.
func (d *Doctor) hbbsBasePort() (int, string) {
	raw := strings.TrimSpace(d.getenv(hbbsPortEnv))
	if raw == "" {
		return config.DefaultIdServerPort, ""
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 3 || port > 65533 {
		return 0, hbbsPortEnv + " is not a TCP port in 3..65533."
	}
	return port, ""
}

// metricsPortChecks reports a metrics exporter that reuses a listener port or
// the other exporter's port. IDs carry the metrics setting so findings stay
// unique within one report.
func (d *Doctor) metricsPortChecks(listeners []doctorListenerPort) []DoctorCheck {
	checks := make([]DoctorCheck, 0, 3)
	metrics := make([]doctorMetricsPort, 0, 2)
	for _, setting := range []string{"HBBS_METRICS_PORT", "HBBR_METRICS_PORT"} {
		port, set, valid := d.portSetting(setting)
		metrics = append(metrics, doctorMetricsPort{name: setting, port: port, set: set, valid: valid})
	}
	for _, entry := range metrics {
		if !entry.set {
			continue
		}
		subject := strings.ToLower(entry.name)
		if !entry.valid {
			checks = append(checks, invalidPortFinding(
				"deployment.metrics_port_invalid."+subject, "A metrics port is not a TCP port",
				entry.name+" is not a TCP port in 1..65535.",
				"Set "+entry.name+" to a TCP port in 1..65535."))
			continue
		}
		for _, listener := range listeners {
			if entry.port != listener.port {
				continue
			}
			checks = append(checks, DoctorCheck{
				ID:       "deployment.metrics_port_collision." + subject,
				Severity: DoctorSeverityWarning,
				Title:    "A metrics port reuses a listener port",
				Detail:   entry.name + " uses " + strconv.Itoa(entry.port) + ", already bound by " + listener.owner + ".",
				Hint:     "Choose a free port for " + entry.name + ".",
			})
			break
		}
	}
	if metrics[0].set && metrics[0].valid && metrics[1].set && metrics[1].valid && metrics[0].port == metrics[1].port {
		checks = append(checks, DoctorCheck{
			ID:       "deployment.metrics_port_shared",
			Severity: DoctorSeverityWarning,
			Title:    "Both metrics exporters use the same port",
			Detail:   "HBBS_METRICS_PORT and HBBR_METRICS_PORT are both " + strconv.Itoa(metrics[0].port) + ".",
			Hint:     "Give each metrics exporter its own port.",
		})
	}
	return checks
}

// invalidPortFinding renders one error-level finding for a port setting that
// cannot be used.
func invalidPortFinding(id, title, detail, hint string) DoctorCheck {
	return DoctorCheck{ID: id, Severity: DoctorSeverityError, Title: title, Detail: detail, Hint: hint}
}

// portSetting reads one port-valued operator setting. It reports whether the
// setting is present and whether its value is a TCP port. The value itself is
// never returned for a setting that is not a port.
func (d *Doctor) portSetting(name string) (int, bool, bool) {
	raw := strings.TrimSpace(d.getenv(name))
	if raw == "" {
		return 0, false, false
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1 || port > 65535 {
		return 0, true, false
	}
	return port, true, true
}

// summarizeChecks counts the findings by severity.
func summarizeChecks(sets ...[]DoctorCheck) DoctorSummary {
	var summary DoctorSummary
	for _, set := range sets {
		for _, check := range set {
			switch check.Severity {
			case DoctorSeverityError:
				summary.Errors++
			case DoctorSeverityWarning:
				summary.Warnings++
			default:
				summary.Infos++
			}
		}
	}
	return summary
}

// CurrentSchemaVersion reads the schema version recorded in the database. It
// is the read-only database input of the doctor report.
func CurrentSchemaVersion(db *gorm.DB) (int, error) {
	if db == nil {
		return 0, errors.New("doctor: no database is available")
	}
	var latest model.Version
	if err := db.Last(&latest).Error; err != nil {
		return 0, err
	}
	return int(latest.Version), nil
}
