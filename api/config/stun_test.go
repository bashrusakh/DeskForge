package config

import (
	"os"
	"testing"
)

func TestSTUNStateMatchesNativeParser(t *testing.T) {
	cases := []struct {
		value   string
		enabled bool
		invalid bool
	}{
		{"", false, false},
		{"N", false, false},
		{"n", false, false},
		{" N ", false, false},
		{"Y", true, false},
		{"y", true, false},
		{" Y ", true, false},
		{"true", false, true},
		{"2", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			enabled, invalid := STUNState(tc.value)
			if enabled != tc.enabled || invalid != tc.invalid {
				t.Fatalf("STUNState(%q) = (%v, %v), want (%v, %v)",
					tc.value, enabled, invalid, tc.enabled, tc.invalid)
			}
		})
	}
}

func TestSTUNEnabledReadsEnvironment(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		unset   bool
		enabled bool
	}{
		{"Y", "Y", false, true},
		{"trimmed lower y", " y ", false, true},
		{"N", "N", false, false},
		{"empty", "", false, false},
		{"invalid", "true", false, false},
		{"unset", "", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unset {
				previous, ok := os.LookupEnv("STUN")
				if err := os.Unsetenv("STUN"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if ok {
						_ = os.Setenv("STUN", previous)
					} else {
						_ = os.Unsetenv("STUN")
					}
				})
			} else {
				t.Setenv("STUN", tc.value)
			}
			if got := STUNEnabled(); got != tc.enabled {
				t.Fatalf("STUNEnabled() with STUN=%q (unset=%v) = %v, want %v",
					tc.value, tc.unset, got, tc.enabled)
			}
		})
	}
}
