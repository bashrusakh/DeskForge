package router

import (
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
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestUpgradeDoctorRoutesRequireServerAdmin proves the read-only doctor
// report and the explicit update check are administrator-only.
func TestUpgradeDoctorRoutesRequireServerAdmin(t *testing.T) {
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
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalDB, oldGlobalConfig, oldLocalizer, oldGlobalLogger := global.DB, global.Config, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.DB, global.Config, global.Localizer, global.Logger = oldGlobalDB, oldGlobalConfig, oldLocalizer, oldGlobalLogger
	})
	global.DB = db
	global.Logger = logger.Discard()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "NoAccess", Other: "No access"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	service.DB = db
	service.Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	service.Logger = global.Logger
	service.AllService = &service.Service{UserService: &service.UserService{}, AppService: &service.AppService{}}

	for _, account := range []struct {
		token string
		role  model.Role
	}{
		{"ordinary", model.RoleSelfService},
		{"operator", model.RoleOperator},
		{"auditor", model.RoleAuditor},
		{"admin", model.RoleAdmin},
	} {
		u := model.User{Username: account.token, Status: model.COMMON_STATUS_ENABLE, Role: account.role}
		if err := db.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.UserToken{
			UserId:    u.Id,
			Token:     account.token,
			ExpiredAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	group := r.Group("/api/admin")
	// The same order as the production router: the public configuration
	// routes are registered before the authenticated chain.
	ConfigBind(group)

	for _, endpoint := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/admin/config/doctor"},
		{http.MethodPost, "/api/admin/config/update_check"},
	} {
		for _, token := range []string{"", "invalid", "ordinary", "operator", "auditor"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(endpoint.method, endpoint.path, nil)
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
			if body.Code != 403 || body.Data != nil {
				t.Fatalf("%s exposed the doctor to %q: %s", endpoint.path, token, w.Body.String())
			}
		}
	}

	// The administrator reaches the read-only report. The update check is
	// not exercised here: it would reach the network.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/config/doctor", nil)
	req.Header.Set("api-token", "admin")
	r.ServeHTTP(w, req)
	var body struct {
		Code int `json:"code"`
		Data struct {
			Environment []struct {
				Name string `json:"name"`
				Set  bool   `json:"set"`
			} `json:"environment"`
			Features []struct {
				ID string `json:"id"`
			} `json:"features"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != 0 {
		t.Fatalf("the administrator was denied the doctor report: %s", w.Body.String())
	}
	if len(body.Data.Environment) == 0 {
		t.Fatal("the doctor report has no environment section")
	}
}
