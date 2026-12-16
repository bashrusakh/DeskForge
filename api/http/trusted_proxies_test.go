package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestConfigureTrustedProxies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, domain, configured, remote, want string
	}{
		{"default rejects spoofing", "", "", "192.0.2.10:12345", "192.0.2.10"},
		{"whitespace is unset", "", "  ", "192.0.2.10:12345", "192.0.2.10"},
		{"untrusted peer", "", "10.0.0.0/24", "192.0.2.10:12345", "192.0.2.10"},
		{"trusted proxy", "", "10.0.0.0/24", "10.0.0.2:12345", "203.0.113.8"},
		{"multiple proxies", "", "192.0.2.5, 10.0.0.0/24", "10.0.0.2:12345", "203.0.113.8"},
		{"ipv6 trusted proxy", "", "2001:db8::/32", "[2001:db8::1]:12345", "203.0.113.8"},
		{"standalone ignores proxy", "desk.example.org", "10.0.0.0/24", "10.0.0.2:12345", "10.0.0.2"},
		{"standalone ignores invalid proxy", "desk.example.org", "not-an-ip", "10.0.0.2:12345", "10.0.0.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gin.New()
			if err := configureTrustedProxies(g, tc.domain, tc.configured); err != nil {
				t.Fatal(err)
			}
			g.GET("/", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remote
			req.Header.Set("X-Forwarded-For", "203.0.113.8")
			req.Header.Set("X-Real-IP", "203.0.113.9")
			w := httptest.NewRecorder()
			g.ServeHTTP(w, req)
			if w.Code != http.StatusOK || w.Body.String() != tc.want {
				t.Fatalf("got %d %q, want %q", w.Code, w.Body.String(), tc.want)
			}
		})
	}
	for _, configured := range []string{"not-an-ip", "10.0.0.0/24,"} {
		err := configureTrustedProxies(gin.New(), "", configured)
		if err == nil {
			t.Fatalf("invalid proxy configuration %q accepted", configured)
		}
		if !strings.Contains(err.Error(), "RUSTDESK_API_GIN_TRUST_PROXY") {
			t.Fatalf("invalid proxy configuration %q error = %q, want setting name", configured, err)
		}
	}
}
