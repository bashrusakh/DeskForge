package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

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

func TestMyOauthReportsQueryFailures(t *testing.T) {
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
	if err := db.AutoMigrate(&model.Oauth{}, &model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := service.DB, service.AllService
	t.Cleanup(func() {
		service.DB, service.AllService = oldDB, oldServices
	})
	service.DB = db
	service.AllService = &service.Service{UserService: &service.UserService{}, OauthService: &service.OauthService{}}

	type item struct {
		Op     string `json:"op"`
		Status int    `json:"status"`
	}
	call := func(wantHTTP int) (int, []item) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		c.Set("curUser", &model.User{IdModel: model.IdModel{Id: 1}})
		(&User{}).MyOauth(c)
		if w.Code != wantHTTP {
			t.Fatalf("HTTP %d, want %d: %s", w.Code, wantHTTP, w.Body.String())
		}
		var payload struct {
			Code int    `json:"code"`
			Data []item `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Code, payload.Data
	}

	if code, data := call(http.StatusOK); code != 0 || data == nil || len(data) != 0 {
		t.Fatalf("empty list should be a successful array: code=%d data=%#v", code, data)
	}
	for _, op := range []string{"github", "google"} {
		if err := db.Create(&model.Oauth{Op: op, OauthType: op}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []model.UserThird{
		{UserId: 1, Op: "github", OauthUser: model.OauthUser{OpenId: "mine"}},
		{UserId: 2, Op: "google", OauthUser: model.OauthUser{OpenId: "other"}},
	} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	code, data := call(http.StatusOK)
	statuses := map[string]int{}
	for _, row := range data {
		statuses[row.Op] = row.Status
	}
	if code != 0 || len(data) != 2 || statuses["github"] != 1 || statuses["google"] != 0 {
		t.Fatalf("unexpected provider bindings: code=%d data=%#v", code, data)
	}
	if err := db.Migrator().DropTable(&model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	if code, data := call(http.StatusInternalServerError); code == 0 || data != nil {
		t.Fatalf("binding query failure was masked: code=%d data=%#v", code, data)
	}
	if err := db.AutoMigrate(&model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.Oauth{}); err != nil {
		t.Fatal(err)
	}
	if code, data := call(http.StatusInternalServerError); code == 0 || data != nil {
		t.Fatalf("provider query failure was masked: code=%d data=%#v", code, data)
	}
}

func TestOauthAdminRecoveryWithUnreadableSecret(t *testing.T) {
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
	if err := db.AutoMigrate(&model.Oauth{}, &model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := service.DB, service.AllService
	oldValidator, oldConfig := global.Validator, global.Config
	oldLocalizer, oldLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService = oldDB, oldServices
		global.Validator, global.Config = oldValidator, oldConfig
		global.Localizer, global.Logger = oldLocalizer, oldLogger
	})
	service.DB = db
	service.AllService = &service.Service{OauthService: &service.OauthService{}}
	global.Config = config.Config{Lang: "en"}
	global.Logger = logger.Discard()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	provider := &model.Oauth{Op: "github", OauthType: "github", ClientId: "client", ClientSecret: "original-secret"}
	if err := db.Create(provider).Error; err != nil {
		t.Fatal(err)
	}
	// Corrupt a single credential while the installation key remains valid.
	const broken = "enc:v1:invalid"
	if err := db.Table("oauths").Where("id = ?", provider.Id).UpdateColumn("client_secret", broken).Error; err != nil {
		t.Fatal(err)
	}
	rawSecret := func() string {
		t.Helper()
		var value string
		if err := db.Table("oauths").Select("client_secret").Where("id = ?", provider.Id).Row().Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	call := func(handler func(*gin.Context), body string, wantHTTP int, wantSuccess bool) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: strconv.FormatUint(uint64(provider.Id), 10)}}
		handler(c)
		if w.Code != wantHTTP || strings.Contains(w.Body.String(), "original-secret") ||
			strings.Contains(w.Body.String(), "replacement-secret") || strings.Contains(w.Body.String(), broken) {
			t.Fatal("unexpected OAuth response status or credential disclosure")
		}
		var payload struct {
			Code int             `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if (payload.Code == 0) != wantSuccess || (!wantSuccess && string(payload.Data) != "null") {
			t.Fatalf("unexpected OAuth response code %d", payload.Code)
		}
	}
	ct := &Oauth{}
	call(ct.Detail, "", http.StatusOK, true)
	call(ct.List, "", http.StatusOK, true)
	call(ct.Create, `{"oauth_type":"github","client_id":"client","client_secret":"replacement-secret"}`, http.StatusOK, false)
	update := func(secret string) string {
		return fmt.Sprintf(`{"id":%d,"oauth_type":"github","client_id":"updated","client_secret":%q}`, provider.Id, secret)
	}
	call(ct.Update, update(""), http.StatusInternalServerError, false)
	if rawSecret() != broken {
		t.Fatal("failed preservation changed the stored secret")
	}
	t.Setenv("SECRET_ENCRYPTION_KEY", "")
	call(ct.Update, update("replacement-secret"), http.StatusOK, false)
	if rawSecret() != broken {
		t.Fatal("replacement without an installation key modified the old secret")
	}
	t.Setenv("SECRET_ENCRYPTION_KEY", "oauth-test-key")
	call(ct.Update, update("replacement-secret"), http.StatusOK, true)
	saved, err := service.AllService.OauthService.InfoById(provider.Id)
	if err != nil || saved.ClientSecret != "replacement-secret" || saved.ClientId != "updated" || !strings.HasPrefix(rawSecret(), "enc:v1:") {
		t.Fatal("explicit replacement did not recover the provider")
	}
	if err := db.Table("oauths").Where("id = ?", provider.Id).UpdateColumn("client_secret", broken).Error; err != nil {
		t.Fatal(err)
	}
	binding := &model.UserThird{UserId: 1, Op: provider.Op, OauthUser: model.OauthUser{OpenId: "bound"}}
	if err := db.Create(binding).Error; err != nil {
		t.Fatal(err)
	}
	deleteBody := fmt.Sprintf(`{"id":%d}`, provider.Id)
	call(ct.Delete, deleteBody, http.StatusOK, false)
	if rawSecret() != broken {
		t.Fatal("bound provider was deleted or altered")
	}
	if err := db.Migrator().DropTable(&model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	call(ct.Delete, deleteBody, http.StatusInternalServerError, false)
	if rawSecret() != broken {
		t.Fatal("binding query failure permitted deletion")
	}
	if err := db.AutoMigrate(&model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	call(ct.Delete, deleteBody, http.StatusOK, true)
	if _, err := service.AllService.OauthService.MetadataById(provider.Id); err != gorm.ErrRecordNotFound {
		t.Fatal("unbound provider was not removed")
	}
}
