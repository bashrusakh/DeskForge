package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/lib/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestPeerAdminUpdateOptionalMetadata(t *testing.T) {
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
	if err := db.AutoMigrate(&model.User{}, &model.Peer{}, &model.ServerAudit{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices := service.DB, service.AllService
	previousValidator, previousConfig := global.Validator, global.Config
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.Validator, global.Config = previousValidator, previousConfig
		global.Localizer, global.Logger = previousLocalizer, previousLogger
	})
	service.DB = db
	service.AllService = &service.Service{PeerService: &service.PeerService{}}
	global.Config = config.Config{Lang: "en"}
	global.Logger = logger.Discard()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	peer := model.Peer{Id: "123", Uuid: "device-uuid", Hostname: "host", Username: "owner", Alias: "office",
		Note: "initial note",
		Cpu:  "cpu", GroupId: 7, UserId: 9, LastOnlineTime: 12345, LastOnlineIp: "192.0.2.1"}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	update := func(fields string) model.Peer {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(fmt.Sprintf(`{"row_id":%d,%s}`, peer.RowId, fields)))
		c.Request.Header.Set("Content-Type", "application/json")
		(&Peer{}).Update(c)
		var payload struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload.Code != 0 {
			t.Fatalf("update failed: %s (%v)", w.Body.String(), err)
		}
		var saved model.Peer
		if err := db.First(&saved, peer.RowId).Error; err != nil {
			t.Fatal(err)
		}
		if saved.Id != peer.Id || saved.Uuid != peer.Uuid || saved.GroupId != peer.GroupId ||
			saved.UserId != peer.UserId || saved.LastOnlineTime != peer.LastOnlineTime || saved.LastOnlineIp != peer.LastOnlineIp {
			t.Fatalf("unrelated device fields changed: %+v", saved)
		}
		return saved
	}

	// The payload carries group_id on every call: the metadata update must
	// neither change nor clear it, and it must never write an assignment
	// audit entry (device-group assignment is the audited /peer/assign path).
	got := update(`"alias":"new alias","hostname":"new host","username":"new owner","note":"new note","group_id":9`)
	if got.Alias != "new alias" || got.Hostname != "new host" || got.Username != "new owner" ||
		got.Note != "new note" {
		t.Fatalf("non-empty metadata not saved: %+v", got)
	}
	got = update(`"cpu":"new cpu","alias":null,"note":null,"group_id":0`)
	if got.Alias != "new alias" || got.Hostname != "new host" || got.Username != "new owner" || got.Cpu != "new cpu" {
		t.Fatalf("omitted/null metadata should be preserved: %+v", got)
	}
	if got.Note != "new note" {
		t.Fatalf("omitted note should be preserved: %+v", got)
	}
	got = update(`"alias":"","hostname":"","username":"","note":"","group_id":9`)
	if got.Alias != "" || got.Hostname != "" || got.Username != "" || got.Cpu != "new cpu" {
		t.Fatalf("explicit empty metadata not saved: %+v", got)
	}
	if got.Note != "" {
		t.Fatalf("explicit empty note not cleared: %+v", got)
	}

	// Overlong Alias/Note values are rejected at the request boundary, never
	// truncated or stored.
	reject := func(fields string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(fmt.Sprintf(`{"row_id":%d,%s}`, peer.RowId, fields)))
		c.Request.Header.Set("Content-Type", "application/json")
		(&Peer{}).Update(c)
		var payload struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode rejection %q: %v", w.Body.String(), err)
		}
		if payload.Code == 0 {
			t.Fatalf("overlong payload accepted: %s", w.Body.String())
		}
	}
	reject(fmt.Sprintf(`"alias":%q`, strings.Repeat("a", 256)))
	reject(fmt.Sprintf(`"note":%q`, strings.Repeat("n", 513)))
	var afterReject model.Peer
	if err := db.First(&afterReject, peer.RowId).Error; err != nil {
		t.Fatal(err)
	}
	if afterReject.Alias != "" || afterReject.Note != "" {
		t.Fatalf("rejected payload changed the row: %+v", afterReject)
	}

	var assignmentAudits int64
	if err := db.Model(&model.ServerAudit{}).
		Where("action = ?", model.ServerAuditActionPeerAssign).Count(&assignmentAudits).Error; err != nil {
		t.Fatal(err)
	}
	if assignmentAudits != 0 {
		t.Fatalf("metadata update wrote %d assignment audit rows", assignmentAudits)
	}
}
