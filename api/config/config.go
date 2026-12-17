package config

import (
	"fmt"
	"github.com/spf13/viper"
	"strings"
	"time"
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

type Admin struct {
	Title           string `mapstructure:"title"`
	Hello           string `mapstructure:"hello"`
	HelloFile       string `mapstructure:"hello-file"`
	IdServerPort    int    `mapstructure:"id-server-port"`
	RelayServerPort int    `mapstructure:"relay-server-port"`
	InternalPort    int    `mapstructure:"internal-port"`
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
	Redis      Redis
	Cache      Cache
	Oss        Oss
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

// Init
func Init(rowVal *Config, path string) *viper.Viper {
	if path == "" {
		path = DefaultConfig
	}
	v := viper.GetViper()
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
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	err := v.ReadInConfig()
	if err != nil {
		panic(fmt.Errorf("Fatal error config file: %s \n", err))
	}
	/*
		v.WatchConfig()

			v.OnConfigChange(func(e fsnotify.Event) {

				fmt.Println("config file changed:", e.Name)
				if err2 := v.Unmarshal(rowVal); err2 != nil {
					fmt.Println(err2)
				}
				rowVal.Rustdesk.LoadKeyFile()
				rowVal.Rustdesk.ParsePort()
			})
	*/
	if err := v.Unmarshal(rowVal); err != nil {
		panic(fmt.Errorf("Fatal error config: %s \n", err))
	}
	rowVal.Rustdesk.LoadKeyFile()
	rowVal.Admin.Init()
	return v
}

// ReadEnv
func ReadEnv(rowVal interface{}) *viper.Viper {
	v := viper.New()
	v.AutomaticEnv()
	if err := v.Unmarshal(rowVal); err != nil {
		fmt.Println(err)
	}
	return v
}
