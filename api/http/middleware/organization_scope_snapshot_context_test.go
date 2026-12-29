package middleware

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func newOrgScopeSnapshotFixture(t *testing.T, role model.Role, mfaSecret string) (*gorm.DB, *model.Organization, *model.User) {
	t.Helper()
	db := newDeviceTokenMiddlewareDB(t)
	if err := db.AutoMigrate(&model.Organization{}); err != nil {
		t.Fatalf("migrate organizations: %v", err)
	}
	service.Config.App.OrganizationsEnabled = true
	org := &model.Organization{Name: "Scope Snapshot Org", Status: model.OrganizationStatusEnabled}
	if err := db.Create(org).Error; err != nil {
		t.Fatalf("create organization: %v", err)
	}
	user := &model.User{
		Username: "scope-snapshot-user", Role: role, MFASecret: mfaSecret,
		OrganizationId: org.Id, OrgRole: model.OrgRoleMember,
		Status: model.COMMON_STATUS_ENABLE,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	return db, org, user
}

func runOrgScopeProbe(t *testing.T, middleware func() gin.HandlerFunc, cur *model.User) (int, string, bool, bool, bool, service.Scope) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	called, hasScope, hasPrincipal := false, false, false
	var scope service.Scope
	engine := gin.New()
	engine.GET("/scope",
		func(c *gin.Context) { c.Set("curUser", cur) },
		middleware(),
		func(c *gin.Context) {
			called = true
			if value, ok := c.Get(service.ScopeContextKey); ok {
				scope, _ = value.(service.Scope)
				hasScope = true
			}
			_, hasPrincipal = c.Get(service.ScopedPrincipalContextKey)
			c.Status(http.StatusOK)
		},
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/scope", nil))
	return recorder.Code, recorder.Body.String(), called, hasScope, hasPrincipal, scope
}

func TestOrgScopeRejectsRoleOrMFASnapshotDivergence(t *testing.T) {
	for _, mw := range []struct {
		name       string
		middleware func() gin.HandlerFunc
		native     bool
	}{
		{"native", OrgScopeNative, true},
		{"admin", OrgScopeAdmin, false},
	} {
		t.Run(mw.name, func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				dbRole  model.Role
				dbMFA   string
				curRole model.Role
				curMFA  string
				allowed bool
			}{
				{"promoted unenrolled admin denied", model.RoleAdmin, "", model.RoleSelfService, "", false},
				{"demoted enrolled admin denied", model.RoleSelfService, "encrypted-secret", model.RoleAdmin, "encrypted-secret", false},
				{"matching unenrolled admin denied", model.RoleAdmin, "", model.RoleAdmin, "", false},
				{"matching enrolled admin allowed", model.RoleAdmin, "encrypted-secret", model.RoleAdmin, "encrypted-secret", true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					_, _, user := newOrgScopeSnapshotFixture(t, tc.dbRole, tc.dbMFA)
					service.Config.App.RequireAdminMFA = true
					cur := *user
					cur.Role, cur.MFASecret = tc.curRole, tc.curMFA
					status, body, called, hasScope, hasPrincipal, scope := runOrgScopeProbe(t, mw.middleware, &cur)
					if tc.allowed {
						if status != http.StatusOK || body != "" || !called || !hasScope || !hasPrincipal {
							t.Fatalf("status=%d body=%q called=%v hasScope=%v hasPrincipal=%v", status, body, called, hasScope, hasPrincipal)
						}
						if tc.dbRole == model.RoleAdmin && (!scope.Global || scope.OrgId != 0) {
							t.Fatalf("admin scope = %+v, want global", scope)
						}
						return
					}
					if called || hasScope || hasPrincipal {
						t.Fatalf("denied request ran handler or stored scope/principal: called=%v hasScope=%v hasPrincipal=%v", called, hasScope, hasPrincipal)
					}
					if mw.native {
						if status != http.StatusUnauthorized || body != `{"error":"Unauthorized"}` {
							t.Fatalf("native denial status=%d body=%q", status, body)
						}
						return
					}
					var envelope struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					}
					if err := json.Unmarshal([]byte(body), &envelope); err != nil ||
						status != http.StatusOK || envelope.Code != 403 || envelope.Message != "No access" {
						t.Fatalf("admin denial status=%d body=%q err=%v", status, body, err)
					}
				})
			}
		})
	}
}

func TestOrgScopeRejectsOrgMembershipSnapshotDivergence(t *testing.T) {
	for _, mw := range []struct {
		name       string
		middleware func() gin.HandlerFunc
		native     bool
	}{
		{"native", OrgScopeNative, true},
		{"admin", OrgScopeAdmin, false},
	} {
		t.Run(mw.name, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				mutate func(t *testing.T, db *gorm.DB, user *model.User)
			}{
				{"org role changed", func(t *testing.T, db *gorm.DB, user *model.User) {
					t.Helper()
					if err := db.Model(user).Update("org_role", model.OrgRoleAdmin).Error; err != nil {
						t.Fatalf("update org role: %v", err)
					}
				}},
				{"org membership moved", func(t *testing.T, db *gorm.DB, user *model.User) {
					t.Helper()
					other := &model.Organization{Name: "Moved Snapshot Org", Status: model.OrganizationStatusEnabled}
					if err := db.Create(other).Error; err != nil {
						t.Fatalf("create other organization: %v", err)
					}
					if err := db.Model(user).Update("organization_id", other.Id).Error; err != nil {
						t.Fatalf("move organization membership: %v", err)
					}
				}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db, _, user := newOrgScopeSnapshotFixture(t, model.RoleSelfService, "")
					cur := *user
					tc.mutate(t, db, user)
					status, body, called, hasScope, hasPrincipal, _ := runOrgScopeProbe(t, mw.middleware, &cur)
					if called || hasScope || hasPrincipal {
						t.Fatalf("denied request ran handler or stored scope/principal: called=%v hasScope=%v hasPrincipal=%v",
							called, hasScope, hasPrincipal)
					}
					if mw.native {
						if status != http.StatusUnauthorized || body != `{"error":"Unauthorized"}` {
							t.Fatalf("native denial status=%d body=%q", status, body)
						}
						return
					}
					var envelope struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					}
					if err := json.Unmarshal([]byte(body), &envelope); err != nil ||
						status != http.StatusOK || envelope.Code != 403 || envelope.Message != "No access" {
						t.Fatalf("admin denial status=%d body=%q err=%v", status, body, err)
					}
				})
			}
		})
	}
}

type orgGuardProbeResult struct {
	status    int
	body      string
	called    bool
	hasCtx    bool
	ctx       *service.OrgContext
	selectCnt int64
}

func runOrgGuardProbe(t *testing.T, db *gorm.DB, cur *model.User, query string) orgGuardProbeResult {
	t.Helper()
	gin.SetMode(gin.TestMode)
	result := orgGuardProbeResult{}
	engine := gin.New()
	engine.GET("/org",
		func(c *gin.Context) { c.Set("curUser", cur) },
		OrgGuard(),
		func(c *gin.Context) {
			result.called = true
			if value, ok := c.Get(orgContextKey); ok {
				result.ctx, result.hasCtx = value.(*service.OrgContext)
			}
			c.Status(http.StatusOK)
		},
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/org"+query, nil))
	result.status = recorder.Code
	result.body = recorder.Body.String()
	if err := db.Model(&model.ServerAudit{}).
		Where("action = ?", model.ServerAuditActionOrganizationSelect).
		Count(&result.selectCnt).Error; err != nil {
		t.Fatalf("count organization selection audits: %v", err)
	}
	return result
}

func TestOrgGuardRejectsAuthorizationSnapshotDivergence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dbRole     model.Role
		dbMFA      string
		curRole    model.Role
		curMFA     string
		dbOrgRole  string
		curOrgRole string
		requireMFA bool
		moveOrg    bool
		selected   bool
		allowed    bool
		wantGlobal bool
		wantAudit  int64
	}{
		{
			name: "promoted unenrolled admin denied", dbRole: model.RoleAdmin, curRole: model.RoleSelfService,
			dbOrgRole: model.OrgRoleMember, curOrgRole: model.OrgRoleMember,
			requireMFA: true, selected: true,
		},
		{
			name: "MFA secret removed denied", dbRole: model.RoleAdmin, curRole: model.RoleAdmin,
			dbOrgRole: model.OrgRoleMember, curOrgRole: model.OrgRoleMember,
			curMFA: "encrypted-secret", selected: true,
		},
		{
			name: "org role divergence denied", dbRole: model.RoleSelfService, curRole: model.RoleSelfService,
			dbOrgRole: model.OrgRoleAdmin, curOrgRole: model.OrgRoleMember,
		},
		{
			name: "org membership divergence denied", dbRole: model.RoleSelfService, curRole: model.RoleSelfService,
			dbOrgRole: model.OrgRoleAdmin, curOrgRole: model.OrgRoleAdmin, moveOrg: true,
		},
		{
			name: "matching unenrolled admin denied", dbRole: model.RoleAdmin, curRole: model.RoleAdmin,
			dbOrgRole: model.OrgRoleMember, curOrgRole: model.OrgRoleMember,
			requireMFA: true, selected: true,
		},
		{
			name: "matching org admin allowed", dbRole: model.RoleSelfService, curRole: model.RoleSelfService,
			dbOrgRole: model.OrgRoleAdmin, curOrgRole: model.OrgRoleAdmin, requireMFA: true, allowed: true,
		},
		{
			name: "matching enrolled global admin allowed", dbRole: model.RoleAdmin, dbMFA: "encrypted-secret",
			curRole: model.RoleAdmin, curMFA: "encrypted-secret",
			dbOrgRole: model.OrgRoleMember, curOrgRole: model.OrgRoleMember,
			requireMFA: true, selected: true, allowed: true, wantGlobal: true, wantAudit: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, org, user := newOrgScopeSnapshotFixture(t, tc.dbRole, tc.dbMFA)
			service.Config.App.RequireAdminMFA = tc.requireMFA
			cur := *user
			selectedOrg := org
			if tc.moveOrg {
				other := &model.Organization{Name: "Moved Guard Org", Status: model.OrganizationStatusEnabled}
				if err := db.Create(other).Error; err != nil {
					t.Fatalf("create other organization: %v", err)
				}
				if err := db.Model(user).Update("organization_id", other.Id).Error; err != nil {
					t.Fatalf("move organization membership: %v", err)
				}
			}
			if tc.dbOrgRole != "" && tc.dbOrgRole != user.OrgRole {
				if err := db.Model(user).Update("org_role", tc.dbOrgRole).Error; err != nil {
					t.Fatalf("update org role: %v", err)
				}
			}
			cur.Role, cur.MFASecret = tc.curRole, tc.curMFA
			if tc.curOrgRole != "" {
				cur.OrgRole = tc.curOrgRole
			}
			query := ""
			if tc.selected {
				query = fmt.Sprintf("?org_id=%d", selectedOrg.Id)
			}
			res := runOrgGuardProbe(t, db, &cur, query)
			if !tc.allowed {
				var envelope struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				}
				if err := json.Unmarshal([]byte(res.body), &envelope); err != nil ||
					res.status != http.StatusOK || envelope.Code != 403 || envelope.Message != "No access" {
					t.Fatalf("status=%d body=%q err=%v, want 403 No access", res.status, res.body, err)
				}
				if res.called || res.hasCtx || res.ctx != nil || res.selectCnt != 0 {
					t.Fatalf("denied request called=%v hasCtx=%v ctx=%+v audits=%d, want handler skipped and no context/audit",
						res.called, res.hasCtx, res.ctx, res.selectCnt)
				}
				return
			}
			if res.status != http.StatusOK || res.body != "" || !res.called || !res.hasCtx || res.ctx == nil {
				t.Fatalf("allowed request status=%d body=%q called=%v hasCtx=%v ctx=%+v",
					res.status, res.body, res.called, res.hasCtx, res.ctx)
			}
			if res.ctx.GlobalAdmin != tc.wantGlobal || res.ctx.Organization == nil {
				t.Fatalf("allowed ctx = %+v, want GlobalAdmin=%v with organization", res.ctx, tc.wantGlobal)
			}
			if res.selectCnt != tc.wantAudit {
				t.Fatalf("selection audits = %d, want %d", res.selectCnt, tc.wantAudit)
			}
		})
	}
}

func TestOrgScopePropagatesCanceledRequestContext(t *testing.T) {
	type scopeContextKey struct{}
	for _, mw := range []struct {
		name       string
		middleware func() gin.HandlerFunc
		native     bool
	}{
		{"native", OrgScopeNative, true},
		{"admin", OrgScopeAdmin, false},
	} {
		t.Run(mw.name, func(t *testing.T) {
			db, _, user := newOrgScopeSnapshotFixture(t, model.RoleSelfService, "")
			sawRequestContext := false
			const callbackName = "test:org_scope_request_context_denied"
			if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if tx.Statement.Context == nil ||
					tx.Statement.Context.Value(scopeContextKey{}) != "request-marker" {
					return
				}
				sawRequestContext = true
				if err := tx.Statement.Context.Err(); err != nil {
					_ = tx.AddError(err)
				}
			}); err != nil {
				t.Fatalf("register query callback: %v", err)
			}
			t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

			ctx, cancel := context.WithCancel(context.WithValue(
				context.Background(), scopeContextKey{}, "request-marker",
			))
			cancel()
			gin.SetMode(gin.TestMode)
			called := false
			engine := gin.New()
			engine.GET("/scope",
				func(c *gin.Context) { c.Set("curUser", user) },
				mw.middleware(),
				func(c *gin.Context) { called = true; c.Status(http.StatusOK) },
			)
			req := httptest.NewRequest(http.MethodGet, "/scope", nil).WithContext(ctx)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, req)
			if !sawRequestContext || called {
				t.Fatalf("sawRequestContext=%v called=%v, want context propagated and handler not called", sawRequestContext, called)
			}
			if mw.native {
				if recorder.Code != http.StatusServiceUnavailable ||
					recorder.Body.String() != `{"error":"AuthDatabaseUnavailable"}` {
					t.Fatalf("native status=%d body=%q", recorder.Code, recorder.Body.String())
				}
				return
			}
			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("admin status=%d body=%q, want 500", recorder.Code, recorder.Body.String())
			}
		})
	}
}
