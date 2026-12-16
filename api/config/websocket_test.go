package config

import "testing"

func TestWebsocketProxyEnabled(t *testing.T) {
	for _, tc := range []struct {
		domain, proxy string
		want          bool
	}{
		{"", "", false},
		{"", "0", false},
		{"", "1", true},
		{"desk.example.org", "", true},
		{"desk.example.org", "0", true},
		{"desk.example.org", "1", true},
	} {
		t.Setenv("DESKFORGE_DOMAIN", tc.domain)
		t.Setenv("DESKFORGE_WS_PROXY", tc.proxy)
		if got := WebsocketProxyEnabled(); got != tc.want {
			t.Errorf("domain=%q proxy=%q: got %t, want %t", tc.domain, tc.proxy, got, tc.want)
		}
	}
}
