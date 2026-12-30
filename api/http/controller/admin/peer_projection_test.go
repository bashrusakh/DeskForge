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
	"log/slog"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// The projection fields are server-derived: no admin create/update payload may
// forge a GUID, match state, quarantine reason or assignment state.
func TestPeerAdminRequestsCannotWriteProjectionFields(t *testing.T) {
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
	if err := db.AutoMigrate(&model.User{}, &model.Peer{}, &model.ServerAudit{}, &model.DeviceDeployment{}, &model.Organization{}); err != nil {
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
	global.Logger = slog.New(slog.DiscardHandler)
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	storedGuid := strings.Repeat("a", 32)
	peer := model.Peer{
		Id: "123", Uuid: "device-uuid", Alias: "office",
		Guid: &storedGuid, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatal(err)
	}
	forged := fmt.Sprintf(`"guid":%q,"match_state":2,"quarantine_reason":"forged","assignment_state":0`, strings.Repeat("b", 32))

	call := func(t *testing.T, handler func(*gin.Context), body string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		handler(c)
		var payload struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload.Code != 0 {
			t.Fatalf("request failed: %s (%v)", w.Body.String(), err)
		}
	}

	call(t, (&Peer{}).Update, fmt.Sprintf(`{"row_id":%d,"alias":"renamed",%s}`, peer.RowId, forged))
	var updated model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&updated).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Alias != "renamed" {
		t.Fatalf("allowed metadata not saved: %+v", updated)
	}
	if updated.Guid == nil || *updated.Guid != storedGuid ||
		updated.MatchState != model.PeerMatchStateMatched || updated.QuarantineReason != "" ||
		updated.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("admin update wrote projection fields: %+v", updated)
	}

	// The create route is now an update-only import alias: it resolves an
	// existing HBBS registration and writes metadata, never the forged
	// projection fields and never a new HBBS registration or device identity
	// (the registration's derived projection row may be created).
	registration := service.PeerRegistration{
		Guid: strings.Repeat("c", 32), Id: "456", Uuid: strings.Repeat("d", 32),
	}
	service.AllService.PeerService.ClaimLookup = &adminPeerLookup{
		registrations: map[string]service.PeerRegistration{"456": registration},
	}
	call(t, (&Peer{}).Create, fmt.Sprintf(`{"id":"456","uuid":"other-uuid",%s}`, forged))
	var imported model.Peer
	if err := db.Where("id = ?", "456").First(&imported).Error; err != nil {
		t.Fatal(err)
	}
	if imported.Guid == nil || *imported.Guid != registration.Guid ||
		imported.MatchState != model.PeerMatchStateMatched || imported.QuarantineReason != "" ||
		imported.AssignmentState != model.PeerAssignmentStateNone ||
		imported.Uuid == "other-uuid" {
		t.Fatalf("admin create alias wrote payload fields: %+v", imported)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"id":"789","alias":"lost"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	(&Peer{}).Create(c)
	var failed struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &failed); err != nil || failed.Code == 0 {
		t.Fatalf("unknown id create = %s (%v), want the error envelope", w.Body.String(), err)
	}
	var unknown int64
	if err := db.Model(&model.Peer{}).Where("id = ?", "789").Count(&unknown).Error; err != nil || unknown != 0 {
		t.Fatalf("unknown id inserted %d row(s), %v", unknown, err)
	}
}

// The admin peer list exposes the projection columns and filters on them so
// the affected rows of a migration can be reviewed read-only. Unverified
// assignments are not permissions; the pre-ACL activation review is a later
// gated stage.
func TestPeerAdminListFiltersProjectionState(t *testing.T) {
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
	if err := db.AutoMigrate(&model.Peer{}, &model.PresenceSnapshot{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices := service.DB, service.AllService
	previousGlobalDB := global.DB
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.DB = previousGlobalDB
	})
	service.DB = db
	service.AllService = &service.Service{PeerService: &service.PeerService{}}
	global.DB = db

	matchedGuid := strings.Repeat("a", 32)
	for _, peer := range []model.Peer{
		{Id: "1", MatchState: model.PeerMatchStateMatched, Guid: &matchedGuid, AssignmentState: model.PeerAssignmentStateUnverified},
		{Id: "2", MatchState: model.PeerMatchStateQuarantined, AssignmentState: model.PeerAssignmentStateUnverified},
		{Id: "3", MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateNone},
		{Id: "4", MatchState: model.PeerMatchStateQuarantined, AssignmentState: model.PeerAssignmentStateNone},
	} {
		if err := db.Create(&peer).Error; err != nil {
			t.Fatal(err)
		}
	}

	type item struct {
		Id              string  `json:"id"`
		Guid            *string `json:"guid"`
		MatchState      int     `json:"match_state"`
		AssignmentState int     `json:"assignment_state"`
		Presence        string  `json:"presence"`
	}
	list := func(query string) []item {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/?page=1&page_size=10&"+query, nil)
		(&Peer{}).List(c)
		var payload struct {
			Code int `json:"code"`
			Data struct {
				Total int    `json:"total"`
				List  []item `json:"list"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload.Code != 0 {
			t.Fatalf("list %q failed: %s (%v)", query, w.Body.String(), err)
		}
		if payload.Data.Total != len(payload.Data.List) {
			t.Fatalf("list %q total %d != rows %d", query, payload.Data.Total, len(payload.Data.List))
		}
		return payload.Data.List
	}

	// All Devices is the catalog: only matched registrations. Other states are
	// reachable through an explicit match_state filter.
	if rows := list(""); len(rows) != 2 {
		t.Fatalf("unfiltered rows = %d, want the 2 matched registrations", len(rows))
	}
	if rows := list("match_state=2"); len(rows) != 2 {
		t.Fatalf("quarantined rows = %d, want 2", len(rows))
	}
	if rows := list("assignment_state=1"); len(rows) != 1 || rows[0].Id != "1" {
		t.Fatalf("unverified catalog rows = %+v, want only the matched peer", rows)
	}
	if rows := list("match_state=2&assignment_state=1"); len(rows) != 1 || rows[0].Id != "2" {
		t.Fatalf("explicit quarantined unverified rows = %+v, want the quarantined peer", rows)
	}
	rows := list("match_state=1&assignment_state=1")
	if len(rows) != 1 || rows[0].Id != "1" || rows[0].Guid == nil || *rows[0].Guid != matchedGuid ||
		rows[0].MatchState != model.PeerMatchStateMatched || rows[0].AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("combined filter rows = %+v, want the matched unverified peer with projection fields", rows)
	}
	if rows[0].Presence != model.PeerPresenceUnknown {
		t.Fatalf("presence = %q, want unknown without an HBBS snapshot", rows[0].Presence)
	}
}
