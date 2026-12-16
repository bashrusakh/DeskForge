package service

import "encoding/json"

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
	if endpoint(false)(configured.Servers[0]) != nil {
		return ""
	}
	return configured.Servers[0]
}
