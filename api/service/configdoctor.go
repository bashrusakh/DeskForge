package service

import (
	"context"
	"errors"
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
	// ConfigPath is the configuration file the deployment uses.
	ConfigPath string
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
	cfg        *config.Config
	getenv     func(string) string
	configPath string
	app        *AppService
	product    *ProductSettings
	license    *LicenseService
	schema     func() (int, error)
	stat       func(string) (os.FileInfo, error)
	internal   func() (int, error)
	relay      func(int) (int, error)
	secretKey  func() bool
	fetcher    ReleaseManifestFetcher
}

// NewDoctor builds a doctor from its explicit dependencies.
func NewDoctor(opts DoctorOptions) *Doctor {
	d := &Doctor{
		cfg:        opts.Config,
		getenv:     opts.Getenv,
		configPath: opts.ConfigPath,
		app:        opts.App,
		product:    opts.ProductSettings,
		license:    opts.License,
		schema:     opts.SchemaVersion,
		stat:       opts.Stat,
		internal:   opts.InternalPort,
		relay:      opts.RelayPort,
		secretKey:  opts.SecretEncryptionKeyConfigured,
		fetcher:    opts.Fetcher,
	}
	if d.cfg == nil {
		d.cfg = &config.Config{}
	}
	if d.getenv == nil {
		d.getenv = os.Getenv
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
// reaches the network, and it never runs on startup or on a page load.
func (d *Doctor) CheckUpdate(ctx context.Context) (*UpdateCheckResult, error) {
	if d.fetcher == nil {
		return nil, errDoctorOffline
	}
	current := UpdateIdentity{
		Version: d.app.GetAppVersion(),
		Commit:  d.app.GetAppCommit(),
		Beta:    d.app.IsBeta(),
	}
	return CheckReleaseUpdate(ctx, d.fetcher, current)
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
func (d *Doctor) storageChecks() []DoctorCheck {
	checks := make([]DoctorCheck, 0, 2)
	storageType := strings.ToLower(strings.TrimSpace(d.cfg.Storage.Type))
	if storageType == "" {
		storageType = config.StorageTypeLocal
	}
	if storageType == config.StorageTypeS3 {
		checks = append(checks, DoctorCheck{
			ID:       "storage.s3",
			Severity: DoctorSeverityInfo,
			Title:    "Artifact storage uses an S3-compatible bucket",
			Detail:   "Client build artifacts and client update payloads live in the bucket, not on the API data volume.",
			Hint:     "Back up the bucket separately: the server backup archive does not include it.",
		})
	} else {
		checks = append(checks, DoctorCheck{
			ID:       "storage.local",
			Severity: DoctorSeverityInfo,
			Title:    "Artifact storage uses the local backend",
			Detail:   "Client build artifacts and client update payloads are written to the local artifact root.",
			Hint:     "Keep the artifact root on a backed-up volume; the server backup archive covers /rdgen-data only.",
		})
	}
	root := strings.TrimSpace(d.cfg.Storage.Local.Root)
	if root == "" {
		root = config.DefaultStorageLocalRoot
	}
	if storageType != config.StorageTypeLocal || root != config.DefaultStorageLocalRoot {
		checks = append(checks, DoctorCheck{
			ID:       "storage.backup_coverage",
			Severity: DoctorSeverityInfo,
			Title:    "The backup archive does not cover the artifact store",
			Detail:   "The archive contains the local /rdgen-data volume only; an S3 bucket or a custom local root is not part of it.",
			Hint:     "Back up the artifact store and its client update payloads separately.",
		})
	}
	return checks
}

// licenseChecks reports the commercial licensing state.
func (d *Doctor) licenseChecks() []DoctorCheck {
	if d.license == nil {
		return []DoctorCheck{{
			ID:       "license.unavailable",
			Severity: DoctorSeverityInfo,
			Title:    "The commercial licensing state is unavailable",
			Detail:   "The licensing owner is not initialized, so no commercial state can be reported.",
		}}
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
	case "expiring":
		return "the license expires in " + strconv.FormatInt(warning.DaysLeft, 10) + " day(s)"
	case "grace":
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
	if !d.stunEnabled() {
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
// administrator two-factor policy.
func (d *Doctor) accessChecks() []DoctorCheck {
	checks := make([]DoctorCheck, 0, 4)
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

	if _, err := d.stat(BackupDeploymentDir); err != nil {
		checks = append(checks, DoctorCheck{
			ID:       "deployment.mount_missing",
			Severity: DoctorSeverityWarning,
			Title:    "The deployment directory is not mounted",
			Detail:   "Without the " + BackupDeploymentDir + " mount the backup archive contains neither .env nor the Compose files.",
			Hint:     "Mount the Compose project directory read-only at " + BackupDeploymentDir + " and recreate the container.",
		})
	}

	internalPort, internalErr := d.internal()
	if internalErr != nil {
		checks = append(checks, DoctorCheck{
			ID:       "deployment.internal_port_invalid",
			Severity: DoctorSeverityError,
			Title:    "The internal policy port is invalid",
			Detail:   internalErr.Error(),
			Hint:     "Set " + config.InternalPortEnv + " to a TCP port in 1..65535.",
		})
	}

	if _, err := d.relay(d.cfg.Admin.RelayServerPort); err != nil {
		checks = append(checks, DoctorCheck{
			ID:       "deployment.relay_port_invalid",
			Severity: DoctorSeverityError,
			Title:    "The relay port is invalid",
			Detail:   err.Error(),
			Hint:     "Set " + config.RelayPortEnv + " to a TCP port in 1..65535.",
		})
	}

	for _, admin := range []struct {
		name string
		port int
	}{
		{"admin.id-server-port", d.cfg.Admin.IdServerPort},
		{"admin.relay-server-port", d.cfg.Admin.RelayServerPort},
	} {
		if admin.port != 0 && (admin.port < 1 || admin.port > 65535) {
			checks = append(checks, DoctorCheck{
				ID:       "deployment.admin_port_invalid",
				Severity: DoctorSeverityError,
				Title:    "An administrator port is out of range",
				Detail:   admin.name + " is " + strconv.Itoa(admin.port) + ", which is not a TCP port.",
				Hint:     "Set " + admin.name + " to a TCP port in 1..65535.",
			})
		}
	}

	checks = append(checks, d.portCollisionChecks(internalPort, internalErr == nil)...)

	switch {
	case !schema.Known:
		checks = append(checks, DoctorCheck{
			ID:       "schema.unknown",
			Severity: DoctorSeverityInfo,
			Title:    "The recorded database schema version is unknown",
			Detail:   "The database could not be read, so the pending migration state is unknown.",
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

// effectiveListenerPorts reports every TCP port the bundled services listen
// on for the effective configuration; it owns the port derivation. HBBS serves
// HBBS_PORT (default 21116), the NAT-test/command port one below it and
// WebSocket two above it (server/src/main.rs, rendezvous_server.rs). HBBR
// serves the local relay port (HBBR_PORT over admin.relay-server-port, default
// 21117) and WebSocket two above it (server/src/relay_server.rs). The API
// serves HTTP on gin.api-addr (or :80/:443 under standalone HTTPS) and the
// loopback policy channel on the internal port. WS_SOCKET and WS_ONLY are
// alternate native modes.
func (d *Doctor) effectiveListenerPorts(internalPort int, internalValid bool) []doctorListenerPort {
	listeners := make([]doctorListenerPort, 0, 8)
	if internalValid {
		listeners = append(listeners, doctorListenerPort{owner: "the loopback policy listener", port: internalPort})
	}
	listeners = append(listeners, d.apiListenerPorts()...)
	if base := d.hbbsBasePort(); base > 0 {
		listeners = append(listeners,
			doctorListenerPort{owner: "the HBBS ID server", port: base},
			doctorListenerPort{owner: "the HBBS NAT-test/command listener", port: base - 1},
			doctorListenerPort{owner: "the HBBS WebSocket endpoint", port: base + 2},
		)
	}
	if relay, err := d.relay(d.cfg.Admin.RelayServerPort); err == nil && relay > 0 {
		listeners = append(listeners, doctorListenerPort{owner: "the HBBR relay server", port: relay})
		if relay <= 65533 {
			listeners = append(listeners, doctorListenerPort{owner: "the HBBR WebSocket endpoint", port: relay + 2})
		}
	}
	return listeners
}

// apiListenerPorts reports the TCP ports of the API HTTP server. Standalone
// HTTPS serves :80 and :443 instead of gin.api-addr (api/http/http.go,
// api/http/acme.go).
func (d *Doctor) apiListenerPorts() []doctorListenerPort {
	if strings.TrimSpace(d.getenv("DESKFORGE_DOMAIN")) != "" {
		return []doctorListenerPort{
			{owner: "the standalone HTTP listener", port: 80},
			{owner: "the standalone HTTPS listener", port: 443},
		}
	}
	addr := strings.TrimSpace(d.cfg.Gin.ApiAddr)
	if addr == "" {
		// net/http serves ":http" (port 80) for an empty address.
		return []doctorListenerPort{{owner: "the API HTTP server", port: 80}}
	}
	_, rawPort, err := net.SplitHostPort(addr)
	if err != nil {
		return nil
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return nil
	}
	return []doctorListenerPort{{owner: "the API HTTP server", port: port}}
}

// hbbsBasePort resolves HBBS's base port from HBBS_PORT (docker/scripts/
// hbbs-run.sh passes it to hbbs -p). hbbs rejects a base below 3 and cannot
// bind its WebSocket port above 65533, so such a value contributes no
// listener.
func (d *Doctor) hbbsBasePort() int {
	raw := strings.TrimSpace(d.getenv(hbbsPortEnv))
	if raw == "" {
		return config.DefaultIdServerPort
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 3 || port > 65533 {
		return 0
	}
	return port
}

// portCollisionChecks reports metrics ports that reuse a listener port or
// each other's port.
func (d *Doctor) portCollisionChecks(internalPort int, internalValid bool) []DoctorCheck {
	checks := make([]DoctorCheck, 0, 3)
	listeners := d.effectiveListenerPorts(internalPort, internalValid)
	metrics := make([]doctorMetricsPort, 0, 2)
	for _, setting := range []string{"HBBS_METRICS_PORT", "HBBR_METRICS_PORT"} {
		port, set, valid := d.portSetting(setting)
		metrics = append(metrics, doctorMetricsPort{name: setting, port: port, set: set, valid: valid})
	}
	for _, entry := range metrics {
		if !entry.set {
			continue
		}
		if !entry.valid {
			checks = append(checks, DoctorCheck{
				ID:       "deployment.metrics_port_invalid",
				Severity: DoctorSeverityError,
				Title:    "A metrics port is not a TCP port",
				Detail:   entry.name + " is not a TCP port in 1..65535.",
				Hint:     "Set " + entry.name + " to a TCP port in 1..65535.",
			})
			continue
		}
		for _, listener := range listeners {
			if entry.port != listener.port {
				continue
			}
			checks = append(checks, DoctorCheck{
				ID:       "deployment.metrics_port_collision",
				Severity: DoctorSeverityWarning,
				Title:    "A metrics port reuses a listener port",
				Detail: entry.name + " uses " + strconv.Itoa(entry.port) +
					", already bound by " + listener.owner + ".",
				Hint: "Choose a free port for " + entry.name + ".",
			})
			break
		}
	}
	if metrics[0].set && metrics[0].valid && metrics[1].set && metrics[1].valid && metrics[0].port == metrics[1].port {
		checks = append(checks, DoctorCheck{
			ID:       "deployment.metrics_port_collision",
			Severity: DoctorSeverityWarning,
			Title:    "Both metrics exporters use the same port",
			Detail:   "HBBS_METRICS_PORT and HBBR_METRICS_PORT are both " + strconv.Itoa(metrics[0].port) + ".",
			Hint:     "Give each metrics exporter its own port.",
		})
	}
	return checks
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

// stunEnabled reports whether the native STUN responder is enabled. The
// native server accepts "Y" and treats everything else as disabled.
func (d *Doctor) stunEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(d.getenv("STUN")), "Y")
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
