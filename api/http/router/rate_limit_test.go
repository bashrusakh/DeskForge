package router

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/utils"
)

func passthrough(c *gin.Context) { c.Next() }

func okHandler(c *gin.Context) { c.Status(http.StatusOK) }

// TestRateLimitedRouteHierarchy mirrors the production layering: the public
// class on the API group, user after authentication, admin on privileged
// groups and sensitive on selected routes. A request is bounded by every
// boundary it crosses, and static/SPA routes are never limited.
func TestRateLimitedRouteHierarchy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := global.RateLimiter
	limiter := utils.NewRateLimiter(utils.RateLimitConfig{
		Window: time.Minute, MaxEntries: 100,
		Public: 3, User: 3, Admin: 1, Sensitive: 1,
	})
	global.RateLimiter = limiter
	t.Cleanup(func() {
		global.RateLimiter = previous
		limiter.Stop()
	})

	g := gin.New()
	api := g.Group("/api")
	api.Use(middleware.RateLimit(utils.RateClassPublic))
	api.GET("/public", okHandler)
	authed := api.Group("")
	authed.Use(passthrough, middleware.RateLimit(utils.RateClassUser))
	authed.GET("/user", okHandler)
	admin := authed.Group("/admin")
	admin.Use(passthrough, middleware.RateLimit(utils.RateClassAdmin))
	admin.GET("/action", okHandler)
	api.POST("/audit/conn", middleware.RateLimit(utils.RateClassSensitive), okHandler)
	g.GET("/admin/spa", okHandler)

	do := func(method, path, remoteAddr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = remoteAddr
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}

	const adminIP = "203.0.113.5:1111"
	if w := do(http.MethodGet, "/api/admin/action", adminIP); w.Code != http.StatusOK {
		t.Fatalf("normal admin request: status = %d, want 200", w.Code)
	}
	if w := do(http.MethodGet, "/api/admin/action", adminIP); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second admin request: status = %d, want 429", w.Code)
	}
	// The user class still has budget for the same source IP.
	if w := do(http.MethodGet, "/api/user", adminIP); w.Code != http.StatusOK {
		t.Fatalf("normal user request after admin limit: status = %d, want 200", w.Code)
	}

	const publicIP = "203.0.113.6:1111"
	for i := 0; i < 3; i++ {
		if w := do(http.MethodGet, "/api/public", publicIP); w.Code != http.StatusOK {
			t.Fatalf("public request %d: status = %d, want 200", i+1, w.Code)
		}
	}
	if w := do(http.MethodGet, "/api/public", publicIP); w.Code != http.StatusTooManyRequests {
		t.Fatalf("overloaded public request: status = %d, want 429", w.Code)
	}

	const auditIP = "203.0.113.7:1111"
	if w := do(http.MethodPost, "/api/audit/conn", auditIP); w.Code != http.StatusOK {
		t.Fatalf("first audit write: status = %d, want 200", w.Code)
	}
	if w := do(http.MethodPost, "/api/audit/conn", auditIP); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second audit write: status = %d, want 429", w.Code)
	}
	// Sensitive exhaustion does not block the admin class.
	if w := do(http.MethodGet, "/api/admin/action", auditIP); w.Code != http.StatusOK {
		t.Fatalf("admin request after sensitive limit: status = %d, want 200", w.Code)
	}

	// Static/SPA assets are outside every limited group.
	for i := 0; i < 20; i++ {
		if w := do(http.MethodGet, "/admin/spa", "203.0.113.8:1111"); w.Code != http.StatusOK {
			t.Fatalf("static request %d: status = %d, want 200", i+1, w.Code)
		}
	}
}
