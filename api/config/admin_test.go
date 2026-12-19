package config

import (
	"os"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestAdminInitLocalPortDefaults(t *testing.T) {
	if DefaultInternalPort != 21120 {
		t.Fatalf("DefaultInternalPort = %d, want 21120", DefaultInternalPort)
	}
	if DefaultRelayServerPort != 21117 {
		t.Fatalf("DefaultRelayServerPort = %d, want 21117", DefaultRelayServerPort)
	}
	admin := Admin{}
	admin.Init()
	if admin.IdServerPort != DefaultIdServerPort || admin.RelayServerPort != DefaultRelayServerPort {
		t.Fatalf("Admin.Init = %+v, want local defaults", admin)
	}
	admin = Admin{IdServerPort: 23456, RelayServerPort: 23457}
	admin.Init()
	if admin.IdServerPort != 23456 || admin.RelayServerPort != 23457 {
		t.Fatalf("Admin.Init overwrote configured ports: %+v", admin)
	}
}

// TestInternalPortIsEnvOnly pins the single representation of the policy port:
// unset or empty selects the default, a valid value is used and an invalid
// explicit value is an error instead of a silent default.
func TestInternalPortIsEnvOnly(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		set     bool
		want    int
		wantErr bool
	}{
		{"unset", "", false, DefaultInternalPort, false},
		{"empty", "", true, DefaultInternalPort, false},
		{"valid", "21121", true, 21121, false},
		{"zero", "0", true, 0, true},
		{"negative", "-1", true, 0, true},
		{"malformed", "not-a-port", true, 0, true},
		{"out of range", "65536", true, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(InternalPortEnv, tc.value)
			if !tc.set {
				if err := os.Unsetenv(InternalPortEnv); err != nil {
					t.Fatalf("unset %s: %v", InternalPortEnv, err)
				}
			}
			got, err := InternalPort()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("InternalPort() = %d, want an error", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("InternalPort() = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

// TestLocalRelayPortPrecedence pins HBBR_PORT over the configured
// admin.relay-server-port and the default; an invalid explicit value is
// reported with the fallback port instead of being silently ignored.
func TestLocalRelayPortPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		value      string
		set        bool
		configured int
		want       int
		wantErr    bool
	}{
		{"unset keeps configured", "", false, 31117, 31117, false},
		{"unset defaults", "", false, 0, DefaultRelayServerPort, false},
		{"empty keeps configured", "", true, 31117, 31117, false},
		{"env wins over configured", "31118", true, 31117, 31118, false},
		{"invalid keeps configured", "not-a-port", true, 31117, 31117, true},
		{"invalid falls back to default", "not-a-port", true, 0, DefaultRelayServerPort, true},
		{"zero keeps configured", "0", true, 31117, 31117, true},
		{"out of range keeps configured", "65536", true, 31117, 31117, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(RelayPortEnv, tc.value)
			if !tc.set {
				if err := os.Unsetenv(RelayPortEnv); err != nil {
					t.Fatalf("unset %s: %v", RelayPortEnv, err)
				}
			}
			got, err := LocalRelayPort(tc.configured)
			if tc.wantErr && err == nil {
				t.Fatalf("LocalRelayPort(%d) = %d, want an error", tc.configured, got)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("LocalRelayPort(%d): %v", tc.configured, err)
			}
			if got != tc.want {
				t.Fatalf("LocalRelayPort(%d) = %d, want %d", tc.configured, got, tc.want)
			}
		})
	}
}

// TestResolveReportRatesFromEnv pins that an environment-only budget reaches
// the limiter fields instead of being lost to viper.Unmarshal.
func TestResolveReportRatesFromEnv(t *testing.T) {
	v := viper.New()
	v.SetEnvPrefix("RUSTDESK_API")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.AutomaticEnv()
	t.Setenv(HeartbeatRateEnv, "4321")
	t.Setenv(ReportRateEnv, "123")
	t.Setenv(SwitchGrantRateEnv, "7")
	app := &App{}
	app.ResolveReportRates(v)
	if app.HeartbeatRatePerMinute != 4321 || app.ReportRatePerMinute != 123 ||
		app.SwitchGrantRatePerMinute != 7 {
		t.Fatalf("resolved rates = %+v, want the environment values", app)
	}
}

// TestValidateReportRates distinguishes an absent budget (documented default
// downstream) from an explicit zero/negative value, which is a startup error.
func TestValidateReportRates(t *testing.T) {
	rates := []struct {
		name string
		key  string
		env  string
	}{
		{"heartbeat", HeartbeatRateKey, HeartbeatRateEnv},
		{"report", ReportRateKey, ReportRateEnv},
		{"switch grant", SwitchGrantRateKey, SwitchGrantRateEnv},
	}
	for _, rate := range rates {
		t.Run(rate.name, func(t *testing.T) {
			cases := []struct {
				name    string
				config  *int
				env     *string
				wantErr bool
			}{
				{"absent", nil, nil, false},
				{"config positive", intPtr(1200), nil, false},
				{"config zero", intPtr(0), nil, true},
				{"config negative", intPtr(-1), nil, true},
				{"env positive", nil, strPtr("1200"), false},
				{"env zero", nil, strPtr("0"), true},
				{"env negative", nil, strPtr("-1"), true},
				{"env wins over zero config", intPtr(0), strPtr("1200"), false},
				{"env zero over positive config", intPtr(1200), strPtr("0"), true},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					v := viper.New()
					v.SetEnvPrefix("RUSTDESK_API")
					v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
					v.AutomaticEnv()
					if tc.config != nil {
						v.MergeConfigMap(map[string]any{
							"app": map[string]any{rate.key[len("app."):]: *tc.config},
						})
					}
					t.Setenv(rate.env, "")
					if tc.env != nil {
						t.Setenv(rate.env, *tc.env)
					} else if err := os.Unsetenv(rate.env); err != nil {
						t.Fatalf("unset %s: %v", rate.env, err)
					}
					err := (&App{}).ValidateReportRates(v)
					if tc.wantErr && err == nil {
						t.Fatal("ValidateReportRates accepted an explicit non-positive value")
					}
					if !tc.wantErr && err != nil {
						t.Fatalf("ValidateReportRates: %v", err)
					}
				})
			}
		})
	}
}

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }
