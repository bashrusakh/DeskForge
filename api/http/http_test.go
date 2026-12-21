package http

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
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
	if err := configureTrustedProxies(gin.New(), "", "not-an-ip"); err == nil {
		t.Fatal("malformed trusted proxy accepted")
	}
	if err := configureTrustedProxies(gin.New(), "", "127.0.0.1, 10.0.0.0/8"); err != nil {
		t.Fatalf("valid trusted proxy list rejected: %v", err)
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
