package service

import (
	"encoding/json"
	"errors"
	"strings"
)

// ValidateRelayList applies the existing endpoint syntax contract without DNS
// lookup. Keep the command under the native socket's 1024-byte input limit.
func ValidateRelayList(value string) error {
	if len(value) == 0 || len(value) > 1000 {
		return errors.New("invalid relay list length")
	}
	for _, address := range strings.Split(value, ",") {
		if address == "" || strings.ContainsAny(address, " \t\r\n") || validateEndpoint("relay", address) != nil {
			return errors.New("invalid relay address; use comma-separated hosts or host:port")
		}
	}
	return nil
}

// ConfiguredRelayEndpoint preserves the legacy response's string type without
// pretending a distributed relay list is a single endpoint. Native list
// configuration (not health-filtered membership) owns the ordinary default.
func ConfiguredRelayEndpoint(legacy string, getenv func(string) string, read func() (string, error)) string {
	if getenv("DESKFORGE_NATIVE_STARTUP") != "1" {
		return legacy
	}
	explicit := getenv("RUSTDESK_API_RUSTDESK_RELAY_SERVER")
	if explicit != "" && explicit != getenv("RELAY") {
		return legacy
	}
	raw, err := read()
	if err != nil {
		return ""
	}
	var configured struct {
		Servers []string `json:"servers"`
	}
	if json.Unmarshal([]byte(raw), &configured) != nil || len(configured.Servers) != 1 {
		return ""
	}
	if configured.Servers[0] == "" || validateEndpoint("relay", configured.Servers[0]) != nil {
		return ""
	}
	return configured.Servers[0]
}
