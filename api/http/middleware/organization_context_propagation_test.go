package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type orgRequestContextKey struct{}

const orgRequestContextValue = "request-marker"

func registerRequestContextObserver(t *testing.T, db *gorm.DB, saw *bool) {
	t.Helper()
	const callbackName = "test:org_request_context_observation"
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Context == nil ||
			tx.Statement.Context.Value(orgRequestContextKey{}) != orgRequestContextValue {
			return
		}
		*saw = true
		if err := tx.Statement.Context.Err(); err != nil {
			_ = tx.AddError(err)
		}
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
}

func TestOrgGuardPropagatesRequestContext(t *testing.T) {
	db, _, user := newOrgScopeSnapshotFixture(t, model.RoleSelfService, "")
	if err := db.Model(user).Update("org_role", model.OrgRoleAdmin).Error; err != nil {
		t.Fatalf("promote org admin: %v", err)
	}
	user.OrgRole = model.OrgRoleAdmin
	sawRequestContext := false
	registerRequestContextObserver(t, db, &sawRequestContext)

	gin.SetMode(gin.TestMode)
	handlerCalled := false
	engine := gin.New()
	engine.GET("/org",
		func(c *gin.Context) { c.Set("curUser", user) },
		OrgGuard(),
		func(c *gin.Context) {
			handlerCalled = true
			c.Status(http.StatusOK)
		},
	)

	activeContext := context.WithValue(
		context.Background(), orgRequestContextKey{}, orgRequestContextValue,
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/org", nil).WithContext(activeContext))
	if !sawRequestContext || !handlerCalled || recorder.Code != http.StatusOK {
		t.Fatalf("active request: sawRequestContext=%v handlerCalled=%v status=%d, want propagated and 200",
			sawRequestContext, handlerCalled, recorder.Code)
	}

	sawRequestContext = false
	handlerCalled = false
	canceledContext, cancel := context.WithCancel(context.WithValue(
		context.Background(), orgRequestContextKey{}, orgRequestContextValue,
	))
	cancel()
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/org", nil).WithContext(canceledContext))
	if !sawRequestContext || handlerCalled {
		t.Fatalf("canceled request: sawRequestContext=%v handlerCalled=%v, want context propagated and handler denied",
			sawRequestContext, handlerCalled)
	}
	if recorder.Code != http.StatusInternalServerError ||
		recorder.Body.String() != `{"code":500,"message":"organization context unavailable","data":null}` {
		t.Fatalf("canceled request status=%d body=%q", recorder.Code, recorder.Body.String())
	}
}

func TestOrganizationShadowScopeLookupPropagatesRequestContext(t *testing.T) {
	previousConfig := global.Config
	t.Cleanup(func() { global.Config = previousConfig })
	global.Config = config.Config{App: config.App{OrganizationsEnabled: false}}

	db, _, user := newOrgScopeSnapshotFixture(t, model.RoleSelfService, "")
	service.Config.App.OrganizationsEnabled = false
	ResetOrganizationShadow()
	t.Cleanup(ResetOrganizationShadow)

	sawRequestContext := false
	registerRequestContextObserver(t, db, &sawRequestContext)

	gin.SetMode(gin.TestMode)
	handlerCalled := false
	engine := gin.New()
	engine.GET("/api/users",
		func(c *gin.Context) { c.Set("curUser", user) },
		OrgShadow(),
		func(c *gin.Context) {
			handlerCalled = true
			c.Status(http.StatusNoContent)
		},
	)

	activeContext := context.WithValue(
		context.Background(), orgRequestContextKey{}, orgRequestContextValue,
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/users", nil).WithContext(activeContext))
	if !sawRequestContext || !handlerCalled || recorder.Code != http.StatusNoContent {
		t.Fatalf("active request: sawRequestContext=%v handlerCalled=%v status=%d, want propagated and 204",
			sawRequestContext, handlerCalled, recorder.Code)
	}
	activeSnapshot := OrganizationShadowSnapshot()
	if activeSnapshot.Requests != 1 || len(activeSnapshot.Cells) != 1 ||
		activeSnapshot.Cells[0].ScopeKind != service.ScopeKindOrg {
		t.Fatalf("active shadow snapshot = %+v, want one org-scoped request", activeSnapshot)
	}

	ResetOrganizationShadow()
	sawRequestContext = false
	handlerCalled = false
	canceledContext, cancel := context.WithCancel(context.WithValue(
		context.Background(), orgRequestContextKey{}, orgRequestContextValue,
	))
	cancel()
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/users", nil).WithContext(canceledContext))
	if !sawRequestContext || !handlerCalled || recorder.Code != http.StatusNoContent {
		t.Fatalf("canceled request: sawRequestContext=%v handlerCalled=%v status=%d, want propagated and 204",
			sawRequestContext, handlerCalled, recorder.Code)
	}
	canceledSnapshot := OrganizationShadowSnapshot()
	if canceledSnapshot.Requests != 1 || len(canceledSnapshot.Cells) != 1 ||
		canceledSnapshot.Cells[0].ScopeKind != service.ScopeKindInvalid {
		t.Fatalf("canceled shadow snapshot = %+v, want canceled scope lookup classified invalid", canceledSnapshot)
	}
}
