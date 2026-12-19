package api

import (
	apilogger "rustdesk-server/api/lib/logger"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// With LDAP enabled the native login entry stays open even when password login
// is disabled: the attempt reaches LDAP authentication instead of being
// rejected up front.
func TestNativeLoginEntryStaysOpenForLDAP(t *testing.T) {
	gin.SetMode(gin.TestMode)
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
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatal(err)
	}

	previousDB, previousServices, previousConfig, previousLogger := service.DB, service.AllService, service.Config, service.Logger
	previousGlobalConfig, previousGlobalLogger, previousLocalizer, previousLimiter := global.Config, global.Logger, global.Localizer, global.LoginLimiter
	previousValidator := global.Validator
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = previousDB, previousServices, previousConfig, previousLogger
		global.Config, global.Logger, global.Localizer, global.LoginLimiter = previousGlobalConfig, previousGlobalLogger, previousLocalizer, previousLimiter
		global.Validator = previousValidator
	})

	global.Config = config.Config{Lang: "en"}
	global.Config.App.DisablePwdLogin = true
	global.Config.Ldap.Enable = true
	service.DB = db
	service.Config = &global.Config
	service.Logger = apilogger.Discard()
	global.Logger = apilogger.Discard()
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: 5, BanThreshold: 5})
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()
	service.AllService = &service.Service{
		UserService: &service.UserService{},
		LdapService: &service.LdapService{},
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"someone","password":"secret"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.RemoteAddr = "192.0.2.1:1234"
	(&Login{}).Login(c)

	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid response %q: %v", w.Body.String(), err)
	}
	if payload.Error == "PwdLoginDisabled" {
		t.Fatalf("LDAP login entry was locked out: %s", w.Body.String())
	}
}
