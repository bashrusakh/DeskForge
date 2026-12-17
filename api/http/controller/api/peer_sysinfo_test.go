package api

import (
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
)

// A sysinfo re-assignment over quota is skipped as a whole device slot but the
// heartbeat metadata is still updated; it is never an error and never an
// overshoot.
func TestSysInfoReassignmentOverQuotaKeepsMetadata(t *testing.T) {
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
	if err := db.AutoMigrate(&model.User{}, &model.Peer{}, &model.LoginLog{},
		&model.License{}, &model.LicenseActivation{}); err != nil {
		t.Fatal(err)
	}

	previousDB, previousServices, previousConfig := service.DB, service.AllService, service.Config
	previousGlobalConfig, previousGlobalLogger, previousGlobalLocalizer := global.Config, global.Logger, global.Localizer
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = previousDB, previousServices, previousConfig
		global.Config, global.Logger, global.Localizer = previousGlobalConfig, previousGlobalLogger, previousGlobalLocalizer
	})
	logger := logrus.New()
	service.DB = db
	service.Config = &config.Config{}
	service.Config.License.FreeQuotas = map[string]uint64{model.LicenseQuotaManagedDevices: 1}
	service.Logger = logger
	global.Config = config.Config{}
	global.Logger = logger
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(i18n.NewBundle(language.English), "en") }
	licenseService := &service.LicenseService{}
	service.AllService = &service.Service{
		PeerService: &service.PeerService{}, UserService: &service.UserService{},
		LicenseService: licenseService,
	}
	if err := licenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}

	// One device already occupies the only managed-devices slot.
	if err := db.Create(&model.Peer{Id: "managed", GroupId: 1}).Error; err != nil {
		t.Fatal(err)
	}
	peer := &model.Peer{Id: "device-1", Uuid: "uuid-1"}
	if err := db.Create(peer).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.LoginLog{UserId: 7, Uuid: "uuid-1", DeviceId: "device-1"}).Error; err != nil {
		t.Fatal(err)
	}

	call := func() {
		t.Helper()
		body := `{"id":"device-1","uuid":"uuid-1","hostname":"new-host"}`
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/sysinfo", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		(&Peer{}).SysInfo(c)
		if w.Code != http.StatusOK || w.Body.String() != "SYSINFO_UPDATED" {
			t.Fatalf("sysinfo response = %d %q", w.Code, w.Body.String())
		}
	}
	load := func() model.Peer {
		t.Helper()
		var current model.Peer
		if err := db.Where("id = ?", "device-1").First(&current).Error; err != nil {
			t.Fatal(err)
		}
		return current
	}

	call()
	if current := load(); current.UserId != 0 || current.Hostname != "new-host" {
		t.Fatalf("over-quota assignment applied or metadata lost: %+v", current)
	}

	// Freeing the slot lets the same heartbeat assign the device.
	if err := db.Where("id = ?", "managed").Delete(&model.Peer{}).Error; err != nil {
		t.Fatal(err)
	}
	call()
	if current := load(); current.UserId != 7 {
		t.Fatalf("under-quota assignment was not applied: %+v", current)
	}
}
