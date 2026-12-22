package router

import (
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
	"log/slog"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// routerMustLogin is the HBBS MUST_LOGIN seam for this router test.
type routerMustLogin bool

func (r routerMustLogin) MustLogin() (bool, error) { return bool(r), nil }

// TestAccessRoutesRequireServerAdmin proves the access administration is
// administrator-only: anonymous and ordinary accounts cannot read the policy,
// change it or touch rules and grants, while an administrator can.
func TestAccessRoutesRequireServerAdmin(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "access-router.db")+"?_txlock=immediate&_busy_timeout=5000"),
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
	if err := db.AutoMigrate(
		&model.User{}, &model.UserToken{}, &model.AccessPolicy{}, &model.UserGroupRule{},
		&model.DeviceGroupGrant{}, &model.Group{}, &model.DeviceGroup{}, &model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate tables: %v", err)
	}

	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalDB, oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger := global.DB, global.Config, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.DB, global.Config, global.Localizer, global.Logger = oldGlobalDB, oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger
	})
	logger := slog.New(slog.DiscardHandler)
	service.DB = db
	service.Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	service.Logger = logger
	service.AllService = &service.Service{
		UserService:   &service.UserService{},
		AccessService: &service.AccessService{MustLogin: routerMustLogin(true)},
	}
	global.DB = db
	global.Logger = logger
	global.ApiInitValidator()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed."},
	); err != nil {
		t.Fatalf("add messages: %v", err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }

	for _, account := range []struct {
		token string
		admin bool
	}{{"ordinary", false}, {"admin", true}} {
		role := model.RoleSelfService
		if account.admin {
			role = model.RoleAdmin
		}
		u := &model.User{Username: account.token, Status: model.COMMON_STATUS_ENABLE, Role: role}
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
	AccessBind(group)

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

	for _, token := range []string{"", "ordinary"} {
		for _, route := range []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodGet, "/api/admin/access/policy", ""},
			{http.MethodPost, "/api/admin/access/policy", `{"unassigned":"any"}`},
			{http.MethodPost, "/api/admin/access/policy/reset", ""},
			{http.MethodGet, "/api/admin/access/user_group_rule/list", ""},
			{http.MethodPost, "/api/admin/access/user_group_rule/create", `{"from_group_id":1,"to_group_id":1}`},
			{http.MethodPost, "/api/admin/access/user_group_rule/delete", `{"id":1}`},
			{http.MethodGet, "/api/admin/access/device_group_grant/list", ""},
			{http.MethodPost, "/api/admin/access/device_group_grant/create", `{"device_group_id":1,"grantee_type":"user","grantee_id":1}`},
			{http.MethodPost, "/api/admin/access/device_group_grant/delete", `{"id":1}`},
			{http.MethodGet, "/api/admin/access/report", ""},
		} {
			if code := call(route.method, route.path, token, route.body); code != 403 {
				t.Fatalf("%s %s as %q code = %d, want 403", route.method, route.path, token, code)
			}
		}
	}
	var policies int64
	if err := db.Model(&model.AccessPolicy{}).Count(&policies).Error; err != nil {
		t.Fatalf("count policies: %v", err)
	}
	if policies != 0 {
		t.Fatalf("policies = %d, want none after refused writes", policies)
	}

	if code := call(http.MethodGet, "/api/admin/access/policy", "admin", ""); code != 0 {
		t.Fatalf("admin policy read code = %d, want success", code)
	}
	if code := call(http.MethodPost, "/api/admin/access/policy", "admin",
		`{"unassigned":"any","require_deployment":true}`); code != 0 {
		t.Fatalf("admin policy update code = %d, want success", code)
	}
	var policy model.AccessPolicy
	if err := db.Where("id = ?", model.AccessPolicyID).First(&policy).Error; err != nil {
		t.Fatalf("load policy: %v", err)
	}
	if policy.Unassigned != model.AccessUnassignedAny || policy.SwitchBypass || !policy.RequireDeployment {
		t.Fatalf("policy = %+v, want any with bypass off and deployment required", policy)
	}

	// A non-boolean require_deployment is a binding error, not a coerced value.
	if code := call(http.MethodPost, "/api/admin/access/policy", "admin",
		`{"unassigned":"any","require_deployment":"yes"}`); code == 0 {
		t.Fatal("string require_deployment accepted")
	}
	var audits int64
	if err := db.Model(&model.ServerAudit{}).Where("action = ?", model.ServerAuditActionAccessPolicyUpdate).
		Count(&audits).Error; err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if audits != 1 {
		t.Fatalf("policy update audit rows = %d, want 1", audits)
	}

	// The explicit reset re-derives the mode from the CURRENT MUST_LOGIN and
	// audits the transition like the update above.
	if code := call(http.MethodPost, "/api/admin/access/policy/reset", "admin", ""); code != 0 {
		t.Fatalf("admin policy reset code = %d, want success", code)
	}
	policy = model.AccessPolicy{}
	if err := db.Where("id = ?", model.AccessPolicyID).First(&policy).Error; err != nil {
		t.Fatalf("load policy after reset: %v", err)
	}
	if policy.Unassigned != model.AccessUnassignedLoggedIn || !policy.RequireDeployment {
		t.Fatalf("policy after reset = %+v, want logged_in with the deployment gate kept", policy)
	}
	if err := db.Model(&model.ServerAudit{}).Where("action = ?", model.ServerAuditActionAccessPolicyUpdate).
		Count(&audits).Error; err != nil {
		t.Fatalf("count reset audit rows: %v", err)
	}
	if audits != 2 {
		t.Fatalf("policy reset audit rows = %d, want 2", audits)
	}
}
