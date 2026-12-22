package middleware

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestRequireRolesMatrix proves RequireRoles allows exactly the listed roles
// and denies every other role, an empty or unknown stored role, and a missing
// account. The role is read from the persisted curUser in the context.
func TestRequireRolesMatrix(t *testing.T) {
	previousServices, previousLocalizer, previousLogger := service.AllService, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.AllService, global.Localizer, global.Logger = previousServices, previousLocalizer, previousLogger
	})
	service.AllService = &service.Service{UserService: &service.UserService{}}
	global.Logger = slog.New(slog.DiscardHandler)
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NoAccess", Other: "No access"},
	); err != nil {
		t.Fatalf("add messages: %v", err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }

	guards := []struct {
		name  string
		roles []model.Role
	}{
		{"admin only", []model.Role{model.RoleAdmin}},
		{"admin and operator", []model.Role{model.RoleAdmin, model.RoleOperator}},
		{"admin and auditor", []model.Role{model.RoleAdmin, model.RoleAuditor}},
		{"all privileged", []model.Role{model.RoleAdmin, model.RoleOperator, model.RoleAuditor}},
	}
	accounts := []struct {
		name   string
		header string
		role   model.Role
		user   bool
	}{
		{"admin", "admin", model.RoleAdmin, true},
		{"operator", "operator", model.RoleOperator, true},
		{"auditor", "auditor", model.RoleAuditor, true},
		{"self-service", "self-service", model.RoleSelfService, true},
		{"empty role", "empty", "", true},
		{"unknown role", "owner", model.Role("owner"), true},
		{"missing user", "missing", "", false},
		{"nil user", "nil", "", false},
	}

	for _, guard := range guards {
		t.Run(guard.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			engine := gin.New()
			engine.Use(func(c *gin.Context) {
				switch c.GetHeader("X-Test-Role") {
				case "missing":
				case "nil":
					c.Set("curUser", (*model.User)(nil))
				case "empty":
					c.Set("curUser", &model.User{})
				default:
					c.Set("curUser", &model.User{Role: model.Role(c.GetHeader("X-Test-Role"))})
				}
				c.Next()
			})
			engine.GET("/guarded", RequireRoles(guard.roles...), func(c *gin.Context) {
				c.String(http.StatusOK, "allowed")
			})

			for _, account := range accounts {
				t.Run(account.name, func(t *testing.T) {
					request := httptest.NewRequest(http.MethodGet, "/guarded", nil)
					request.Header.Set("X-Test-Role", account.header)
					recorder := httptest.NewRecorder()
					engine.ServeHTTP(recorder, request)

					wantAllowed := account.user && slices.Contains(guard.roles, account.role)
					if wantAllowed {
						if recorder.Body.String() != "allowed" {
							t.Fatalf("allowed request did not reach the handler: %q", recorder.Body.String())
						}
						return
					}
					var envelope struct {
						Code int `json:"code"`
					}
					if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
						t.Fatalf("denied response is not the response envelope: %v (%q)", err, recorder.Body.String())
					}
					if envelope.Code != 403 {
						t.Fatalf("denied response code = %d, want 403", envelope.Code)
					}
				})
			}
		})
	}
}
