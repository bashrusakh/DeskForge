package config

import (
	"fmt"
	"os"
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
	// class has its own token bucket; non-positive values select the
	// documented defaults in utils (heartbeat 1200, sysinfo/audit 300).
	HeartbeatRatePerMinute int `mapstructure:"heartbeat-rate-per-minute"`
	ReportRatePerMinute    int `mapstructure:"report-rate-per-minute"`

	// DownloadKeyTTL — время жизни capability-ссылки на скачивание билда
	// <=0 => дефолт 7 дней (см. CustomBuild.Create).
	DownloadKeyTTL time.Duration `mapstructure:"download-key-ttl"`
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


// ReadEnv
func ReadEnv(rowVal interface{}) *viper.Viper {
	v := viper.New()
	v.AutomaticEnv()
	if err := v.Unmarshal(rowVal); err != nil {
		fmt.Println(err)
	}
	return v
}

