package config

import "os"

type Gin struct {
	ApiAddr       string `mapstructure:"api-addr"`
	AdminAddr     string `mapstructure:"admin-addr"`
	Mode          string
	ResourcesPath string `mapstructure:"resources-path"`
	TrustProxy    string `mapstructure:"trust-proxy"`
}

// TrustedProxyEnabled reports whether forwarded client-IP headers may be
// trusted. Standalone TLS (DESKFORGE_DOMAIN) terminates at the API itself, so
// no proxy header is trusted; otherwise trust requires an explicit
// gin.trust-proxy value. Without it, Gin's unsafe trust-all default is
// disabled at startup and ClientIP is the direct peer address.
func (g Gin) TrustedProxyEnabled() bool {
	return os.Getenv("DESKFORGE_DOMAIN") == "" && g.TrustProxy != ""
}
