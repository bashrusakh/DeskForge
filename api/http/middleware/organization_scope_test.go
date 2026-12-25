package middleware

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type orgScopeNativeResult struct {
	recorder *httptest.ResponseRecorder
	called   bool
	scope    service.Scope
	hasScope bool
}

func callOrgScopeNative(t *testing.T, user *model.User) orgScopeNativeResult {
	t.Helper()
	gin.SetMode(gin.TestMode)
	result := orgScopeNativeResult{recorder: httptest.NewRecorder()}
	engine := gin.New()
	engine.GET("/native",
		func(c *gin.Context) {
			if user != nil {
				c.Set("curUser", user)
			}
		},
		OrgScopeNative(),
		func(c *gin.Context) {
			result.called = true
			if value, ok := c.Get(service.ScopeContextKey); ok {
				result.scope, result.hasScope = value.(service.Scope)
			}
			c.Status(http.StatusOK)
		},
	)
	engine.ServeHTTP(result.recorder, httptest.NewRequest(http.MethodGet, "/native", nil))
	return result
}

func assertOrgScopeNative(t *testing.T, res orgScopeNativeResult, status int, body string, called, hasScope bool) {
	t.Helper()
	if res.recorder.Code != status || res.recorder.Body.String() != body ||
		res.called != called || res.hasScope != hasScope {
		t.Fatalf("status=%d body=%q called=%v hasScope=%v; want %d %q %v %v",
			res.recorder.Code, res.recorder.Body.String(), res.called, res.hasScope,
			status, body, called, hasScope)
	}
}

func TestOrgScopeNativeClassificationAndScopes(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	if err := db.AutoMigrate(&model.Organization{}); err != nil {
		t.Fatal(err)
	}
	service.Config.App.OrganizationsEnabled = true
	create := func(value any) {
		t.Helper()
		if err := db.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	enabled := &model.Organization{Name: "Scope Enabled", Status: model.OrganizationStatusEnabled}
	disabled := &model.Organization{Name: "Scope Disabled"}
	create(enabled)
	create(disabled)
	if err := db.Model(&model.Organization{}).Where("id = ?", disabled.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	newUser := func(name string, role model.Role, orgID uint, orgRole string, status model.StatusCode) *model.User {
		user := &model.User{Username: name, Role: role, OrganizationId: orgID, OrgRole: orgRole, Status: status}
		create(user)
		return user
	}
	globalStaff := newUser("scope-global", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	orgMember := newUser("scope-member", model.RoleSelfService, enabled.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	unscoped := newUser("scope-unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	disabledOrgMember := newUser("scope-disabled-org", model.RoleSelfService, disabled.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	disabledUser := newUser("scope-disabled-user", model.RoleSelfService, enabled.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)

	for _, tc := range []struct {
		name string
		user *model.User
	}{
		{"unscoped", unscoped},
		{"disabled organization", disabledOrgMember},
		{"disabled user", disabledUser},
	} {
		assertOrgScopeNative(t, callOrgScopeNative(t, tc.user), http.StatusUnauthorized, `{"error":"Unauthorized"}`, false, false)
	}

	globalRes := callOrgScopeNative(t, globalStaff)
	assertOrgScopeNative(t, globalRes, http.StatusOK, "", true, true)
	if !globalRes.scope.Global || globalRes.scope.OrgId != 0 {
		t.Fatalf("global scope = %+v", globalRes.scope)
	}
	orgRes := callOrgScopeNative(t, orgMember)
	assertOrgScopeNative(t, orgRes, http.StatusOK, "", true, true)
	if orgRes.scope.Global || orgRes.scope.OrgId != enabled.Id {
		t.Fatalf("org scope = %+v, want %d", orgRes.scope, enabled.Id)
	}

	service.Config.App.OrganizationsEnabled = false
	assertOrgScopeNative(t, callOrgScopeNative(t, unscoped), http.StatusOK, "", true, false)
	service.Config.App.OrganizationsEnabled = true

	previousDB, previousServices := service.DB, service.AllService
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })
	service.DB = nil
	assertOrgScopeNative(t, callOrgScopeNative(t, globalStaff), http.StatusUnauthorized, `{"error":"Unauthorized"}`, false, false)
	service.DB = previousDB
	service.AllService = nil
	assertOrgScopeNative(t, callOrgScopeNative(t, globalStaff), http.StatusUnauthorized, `{"error":"Unauthorized"}`, false, false)
	service.AllService = previousServices

	var logs strings.Builder
	global.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	assertOrgScopeNative(t, callOrgScopeNative(t, globalStaff), http.StatusServiceUnavailable,
		`{"error":"AuthDatabaseUnavailable"}`, false, false)
	if !strings.Contains(logs.String(), "organization scope unavailable") {
		t.Fatalf("DB failure log missing organization scope unavailable: %s", logs.String())
	}
}
