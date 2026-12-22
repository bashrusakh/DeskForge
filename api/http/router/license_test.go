package router

import (
	apilogger "rustdesk-server/api/lib/logger"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestLicenseEndpointsAreAdminOnly(t *testing.T) {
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
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.License{}, &model.LicenseActivation{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalDB, oldGlobalConfig, oldLocalizer, oldGlobalLogger := global.DB, global.Config, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.DB, global.Config, global.Localizer, global.Logger = oldGlobalDB, oldGlobalConfig, oldLocalizer, oldGlobalLogger
	})
	global.DB = db
	global.Config = config.Config{Lang: "en"}
	global.Logger = apilogger.Discard()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "NoAccess", Other: "No access"}); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	global.ApiInitValidator()
	service.DB = db
	service.Config = &global.Config
	service.Config.App.TokenExpire = time.Hour
	service.Logger = global.Logger
	service.AllService = &service.Service{
		UserService:    &service.UserService{},
		LicenseService: &service.LicenseService{},
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	global.Config.License.PublicKeys = base64.StdEncoding.EncodeToString(pub)

	accounts := []struct {
		token string
		admin bool
	}{{"ordinary", false}, {"admin", true}}
	for _, account := range accounts {
		role := model.RoleSelfService
		if account.admin {
			role = model.RoleAdmin
		}
		user := &model.User{Username: account.token, Status: model.COMMON_STATUS_ENABLE, Role: role}
		if err := db.Create(user).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.UserToken{UserId: user.Id, Token: account.token, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC()
	payload := model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "lic-router-1",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "install-router"},
		Features:      []string{model.LicenseFeatureSSO},
		Quotas:        map[string]uint64{model.LicenseQuotaUsers: 5},
		IssuedAt:      now.Add(-time.Hour).Unix(),
		NotBefore:     now.Add(-time.Hour).Unix(),
		ExpiresAt:     now.Add(24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	artifact := `{"payload":` + string(payloadBytes) + `,"signature":"` +
		base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payloadBytes)) + `"}`

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	group := engine.Group("/api/admin")
	group.Use(middleware.BackendUserAuth())
	LicenseBind(group)

	type endpoint struct {
		method string
		path   string
		body   string
	}
	endpoints := []endpoint{
		{http.MethodGet, "/api/admin/license/status", ""},
		{http.MethodPost, "/api/admin/license/import", `{"artifact":` + mustJSON(t, artifact) + `}`},
		// Runs after the import so a license exists; it only lowers the
		// watermark and must never require more than the admin session.
		{http.MethodPost, "/api/admin/license/reset-clock", `{"confirm":true}`},
		{http.MethodPost, "/api/admin/license/profile", `{"profile":"self_hosted","confirm":true}`},
		{http.MethodPost, "/api/admin/license/revoke", `{"confirm":true}`},
	}
	for _, ep := range endpoints {
		for _, token := range []string{"", "ordinary", "admin"} {
			recorder := httptest.NewRecorder()
			var request *http.Request
			if ep.body == "" {
				request = httptest.NewRequest(ep.method, ep.path, nil)
			} else {
				request = httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
				request.Header.Set("Content-Type", "application/json")
			}
			if token != "" {
				request.Header.Set("api-token", token)
			}
			engine.ServeHTTP(recorder, request)
			var envelope struct {
				Code int             `json:"code"`
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("%s %s: invalid envelope: %s", ep.path, token, recorder.Body.String())
			}
			if token == "admin" {
				if envelope.Code != 0 {
					t.Fatalf("%s admin denied: %s", ep.path, recorder.Body.String())
				}
				if strings.Contains(recorder.Body.String(), "signature") {
					t.Fatalf("%s leaked artifact material: %s", ep.path, recorder.Body.String())
				}
			} else if envelope.Code != 403 || (len(envelope.Data) != 0 && string(envelope.Data) != "null") {
				t.Fatalf("%s exposed to %q: %s", ep.path, token, recorder.Body.String())
			}
		}
	}
}

func mustJSON(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
