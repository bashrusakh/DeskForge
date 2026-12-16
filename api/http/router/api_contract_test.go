package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

func TestNativeAndWebClientRouteContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Chdir("../..") // ApiInit loads the production templates relative to the API root.
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })

	for _, enabled := range []int{0, 1} {
		global.Config = config.Config{App: config.App{WebClient: enabled}}
		r := gin.New()
		ApiInit(r)
		routes := make(map[string]bool)
		for _, route := range r.Routes() {
			routes[route.Method+" "+route.Path] = true
		}

		for _, route := range []string{
			"GET /api/", "GET /api/version", "GET /api/login-options",
			"POST /api/login", "POST /api/logout", "POST /api/currentUser",
			"POST /api/oidc/auth", "GET /api/oidc/auth-query",
			"GET /api/oidc/callback", "GET /api/oidc/msg",
			"POST /api/heartbeat", "POST /api/sysinfo", "POST /api/sysinfo_ver",
			"POST /api/audit/conn", "POST /api/audit/file",
			"GET /api/users", "GET /api/peers", "GET /api/device-group/accessible",
		} {
			if !routes[route] {
				t.Errorf("missing supported route %s", route)
			}
		}

		for _, route := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/user/info"},
			{http.MethodGet, "/api/oauth/callback"},
			{http.MethodGet, "/api/oauth/login"},
			{http.MethodGet, "/api/oauth/msg"},
			{http.MethodGet, "/api/oidc/login"},
			{http.MethodPost, "/api/server-config-v2"},
		} {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route.method, route.path, nil))
			if w.Code != http.StatusNotFound {
				t.Errorf("retired %s %s returned %d", route.method, route.path, w.Code)
			}
		}

		for _, path := range []string{"/api/server-config", "/api/shared-peer"} {
			if routes["POST "+path] != (enabled == 1) {
				t.Errorf("%s registration with web client=%d", path, enabled)
			}
		}
		protected := []string{"/api/currentUser", "/api/logout"}
		if enabled == 1 {
			protected = append(protected, "/api/server-config")
		}
		for _, path := range protected {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
			if w.Code != http.StatusUnauthorized {
				t.Errorf("unauthenticated POST %s returned %d", path, w.Code)
			}
		}
	}
}
