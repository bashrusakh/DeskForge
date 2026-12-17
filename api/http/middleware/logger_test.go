package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
)

func TestRequestLoggerOmitsCredentialValues(t *testing.T) {
	var output bytes.Buffer
	old := global.Logger
	global.Logger = slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { global.Logger = old })

	r := gin.New()
	r.Use(Logger())
	r.GET("/api/oidc/auth-query", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	r.GET("/download/:key", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, path := range []string{
		"/api/oidc/auth-query?code=fixture-oauth-state",
		"/download/fixture-download-secret?query=fixture-query-secret",
		"/fixture-unmatched-secret",
	} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	logged := output.String()
	for _, secret := range []string{"fixture-oauth-state", "fixture-download-secret", "fixture-query-secret", "fixture-unmatched-secret"} {
		if strings.Contains(logged, secret) {
			t.Fatal("request logger included a credential value")
		}
	}
	for _, route := range []string{"/api/oidc/auth-query", "/download/:key", "(unmatched)"} {
		if !strings.Contains(logged, route) {
			t.Fatalf("request logger omitted route template %q", route)
		}
	}
}
