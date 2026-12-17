package api

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// The provider may disappear after a successful exchange. Exercise the
// actual callback and its second, metadata-only lookup without external I/O.
func TestOauthCallbackProviderPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		removeProvider bool
		wantStatus int
	}{
		{"provider removed after exchange", true, http.StatusOK},
		{"unset auto-register requires binding", false, http.StatusFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SECRET_ENCRYPTION_KEY", "oauth-test-key")
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = sqlDB.Close() })
			if err := db.AutoMigrate(&model.Oauth{}, &model.UserThird{}, &model.User{}); err != nil {
				t.Fatal(err)
			}
			oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
			t.Cleanup(func() {
				service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
			})
			service.DB, service.Config, service.Logger = db, &config.Config{}, logger.Discard()
			oauth := &service.OauthService{}
			service.AllService = &service.Service{OauthService: oauth, UserService: &service.UserService{}}
			const op = "oidc-test"
			var issuer string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var body any
				switch req.URL.Path {
				case "/.well-known/openid-configuration":
					body = map[string]any{
						"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
						"token_endpoint": issuer + "/token", "userinfo_endpoint": issuer + "/userinfo",
						"jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
					}
				case "/token":
					body = map[string]any{"access_token": "test-token", "token_type": "Bearer"}
				case "/userinfo":
					if tc.removeProvider {
						if err := db.Where("op = ?", op).Delete(&model.Oauth{}).Error; err != nil {
							t.Error("failed to remove test provider")
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
					}
					body = map[string]any{"sub": "external-user", "preferred_username": "external-user"}
				default:
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if err := json.NewEncoder(w).Encode(body); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(srv.Close)
			issuer = srv.URL
			provider := &model.Oauth{Op: op, OauthType: model.OauthTypeOidc, Issuer: issuer, ClientId: "test-client", ClientSecret: "test-secret"}
			if err := db.Create(provider).Error; err != nil {
				t.Fatal(err)
			}
			const state = "test-callback-provider-policy"
			oauth.SetOauthCache(state, &service.OauthCacheItem{Action: service.OauthActionTypeLogin, Op: op}, 0)
			t.Cleanup(func() { oauth.DeleteOauthCache(state) })
			router := gin.New()
			router.SetHTMLTemplate(template.Must(template.New("oauth_fail.html").Parse("{{.message}}")))
			router.GET("/callback", (&Oauth{}).OauthCallback)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/callback?state="+state+"&code=test-code", nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("unexpected callback status: %d", w.Code)
			}
			item := oauth.GetOauthCache(state)
			if tc.removeProvider {
				if w.Body.String() != "OauthFailed" || item == nil || item.UserId != 0 || item.OpenId != "" {
					t.Fatal("missing provider did not stop authorization")
				}
			} else if w.Header().Get("Location") != "/admin/#/oauth/bind/"+state || item == nil || item.UserId != 0 || item.OpenId != "external-user" {
				t.Fatal("unset auto-registration did not require explicit binding")
			}
			var users int64
			if err := db.Model(&model.User{}).Count(&users).Error; err != nil || users != 0 {
				t.Fatal("callback created an account without auto-registration")
			}
		})
	}
}
