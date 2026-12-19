package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const (
	DebugMode     = "debug"
	ReleaseMode   = "release"
	DefaultConfig = "conf/config.yaml"
)

type App struct {
	WebClient        int           `mapstructure:"web-client"`
	Register         bool          `mapstructure:"register"`
	RegisterStatus   int           `mapstructure:"register-status"`
	ShowSwagger      int           `mapstructure:"show-swagger"`
	TokenExpire      time.Duration `mapstructure:"token-expire"`
	WebSso           bool          `mapstructure:"web-sso"`
	DisablePwdLogin  bool          `mapstructure:"disable-pwd-login"`
	RequireAdminMFA  bool          `mapstructure:"require-admin-mfa"`
	CaptchaThreshold int           `mapstructure:"captcha-threshold"`
	BanThreshold     int           `mapstructure:"ban-threshold"`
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

// DefaultInternalPort is the loopback-only port on which HBBS asks the API
// for registration-continuity policy. It is never published.
const DefaultInternalPort = 21120

// InternalPortEnv is the single authoritative representation of the internal
// command port, shared with HBBS (server/src/api_policy.rs). It is read from
// the process environment only: a config-file value would let the API listen
// on a port HBBS never queries.
const InternalPortEnv = "RUSTDESK_API_ADMIN_INTERNAL_PORT"

type Admin struct {
	Title           string `mapstructure:"title"`
	Hello           string `mapstructure:"hello"`
	HelloFile       string `mapstructure:"hello-file"`
	IdServerPort    int    `mapstructure:"id-server-port"`
	RelayServerPort int    `mapstructure:"relay-server-port"`
	// InternalPort is environment-only (InternalPortEnv); it deliberately has
	// no config-file representation.
	InternalPort int `mapstructure:"-"`
}

// Audit bounds stored audit/login history. Retention is opt-in: zero keeps
// rows forever and is the default.
type Audit struct {
	// RetentionDays purges AuditConn, AuditFile, LoginLog and ServerCmdAudit
	// rows older than this many days. 0 = keep forever; a positive value
	// enables the daily bounded purge.
	RetentionDays int `mapstructure:"retention-days"`
}

type Config struct {
	Lang       string `mapstructure:"lang"`
	App        App
	Admin      Admin
	Audit      Audit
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
}

// LocalPasswordLoginDisabled reports whether the local account password entry
// is closed. disable-pwd-login closes it, but an enabled LDAP directory is
// still a password authentication entry (and is never gated by the tariff), so
// it keeps the login path open.
func (c Config) LocalPasswordLoginDisabled() bool {
	return c.App.DisablePwdLogin && !c.Ldap.Enable
}

func (a *Admin) Init() {
	if a.IdServerPort == 0 {
		a.IdServerPort = DefaultIdServerPort
	}
	if a.RelayServerPort == 0 {
		a.RelayServerPort = DefaultRelayServerPort
	}
	if a.InternalPort == 0 {
		a.InternalPort = DefaultInternalPort
	}
}

// internalPortFromEnv resolves the shared internal port from the process
// environment, its only representation. Unset, empty, zero, out-of-range or
// unparsable values fall back to DefaultInternalPort with a warning, matching
// HBBS (server/src/api_policy.rs).
func internalPortFromEnv() int {
	raw, ok := os.LookupEnv(InternalPortEnv)
	if !ok || strings.TrimSpace(raw) == "" {
		return DefaultInternalPort
	}
	port, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || port <= 0 || port > 65535 {
		fmt.Fprintf(os.Stderr, "Invalid %s=%q, using %d\n", InternalPortEnv, raw, DefaultInternalPort)
		return DefaultInternalPort
	}
	return port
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
	if path == "" {
		path = DefaultConfig
	}
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.SetEnvPrefix("RUSTDESK_API")
	v.SetDefault("app.require-admin-mfa", false)
	// Protective starting defaults for the commercial relay context, not
	// final tariffs: an operator overrides them per deployment.
	v.SetDefault("license.relay.free-channels", 1)
	v.SetDefault("license.relay.free-bandwidth-mbps", 5)
	v.SetDefault("license.relay.pro-bandwidth-mbps", 32)
	// Bind the request-protection keys explicitly so RUSTDESK_API_APP_*
	// overrides work even with an older config file that predates them.
	for _, key := range []string{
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
	v.SetDefault("app.show-swagger", 1)
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	return v.ReadInConfig()
}

// Init loads deployment configuration before persisted product settings.
func Init(rowVal *Config, path string) *viper.Viper {
	v := viper.GetViper()
	if err := readConfig(v, path); err != nil {
		panic(fmt.Errorf("fatal error config file: %w", err))
	}
	if err := v.Unmarshal(rowVal); err != nil {
		panic(fmt.Errorf("fatal error config: %w", err))
	}
	if err := rowVal.License.Relay.Validate(); err != nil {
		panic(fmt.Errorf("fatal error config: %w", err))
	}
	if err := resolveLDAPTLS(v, &rowVal.Ldap); err != nil {
		panic(err)
	}
	// Direct lookup also handles an environment-only key-file in custom YAML.
	rowVal.Rustdesk.KeyFile = v.GetString("rustdesk.key-file")
	if err := rowVal.Rustdesk.LoadKeyFile(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if err := checkLegacyPublicKey(v, &rowVal.Rustdesk); err != nil {
		panic(err)
	}
	if v.InConfig("admin.internal-port") {
		fmt.Fprintln(os.Stderr, "Deprecated admin.internal-port in the config file is ignored; set RUSTDESK_API_ADMIN_INTERNAL_PORT instead.")
	}
	rowVal.Admin.InternalPort = internalPortFromEnv()
	rowVal.Admin.Init()
	return v
}
