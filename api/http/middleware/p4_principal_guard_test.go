package middleware

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type p4GuardFixture struct {
	db                      *gorm.DB
	orgA, orgB, orgDisabled *model.Organization
	users                   map[string]*model.User
}

func newP4GuardFixture(t *testing.T, enabled bool) *p4GuardFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Organization{}, &model.Group{}, &model.User{}, &model.UserToken{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	previousDB, previousServices, previousConfig, previousGlobal, previousLocalizer, previousLogger :=
		service.DB, service.AllService, service.Config, global.Config, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = previousDB, previousServices, previousConfig
		global.Config, global.Localizer, global.Logger = previousGlobal, previousLocalizer, previousLogger
	})
	global.Config = config.Config{App: config.App{OrganizationsEnabled: enabled}}
	global.Logger = slog.New(slog.DiscardHandler)
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English, &i18n.Message{ID: "NoAccess", Other: "No access"}); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	service.DB = db
	service.Config = &global.Config
	service.AllService = &service.Service{UserService: &service.UserService{}}
	f := &p4GuardFixture{db: db, users: map[string]*model.User{}}
	createOrg := func(name string, disabled bool) *model.Organization {
		org, err := service.CreateOrganization(db, &model.Organization{Name: name})
		if err != nil {
			t.Fatalf("create org %s: %v", name, err)
		}
		if disabled {
			if err := db.Model(&model.Organization{}).Where("id = ?", org.Id).
				Update("status", model.OrganizationStatusDisabled).Error; err != nil {
				t.Fatal(err)
			}
			org.Status = model.OrganizationStatusDisabled
		}
		return org
	}
	f.orgA = createOrg("P4 Org A", false)
	f.orgB = createOrg("P4 Org B", false)
	f.orgDisabled = createOrg("P4 Disabled", true)
	add := func(name string, role model.Role, orgID uint, orgRole string) {
		u := &model.User{Username: name, Role: role, OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE}
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("create user %s: %v", name, err)
		}
		f.users[name] = u
	}
	add("globalAdmin", model.RoleAdmin, 0, "")
	add("globalOperator", model.RoleOperator, 0, "")
	add("globalAuditor", model.RoleAuditor, 0, "")
	add("orgAdminA", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin)
	add("orgMemberA", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember)
	add("orgAdminB", model.RoleSelfService, f.orgB.Id, model.OrgRoleAdmin)
	add("disabledAdmin", model.RoleSelfService, f.orgDisabled.Id, model.OrgRoleAdmin)
	add("unscoped", model.RoleSelfService, 0, "")
	add("unknownRole", model.Role("owner"), f.orgA.Id, model.OrgRoleAdmin)
	return f
}

func (f *p4GuardFixture) engine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if name := c.GetHeader("X-Actor"); name != "" {
			c.Set("curUser", f.users[name])
		}
		c.Next()
	})
	probe := func(c *gin.Context) {
		scope, err := RequestScope(c)
		if err != nil {
			c.String(http.StatusInternalServerError, err.Error())
			return
		}
		c.String(http.StatusOK, fmt.Sprintf("%s:%d", scope.Kind(), scope.OrgId))
	}
	engine.GET("/admin-only", RequireRolesOrOrgAdmin(model.RoleAdmin), probe)
	engine.GET("/admin-operator", RequireRolesOrOrgAdmin(model.RoleAdmin, model.RoleOperator), probe)
	engine.GET("/roles", RequireRoles(model.RoleAdmin, model.RoleOperator), probe)
	return engine
}

func TestP4DualRoleGuardFlagOffMatchesRequireRoles(t *testing.T) {
	f := newP4GuardFixture(t, false)
	engine := f.engine(t)
	for _, actor := range []string{"globalAdmin", "globalOperator", "globalAuditor", "orgAdminA", "orgMemberA", "unknownRole"} {
		for _, path := range []string{"/roles", "/admin-operator"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("X-Actor", actor)
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			if actor == "globalAdmin" || actor == "globalOperator" {
				if rec.Body.String() != "global:0" {
					t.Fatalf("flag off %s %s = %d %q, want legacy allow", actor, path, rec.Code, rec.Body.String())
				}
				continue
			}
			var env struct {
				Code int `json:"code"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != 403 {
				t.Fatalf("flag off %s %s = %d %q, want legacy 403 envelope", actor, path, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestP4DualRoleGuardFlagOnMatrixAndScope(t *testing.T) {
	f := newP4GuardFixture(t, true)
	engine := f.engine(t)
	cases := []struct {
		actor, path, wantBody string
		wantCode              int
	}{
		{"globalAdmin", "/admin-only", "global:0", 0},
		{"globalAdmin", "/admin-operator", "global:0", 0},
		{"globalOperator", "/admin-only", "", 403},
		{"globalOperator", "/admin-operator", "global:0", 0},
		{"globalAuditor", "/admin-operator", "", 403},
		{"orgAdminA", "/admin-only?org_id=" + fmt.Sprint(f.orgB.Id), "org:" + fmt.Sprint(f.orgA.Id), 0},
		{"orgAdminA", "/admin-operator", "org:" + fmt.Sprint(f.orgA.Id), 0},
		{"orgAdminB", "/admin-only?org_id=" + fmt.Sprint(f.orgA.Id), "org:" + fmt.Sprint(f.orgB.Id), 0},
		{"orgMemberA", "/admin-operator", "", 403},
		{"disabledAdmin", "/admin-operator", "", 403},
		{"unscoped", "/admin-operator", "", 403},
		{"unknownRole", "/admin-operator", "", 403},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("X-Actor", tc.actor)
		req.Header.Set("org_id", fmt.Sprint(f.orgB.Id))
		req.Header.Set("X-Organization-Id", fmt.Sprint(f.orgB.Id))
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if tc.wantCode == 0 {
			if rec.Code != http.StatusOK || rec.Body.String() != tc.wantBody {
				t.Fatalf("flag on %s %s = %d %q, want %q", tc.actor, tc.path, rec.Code, rec.Body.String(), tc.wantBody)
			}
			continue
		}
		var env struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || rec.Code != http.StatusOK || env.Code != tc.wantCode {
			t.Fatalf("flag on denied %s %s = %d %q, want code %d", tc.actor, tc.path, rec.Code, rec.Body.String(), tc.wantCode)
		}
		if strings.Contains(rec.Body.String(), "P4 Org") || strings.Contains(rec.Body.String(), "owner") {
			t.Fatalf("denied response leaked detail: %s", rec.Body.String())
		}
	}
}

func TestP4PrincipalScopeMiddlewareFlagGating(t *testing.T) {
	f := newP4GuardFixture(t, true)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("curUser", f.users[c.GetHeader("X-Actor")])
		c.Next()
	}, PrincipalScope())
	engine.GET("/probe", func(c *gin.Context) {
		scope, err := RequestScope(c)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.String(http.StatusOK, scope.Kind())
	})
	for _, tc := range []struct {
		actor string
		code  int
		body  string
	}{
		{"globalAdmin", http.StatusOK, service.ScopeKindGlobal},
		{"orgAdminA", http.StatusOK, service.ScopeKindOrg},
		{"orgMemberA", http.StatusOK, service.ScopeKindOrg},
		{"unscoped", http.StatusOK, ""},
		{"disabledAdmin", http.StatusOK, ""},
	} {
		req := httptest.NewRequest(http.MethodGet, "/probe", nil)
		req.Header.Set("X-Actor", tc.actor)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if tc.body != "" {
			if rec.Code != tc.code || rec.Body.String() != tc.body {
				t.Fatalf("PrincipalScope %s = %d %q, want %q", tc.actor, rec.Code, rec.Body.String(), tc.body)
			}
			continue
		}
		var env struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != 403 {
			t.Fatalf("PrincipalScope denied %s = %d %q, want 403 envelope", tc.actor, rec.Code, rec.Body.String())
		}
	}
}
