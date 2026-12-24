package middleware

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// lastServiceLogBuf is the log buffer of the engine built by the last
// featureTestEngine call, so tests without direct access can inspect it.
var lastServiceLogBuf *strings.Builder

func featureTestEngine(t *testing.T, guard gin.HandlerFunc, handlerCalled *bool) *gin.Engine {
	t.Helper()
	return featureTestEngineWithGuards(t, handlerCalled, guard)
}

func featureTestEngineWithGuards(t *testing.T, handlerCalled *bool, guards ...gin.HandlerFunc) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.License{}, &model.LicenseActivation{}); err != nil {
		t.Fatal(err)
	}

	previousServices := service.AllService
	previousDB, previousConfig, previousLogger := service.DB, service.Config, service.Logger
	previousGlobalLogger := global.Logger
	t.Cleanup(func() {
		service.AllService = previousServices
		service.DB, service.Config, service.Logger = previousDB, previousConfig, previousLogger
		global.Logger = previousGlobalLogger
	})

	logBuf := &strings.Builder{}
	lastServiceLogBuf = logBuf
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	service.DB = db
	service.Config = &config.Config{}
	service.Logger = logger
	global.Logger = logger
	service.AllService = &service.Service{LicenseService: &service.LicenseService{}}

	g := gin.New()
	handlers := append(append([]gin.HandlerFunc{}, guards...), func(c *gin.Context) {
		*handlerCalled = true
		c.Status(http.StatusOK)
	})
	g.GET("/gated", handlers...)
	return g
}

func TestRequireFeatureProfileOffPasses(t *testing.T) {
	called := false
	g := featureTestEngine(t, RequireFeature(model.LicenseFeatureSSO), &called)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gated", nil))
	if w.Code != http.StatusOK || !called {
		t.Fatalf("profile off: status = %d, handler called = %v", w.Code, called)
	}
}

func TestRequireFeatureRejectsWithDistinctEnvelope(t *testing.T) {
	called := false
	g := featureTestEngine(t, RequireFeature(model.LicenseFeatureSSO), &called)
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 5; i++ {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gated", nil))
		var envelope struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("request %d: invalid envelope %q: %v", i, w.Body.String(), err)
		}
		// Distinct from auth (403) and ACL (101).
		if envelope.Code != 402 {
			t.Fatalf("request %d: code = %d, want 402", i, envelope.Code)
		}
		if envelope.Message != "feature not included in the current license" {
			t.Fatalf("request %d: message = %q", i, envelope.Message)
		}
	}
	if called {
		t.Fatal("handler ran for a rejected feature")
	}
	// Five denials inside the throttle window log at most once. Other
	// license lines (the startup warning set) are not denials.
	denials := 0
	for _, line := range strings.Split(strings.TrimSpace(serviceLog()), "\n") {
		if strings.Contains(line, "license feature denied") {
			denials++
		}
	}
	if denials > 1 {
		t.Fatalf("denial log was not throttled: %q", serviceLog())
	}
}

// Native client routes keep their legacy {"error": ...} shape: a numeric
// "code" field would collide with the string code of a successful response.
func TestRequireFeatureNativeKeepsNativeErrorShape(t *testing.T) {
	called := false
	g := featureTestEngine(t, RequireFeatureNative(model.LicenseFeatureSSO), &called)
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gated", nil))
	var native struct {
		Error string `json:"error"`
		Code  any    `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &native); err != nil {
		t.Fatalf("invalid native error %q: %v", w.Body.String(), err)
	}
	if native.Error != "feature not included in the current license" {
		t.Fatalf("native error = %q", native.Error)
	}
	if native.Code != nil {
		t.Fatalf("native rejection carried the admin code field: %s", w.Body.String())
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("native rejection status = %d, want 400", w.Code)
	}
	if called {
		t.Fatal("handler ran for a rejected feature")
	}
}

// Organization mutation routes check an enforced expired license before the
// multi_user feature guard so expiry keeps its bounded license_expired
// rejection while profile off still ignores a stored expired license.
func TestRequireOrgMutationEntitlementOrdersExpiryBeforeFeature(t *testing.T) {
	now := time.Now()
	seedLicense := func(t *testing.T, profile string, expired bool) {
		t.Helper()
		if err := service.DB.Create(&model.LicenseActivation{Profile: profile}).Error; err != nil {
			t.Fatal(err)
		}
		if !expired {
			return
		}
		if err := service.DB.Create(&model.License{
			LicenseId:       "middleware-expired-license",
			ScopeType:       model.LicenseScopeSelfHosted,
			ScopeIdentifier: "middleware-install",
			Features:        "[]",
			Quotas:          "{}",
			State:           model.LicenseStateExpired,
			IssuedAt:        now.Add(-60 * 24 * time.Hour).Unix(),
			NotBefore:       now.Add(-60 * 24 * time.Hour).Unix(),
			ExpiresAt:       now.Add(-20 * 24 * time.Hour).Unix(),
			PolicyVersion:   "2026.1",
			Source:          model.LicenseSourceOfflineFile,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name        string
		profile     string
		expired     bool
		wantCode    int
		wantMessage string
		wantCalled  bool
	}{
		{"profile off ignores expired stored license", model.LicenseProfileOff, true, 0, "", true},
		{"enforced expired license returns license_expired", model.LicenseProfileSelfHosted, true, 402, "license expired", false},
		{"enforced non-expired feature denial stays feature_not_included", model.LicenseProfileSelfHosted, false, 402, "feature not included in the current license", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			g := featureTestEngineWithGuards(t, &called,
				RequireOrgMutationEntitlement(), RequireFeature(model.LicenseFeatureMultiUser))
			seedLicense(t, tc.profile, tc.expired)
			ent := service.AllService.LicenseService.Entitlements()
			if tc.expired && tc.profile == model.LicenseProfileOff && (ent.Enforced || ent.State != model.LicenseStateExpired) {
				t.Fatalf("profile off precondition entitlements = %+v", ent)
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gated", nil))
			if called != tc.wantCalled {
				t.Fatalf("handler called = %v, want %v (%s)", called, tc.wantCalled, w.Body.String())
			}
			if tc.wantCode == 0 {
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", w.Code)
				}
				return
			}
			var envelope struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("invalid envelope %q: %v", w.Body.String(), err)
			}
			if envelope.Code != tc.wantCode || envelope.Message != tc.wantMessage {
				t.Fatalf("envelope = %+v, want code %d message %q", envelope, tc.wantCode, tc.wantMessage)
			}
		})
	}
}

// serviceLog returns the captured log output of the current test engine.
func serviceLog() string {
	if lastServiceLogBuf == nil {
		return ""
	}
	return lastServiceLogBuf.String()
}
