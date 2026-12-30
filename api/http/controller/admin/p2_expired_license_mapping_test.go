package admin

import (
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
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestExpiredLicenseControllerEnvelopes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.AddressBook{},
		&model.License{}, &model.LicenseActivation{}, &model.MutationGuard{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Where("name = ?", model.MutationGuardGlobal).
		FirstOrCreate(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices, previousConfig, previousLogger := service.DB, service.AllService, service.Config, service.Logger
	previousGlobalConfig, previousGlobalLogger, previousLocalizer := global.Config, global.Logger, global.Localizer
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = previousDB, previousServices, previousConfig, previousLogger
		global.Config, global.Logger, global.Localizer = previousGlobalConfig, previousGlobalLogger, previousLocalizer
	})
	cfg := &config.Config{}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg.License.PublicKeys = base64.StdEncoding.EncodeToString(pub)
	licenseService := &service.LicenseService{}
	service.DB, service.Config, service.Logger = db, cfg, apilogger.Discard()
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		LdapService:        &service.LdapService{},
		AddressBookService: &service.AddressBookService{},
		LicenseService:     licenseService,
	}
	global.Config = config.Config{Lang: "en"}
	global.Logger = apilogger.Discard()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	now := time.Now().UTC()
	payload := model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "expired-controller-license",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "expired-install"},
		Features:      model.LicenseFeatureIDs(),
		Quotas:        map[string]uint64{model.LicenseQuotaUsers: 100, model.LicenseQuotaAddressBookEntries: 100},
		IssuedAt:      now.Add(-60 * 24 * time.Hour).Unix(),
		NotBefore:     now.Add(-60 * 24 * time.Hour).Unix(),
		ExpiresAt:     now.Add(-30 * 24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(priv, payloadBytes)
	artifact := `{"payload":` + string(payloadBytes) + `,"signature":"` + base64.StdEncoding.EncodeToString(signature) + `"}`
	if err := licenseService.Import(artifact); err != nil {
		t.Fatal(err)
	}
	if err := licenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}

	call := func(handler func(*gin.Context), body string) (int, int, string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		handler(c)
		var payload struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("invalid envelope %q: %v", w.Body.String(), err)
		}
		return w.Code, payload.Code, payload.Message
	}
	for _, tc := range []struct {
		name    string
		handler func(*gin.Context)
		body    string
	}{
		{"user create", (&User{}).Create, `{"username":"expired-user","group_id":1,"status":1}`},
		{"address book create", (&AddressBook{}).Create, `{"id":"expired-ab","user_id":1}`},
		{"address book batch", (&AddressBook{}).BatchCreate, `{"id":"expired-batch","user_ids":[1,2]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, code, message := call(tc.handler, tc.body)
			if status != http.StatusOK || code != 402 || message != "license expired" {
				t.Fatalf("envelope = HTTP %d code %d %q, want 402 license expired", status, code, message)
			}
		})
	}
	var users, entries int64
	db.Model(&model.User{}).Count(&users)
	db.Model(&model.AddressBook{}).Count(&entries)
	if users != 0 || entries != 0 {
		t.Fatalf("expired controller mutations wrote users=%d entries=%d", users, entries)
	}
}
