package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/lock"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type oauthCallbackFixture struct {
	db     *gorm.DB
	router *gin.Engine
	state  string
}

func newOauthCallbackFixture(t *testing.T, organizationsEnabled bool, userinfo map[string]any) *oauthCallbackFixture {
	t.Helper()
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
	if err := db.AutoMigrate(&model.Oauth{}, &model.UserThird{}, &model.User{}, &model.Organization{}, &model.Group{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices, oldConfig, oldLogger, oldLock := service.DB, service.AllService, service.Config, service.Logger, service.Lock
	oldGlobalConfig, oldGlobalLogger := global.Config, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger, service.Lock = oldDB, oldServices, oldConfig, oldLogger, oldLock
		global.Config, global.Logger = oldGlobalConfig, oldGlobalLogger
	})
	cfg := &config.Config{}
	cfg.App.OrganizationsEnabled = organizationsEnabled
	service.DB, service.Config, service.Logger, service.Lock = db, cfg, logger.Discard(), lock.NewLocal()
	global.Config = config.Config{}
	global.Logger = slog.New(slog.DiscardHandler)
	oauth := &service.OauthService{}
	service.AllService = &service.Service{OauthService: oauth, UserService: &service.UserService{}}

	const op = "oidc-bounded-test"
	var issuer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body any
		switch req.URL.Path {
		case "/.well-known/openid-configuration":
			body = map[string]any{
				"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
				"token_endpoint": issuer + "/token", "userinfo_endpoint": issuer + "/userinfo",
				"jwks_uri":                              issuer + "/jwks",
				"id_token_signing_alg_values_supported": []string{"RS256"},
			}
		case "/token":
			body = map[string]any{"access_token": "test-token", "token_type": "Bearer"}
		case "/userinfo":
			body = userinfo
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
	autoRegister := true
	provider := &model.Oauth{
		Op: op, OauthType: model.OauthTypeOidc, Issuer: issuer,
		ClientId: "test-client", ClientSecret: "test-secret", AutoRegister: &autoRegister,
	}
	if err := db.Create(provider).Error; err != nil {
		t.Fatal(err)
	}
	state := "bounded-callback-" + strings.ReplaceAll(t.Name(), "/", "-")
	oauth.SetOauthCache(state, &service.OauthCacheItem{Action: service.OauthActionTypeLogin, Op: op}, 0)
	t.Cleanup(func() { oauth.DeleteOauthCache(state) })
	router := gin.New()
	router.SetHTMLTemplate(template.Must(template.New("oauth_fail.html").Parse("{{.message}}")))
	router.GET("/callback", (&Oauth{}).OauthCallback)
	return &oauthCallbackFixture{db: db, router: router, state: state}
}

func (f *oauthCallbackFixture) callbackBody(t *testing.T) string {
	t.Helper()
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/callback?state="+f.state+"&code=test-code", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("callback status = %d, want 200", w.Code)
	}
	return w.Body.String()
}

func configureBrokenOauthLDAP(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	service.Config.Ldap.Enable = true
	service.Config.Ldap.Url = "ldap://" + addr
	service.Config.Ldap.BaseDn = "dc=example,dc=com"
	service.Config.Ldap.BindDn = "cn=service,dc=example,dc=com"
	service.Config.Ldap.BindPassword = "bind-secret"
	return addr
}

func TestOauthCallbackBoundedFailureMessages(t *testing.T) {
	cases := []struct {
		name          string
		organizations bool
		verifiedEmail bool
		setup         func(t *testing.T, f *oauthCallbackFixture) string
	}{
		{
			name:          "flag off database failure",
			organizations: false,
			verifiedEmail: false,
			setup: func(t *testing.T, f *oauthCallbackFixture) string {
				existing := &model.User{Username: "oauth-db-off", Email: "oauth-callback@example.com",
					Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE}
				if err := f.db.Create(existing).Error; err != nil {
					t.Fatal(err)
				}
				const secret = "DB_SECRET_FLAG_OFF_USER_THIRD_INSERT"
				const callbackName = "test:controller_oauth_off_db_failure"
				if err := f.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
					if _, ok := tx.Statement.Dest.(*model.UserThird); ok {
						_ = tx.AddError(errors.New(secret))
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.db.Callback().Create().Remove(callbackName) })
				return secret
			},
		},
		{
			name:          "flag on database failure",
			organizations: true,
			verifiedEmail: true,
			setup: func(t *testing.T, f *oauthCallbackFixture) string {
				const secret = "DB_SECRET_FLAG_ON_USER_QUERY"
				const callbackName = "test:controller_oauth_on_db_failure"
				if err := f.db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
					if _, ok := tx.Statement.Dest.(*[]model.User); ok {
						_ = tx.AddError(errors.New(secret))
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = f.db.Callback().Query().Remove(callbackName) })
				return secret
			},
		},
		{
			name:          "flag off LDAP failure",
			organizations: false,
			verifiedEmail: false,
			setup: func(t *testing.T, _ *oauthCallbackFixture) string {
				return configureBrokenOauthLDAP(t)
			},
		},
		{
			name:          "flag on LDAP failure",
			organizations: true,
			verifiedEmail: true,
			setup: func(t *testing.T, _ *oauthCallbackFixture) string {
				return configureBrokenOauthLDAP(t)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newOauthCallbackFixture(t, tc.organizations, map[string]any{
				"sub": "oauth-bounded-sub", "preferred_username": "oauth-bounded",
				"email": "oauth-callback@example.com", "email_verified": tc.verifiedEmail, "name": "OAuth Bounded",
			})
			var logBuf bytes.Buffer
			previousLogger := global.Logger
			global.Logger = slog.New(slog.NewTextHandler(&logBuf, nil))
			t.Cleanup(func() { global.Logger = previousLogger })
			raw := tc.setup(t, fixture)
			body := fixture.callbackBody(t)
			if body != "OauthRegisterFailed" {
				t.Fatalf("callback body = %q, want bounded OauthRegisterFailed", body)
			}
			if strings.Contains(body, raw) || strings.Contains(body, "SECRET") {
				t.Fatalf("callback HTML leaked internal detail %q: %q", raw, body)
			}
			if !strings.Contains(logBuf.String(), raw) {
				t.Fatalf("callback failure did not log detailed cause %q: %q", raw, logBuf.String())
			}
		})
	}
}

func TestOauthCallbackRendersLinkRejectionMessage(t *testing.T) {
	fixture := newOauthCallbackFixture(t, true, map[string]any{
		"sub": "oauth-reject-sub", "preferred_username": "oauth-reject",
		"email": "oauth-reject@example.com", "email_verified": true, "name": "OAuth Reject",
	})
	defaultOrg := &model.Organization{Name: "Default Org", Status: model.OrganizationStatusEnabled}
	if err := fixture.db.Create(defaultOrg).Error; err != nil {
		t.Fatal(err)
	}
	otherOrg := &model.Organization{Name: "Other Org", Status: model.OrganizationStatusEnabled}
	if err := fixture.db.Create(otherOrg).Error; err != nil {
		t.Fatal(err)
	}
	candidate := &model.User{
		Username: "oauth-reject-candidate", Email: "oauth-reject@example.com",
		Role: model.RoleSelfService, OrganizationId: otherOrg.Id, OrgRole: model.OrgRoleMember,
		Status: model.COMMON_STATUS_ENABLE,
	}
	if err := fixture.db.Create(candidate).Error; err != nil {
		t.Fatal(err)
	}
	if body := fixture.callbackBody(t); body != service.ErrOauthEmailLinkRejected.Error() {
		t.Fatalf("callback body = %q, want fixed %q", body, service.ErrOauthEmailLinkRejected.Error())
	}
}
