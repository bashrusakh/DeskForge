package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	apilogger "rustdesk-server/api/lib/logger"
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
)

// The address-book batch-create pre-check answers with the entitlement
// envelope when the batch is over quota and with a 500 envelope (never an
// empty 200) when the quota count itself fails.
func TestAddressBookBatchCreateQuotaEnvelopes(t *testing.T) {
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
	if err := db.AutoMigrate(&model.AddressBook{}, &model.License{}, &model.LicenseActivation{}, &model.MutationGuard{}); err != nil {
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

	licenseService := &service.LicenseService{}
	service.DB = db
	service.Config = &config.Config{}
	service.Config.License.FreeQuotas = map[string]uint64{model.LicenseQuotaAddressBookEntries: 1}
	service.Logger = apilogger.Discard()
	service.AllService = &service.Service{
		AddressBookService: &service.AddressBookService{},
		LicenseService:     licenseService,
	}
	global.Config = config.Config{Lang: "en"}
	global.Logger = apilogger.Discard()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()
	if err := licenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}

	call := func(body string) (status, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		(&AddressBook{}).BatchCreate(c)
		var payload struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("invalid envelope %q: %v", w.Body.String(), err)
		}
		return w.Code, payload.Code
	}

	if status, code := call(`{"id":"peer-1","user_ids":[1,2]}`); code != 409 || status != http.StatusOK {
		t.Fatalf("over-quota batch = HTTP %d code %d, want the 409 entitlement envelope", status, code)
	}

	// A failing count (missing table) is an internal error, not an empty 200.
	if err := db.Migrator().DropTable(&model.AddressBook{}); err != nil {
		t.Fatal(err)
	}
	if status, code := call(`{"id":"peer-2","user_ids":[1]}`); status != http.StatusInternalServerError || code != 500 {
		t.Fatalf("failed quota count = HTTP %d code %d, want the 500 envelope", status, code)
	}
}
