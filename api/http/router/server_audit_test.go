package router

import (
	apilogger "rustdesk-server/api/lib/logger"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// TestServerAuditRoutesRequireServerAdmin proves the server-observed audit
// surface is administrator-only: anonymous and ordinary accounts are refused
// and cannot delete rows, while an administrator can list and delete.
func TestServerAuditRoutesRequireServerAdmin(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "server-audit-router.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.ServerAudit{}); err != nil {
		t.Fatalf("migrate tables: %v", err)
	}

	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalDB, oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger := global.DB, global.Config, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.DB, global.Config, global.Localizer, global.Logger = oldGlobalDB, oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger
	})
	logger := apilogger.Discard()
	service.DB = db
	service.Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	service.Logger = logger
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		ServerAuditService: &service.ServerAuditService{},
	}
	global.DB = db
	global.Logger = logger
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
	); err != nil {
		t.Fatalf("add messages: %v", err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }

	for _, account := range []struct {
		token string
		admin bool
	}{{"ordinary", false}, {"admin", true}} {
		isAdmin := account.admin
		u := &model.User{Username: account.token, Status: model.COMMON_STATUS_ENABLE, IsAdmin: &isAdmin}
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("create user: %v", err)
		}
		if err := db.Create(&model.UserToken{
			UserId: u.Id, Token: account.token, ExpiredAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatalf("create token: %v", err)
		}
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	group := engine.Group("/api/admin")
	group.Use(middleware.BackendUserAuth())
	ServerAuditBind(group)

	call := func(method, path, token, body string) int {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			request.Header.Set("api-token", token)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		var envelope struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s %s: decode response %q: %v", method, path, recorder.Body.String(), err)
		}
		return envelope.Code
	}
	rowCount := func() int64 {
		t.Helper()
		var count int64
		if err := db.Model(&model.ServerAudit{}).Count(&count).Error; err != nil {
			t.Fatalf("count audit rows: %v", err)
		}
		return count
	}

	for _, token := range []string{"", "ordinary"} {
		if code := call(http.MethodGet, "/api/admin/server_audit/list", token, ""); code != 403 {
			t.Fatalf("list as %q code = %d, want 403", token, code)
		}
	}
	if code := call(http.MethodGet, "/api/admin/server_audit/list", "admin", ""); code != 0 {
		t.Fatalf("list as admin code = %d, want success", code)
	}

	first := &model.ServerAudit{Action: model.ServerAuditActionPeerDelete, Result: model.ServerAuditResultSuccess}
	second := &model.ServerAudit{Action: model.ServerAuditActionUserDelete, Result: model.ServerAuditResultFailure}
	for _, row := range []*model.ServerAudit{first, second} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed audit row: %v", err)
		}
	}
	for _, token := range []string{"", "ordinary"} {
		if code := call(http.MethodPost, "/api/admin/server_audit/delete", token, `{"id":1}`); code != 403 {
			t.Fatalf("delete as %q code = %d, want 403", token, code)
		}
		if code := call(http.MethodPost, "/api/admin/server_audit/batchDelete", token, `{"ids":[2]}`); code != 403 {
			t.Fatalf("batch delete as %q code = %d, want 403", token, code)
		}
	}
	if got := rowCount(); got != 2 {
		t.Fatalf("rows after refused deletions = %d, want 2", got)
	}
	if code := call(http.MethodPost, "/api/admin/server_audit/delete", "admin", `{"id":1}`); code != 0 {
		t.Fatalf("admin delete code = %d, want success", code)
	}
	if code := call(http.MethodPost, "/api/admin/server_audit/batchDelete", "admin", `{"ids":[2]}`); code != 0 {
		t.Fatalf("admin batch delete code = %d, want success", code)
	}
	if got := rowCount(); got != 0 {
		t.Fatalf("rows after admin deletions = %d, want 0", got)
	}

	// The admin rate class applies to this surface too: with an admin budget
	// of one request, a second admin call is refused. A bind guarded only by
	// AdminPrivilege would inherit the (much larger) user class instead.
	previous := global.RateLimiter
	limiter := utils.NewRateLimiter(utils.RateLimitConfig{
		Window: time.Minute, MaxEntries: 100,
		Public: 100, User: 100, Admin: 1, Sensitive: 100,
	})
	global.RateLimiter = limiter
	t.Cleanup(func() {
		global.RateLimiter = previous
		limiter.Stop()
	})
	probe := func() int {
		request := httptest.NewRequest(http.MethodGet, "/api/admin/server_audit/list", nil)
		request.Header.Set("api-token", "admin")
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		return recorder.Code
	}
	if code := probe(); code != http.StatusOK {
		t.Fatalf("first admin-class request: status = %d, want 200", code)
	}
	if code := probe(); code != http.StatusTooManyRequests {
		t.Fatalf("second admin-class request: status = %d, want 429", code)
	}
}
