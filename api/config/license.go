package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// DefaultLicenseClockSkew is the tolerance applied when comparing the system
// clock with the persisted watermark. A smaller clock rollback is treated as
// ordinary NTP jitter instead of an attack.
const DefaultLicenseClockSkew = 5 * time.Minute

// License configures offline license verification for the commercial mode.
// Commercial mode is opt-in: an installation with no license configuration and
// the default "off" activation profile behaves exactly like a fully featured
// self-hosted installation.
type License struct {
	// PublicKeys is a comma-separated list of standard base64 encoded Ed25519
	// public keys (32 bytes each). Multiple keys support rotation: a license is
	// accepted when any configured key verifies it. There is deliberately no
	// default key, and a private key (64 bytes) is rejected.
	PublicKeys string `mapstructure:"public-keys"`
	// ClockSkew is how far the system clock may sit behind the monotonic
	// watermark before a clock rollback is declared. Zero selects
	// DefaultLicenseClockSkew.
	ClockSkew time.Duration `mapstructure:"clock-skew"`
	// FreeQuotas are the quota limits applied when commercial mode is active
	// but no valid license is present (the Free tier). Names come from the
	// bounded quota vocabulary; a zero or unset entry means no limit and logs
	// a warning. Exception: relay_channels is a concurrent-pair cap carried to
	// HBBR, and a zero or unset entry there means "use the per-user default
	// from license.relay.free-channels" (itself 0 = no cap, like the other
	// relay caps; never a hidden number). Tariff numbers are deployment policy
	// and are never hard-coded.
	FreeQuotas map[string]uint64 `mapstructure:"free-quotas"`
	// Relay is the commercial relay context HBBS hands to HBBR with each
	// admission. These are protective starting defaults, not final tariffs.
	Relay LicenseRelay `mapstructure:"relay"`
}

// LicenseRelay configures the bounded commercial context of relay admissions.
// The values are deployment policy: they are read from the signed license or
// this configuration and are never hard-coded in the relay. Bandwidth is in
// Mb/s with the same binary unit as HBBR's own bandwidth settings (1 Mb/s =
// 1024 kbit/s). A zero value disables that commercial cap for the dimension;
// the channels field only applies to authenticated Free users and the
// bandwidth fields are per relay pair.
type LicenseRelay struct {
	// FreeChannels is the per-user concurrent outgoing relay pair cap of the
	// Free tier. The starter profile uses 1.
	FreeChannels uint64 `mapstructure:"free-channels"`
	// FreeBandwidthMbps is the per-pair bandwidth cap of the Free tier.
	FreeBandwidthMbps float64 `mapstructure:"free-bandwidth-mbps"`
	// ProBandwidthMbps is the per-pair bandwidth cap of the Pro tier. It never
	// raises HBBR's protective SINGLE_BANDWIDTH cap, only lowers it.
	ProBandwidthMbps float64 `mapstructure:"pro-bandwidth-mbps"`
}

// Validate rejects explicit relay caps that cannot be caps. Zero keeps its
// documented meaning (no commercial cap for that dimension); a negative, NaN
// or infinite value is a configuration error instead of silently disabling a
// cap the operator asked for.
func (r LicenseRelay) Validate() error {
	for _, entry := range []struct {
		name  string
		value float64
	}{
		{"license.relay.free-bandwidth-mbps", r.FreeBandwidthMbps},
		{"license.relay.pro-bandwidth-mbps", r.ProBandwidthMbps},
	} {
		if math.IsNaN(entry.value) || math.IsInf(entry.value, 0) || entry.value < 0 {
			return fmt.Errorf("%s must be a finite non-negative number, got %v", entry.name, entry.value)
		}
	}
	return nil
}

// EffectiveClockSkew resolves the configured skew with the protective default.
func (l License) EffectiveClockSkew() time.Duration {
	if l.ClockSkew <= 0 {
		return DefaultLicenseClockSkew
	}
	return l.ClockSkew
}

// PublicKeyStrings splits the configured comma-separated key list, trimming
// whitespace and dropping empty entries. It never returns key material in an
// error.
func (l License) PublicKeyStrings() []string {
	parts := strings.Split(l.PublicKeys, ",")
	keys := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			keys = append(keys, part)
		}
	}
	return keys
}

// ParsePublicKeys validates and decodes every configured key.
func (l License) ParsePublicKeys() ([]ed25519.PublicKey, error) {
	values := l.PublicKeyStrings()
	keys := make([]ed25519.PublicKey, 0, len(values))
	for i, value := range values {
		key, err := ParseLicensePublicKey(value)
		if err != nil {
			return nil, fmt.Errorf("license public key %d: %w", i+1, err)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// ErrLicensePublicKeyInvalid is returned for a key that is not the standard
// base64 encoding of exactly one 32-byte Ed25519 public key. The offending
// value is never included in the error.
var ErrLicensePublicKeyInvalid = errors.New("not a base64 Ed25519 public key (32 bytes)")

// ParseLicensePublicKey decodes one configured public key. A 64-byte Ed25519
// private key is rejected by the exact length check. A 32-byte private seed is
// indistinguishable from a public key on the wire, so it cannot be structurally
// rejected: operators must configure public keys only (a seed used as a key
// simply never verifies anything).
func ParseLicensePublicKey(value string) (ed25519.PublicKey, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, ErrLicensePublicKeyInvalid
	}
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, ErrLicensePublicKeyInvalid
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, ErrLicensePublicKeyInvalid
	}
	return ed25519.PublicKey(raw), nil
}
