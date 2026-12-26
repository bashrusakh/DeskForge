package service

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newScopeRequestContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	return c
}

func scopeActor(id uint) *model.User {
	return &model.User{IdModel: model.IdModel{Id: id}}
}

func TestRequestScopedPrincipalUsesStoredPrincipal(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	userA := f.createUser("scope-reuse-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	userB := f.createUser("scope-reuse-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	principal, err := ResolveScopedPrincipal(f.db, userA.Id)
	if err != nil {
		t.Fatalf("resolve principal: %v", err)
	}

	queries := 0
	const callbackName = "test:scope_principal_query_count"
	if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(*gorm.DB) {
		queries++
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })

	t.Run("stored principal", func(t *testing.T) {
		c := newScopeRequestContext()
		StoreRequestPrincipal(c, principal)
		got, err := RequestScopedPrincipal(c, scopeActor(userA.Id))
		if err != nil || got != principal || queries != 0 {
			t.Fatalf("stored principal = %+v err=%v queries=%d, want reused with no query", got, err, queries)
		}
		scopeValue, ok := c.Get(ScopeContextKey)
		if !ok || scopeValue.(Scope) != principal.Scope {
			t.Fatalf("stored scope = %v ok=%v, want %+v", scopeValue, ok, principal.Scope)
		}
		oldDB := DB
		DB = nil
		defer func() { DB = oldDB }()
		if got, err := RequestScopedPrincipal(c, scopeActor(userA.Id)); err != nil || got != principal || queries != 0 {
			t.Fatalf("stored principal without DB = %+v err=%v queries=%d", got, err, queries)
		}
	})

	t.Run("mismatches fail closed", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			setup func(*gin.Context)
			actor *model.User
		}{
			{"actor mismatch", func(c *gin.Context) { StoreRequestPrincipal(c, principal) }, scopeActor(userB.Id)},
			{"scope mismatch", func(c *gin.Context) {
				StoreRequestPrincipal(c, principal)
				c.Set(ScopeContextKey, scopeB(f))
			}, scopeActor(userA.Id)},
			{"malformed stored scope", func(c *gin.Context) {
				StoreRequestPrincipal(c, principal)
				c.Set(ScopeContextKey, "invalid")
			}, scopeActor(userA.Id)},
			{"malformed stored principal", func(c *gin.Context) {
				c.Set(ScopedPrincipalContextKey, &ScopedPrincipal{User: principal.User})
			}, scopeActor(userA.Id)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c := newScopeRequestContext()
				tc.setup(c)
				if got, err := RequestScopedPrincipal(c, tc.actor); !errors.Is(err, ErrScopeInvalid) || got != nil {
					t.Fatalf("request principal = %+v err=%v, want ErrScopeInvalid", got, err)
				}
			})
		}
	})

	t.Run("invalid principal is not stored", func(t *testing.T) {
		c := newScopeRequestContext()
		StoreRequestPrincipal(c, &ScopedPrincipal{User: &model.User{IdModel: model.IdModel{Id: userA.Id}}})
		if _, ok := c.Get(ScopedPrincipalContextKey); ok {
			t.Fatal("invalid principal was stored")
		}
		if _, ok := c.Get(ScopeContextKey); ok {
			t.Fatal("invalid principal stored a scope")
		}
	})

	t.Run("fallback without stored principal", func(t *testing.T) {
		c := newScopeRequestContext()
		got, err := RequestScopedPrincipal(c, scopeActor(userA.Id))
		if err != nil || got.Scope.OrgId != f.orgA.Id || queries == 0 {
			t.Fatalf("fallback principal = %+v err=%v queries=%d", got, err, queries)
		}
		matching := newScopeRequestContext()
		StoreRequestScope(matching, got.Scope)
		if got2, err := RequestScopedPrincipal(matching, scopeActor(userA.Id)); err != nil || got2.User.Id != userA.Id {
			t.Fatalf("fallback with matching scope = %+v err=%v", got2, err)
		}
		mismatched := newScopeRequestContext()
		StoreRequestScope(mismatched, scopeB(f))
		if got, err := RequestScopedPrincipal(mismatched, scopeActor(userA.Id)); !errors.Is(err, ErrScopeInvalid) || got != nil {
			t.Fatalf("fallback with mismatched scope = %+v err=%v, want ErrScopeInvalid", got, err)
		}
	})
}
