package service

import (
	"errors"
	"testing"
)

func TestConfiguredRelayEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, managed, envRelay, envLegacy, response, want string
		readErr bool
	}{
		{"manual", "", "", "", "", "legacy.example:21117", false},
		{"matching old ENV", "1", "old.example:21117", "old.example:21117", `{"servers":["new.example:21117"]}`, "new.example:21117", false},
		{"distinct legacy override", "1", "native.example:21117", "legacy.example:21117", "", "legacy.example:21117", true},
		{"single configured", "1", "old.example:21117", "", `{"servers":["new.example:21117"]}`, "new.example:21117", false},
		{"multi relay", "1", "", "", `{"servers":["a.example","b.example"]}`, "", false},
		{"no relay", "1", "", "", `{"servers":[]}`, "", false},
		{"query failure", "1", "", "", "", "", true},
		{"invalid query", "1", "", "", "not JSON", "", false},
		{"invalid address", "1", "", "", `{"servers":["https://bad.example"]}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"DESKFORGE_NATIVE_STARTUP":tc.managed,"RELAY":tc.envRelay,"RUSTDESK_API_RUSTDESK_RELAY_SERVER":tc.envLegacy}
			got := ConfiguredRelayEndpoint("legacy.example:21117",func(k string) string { return env[k] },func()(string,error){
				if tc.readErr { return "",errors.New("native unavailable") }
				return tc.response,nil
			})
			if got != tc.want { t.Fatalf("got %q, want %q",got,tc.want) }
		})
	}
}

func TestValidateRelayList(t *testing.T) {
	for _, value := range []string{"relay.example", "127.0.0.1:21117,relay.example:21117", "[::1]:21117"} {
		if err := ValidateRelayList(value); err != nil { t.Fatalf("valid list rejected: %v", err) }
	}
	for _, value := range []string{"", "relay.example,", "https://relay.example", "a.example b.example", "relay.example:0"} {
		if ValidateRelayList(value) == nil { t.Fatalf("invalid list accepted: %q", value) }
	}
}
