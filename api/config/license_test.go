package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"

	"rustdesk-server/api/model"
)

func TestParseLicensePublicKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseLicensePublicKey(base64.StdEncoding.EncodeToString(pub))
	if err != nil {
		t.Fatalf("valid public key rejected: %v", err)
	}
	if !key.Equal(pub) {
		t.Fatal("decoded key differs")
	}
	for name, value := range map[string]string{
		"empty":       "",
		"not base64":  "!!!",
		"private key": base64.StdEncoding.EncodeToString(priv),
		"short":       base64.StdEncoding.EncodeToString(pub[:16]),
	} {
		if _, err := ParseLicensePublicKey(value); !errors.Is(err, ErrLicensePublicKeyInvalid) {
			t.Fatalf("%s: error = %v, want invalid key", name, err)
		}
	}
}

func TestLicensePublicKeyList(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(pub)
	other := base64.StdEncoding.EncodeToString(otherPub)

	cfg := License{PublicKeys: " " + encoded + " , ," + other + " "}
	if got := cfg.PublicKeyStrings(); len(got) != 2 || got[0] != encoded || got[1] != other {
		t.Fatalf("key list = %v", got)
	}
	keys, err := cfg.ParsePublicKeys()
	if err != nil || len(keys) != 2 {
		t.Fatalf("parsed keys = %d, err = %v", len(keys), err)
	}

	cfg.PublicKeys = encoded + "," + "broken"
	if _, err := cfg.ParsePublicKeys(); err == nil {
		t.Fatal("invalid key in list accepted")
	}

	if got := (License{}).PublicKeyStrings(); len(got) != 0 {
		t.Fatalf("empty config keys = %v", got)
	}
	if _, err := (License{}).ParsePublicKeys(); err != nil {
		t.Fatalf("empty config: %v", err)
	}
}

func TestLicenseClockSkew(t *testing.T) {
	if got := (License{}).EffectiveClockSkew(); got != DefaultLicenseClockSkew {
		t.Fatalf("default skew = %v", got)
	}
	if got := (License{ClockSkew: time.Minute}).EffectiveClockSkew(); got != time.Minute {
		t.Fatalf("configured skew = %v", got)
	}
	if got := (License{ClockSkew: -time.Minute}).EffectiveClockSkew(); got != DefaultLicenseClockSkew {
		t.Fatalf("negative skew = %v", got)
	}
}

func TestFreeQuotaEnvironmentBindings(t *testing.T) {
	bound := make(map[string]bool, len(freeQuotaNames))
	for _, name := range freeQuotaNames {
		bound[name] = true
	}
	for _, name := range model.LicenseQuotaNames() {
		if !bound[name] {
			t.Fatalf("free quota %q has no environment binding", name)
		}
	}

	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("license:\n  free-quotas:\n    users: 4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range freeQuotaNames {
		t.Setenv("RUSTDESK_API_LICENSE_FREE_QUOTAS_"+strings.ToUpper(name), "")
	}
	var cfg Config
	Init(&cfg, path)
	if cfg.License.FreeQuotas[model.LicenseQuotaUsers] != 4 {
		t.Fatalf("users = %d, want 4 from YAML", cfg.License.FreeQuotas[model.LicenseQuotaUsers])
	}

	t.Setenv("RUSTDESK_API_LICENSE_FREE_QUOTAS_USERS", "7")
	t.Setenv("RUSTDESK_API_LICENSE_FREE_QUOTAS_RELAY_CHANNELS", "3")
	Init(&cfg, path)
	if cfg.License.FreeQuotas[model.LicenseQuotaUsers] != 7 {
		t.Fatalf("users = %d, want 7 from the environment", cfg.License.FreeQuotas[model.LicenseQuotaUsers])
	}
	if cfg.License.FreeQuotas[model.LicenseQuotaRelayChannels] != 3 {
		t.Fatalf("relay_channels = %d, want 3 from the environment", cfg.License.FreeQuotas[model.LicenseQuotaRelayChannels])
	}

	// An older config file without the map at all still receives the
	// explicitly bound environment entries.
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	viper.Reset()
	Init(&cfg, path)
	if cfg.License.FreeQuotas[model.LicenseQuotaUsers] != 7 {
		t.Fatalf("users = %d, want 7 from the environment without a YAML map", cfg.License.FreeQuotas[model.LicenseQuotaUsers])
	}
}

func TestLicenseRelayRejectsInvalidBandwidth(t *testing.T) {
	for _, valid := range []LicenseRelay{
		{},
		{FreeBandwidthMbps: 5, ProBandwidthMbps: 32},
		{FreeBandwidthMbps: 0, ProBandwidthMbps: 0.5},
	} {
		if err := valid.Validate(); err != nil {
			t.Fatalf("valid relay caps %+v rejected: %v", valid, err)
		}
	}
	for _, invalid := range []LicenseRelay{
		{FreeBandwidthMbps: -1},
		{ProBandwidthMbps: -0.5},
		{FreeBandwidthMbps: math.NaN()},
		{ProBandwidthMbps: math.Inf(1)},
		{ProBandwidthMbps: math.Inf(-1)},
	} {
		if err := invalid.Validate(); err == nil {
			t.Fatalf("invalid relay caps %+v accepted", invalid)
		}
	}
}

func TestLicenseRelayInvalidBandwidthAbortsStartup(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	for _, key := range []string{
		"RUSTDESK_API_LICENSE_RELAY_FREE_BANDWIDTH_MBPS",
		"RUSTDESK_API_LICENSE_RELAY_PRO_BANDWIDTH_MBPS",
	} {
		t.Setenv(key, "")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("license:\n  relay:\n    free-bandwidth-mbps: -1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("negative relay bandwidth did not abort startup")
		}
	}()
	var cfg Config
	Init(&cfg, path)
}
