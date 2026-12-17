package http

import (
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestParseTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured string
		standalone bool
		want       []string
		wantErr    bool
	}{
		{name: "unset trusts none"},
		{name: "blank trusts none", configured: "   "},
		{name: "single address", configured: "127.0.0.1", want: []string{"127.0.0.1"}},
		{name: "list with spaces", configured: "127.0.0.1, 10.0.0.0/8", want: []string{"127.0.0.1", "10.0.0.0/8"}},
		{name: "standalone ignores setting", configured: "127.0.0.1", standalone: true},
		{name: "empty entry", configured: "127.0.0.1,,10.0.0.0/8", wantErr: true},
		{name: "trailing comma", configured: "127.0.0.1,", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseTrustedProxies(tc.configured, tc.standalone)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseTrustedProxies(%q) accepted an empty entry", tc.configured)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseTrustedProxies(%q): %v", tc.configured, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseTrustedProxies(%q) = %v, want %v", tc.configured, got, tc.want)
			}
		})
	}
}

func TestConfigureTrustedProxiesRejectsMalformedEntry(t *testing.T) {
	if err := configureTrustedProxies(gin.New(), "not-an-ip", false); err == nil {
		t.Fatal("malformed trusted proxy accepted")
	}
	if err := configureTrustedProxies(gin.New(), "127.0.0.1, 10.0.0.0/8", false); err != nil {
		t.Fatalf("valid trusted proxy list rejected: %v", err)
	}
}
