package router

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestAdminMetricsRouteWiring: the route exists on the real tree and sits
// behind authentication like the other admin routes, in both formats.
func TestAdminMetricsRouteWiring(t *testing.T) {
	g := wiringEngine(t)

	registered := false
	for _, route := range g.Routes() {
		if route.Method == http.MethodGet && route.Path == "/api/admin/metrics" {
			registered = true
			break
		}
	}
	if !registered {
		t.Fatal("GET /api/admin/metrics is not registered")
	}

	for _, path := range []string{"/api/admin/metrics", "/api/admin/metrics?format=prometheus"} {
		w := wiringRequest(g, http.MethodGet, path, "")
		var envelope response.Response
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s: unauthenticated response is not the envelope: %v (%s)", path, err, w.Body.String())
		}
		if envelope.Code != http.StatusForbidden {
			t.Fatalf("%s: unauthenticated code = %d, want 403", path, envelope.Code)
		}
	}
}

// TestAdminMetricsPrivilege is the authenticated half of the wiring proof: a
// non-administrator account is refused by AdminPrivilege while an administrator
// gets the snapshot (JSON or Prometheus text).
func TestAdminMetricsPrivilege(t *testing.T) {
	g := wiringEngine(t)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer func(db *sql.DB) { _ = db.Close() }(sqlDB)
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}); err != nil {
		t.Fatalf("migrate auth models: %v", err)
	}

	adminFlag := true
	accounts := map[string]*model.User{
		"admin-token": {Username: "metrics-admin", Status: model.COMMON_STATUS_ENABLE, IsAdmin: &adminFlag},
		"user-token":  {Username: "metrics-user", Status: model.COMMON_STATUS_ENABLE},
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

	previousDB, previousGlobalDB := service.DB, global.DB
	previousConfig, previousServices := service.Config, service.AllService
	service.DB, global.DB = db, db
	service.Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	service.AllService = &service.Service{UserService: &service.UserService{}}
	t.Cleanup(func() {
		service.DB, global.DB = previousDB, previousGlobalDB
		service.Config, service.AllService = previousConfig, previousServices
	})

	do := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("api-token", token)
		req.RemoteAddr = "203.0.113.9:1234"
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}

	// A valid session without administrator privilege is refused.
	w := do("/api/admin/metrics", "user-token")
	var envelope response.Response
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("non-admin response is not the envelope: %v (%s)", err, w.Body.String())
	}
	if envelope.Code != http.StatusForbidden {
		t.Fatalf("non-admin code = %d, want 403", envelope.Code)
	}

	// The administrator gets the snapshot; no server command port is
	// listening in this test, so both servers are explicitly unavailable.
	w = do("/api/admin/metrics", "admin-token")
	if w.Code != http.StatusOK {
		t.Fatalf("admin status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("admin response is not the envelope: %v (%s)", err, w.Body.String())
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

	// Prometheus format is raw text, not the envelope.
	w = do("/api/admin/metrics?format=prometheus", "admin-token")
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

	// Unknown formats are rejected, not silently treated as JSON.
	if w := do("/api/admin/metrics?format=xml", "admin-token"); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown format status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
}
