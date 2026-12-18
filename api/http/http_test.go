package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
)

func ipEngine(t *testing.T) *gin.Engine {
	t.Helper()
	g := gin.New()
	g.GET("/ip", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })
	return g
}

func queryIP(t *testing.T, g *gin.Engine, remoteAddr, forwardedFor string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req.RemoteAddr = remoteAddr
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w.Body.String()
}

func TestTrustedProxiesSafeByDefault(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	t.Setenv("DESKFORGE_DOMAIN", "")

	// Unconfigured: no proxy is trusted, so forwarding headers are ignored.
	global.Config.Gin.TrustProxy = ""
	g := ipEngine(t)
	if err := configureTrustedProxies(g, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := queryIP(t, g, "198.51.100.7:1234", "203.0.113.9"); got != "198.51.100.7" {
		t.Fatalf("unconfigured ClientIP = %q, want direct peer 198.51.100.7", got)
	}

	// Explicit trusted proxy: headers count only from that peer.
	global.Config.Gin.TrustProxy = "127.0.0.1, 10.0.0.0/8"
	g = ipEngine(t)
	if err := configureTrustedProxies(g, "", global.Config.Gin.TrustProxy); err != nil {
		t.Fatal(err)
	}
	if got := queryIP(t, g, "127.0.0.1:1234", "203.0.113.9"); got != "203.0.113.9" {
		t.Fatalf("trusted proxy ClientIP = %q, want 203.0.113.9", got)
	}
	if got := queryIP(t, g, "198.51.100.7:1234", "203.0.113.9"); got != "198.51.100.7" {
		t.Fatalf("non-proxy ClientIP = %q, want 198.51.100.7", got)
	}

	// Standalone TLS terminates at the API: forwarded headers never count.
	t.Setenv("DESKFORGE_DOMAIN", "desk.example.org")
	g = ipEngine(t)
	if err := configureTrustedProxies(g, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := queryIP(t, g, "127.0.0.1:1234", "203.0.113.9"); got != "127.0.0.1" {
		t.Fatalf("standalone ClientIP = %q, want direct peer 127.0.0.1", got)
	}
}

func TestTrustedProxiesRejectUniversalTrust(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// The environment/config-file path must apply the same rule the product
	// settings UI enforces: a zero-length prefix trusts every peer, which lets
	// any client spoof forwarded headers.
	for _, configured := range []string{"0.0.0.0/0", "::/0", "127.0.0.1, 0.0.0.0/0"} {
		g := ipEngine(t)
		if err := configureTrustedProxies(g, "", configured); err == nil {
			t.Fatalf("configureTrustedProxies accepted %q", configured)
		}
	}
	// Standalone TLS ignores the setting (no proxy header is trusted), so it
	// is not an applied representation there.
	t.Setenv("DESKFORGE_DOMAIN", "desk.example.org")
	if err := configureTrustedProxies(ipEngine(t), "desk.example.org", "0.0.0.0/0"); err != nil {
		t.Fatalf("standalone rejected an ignored setting: %v", err)
	}
}

// TestUploadBodyLimitFallback: a custom/older config.yaml without
// request-body-limit-upload leaves the value at 0. The upload rule must still
// raise the bound above the 1 MiB global default (up to the 6 MiB fallback)
// instead of being dropped and rejecting legitimate PNG uploads.
func TestUploadBodyLimitFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	global.Config.App.RequestBodyLimit = middleware.DefaultRequestBodyLimit
	global.Config.App.RequestBodyLimitUpload = 0

	g := gin.New()
	g.Use(middleware.BodyLimit(bodyLimitConfig()))
	g.POST("/api/admin/file/upload", func(c *gin.Context) { c.Status(http.StatusOK) })
	g.POST("/api/other", func(c *gin.Context) { c.Status(http.StatusOK) })

	serve := func(path string, size int64) int {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("a", int(size)))))
		return w.Code
	}

	// Above the 1 MiB global default, within the 6 MiB upload fallback.
	if code := serve("/api/admin/file/upload", 5<<20); code != http.StatusOK {
		t.Fatalf("5 MiB upload with unset config: status = %d, want 200", code)
	}
	// The rule is a bound, not an exemption.
	if code := serve("/api/admin/file/upload", middleware.DefaultRequestBodyLimitUpload+1); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("upload over the fallback: status = %d, want 413", code)
	}
	// Other routes keep the 1 MiB global default.
	if code := serve("/api/other", 2<<20); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("non-upload route: status = %d, want 413", code)
	}
}
