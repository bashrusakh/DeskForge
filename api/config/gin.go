package config

import (
	"errors"
	"net"
	"os"
	"strings"
)

type Gin struct {
	ApiAddr       string `mapstructure:"api-addr"`
	Mode          string
	ResourcesPath string `mapstructure:"resources-path"`
	TrustProxy    string `mapstructure:"trust-proxy"`
}

// ValidateTrustedProxies checks a comma-separated trusted reverse-proxy list:
// IP addresses or CIDRs, never a zero-length prefix. `0.0.0.0/0` or `::/0`
// would trust every peer, letting any client spoof forwarded headers and the
// client IP that feeds rate limits, audit and login thresholds. The empty
// value is valid and trusts no proxy. It is the one validator for every
// representation (config file, environment, product setting) and mirrors the
// Rust parser used by HBBS/HBBR (server/src/common.rs).
func ValidateTrustedProxies(value string) error {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if net.ParseIP(item) != nil {
			continue
		}
		_, network, err := net.ParseCIDR(item)
		if err != nil {
			return errors.New("expected comma-separated proxy IP addresses or CIDRs")
		}
		if bits, _ := network.Mask.Size(); bits == 0 {
			return errors.New("trusting all proxies is not allowed")
		}
	}
	return nil
}

// TrustedProxyEnabled reports whether forwarded client-IP headers may be
// trusted. Standalone TLS (DESKFORGE_DOMAIN) terminates at the API itself, so
// no proxy header is trusted; otherwise trust requires an explicit
// gin.trust-proxy value. Without it, Gin's unsafe trust-all default is
// disabled at startup and ClientIP is the direct peer address.
func (g Gin) TrustedProxyEnabled() bool {
	return os.Getenv("DESKFORGE_DOMAIN") == "" && g.TrustProxy != ""
}
