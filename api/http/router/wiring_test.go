package router

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/utils"
)

// wiringEngine registers the real route tree (WebInit, Init, ApiInit) on a
// bare gin engine. Static resources go to a temp dir and the HTML templates
// are loaded from the real api directory.
func wiringEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Chdir("../..")

	previousConfig := global.Config
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		global.Config = previousConfig
		global.Localizer, global.Logger = previousLocalizer, previousLogger
	})

	global.Config = config.Config{}
	global.Config.Gin.ResourcesPath = t.TempDir()
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	global.Logger = logger
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer {
		return i18n.NewLocalizer(bundle, lang)
	}

	g := gin.New()
	WebInit(g)
	Init(g)
	ApiInit(g)
	return g
}

// installLimiter swaps the global limiter for one probe and stops the previous.
func installLimiter(t *testing.T, cfg utils.RateLimitConfig) {
	t.Helper()
	if global.RateLimiter != nil {
		global.RateLimiter.Stop()
	}
	limiter := utils.NewRateLimiter(cfg)
	global.RateLimiter = limiter
	t.Cleanup(func() {
		if global.RateLimiter == limiter {
			limiter.Stop()
			global.RateLimiter = nil
		}
	})
}

func wiringRequest(g *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "203.0.113.9:1234"
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

// TestRouterWiringClassLayers exercises the production wiring instead of a
// synthetic group tree. Observable layers:
//   - public native route: public class (second request 429);
//   - authenticated route: RustAuth aborts unauthenticated requests (401),
//     and the public class runs before it;
//   - admin route: BackendUserAuth aborts unauthenticated requests (403
//     envelope), and the public class runs before it;
//   - sensitive route: the sensitive class is attached to the audit write;
//   - static route: no rate class at all.
//
// The user and admin class layers sit after authentication, so proving them
// needs a valid session row in a database (InfoByAccessToken); without a live
// DB this test can only prove the auth boundary in front of them.
func TestRouterWiringClassLayers(t *testing.T) {
	g := wiringEngine(t)

	registered := make(map[string]bool, len(g.Routes()))
	for _, route := range g.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"GET /api/",
		"GET /api/user/info",
		"GET /api/admin/user/list",
		"POST /api/audit/conn",
		"POST /api/admin/file/upload",
		"GET /admin/*filepath",
	} {
		if !registered[want] {
			t.Errorf("route %q is not registered", want)
		}
	}

	t.Run("public native route", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 1, User: 100, Admin: 100, Sensitive: 100})
		if w := wiringRequest(g, http.MethodGet, "/api/", ""); w.Code != http.StatusOK {
			t.Fatalf("first request: status = %d, want 200", w.Code)
		}
		if w := wiringRequest(g, http.MethodGet, "/api/", ""); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request: status = %d, want 429", w.Code)
		}
	})

	t.Run("authenticated route", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 1, User: 100, Admin: 100, Sensitive: 100})
		if w := wiringRequest(g, http.MethodGet, "/api/user/info", ""); w.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated request: status = %d, want 401", w.Code)
		}
		// Public runs before RustAuth: the second request is denied early.
		if w := wiringRequest(g, http.MethodGet, "/api/user/info", ""); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request: status = %d, want 429", w.Code)
		}
	})

	t.Run("admin route", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 1, User: 100, Admin: 100, Sensitive: 100})
		w := wiringRequest(g, http.MethodGet, "/api/admin/user/list", "")
		var envelope response.Response
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode envelope %q: %v", w.Body.String(), err)
		}
		if envelope.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated admin request: code = %d, want 403", envelope.Code)
		}
		if w := wiringRequest(g, http.MethodGet, "/api/admin/user/list", ""); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request: status = %d, want 429", w.Code)
		}
	})

	t.Run("sensitive route", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 100, User: 100, Admin: 100, Sensitive: 1})
		// Invalid payload: the handler rejects before touching the database.
		if w := wiringRequest(g, http.MethodPost, "/api/audit/conn", "{"); w.Code != http.StatusBadRequest {
			t.Fatalf("first request: status = %d, want 400", w.Code)
		}
		if w := wiringRequest(g, http.MethodPost, "/api/audit/conn", "{"); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request: status = %d, want 429", w.Code)
		}
	})

	t.Run("static route", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 1, User: 1, Admin: 1, Sensitive: 1})
		for i := 0; i < 5; i++ {
			w := wiringRequest(g, http.MethodGet, "/admin/missing-file.js", "")
			if w.Code == http.StatusTooManyRequests {
				t.Fatalf("static request %d was rate limited", i+1)
			}
		}
	})
}
