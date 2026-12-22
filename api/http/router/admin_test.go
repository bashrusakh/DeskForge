package router

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestAdminLogoutRevokesSuppliedToken(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer func(db *sql.DB) { _ = db.Close() }(sqlDB)
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}); err != nil {
		t.Fatalf("migrate auth models: %v", err)
	}

	previousDB, previousServices, previousConfig := service.DB, service.AllService, service.Config
	service.DB = db
	service.Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	service.AllService = &service.Service{UserService: &service.UserService{}}
	t.Cleanup(func() {
		service.DB = previousDB
		service.AllService = previousServices
		service.Config = previousConfig
	})

	user := &model.User{Username: "logout-user", Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	const token = "admin-session-token"
	if err := db.Create(&model.UserToken{
		UserId:    user.Id,
		Token:     token,
		ExpiredAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("create user token: %v", err)
	}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	LoginBind(router.Group("/api/admin"))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/admin/logout", nil)
	request.Header.Set("api-token", token)
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("logout status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}

	var remaining int64
	if err := db.Model(&model.UserToken{}).Where("token = ?", token).Count(&remaining).Error; err != nil {
		t.Fatalf("count revoked token: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("logout left supplied token stored: %d row(s)", remaining)
	}
}

func TestDashboardRequiresServerAdmin(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.Peer{}, &model.Group{}, &model.LoginLog{}, &model.PresenceSnapshot{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalDB, oldGlobalConfig, oldLocalizer, oldGlobalLogger := global.DB, global.Config, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.DB, global.Config, global.Localizer, global.Logger = oldGlobalDB, oldGlobalConfig, oldLocalizer, oldGlobalLogger
	})
	global.DB = db
	global.Config.Admin.IdServerPort = 1 // invalid socket targets, no real daemons needed
	global.Config.Admin.RelayServerPort = 0
	global.Logger = logger.Discard()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English, &i18n.Message{ID: "NeedLogin", Other: "Need login"}, &i18n.Message{ID: "NoAccess", Other: "No access"}); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	service.DB = db
	service.Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	service.Logger = global.Logger
	service.AllService = &service.Service{UserService: &service.UserService{}, ServerCmdService: &service.ServerCmdService{}}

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
			t.Fatal(err)
		}
		if err := db.Create(&model.UserToken{UserId: u.Id, Token: account.token, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	group := r.Group("/api/admin")
	group.Use(middleware.BackendUserAuth())
	DashboardBind(group)
	for _, endpoint := range []string{"stats", "health"} {
		for _, token := range []string{"", "invalid", "ordinary", "admin"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/admin/dashboard/"+endpoint, nil)
			if token != "" {
				req.Header.Set("api-token", token)
			}
			r.ServeHTTP(w, req)
			var body struct {
				Code int `json:"code"`
				Data any `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if token == "admin" {
				if body.Code != 0 || body.Data == nil {
					t.Fatalf("%s admin denied: %s", endpoint, w.Body.String())
				}
				if endpoint == "health" {
					data, ok := body.Data.(map[string]any)
					if !ok {
						t.Fatalf("invalid health data: %s", w.Body.String())
					}
					database, ok := data["database"].(map[string]any)
					if !ok || database["online"] != true {
						t.Fatalf("healthy database missing from health response: %s", w.Body.String())
					}
				}
			} else if body.Code != 403 || body.Data != nil {
				t.Fatalf("%s exposed global data to %q: %s", endpoint, token, w.Body.String())
			}
		}
	}

	// A database failure must not look like token expiration or disclose
	// authenticated dashboard data. Missing credentials still fail normally.
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"stats", "health"} {
		for _, token := range []string{"admin", "ordinary", "invalid", ""} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/admin/dashboard/"+endpoint, nil)
			if token != "" {
				req.Header.Set("api-token", token)
			}
			r.ServeHTTP(w, req)
			var body struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
				Data    any    `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if token == "" {
				if body.Code != 403 || body.Data != nil {
					t.Fatalf("%s missing credentials: %s", endpoint, w.Body.String())
				}
			} else if w.Code != http.StatusServiceUnavailable || body.Code != http.StatusServiceUnavailable ||
				body.Message != "AuthDatabaseUnavailable" || body.Data != nil {
				t.Fatalf("%s infrastructure failure for %q: HTTP %d %s", endpoint, token, w.Code, w.Body.String())
			}
		}
	}

}
