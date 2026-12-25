package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestOrgScopeMiddlewaresStorePrincipalForHandlerReuse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		middleware func() gin.HandlerFunc
	}{
		{"native", OrgScopeNative},
		{"admin", OrgScopeAdmin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newDeviceTokenMiddlewareDB(t)
			if err := db.AutoMigrate(&model.Organization{}); err != nil {
				t.Fatal(err)
			}
			service.Config.App.OrganizationsEnabled = true
			org := &model.Organization{Name: "Scope Reuse Org", Status: model.OrganizationStatusEnabled}
			if err := db.Create(org).Error; err != nil {
				t.Fatal(err)
			}
			user := &model.User{
				Username: "scope-reuse-user", Role: model.RoleSelfService,
				OrganizationId: org.Id, OrgRole: model.OrgRoleMember,
				Status: model.COMMON_STATUS_ENABLE,
			}
			if err := db.Create(user).Error; err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}

			queries := 0
			const callbackName = "test:scope_middleware_reuse_query_count"
			if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(*gorm.DB) {
				queries++
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

			var gotScope service.Scope
			var handlerStartQueries int
			gin.SetMode(gin.TestMode)
			engine := gin.New()
			engine.GET("/scoped",
				func(c *gin.Context) { c.Set("curUser", user) },
				tc.middleware(),
				func(c *gin.Context) {
					handlerStartQueries = queries
					principal, err := service.RequestScopedPrincipal(c, &model.User{IdModel: model.IdModel{Id: user.Id}})
					if err != nil {
						c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
						return
					}
					gotScope = principal.Scope
					if err := sqlDB.Close(); err != nil {
						c.JSON(http.StatusInternalServerError, gin.H{"error": "close db"})
						return
					}
					if again, err := service.RequestScopedPrincipal(c, &model.User{IdModel: model.IdModel{Id: user.Id}}); err != nil || again != principal {
						c.JSON(http.StatusInternalServerError, gin.H{"error": "reuse after close"})
						return
					}
					c.Status(http.StatusOK)
				},
			)
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/scoped", nil))
			if rec.Code != http.StatusOK || gotScope.OrgId != org.Id || gotScope.Global {
				t.Fatalf("status=%d scope=%+v body=%s, want org %d", rec.Code, gotScope, rec.Body.String(), org.Id)
			}
			if handlerStartQueries == 0 || queries != handlerStartQueries {
				t.Fatalf("middleware queries=%d handler-start=%d, want no second principal query", queries, handlerStartQueries)
			}
		})
	}
}
