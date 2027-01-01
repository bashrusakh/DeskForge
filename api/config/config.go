package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"

	"rustdesk-server/api/lib/artifactstore"
)

const (
	DebugMode     = "debug"
	ReleaseMode   = "release"
	DefaultConfig = "conf/config.yaml"
)

type App struct {
	WebClient int `mapstructure:"web-client"`
	// OrganizationsEnabled exposes the organization portal, global
	// organization administration and organization user management. Off by
	// default: existing single-tenant behavior and routes remain unchanged,
	// and authenticated requests record aggregate shadow classifications only.
	OrganizationsEnabled bool          `mapstructure:"organizations-enabled"`
	Register             bool          `mapstructure:"register"`
	RegisterStatus       int           `mapstructure:"register-status"`
	ShowSwagger          int           `mapstructure:"show-swagger"`
	TokenExpire          time.Duration `mapstructure:"token-expire"`
	WebSso               bool          `mapstructure:"web-sso"`
	DisablePwdLogin      bool          `mapstructure:"disable-pwd-login"`
	RequireAdminMFA      bool          `mapstructure:"require-admin-mfa"`
	// RequireOrgAdminMFA extends mandatory enrollment to self-service
	// organization administrators only while OrganizationsEnabled is true.
	RequireOrgAdminMFA bool   `mapstructure:"require-org-admin-mfa"`
	CaptchaThreshold   int    `mapstructure:"captcha-threshold"`
	BanThreshold       int    `mapstructure:"ban-threshold"`
	ApiBase            string `mapstructure:"api-base"`
	// Pre-login report budgets per client IP, in requests per minute. Each
	// class has its own token bucket. An absent value selects the documented
	// defaults in utils (sysinfo/audit 300, switch-grant 60); an explicit
	// value from the config file or environment must be positive and is
	// validated at startup by ValidateReportRates.
	ReportRatePerMinute      int `mapstructure:"report-rate-per-minute"`
	SwitchGrantRatePerMinute int `mapstructure:"switch-grant-rate-per-minute"`
	// DownloadKeyTTL — время жизни capability-ссылки на скачивание билда
	// <=0 => дефолт 7 дней (см. CustomBuild.Create).
	DownloadKeyTTL time.Duration `mapstructure:"download-key-ttl"`
	// RequestBodyLimit bounds every API request body in bytes (default 1 MiB).
	RequestBodyLimit int64 `mapstructure:"request-body-limit"`
	// RequestBodyLimitUpload overrides that bound for the admin PNG upload
	// route (default 6 MiB: the 5 MiB file limit plus multipart overhead).
	RequestBodyLimitUpload int64 `mapstructure:"request-body-limit-upload"`
	// RateLimit bounds requests per source IP, per authenticated user and
	// process-wide, by endpoint class.
	RateLimit RateLimit `mapstructure:"rate-limit"`
}

// RateLimit configures the endpoint-class request limiter. Zero values select
// the protective defaults documented in docs/DEPLOYMENT.md.
type RateLimit struct {
	Disable    bool          `mapstructure:"disable"`
	Window     time.Duration `mapstructure:"window"`
	MaxEntries int           `mapstructure:"max-entries"`
	Public     int           `mapstructure:"public"`
	User       int           `mapstructure:"user"`
	Admin      int           `mapstructure:"admin"`
	Sensitive  int           `mapstructure:"sensitive"`
	// PerUser adds an account-keyed budget on top of the per-IP window for
	// authenticated requests in the user, admin and sensitive classes.
	PerUser RateLimitPerUser `mapstructure:"per-user"`
	// Global is one process-wide window per class, bounding distributed
	// address spraying that stays under every per-IP budget.
	Global RateLimitGlobal `mapstructure:"global"`
}

// RateLimitPerUser holds one per-account budget per authenticated class.
type RateLimitPerUser struct {
	User      int `mapstructure:"user"`
	Admin     int `mapstructure:"admin"`
	Sensitive int `mapstructure:"sensitive"`
}

// RateLimitGlobal holds one process-wide cap per class.
type RateLimitGlobal struct {
	Public    int `mapstructure:"public"`
	User      int `mapstructure:"user"`
	Admin     int `mapstructure:"admin"`
	Sensitive int `mapstructure:"sensitive"`
}

// Artifact storage backend names.
const (
	StorageTypeLocal = "local"
	StorageTypeS3    = "s3"
)

// Artifact storage defaults and bounds.
const (
	DefaultStorageLocalRoot = "/rdgen-data"
	DefaultSignedURLTTL     = time.Hour
	MaxSignedURLTTL         = artifactstore.MaxSignedURLTTL
)

// Storage configures where client-build artifacts and update payloads live.
// Resolve is the single owner of its defaults, backend selection and
// validation.
type Storage struct {
	Type         string        `mapstructure:"type"`
	Local        StorageLocal  `mapstructure:"local"`
	S3           StorageS3     `mapstructure:"s3"`
	SignedURLTTL time.Duration `mapstructure:"signed-url-ttl"`
}

// StorageLocal configures the filesystem backend.
type StorageLocal struct {
	Root string `mapstructure:"root"`
}

// StorageS3 configures the S3-compatible backend. AccessKey and SecretKey are
// confidential: they are redacted from String and never included in errors.
type StorageS3 struct {
	Endpoint       string `mapstructure:"endpoint"`
	Region         string `mapstructure:"region"`
	Bucket         string `mapstructure:"bucket"`
	Prefix         string `mapstructure:"prefix"`
	AccessKey      string `mapstructure:"access-key" json:"-"`
	SecretKey      string `mapstructure:"secret-key" json:"-"`
	Secure         bool   `mapstructure:"secure"`
	PathStyle      bool   `mapstructure:"path-style"`
	PublicEndpoint string `mapstructure:"public-endpoint"`
}

// String redacts the credential fields so a logged Config cannot leak them.
func (s StorageS3) String() string {
	return fmt.Sprintf(
		"{endpoint:%q region:%q bucket:%q prefix:%q access-key:%q secret-key:%q secure:%t path-style:%t public-endpoint:%q}",
		s.Endpoint, s.Region, s.Bucket, s.Prefix, redactStorageSecret(s.AccessKey),
		redactStorageSecret(s.SecretKey), s.Secure, s.PathStyle, s.PublicEndpoint,
	)
}

// GoString keeps %#v from printing the credentials.
func (s StorageS3) GoString() string {
	return s.String()
}

func redactStorageSecret(secret string) string {
	if secret == "" {
		return ""
	}
	return "[redacted]"
}

// EffectiveType returns the selected artifact backend without validating it.
// An explicit type wins; an empty type selects s3 when a bucket is configured
// and local otherwise.
func (s Storage) EffectiveType() string {
	typ := strings.ToLower(strings.TrimSpace(s.Type))
	if typ != "" {
		return typ
	}
	if strings.TrimSpace(s.S3.Bucket) != "" {
		return StorageTypeS3
	}
	return StorageTypeLocal
}

// EffectiveLocalRoot returns the configured local artifact root, normalized
// when valid, or the packaged default when unset.
func (s Storage) EffectiveLocalRoot() string {
	root := strings.TrimSpace(s.Local.Root)
	if root == "" {
		return DefaultStorageLocalRoot
	}
	if clean, err := NormalizeLocalArtifactRoot(root); err == nil {
		return clean
	}
	return root
}

// NormalizeLocalArtifactRoot validates a local artifact root and returns its
// clean canonical path. Equivalent forms such as a trailing separator or "."
// segments normalize to the same path; non-absolute paths, NUL, empty values,
// parent traversal segments and the filesystem root are rejected.
func NormalizeLocalArtifactRoot(root string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", errors.New("storage.local.root must not be empty")
	}
	if strings.ContainsRune(root, 0) {
		return "", errors.New("storage.local.root must not contain NUL")
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("storage.local.root must be an absolute path, got %q", root)
	}
	for _, segment := range strings.Split(filepath.ToSlash(root), "/") {
		if segment == ".." {
			return "", fmt.Errorf("storage.local.root must not contain parent traversal, got %q", root)
		}
	}
	clean := filepath.Clean(root)
	if clean == filepath.VolumeName(clean)+string(filepath.Separator) {
		return "", fmt.Errorf("storage.local.root must not be the filesystem root %q", clean)
	}
	return clean, nil
}

// ValidateLocalArtifactRoot checks the shape of a local artifact root before
// it is walked or written. Filesystem symlink checks belong to the walk and
// restore write paths.
func ValidateLocalArtifactRoot(root string) error {
	_, err := NormalizeLocalArtifactRoot(root)
	return err
}

// ResolveLocal reads only the storage fields that locate the local artifact
// directory, without applying defaults or validating S3 settings. Offline
// restore and backup use it so a malformed unrelated storage setting cannot
// block recovery and an unset root stays distinguishable from the default.
// EffectiveType and EffectiveLocalRoot apply the defaults; Resolve remains the
// startup validator.
func (s *Storage) ResolveLocal(v *viper.Viper) {
	if v == nil {
		return
	}
	s.Type = strings.ToLower(strings.TrimSpace(v.GetString("storage.type")))
	s.Local.Root = strings.TrimSpace(v.GetString("storage.local.root"))
	if clean, err := NormalizeLocalArtifactRoot(s.Local.Root); err == nil {
		s.Local.Root = clean
	}
	s.S3.Bucket = strings.TrimSpace(v.GetString("storage.s3.bucket"))
}

// Resolve reads the storage settings from v, applies the documented defaults
// and validates the effective backend. An explicit type wins; an empty type
// selects s3 when a bucket is configured and local otherwise. Invalid values
// are returned as errors, never silently replaced by defaults. This validates
// configuration syntax only (endpoint/public-endpoint URL shape, prefix, TTL):
// reachability, credentials and bucket access are first-use concerns owned by
// the artifact store.
func (s *Storage) Resolve(v *viper.Viper) error {
	if v == nil {
		return fmt.Errorf("storage: no configuration source")
	}
	s.Type = strings.ToLower(strings.TrimSpace(v.GetString("storage.type")))
	s.Local.Root = strings.TrimSpace(v.GetString("storage.local.root"))
	s.S3.Endpoint = strings.TrimSpace(v.GetString("storage.s3.endpoint"))
	s.S3.Region = strings.TrimSpace(v.GetString("storage.s3.region"))
	s.S3.Bucket = strings.TrimSpace(v.GetString("storage.s3.bucket"))
	s.S3.Prefix = strings.TrimSpace(v.GetString("storage.s3.prefix"))
	s.S3.AccessKey = v.GetString("storage.s3.access-key")
	s.S3.SecretKey = v.GetString("storage.s3.secret-key")
	s.S3.PublicEndpoint = strings.TrimSpace(v.GetString("storage.s3.public-endpoint"))
	s.S3.PathStyle = v.GetBool("storage.s3.path-style")
	// Absence means true; an explicit false must stay false.
	s.S3.Secure = true
	if v.IsSet("storage.s3.secure") {
		s.S3.Secure = v.GetBool("storage.s3.secure")
	}
	root, err := NormalizeLocalArtifactRoot(s.EffectiveLocalRoot())
	if err != nil {
		return err
	}
	s.Local.Root = root

	typ := s.EffectiveType()
	switch typ {
	case StorageTypeLocal:
		// Only the root is required; S3 settings are ignored.
	case StorageTypeS3:
		if s.S3.Bucket == "" {
			return fmt.Errorf("storage.s3.bucket is required when storage.type is %q", StorageTypeS3)
		}
		if s.S3.Endpoint == "" {
			return fmt.Errorf("storage.s3.endpoint is required when storage.type is %q", StorageTypeS3)
		}
		if _, err := artifactstore.NormalizeEndpoint(s.S3.Endpoint, s.S3.Secure); err != nil {
			return fmt.Errorf("storage.s3.endpoint: %w", err)
		}
		if s.S3.PublicEndpoint != "" {
			if _, err := artifactstore.NormalizeEndpoint(s.S3.PublicEndpoint, s.S3.Secure); err != nil {
				return fmt.Errorf("storage.s3.public-endpoint: %w", err)
			}
		}
		if (s.S3.AccessKey == "") != (s.S3.SecretKey == "") {
			return fmt.Errorf("storage.s3.access-key and storage.s3.secret-key must be set together")
		}
		prefix, err := artifactstore.NormalizeStorePrefix(s.S3.Prefix)
		if err != nil {
			return fmt.Errorf("storage.s3.prefix: %w", err)
		}
		s.S3.Prefix = prefix
	default:
		return fmt.Errorf("storage.type must be %q or %q, got %q", StorageTypeLocal, StorageTypeS3, typ)
	}

	s.SignedURLTTL = DefaultSignedURLTTL
	if v.IsSet("storage.signed-url-ttl") {
		s.SignedURLTTL = v.GetDuration("storage.signed-url-ttl")
	}
	if s.SignedURLTTL <= 0 || s.SignedURLTTL > MaxSignedURLTTL {
		return fmt.Errorf("storage.signed-url-ttl must be greater than 0 and at most %s", MaxSignedURLTTL)
	}
	s.Type = typ
	return nil
}

// DefaultInternalPort is the loopback-only port on which HBBS asks the API
// for registration-continuity policy. It is never published.
const DefaultInternalPort = 21120

// InternalPortEnv is the single representation of the internal policy port.
// HBBS and the Go API both read it directly; there is no config-file setting.
const InternalPortEnv = "RUSTDESK_API_ADMIN_INTERNAL_PORT"

// InternalPort resolves the loopback-only policy port from the deployment
// environment. Unset or empty selects DefaultInternalPort. A malformed or
// out-of-range value is returned as an error, never silently replaced by the
// default; callers must treat it as a startup error. HBBS treats the same
// value as unavailable and fails closed.
func InternalPort() (int, error) {
	return InternalPortFrom(os.LookupEnv)
}

// InternalPortFrom resolves the policy port from an environment lookup. It is
// the same precedence for the process environment and for the deployment .env
// file the offline doctor reads.
func InternalPortFrom(lookup func(string) (string, bool)) (int, error) {
	raw, ok := lookup(InternalPortEnv)
	if !ok || strings.TrimSpace(raw) == "" {
		return DefaultInternalPort, nil
	}
	port, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%s must be a TCP port in 1..65535, got %q", InternalPortEnv, raw)
	}
	return port, nil
}

// DefaultAuditRetentionDays is the default number of days audit/login history
// is kept. An explicit 0 keeps history forever.
const DefaultAuditRetentionDays = 90

// Audit bounds stored audit/login history. Retention defaults to
// DefaultAuditRetentionDays days; an explicit 0 keeps rows forever.
type Audit struct {
	// RetentionDays purges AuditConn, AuditFile, LoginLog, ServerCmdAudit and
	// ServerAudit rows older than this many days. 0 = keep forever; a positive
	// value enables the daily bounded purge.
	RetentionDays int `mapstructure:"retention-days"`
}

type Admin struct {
	Title           string `mapstructure:"title"`
	Hello           string `mapstructure:"hello"`
	HelloFile       string `mapstructure:"hello-file"`
	IdServerPort    int    `mapstructure:"id-server-port"`
	RelayServerPort int    `mapstructure:"relay-server-port"`
}

// Pre-login report budget keys and their environment names. An explicit value
// (config file or environment) must be positive; an absent one selects the
// documented default in utils (sysinfo/audit 300, switch-grant 60 requests per
// minute). HTTP heartbeats have no per-IP budget.
const (
	ReportRateKey      = "app.report-rate-per-minute"
	ReportRateEnv      = "RUSTDESK_API_APP_REPORT_RATE_PER_MINUTE"
	SwitchGrantRateKey = "app.switch-grant-rate-per-minute"
	SwitchGrantRateEnv = "RUSTDESK_API_APP_SWITCH_GRANT_RATE_PER_MINUTE"
)

// ResolveReportRates loads the effective pre-login budgets from viper into the
// App fields, so an environment-only value is not lost when the config file
// does not declare the key (viper.Unmarshal ignores env-only keys). Absent
// values become zero and select the documented defaults in utils.
func (a *App) ResolveReportRates(v *viper.Viper) {
	if v == nil {
		return
	}
	a.ReportRatePerMinute = v.GetInt(ReportRateKey)
	a.SwitchGrantRatePerMinute = v.GetInt(SwitchGrantRateKey)
}

// ValidateReportRates rejects an explicitly configured pre-login budget that is
// not positive. Explicit presence is detected from viper.InConfig for the
// config file and os.LookupEnv for the environment, so absence (which selects
// the documented default) is distinguished from an explicit zero or negative
// value (a startup error, never a silent default). The effective value comes
// from viper when available, so an environment value is honored even when the
// config file does not declare the key.
func (a *App) ValidateReportRates(v *viper.Viper) error {
	effective := func(key string, fallback int) int {
		if v != nil {
			return v.GetInt(key)
		}
		return fallback
	}
	for _, setting := range []struct {
		key   string
		env   string
		value int
	}{
		{ReportRateKey, ReportRateEnv, a.ReportRatePerMinute},
		{SwitchGrantRateKey, SwitchGrantRateEnv, a.SwitchGrantRatePerMinute},
	} {
		_, envSet := os.LookupEnv(setting.env)
		if !envSet && (v == nil || !v.InConfig(setting.key)) {
			continue
		}
		if value := effective(setting.key, setting.value); value <= 0 {
			return fmt.Errorf(
				"%s must be a positive integer (requests per minute), got %d",
				setting.env, value,
			)
		}
	}
	return nil
}

type Config struct {
	Lang       string `mapstructure:"lang"`
	App        App
	Admin      Admin
	Audit      Audit
	Backup     Backup
	Gorm       Gorm
	Mysql      Mysql
	Postgresql Postgresql
	Gin        Gin
	Logger     Logger
	Jwt        Jwt
	Rustdesk   Rustdesk
	Proxy      Proxy
	Ldap       Ldap
	License    License
	Storage    Storage
}

func (a *Admin) Init() {
	if a.IdServerPort == 0 {
		a.IdServerPort = DefaultIdServerPort
	}
	if a.RelayServerPort == 0 {
		a.RelayServerPort = DefaultRelayServerPort
	}
}

// RelayPortEnv is the deployment variable that owns HBBR's local port: hbbr
// listens on it, HBBS delivers relay grants to it, and the API derives its
// local relay command/WebSocket port from it.
const RelayPortEnv = "HBBR_PORT"

// LocalRelayPort resolves the local HBBR port. HBBR_PORT, when set to a TCP
// port, wins over configured (admin.relay-server-port, which viper fills from
// RUSTDESK_API_ADMIN_RELAY_SERVER_PORT or the config file). Unset or empty
// HBBR_PORT keeps that configured value, defaulting to DefaultRelayServerPort.
// An invalid HBBR_PORT returns the fallback port together with an error: the
// caller must report it, so the value is never silently ignored. HBBS treats
// the same value as unavailable and fails closed.
func LocalRelayPort(configured int) (int, error) {
	return LocalRelayPortFrom(os.LookupEnv, configured)
}

// LocalRelayPortFrom resolves the local relay port from an environment lookup
// over the configured fallback. It is the same precedence for the process
// environment and for the deployment .env file the offline doctor reads.
func LocalRelayPortFrom(lookup func(string) (string, bool), configured int) (int, error) {
	fallback := configured
	if fallback <= 0 {
		fallback = DefaultRelayServerPort
	}
	raw, ok := lookup(RelayPortEnv)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	port, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || port < 1 || port > 65535 {
		return fallback, fmt.Errorf(
			"%s must be a TCP port in 1..65535, got %q; keeping %d", RelayPortEnv, raw, fallback,
		)
	}
	return port, nil
}

// freeQuotaNames is the bounded v1 Free-tier quota vocabulary whose
// environment overrides are bound explicitly. model.LicenseQuotaNames is the
// authoritative set (the config package stays independent of model); a test
// keeps the two identical.
var freeQuotaNames = []string{
	"users",
	"managed_devices",
	"relay_channels",
	"address_book_entries",
	"assignments",
}

// readConfig keeps YAML and environment precedence identical for both API
// startup and the native key-generation preflight.
func readConfig(v *viper.Viper, path string) error {
	if err := readConfigFile(v, path, false); err != nil {
		return err
	}
	return nil
}

// LoadForRestore loads deployment configuration for the offline restore
// command. A missing configuration file is allowed (the archive may be the
// only surviving copy), but an unreadable or malformed one is an error. It
// resolves only the local storage location so an unrelated malformed S3
// setting cannot block restoring local data, and it never opens a database.
func LoadForRestore(cfg *Config, path string) (*viper.Viper, error) {
	return loadOffline(cfg, path, offlineStorageLocal)
}

// LoadForBackup loads deployment configuration for the local backup command.
// A missing configuration file is allowed like the restore path: the packaged
// defaults still resolve the data roots, and the archive records only a
// configuration file that exists. It resolves the local storage location
// without requiring S3 settings to be valid, and it never opens a database.
func LoadForBackup(cfg *Config, path string) (*viper.Viper, error) {
	return loadOffline(cfg, path, offlineStorageLocal)
}

// LoadForDiagnostics loads deployment configuration for the read-only
// upgrade doctor. A missing configuration file is allowed (the operator may
// run the doctor before one exists), but an unreadable or malformed one is an
// error. It never opens a database, and it resolves the artifact storage
// settings because the doctor reports the effective storage mode.
func LoadForDiagnostics(cfg *Config, path string) (*viper.Viper, error) {
	return loadOffline(cfg, path, offlineStorageFull)
}

type offlineStorageMode int

const (
	// offlineStorageLocal derives the local artifact location without
	// validating backend-specific S3 settings.
	offlineStorageLocal offlineStorageMode = iota
	// offlineStorageFull validates the complete storage configuration.
	offlineStorageFull
)

// loadOffline loads deployment configuration without opening a database.
func loadOffline(cfg *Config, path string, storageMode offlineStorageMode) (*viper.Viper, error) {
	v := viper.New()
	if err := readConfigFile(v, path, true); err != nil {
		return nil, err
	}
	if err := v.Unmarshal(cfg); err != nil {
		return nil, err
	}
	applyDirectEnvKeys(v, cfg)
	switch storageMode {
	case offlineStorageLocal:
		cfg.Storage.ResolveLocal(v)
	case offlineStorageFull:
		if err := cfg.Storage.Resolve(v); err != nil {
			return nil, err
		}
	}
	cfg.Admin.Init()
	return v, nil
}

// applyDirectEnvKeys reads the keys that must work even when the YAML file is
// missing. Viper's Unmarshal ignores automatic-environment keys that no YAML
// key or explicit binding declares, so an archive-only restore (.env without a
// config file) would otherwise see empty database settings. Direct lookup
// resolves environment over YAML, exactly like startup.
func applyDirectEnvKeys(v *viper.Viper, cfg *Config) {
	cfg.Rustdesk.KeyFile = v.GetString("rustdesk.key-file")
	cfg.Gorm.Type = v.GetString("gorm.type")
	cfg.Mysql.Addr = v.GetString("mysql.addr")
	cfg.Mysql.Username = v.GetString("mysql.username")
	cfg.Mysql.Password = v.GetString("mysql.password")
	cfg.Mysql.Dbname = v.GetString("mysql.dbname")
	cfg.Mysql.Tls = v.GetString("mysql.tls")
	cfg.Postgresql.Host = v.GetString("postgresql.host")
	cfg.Postgresql.Port = v.GetString("postgresql.port")
	cfg.Postgresql.User = v.GetString("postgresql.user")
	cfg.Postgresql.Password = v.GetString("postgresql.password")
	cfg.Postgresql.Dbname = v.GetString("postgresql.dbname")
	cfg.Postgresql.Sslmode = v.GetString("postgresql.sslmode")
	cfg.Postgresql.TimeZone = v.GetString("postgresql.time-zone")
}

// readConfigFile applies the shared defaults and environment bindings, then
// reads the YAML file. allowMissing tolerates an absent file for the restore
// path only.
func readConfigFile(v *viper.Viper, path string, allowMissing bool) error {
	if path == "" {
		path = DefaultConfig
	}
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.SetEnvPrefix("RUSTDESK_API")
	v.SetDefault("app.require-admin-mfa", false)
	v.SetDefault("app.require-org-admin-mfa", false)
	v.SetDefault("app.organizations-enabled", false)
	v.SetDefault("app.show-swagger", 1)
	v.SetDefault("gorm.type", TypeSqlite)
	v.SetDefault("gorm.max-idle-conns", DefaultMaxIdleConns)
	v.SetDefault("gorm.max-open-conns", DefaultMaxOpenConns)
	v.SetDefault("gorm.conn-max-lifetime", DefaultConnMaxLifetime)
	v.SetDefault("gorm.conn-max-idle-time", DefaultConnMaxIdleTime)
	v.SetDefault("gorm.connect-timeout", DefaultConnectTimeout)
	v.SetDefault("postgresql.time-zone", DefaultPostgresqlTimeZone)
	v.SetDefault("audit.retention-days", DefaultAuditRetentionDays)
	// Protective starting defaults for the commercial relay context, not
	// final tariffs: an operator overrides them per deployment.
	v.SetDefault("license.relay.free-channels", 1)
	v.SetDefault("license.relay.free-bandwidth-mbps", 5)
	v.SetDefault("license.relay.pro-bandwidth-mbps", 32)
	// Bind database keys explicitly so environment overrides also work with
	// older config files that omit the keys or their sections.
	for _, key := range []string{
		"gorm.type",
		"gorm.max-idle-conns",
		"gorm.max-open-conns",
		"gorm.conn-max-lifetime",
		"gorm.conn-max-idle-time",
		"gorm.connect-timeout",
		"mysql.username",
		"mysql.password",
		"mysql.addr",
		"mysql.dbname",
		"mysql.tls",
		"postgresql.host",
		"postgresql.port",
		"postgresql.user",
		"postgresql.password",
		"postgresql.dbname",
		"postgresql.sslmode",
		"postgresql.time-zone",
	} {
		_ = v.BindEnv(key)
	}
	// Bind the request-protection keys explicitly so RUSTDESK_API_APP_*
	// overrides work even with an older config file that predates them.
	for _, key := range []string{
		"app.organizations-enabled",
		"app.require-org-admin-mfa",
		"app.request-body-limit",
		"app.request-body-limit-upload",
		"app.rate-limit.disable",
		"app.rate-limit.window",
		"app.rate-limit.max-entries",
		"app.rate-limit.public",
		"app.rate-limit.user",
		"app.rate-limit.admin",
		"app.rate-limit.sensitive",
		"app.rate-limit.per-user.user",
		"app.rate-limit.per-user.admin",
		"app.rate-limit.per-user.sensitive",
		"app.rate-limit.global.public",
		"app.rate-limit.global.user",
		"app.rate-limit.global.admin",
		"app.rate-limit.global.sensitive",
		"audit.retention-days",
		"backup.enabled",
	} {
		_ = v.BindEnv(key)
	}
	// Bind the artifact-storage keys explicitly so RUSTDESK_API_STORAGE_*
	// overrides work even with an older config file that predates them.
	for _, key := range []string{
		"storage.type",
		"storage.local.root",
		"storage.s3.endpoint",
		"storage.s3.region",
		"storage.s3.bucket",
		"storage.s3.prefix",
		"storage.s3.access-key",
		"storage.s3.secret-key",
		"storage.s3.secure",
		"storage.s3.path-style",
		"storage.s3.public-endpoint",
		"storage.signed-url-ttl",
	} {
		_ = v.BindEnv(key)
	}
	// Bind the license keys explicitly so RUSTDESK_API_LICENSE_* overrides work
	// even with an older config file that predates them.
	for _, key := range []string{
		"license.public-keys",
		"license.clock-skew",
		"license.relay.free-channels",
		"license.relay.free-bandwidth-mbps",
		"license.relay.pro-bandwidth-mbps",
	} {
		_ = v.BindEnv(key)
	}
	// Bind each bounded Free-tier quota explicitly: a map entry cannot be
	// overridden through the parent key, and an older config file may not
	// list it at all.
	for _, name := range freeQuotaNames {
		_ = v.BindEnv("license.free-quotas." + name)
	}
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	err := v.ReadInConfig()
	if err != nil && allowMissing && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Init loads deployment configuration before persisted product settings.
func Init(rowVal *Config, path string) *viper.Viper {
	v := viper.GetViper()
	if err := readConfig(v, path); err != nil {
		panic(fmt.Errorf("fatal error config file: %w", err))
	}
	warnRetiredHeartbeatRate(v)
	if err := v.Unmarshal(rowVal); err != nil {
		panic(fmt.Errorf("fatal error config: %w", err))
	}
	if err := rowVal.License.Relay.Validate(); err != nil {
		panic(fmt.Errorf("fatal error config: %w", err))
	}
	if err := rowVal.Storage.Resolve(v); err != nil {
		panic(fmt.Errorf("fatal error config: %w", err))
	}
	if err := resolveLDAPTLS(v, &rowVal.Ldap); err != nil {
		panic(err)
	}
	// Direct lookup also handles environment-only keys in a minimal YAML.
	applyDirectEnvKeys(v, rowVal)
	if err := rowVal.Rustdesk.LoadKeyFile(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if err := checkLegacyPublicKey(v, &rowVal.Rustdesk); err != nil {
		panic(err)
	}
	rowVal.Admin.Init()
	return v
}
