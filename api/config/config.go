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
	ApiBase          string        `mapstructure:"api-base"`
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
	raw, ok := os.LookupEnv(InternalPortEnv)
	if !ok || strings.TrimSpace(raw) == "" {
		return DefaultInternalPort, nil
	}
	port, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("%s must be a TCP port in 1..65535, got %q", InternalPortEnv, raw)
	}
	return port, nil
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
	fallback := configured
	if fallback <= 0 {
		fallback = DefaultRelayServerPort
	}
	raw, ok := os.LookupEnv(RelayPortEnv)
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
	if path == "" {
		path = DefaultConfig
	}
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.SetEnvPrefix("RUSTDESK_API")
	v.SetDefault("app.require-admin-mfa", false)
	v.SetDefault("app.show-swagger", 1)
	// Protective starting defaults for the commercial relay context, not
	// final tariffs: an operator overrides them per deployment.
	v.SetDefault("license.relay.free-channels", 1)
	v.SetDefault("license.relay.free-bandwidth-mbps", 5)
	v.SetDefault("license.relay.pro-bandwidth-mbps", 32)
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
	return v.ReadInConfig()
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
	rowVal.Admin.Init()
	return v
}
