package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

// TestRelayContextConfigDefaultsAndEnv pins the protective starting defaults
// and proves that both YAML and the explicitly bound environment keys reach
// the nested relay struct.
func TestRelayContextConfigDefaultsAndEnv(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"RUSTDESK_API_LICENSE_RELAY_FREE_CHANNELS",
		"RUSTDESK_API_LICENSE_RELAY_FREE_BANDWIDTH_MBPS",
		"RUSTDESK_API_LICENSE_RELAY_PRO_BANDWIDTH_MBPS",
	} {
		t.Setenv(key, "")
	}

	var cfg Config
	Init(&cfg, path)
	if got, want := cfg.License.Relay, (LicenseRelay{FreeChannels: 1, FreeBandwidthMbps: 5, ProBandwidthMbps: 32}); got != want {
		t.Fatalf("relay defaults = %+v, want %+v", got, want)
	}

	// An explicit zero disables that commercial cap; env overrides the default.
	t.Setenv("RUSTDESK_API_LICENSE_RELAY_FREE_CHANNELS", "0")
	t.Setenv("RUSTDESK_API_LICENSE_RELAY_PRO_BANDWIDTH_MBPS", "64")
	Init(&cfg, path)
	if got, want := cfg.License.Relay, (LicenseRelay{FreeChannels: 0, FreeBandwidthMbps: 5, ProBandwidthMbps: 64}); got != want {
		t.Fatalf("relay env values = %+v, want %+v", got, want)
	}

	// YAML values participate too.
	if err := os.WriteFile(path, []byte("license:\n  relay:\n    free-bandwidth-mbps: 2.5\n"), 0600); err != nil {
		t.Fatal(err)
	}
	Init(&cfg, path)
	if cfg.License.Relay.FreeBandwidthMbps != 2.5 {
		t.Fatalf("free bandwidth = %v, want 2.5 from YAML", cfg.License.Relay.FreeBandwidthMbps)
	}
}
