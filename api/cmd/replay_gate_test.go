package main

import (
	"os"
	"testing"
)

func TestReplayServerCmdsEnabled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		value  string
		setEnv bool
		want   bool
	}{
		{name: "managed mode skips legacy replay", value: "1", setEnv: true, want: false},
		{name: "unset enables legacy replay", setEnv: false, want: true},
		{name: "empty enables legacy replay", value: "", setEnv: true, want: true},
		{name: "zero enables legacy replay", value: "0", setEnv: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setEnv {
				t.Setenv("DESKFORGE_NATIVE_STARTUP", tc.value)
			} else {
				previous, hadPrevious := os.LookupEnv("DESKFORGE_NATIVE_STARTUP")
				if err := os.Unsetenv("DESKFORGE_NATIVE_STARTUP"); err != nil {
					t.Fatalf("unset DESKFORGE_NATIVE_STARTUP: %v", err)
				}
				t.Cleanup(func() {
					if hadPrevious {
						_ = os.Setenv("DESKFORGE_NATIVE_STARTUP", previous)
					} else {
						_ = os.Unsetenv("DESKFORGE_NATIVE_STARTUP")
					}
				})
			}
			if got := replayServerCmdsEnabled(); got != tc.want {
				t.Fatalf("replayServerCmdsEnabled() = %t, want %t", got, tc.want)
			}
		})
	}
}
