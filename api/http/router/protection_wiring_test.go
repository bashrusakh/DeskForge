package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

const (
	wiringAdminToken    = "wiring-admin-token"
	wiringNonAdminToken = "wiring-user-token"
)

// protectionEngine registers the real route tree (WebInit, Init, ApiInit) on
// a bare gin engine backed by an in-memory database with one administrator and
// one ordinary account.
func protectionEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Chdir("../..")

	previousConfig := global.Config
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	previousDB, previousServices := service.DB, service.AllService
	previousServiceConfig, previousGlobalDB := service.Config, global.DB
	previousLoginLimiter := global.LoginLimiter
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: -1})
	t.Cleanup(func() {
		global.Config = previousConfig
		global.Localizer, global.Logger = previousLocalizer, previousLogger
		global.DB = previousGlobalDB
		global.LoginLimiter = previousLoginLimiter
		service.DB, service.AllService = previousDB, previousServices
		service.Config = previousServiceConfig
	})

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.CustomBuild{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	adminFlag := true
	accounts := map[string]*model.User{
		wiringAdminToken:    {Username: "wiring-admin", Status: model.COMMON_STATUS_ENABLE, IsAdmin: &adminFlag},
		wiringNonAdminToken: {Username: "wiring-user", Status: model.COMMON_STATUS_ENABLE},
	}
	for token, account := range accounts {
		if err := db.Create(account).Error; err != nil {
			t.Fatalf("create %s: %v", account.Username, err)
		}
		if err := db.Create(&model.UserToken{
			UserId:    account.Id,
			Token:     token,
			ExpiredAt: time.Now().Add(2 * time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatalf("create token for %s: %v", account.Username, err)
		}
	}

	global.Config = config.Config{Lang: "en"}
	global.Config.App.TokenExpire = time.Hour
	global.Config.Gin.ResourcesPath = t.TempDir()
	global.DB = db
	global.Logger = apilogger.Discard()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	service.DB = db
	service.Config = &global.Config
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		CustomBuildService: &service.CustomBuildService{},
	}

	g := gin.New()
	g.Use(gin.Recovery())
	WebInit(g)
	Init(g)
	ApiInit(g)
	return g
}

// installLimiter swaps the global limiter for one probe and stops it after.
func installLimiter(t *testing.T, cfg utils.RateLimitConfig) {
	t.Helper()
	previous := global.RateLimiter
	limiter := utils.NewRateLimiter(cfg)
	global.RateLimiter = limiter
	t.Cleanup(func() {
		if global.RateLimiter == limiter {
			global.RateLimiter = previous
		}
		limiter.Stop()
	})
}

// wiringRequest serves one request from a fixed source address. An api-token
// is attached only when token is non-empty.
func wiringRequest(g *gin.Engine, method, path, token, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remoteAddr
	if token != "" {
		req.Header.Set("api-token", token)
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)
	return w
}

// TestProtectionRoutesRegistered proves the protection and observability
// routes exist on the real tree.
func TestProtectionRoutesRegistered(t *testing.T) {
	g := protectionEngine(t)
	registered := make(map[string]bool, len(g.Routes()))
	for _, route := range g.Routes() {
		registered[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"GET /api/",
		"POST /api/currentUser",
		"GET /api/admin/user/list",
		"GET /api/admin/metrics",
		"POST /api/admin/file/upload",
		"POST /api/audit/conn",
		"GET /admin/*filepath",
	} {
		if !registered[want] {
			t.Errorf("route %q is not registered", want)
		}
	}
}

// TestAdminMetricsEndpoint is the wiring proof of the observability snapshot:
// unauthenticated and non-administrator requests are refused, the
// administrator gets the JSON snapshot and the Prometheus text form, and an
// unknown format is rejected.
func TestAdminMetricsEndpoint(t *testing.T) {
	g := protectionEngine(t)

	for _, path := range []string{"/api/admin/metrics", "/api/admin/metrics?format=prometheus"} {
		w := wiringRequest(g, http.MethodGet, path, "", "203.0.113.9:1234")
		var envelope response.Response
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s: unauthenticated response is not the envelope: %v (%s)", path, err, w.Body.String())
		}
		if envelope.Code != http.StatusForbidden {
			t.Fatalf("%s: unauthenticated code = %d, want 403", path, envelope.Code)
		}
	}

	if w := wiringRequest(g, http.MethodGet, "/api/admin/metrics", wiringNonAdminToken, "203.0.113.10:1234"); w.Code != http.StatusOK {
		t.Fatalf("non-admin request status = %d, want 200 envelope; body=%s", w.Code, w.Body.String())
	} else {
		var envelope response.Response
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("non-admin response is not the envelope: %v", err)
		}
		if envelope.Code != http.StatusForbidden {
			t.Fatalf("non-admin code = %d, want 403", envelope.Code)
		}
	}

	w := wiringRequest(g, http.MethodGet, "/api/admin/metrics", wiringAdminToken, "203.0.113.11:1234")
	if w.Code != http.StatusOK {
		t.Fatalf("admin status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var envelope response.Response
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("admin response is not the envelope: %v", err)
	}
	data, ok := envelope.Data.(map[string]any)
	if !ok {
		t.Fatalf("admin data = %#v", envelope.Data)
	}
	api, ok := data["api"].(map[string]any)
	if !ok {
		t.Fatalf("api section = %#v", data["api"])
	}
	if _, ok := api["rate_limit_denials"].([]any); !ok {
		t.Fatalf("rate_limit_denials = %#v", api["rate_limit_denials"])
	}
	for _, name := range []string{"id_server", "relay_server"} {
		server, ok := data[name].(map[string]any)
		if !ok || server["available"] != false {
			t.Fatalf("%s = %#v, want unavailable without a command server", name, data[name])
		}
		if errorText, ok := server["error"].(string); !ok || errorText == "" {
			t.Fatalf("%s error = %#v", name, server["error"])
		}
	}

	w = wiringRequest(g, http.MethodGet, "/api/admin/metrics?format=prometheus", wiringAdminToken, "203.0.113.12:1234")
	if w.Code != http.StatusOK {
		t.Fatalf("prometheus status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if contentType := w.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("prometheus content type = %q", contentType)
	}
	for _, want := range []string{"deskforge_api_uptime_seconds", "deskforge_api_rate_limit_denials_total"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("prometheus body missing %q:\n%s", want, w.Body.String())
		}
	}
	if strings.Contains(w.Body.String(), "deskforge_server_metric") {
		t.Fatalf("unavailable servers must not export series:\n%s", w.Body.String())
	}

	if w := wiringRequest(g, http.MethodGet, "/api/admin/metrics?format=xml", wiringAdminToken, "203.0.113.13:1234"); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown format status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
}

// TestProtectionRateLimitLayers exercises the production wiring: the public
// class bounds the unauthenticated entry groups, the sensitive class bounds
// the expensive public download, the admin class bounds privileged console
// routes after authentication, and static files are outside every class.
func TestProtectionRateLimitLayers(t *testing.T) {
	g := protectionEngine(t)

	t.Run("public native route", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 1, User: 100, Admin: 100, Sensitive: 100})
		if w := wiringRequest(g, http.MethodGet, "/api/", "", "198.51.100.1:1111"); w.Code != http.StatusOK {
			t.Fatalf("first request: status = %d, want 200", w.Code)
		}
		if w := wiringRequest(g, http.MethodGet, "/api/", "", "198.51.100.1:1111"); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request: status = %d, want 429", w.Code)
		}
	})

	t.Run("public admin entry", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 1, User: 100, Admin: 100, Sensitive: 100})
		// Unauthenticated console entry is bounded by the public class before auth.
		if w := wiringRequest(g, http.MethodGet, "/api/admin/login-options", "", "198.51.100.2:1111"); w.Code != http.StatusOK {
			t.Fatalf("first request: status = %d, want 200", w.Code)
		}
		if w := wiringRequest(g, http.MethodGet, "/api/admin/login-options", "", "198.51.100.2:1111"); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request: status = %d, want 429", w.Code)
		}
	})

	t.Run("admin class after authentication", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 100, User: 100, Admin: 1, Sensitive: 100})
		const ip = "198.51.100.3:1111"
		if w := wiringRequest(g, http.MethodGet, "/api/admin/metrics", wiringAdminToken, ip); w.Code != http.StatusOK {
			t.Fatalf("first admin request: status = %d, want 200; body=%s", w.Code, w.Body.String())
		}
		if w := wiringRequest(g, http.MethodGet, "/api/admin/metrics", wiringAdminToken, ip); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second admin request: status = %d, want 429", w.Code)
		}
	})

	t.Run("sensitive public download", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 100, User: 100, Admin: 100, Sensitive: 1})
		const path = "/api/admin/custom_build/public/download/missing-key"
		if w := wiringRequest(g, http.MethodGet, path, "", "198.51.100.4:1111"); w.Code != http.StatusOK {
			// The handler answers the project envelope for an unknown key.
			t.Fatalf("first download request: status = %d, want 200 envelope; body=%s", w.Code, w.Body.String())
		}
		if w := wiringRequest(g, http.MethodGet, path, "", "198.51.100.4:1111"); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second download request: status = %d, want 429", w.Code)
		}
	})

	t.Run("static route", func(t *testing.T) {
		installLimiter(t, utils.RateLimitConfig{Window: time.Minute, Public: 1, User: 1, Admin: 1, Sensitive: 1})
		for i := 0; i < 5; i++ {
			w := wiringRequest(g, http.MethodGet, "/upload/missing-file.png", "", "198.51.100.5:1111")
			if w.Code == http.StatusTooManyRequests {
				t.Fatalf("static request %d was rate limited", i+1)
			}
		}
	})
}
