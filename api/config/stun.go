package config

import (
	"os"
	"strings"
)

// STUNState classifies the STUN setting like the native parser
// (server/src/stun.rs): values are trimmed and case-insensitive, Y enables,
// unset/empty/N disables, and any other value is invalid.
func STUNState(value string) (enabled, invalid bool) {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "", "N":
		return false, false
	case "Y":
		return true, false
	default:
		return false, true
	}
}

// STUNEnabled reports whether the browser bootstrap should advertise the STUN
// responder. Invalid values disable it here because HBBS refuses to start.
func STUNEnabled() bool {
	enabled, _ := STUNState(os.Getenv("STUN"))
	return enabled
}
