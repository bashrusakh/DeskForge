package service

import (
	"testing"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

func TestRegistrationAvailablePolicy(t *testing.T) {
	previousConfig, previousGlobal := Config, global.Config
	t.Cleanup(func() { Config, global.Config = previousConfig, previousGlobal })
	for _, tc := range []struct {
		name       string
		nilConfig  bool
		orgEnabled bool
		register   bool
		want       bool
	}{
		{"flag off register enabled", false, false, true, true},
		{"flag off register disabled", false, false, false, false},
		{"flag on register enabled stays closed", false, true, true, false},
		{"flag on register disabled stays closed", false, true, false, false},
		{"nil service config falls back to global", true, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.nilConfig {
				Config = nil
				global.Config = config.Config{App: config.App{Register: tc.register}}
			} else {
				cfg := &config.Config{App: config.App{OrganizationsEnabled: tc.orgEnabled, Register: tc.register}}
				Config = cfg
				global.Config = *cfg
			}
			if got := (&UserService{}).RegistrationAvailable(); got != tc.want {
				t.Fatalf("RegistrationAvailable = %v, want %v", got, tc.want)
			}
		})
	}
}
