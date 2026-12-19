package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

// TestSwitchGrantRouteIsPublic proves the stock client's switch-grant
// registration is reachable without a bearer token: it is registered before
// the /api auth middleware, and malformed or oversized bodies keep the
// contract answer 200 {"accepted":false}. A route behind RustAuth would answer
// 401 {"error":"Unauthorized"} instead.
func TestSwitchGrantRouteIsPublic(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// ApiInit loads HTML templates from a relative resources path; run the
	// test in a temporary tree with one template so it writes nothing into the
	// repository.
	dir := t.TempDir()
	templateDir := filepath.Join(dir, "resources", "templates")
	if err := os.MkdirAll(templateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templateDir, "index.html"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	global.Config = config.Config{}

	engine := gin.New()
	ApiInit(engine)

	tests := []struct {
		name string
		body string
	}{
		{"invalid json", `{"id":`},
		{"wrong field type", `{"id":1,"switch_code_verifier":"AAAA","timestamp":"1","signature":"AAAA"}`},
		{"empty fields", `{}`},
		{"oversized body", `{"id":"` + strings.Repeat("a", 17<<10) + `"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/api/switch-grant", strings.NewReader(tt.body))
			request.Header.Set("Content-Type", "application/json")
			// No Authorization header: the route must not require one.
			engine.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
			}
			var answer struct {
				Accepted   bool   `json:"accepted"`
				ServerTime *int64 `json:"server_time"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("answer %q is not JSON: %v", recorder.Body.String(), err)
			}
			if answer.Accepted || answer.ServerTime != nil {
				t.Fatalf("answer = %s, want exactly accepted false", recorder.Body.String())
			}
		})
	}
}
