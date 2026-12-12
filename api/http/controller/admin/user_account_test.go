package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func TestAccountPasswordWorkflow(t *testing.T) {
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
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices, previousConfig := service.DB, service.AllService, service.Config
	previousValidator, previousGlobalConfig := global.Validator, global.Config
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = previousDB, previousServices, previousConfig
		global.Validator, global.Config = previousValidator, previousGlobalConfig
		global.Localizer, global.Logger = previousLocalizer, previousLogger
	})
	service.DB, service.Config = db, &config.Config{}
	service.AllService = &service.Service{UserService: &service.UserService{}, LdapService: &service.LdapService{}}
	global.Config = config.Config{Lang: "en"}
	global.Logger = logrus.New()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	call := func(handler func(*gin.Context), body string, current *model.User) int {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		if current != nil {
			c.Set("curUser", current)
		}
		handler(c)
		var payload struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Code
	}

	ct := &User{}
	if code := call(ct.Create, `{"username":"local-account","group_id":1,"status":1,"password":"initial-password"}`, nil); code != 0 {
		t.Fatalf("create with password returned code %d", code)
	}
	local := service.AllService.UserService.InfoByUsername("local-account")
	if ok, _, err := utils.VerifyPassword(local.Password, "initial-password"); err != nil || !ok {
		t.Fatal("account creation did not store the submitted password")
	}
	if code := call(ct.ChangeCurPwd, `{"new_password":"replacement-password"}`, local); code == 0 {
		t.Fatal("existing credential accepted a missing old password")
	}
	if code := call(ct.ChangeCurPwd, `{"old_password":"incorrect","new_password":"replacement-password"}`, local); code == 0 {
		t.Fatal("existing credential accepted an incorrect old password")
	}
	if code := call(ct.ChangeCurPwd, `{"old_password":"initial-password","new_password":"replacement-password"}`, local); code != 0 {
		t.Fatalf("valid credential change returned code %d", code)
	}
	local = service.AllService.UserService.InfoById(local.Id)
	if ok, _, err := utils.VerifyPassword(local.Password, "replacement-password"); err != nil || !ok {
		t.Fatal("changed password was not persisted")
	}

	if code := call(ct.Create, `{"username":"sso-account","group_id":1,"status":1}`, nil); code != 0 {
		t.Fatalf("SSO account provisioning returned code %d", code)
	}
	sso := service.AllService.UserService.InfoByUsername("sso-account")
	if sso.Id == 0 || sso.Password != "" {
		t.Fatal("SSO provisioning created a local credential")
	}
	if code := call(ct.ChangeCurPwd, `{"new_password":"first-password"}`, sso); code != 0 {
		t.Fatalf("first local password setup returned code %d", code)
	}
	sso = service.AllService.UserService.InfoById(sso.Id)
	if ok, _, err := utils.VerifyPassword(sso.Password, "first-password"); err != nil || !ok {
		t.Fatal("first password was not persisted")
	}

	if code := call(ct.Create, `{"username":"bad-account","group_id":1,"status":1,"password":"abc"}`, nil); code == 0 {
		t.Fatal("invalid password was accepted")
	}
	if got := service.AllService.UserService.InfoByUsername("bad-account"); got.Id != 0 {
		t.Fatal("invalid password left a user record behind")
	}
}
