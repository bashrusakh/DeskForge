package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
)

func clientIPWithTrustConfig(t *testing.T, domain, trustProxy, remoteAddr, forwardedFor string) string {
	t.Helper()
	t.Setenv("DESKFORGE_DOMAIN", domain)
	previous := global.Config.Gin.TrustProxy
	global.Config.Gin.TrustProxy = trustProxy
	t.Cleanup(func() { global.Config.Gin.TrustProxy = previous })
	gin.SetMode(gin.TestMode)
	g := gin.New()
	if err := configureTrustedProxies(g); err != nil {
		t.Fatalf("configureTrustedProxies: %v", err)
	}
	captured := ""
	g.GET("/", func(c *gin.Context) { captured = c.ClientIP() })
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remoteAddr
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	g.ServeHTTP(httptest.NewRecorder(), req)
	return captured
}

func TestConfigureTrustedProxiesSecureByDefault(t *testing.T) {
	// Nothing configured: a spoofed forwarding header is ignored and the
	// direct peer address becomes the ClientIP (limiter/stamp identity).
	got := clientIPWithTrustConfig(t, "", "", "203.0.113.9:5555", "198.51.100.7")
	if got != "203.0.113.9" {
		t.Fatalf("default ClientIP = %q, want direct peer 203.0.113.9", got)
	}
	// An explicitly configured trusted proxy is honored.
	got = clientIPWithTrustConfig(t, "", "127.0.0.1", "127.0.0.1:5555", "198.51.100.7")
	if got != "198.51.100.7" {
		t.Fatalf("trusted-proxy ClientIP = %q, want forwarded 198.51.100.7", got)
	}
	// Standalone HTTPS trusts nobody even if a proxy value is present.
	got = clientIPWithTrustConfig(t, "desk.example.org", "127.0.0.1", "127.0.0.1:5555", "198.51.100.7")
	if got != "127.0.0.1" {
		t.Fatalf("standalone ClientIP = %q, want direct peer 127.0.0.1", got)
	}
}
