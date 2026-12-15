package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func assert(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}

func setupUnauthPeerTest(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	assert(t, err == nil, "%v", err)
	sqlDB, err := db.DB()
	assert(t, err == nil, "%v", err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	assert(t, db.AutoMigrate(&model.Peer{}, &model.AuditConn{}, &model.AuditFile{}, &model.LoginLog{}) == nil, "migrate failed")
	previousDB, previousServices := service.DB, service.AllService
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.Localizer, global.Logger = previousLocalizer, previousLogger
	})
	service.DB = db
	service.AllService = &service.Service{PeerService: &service.PeerService{}, UserService: &service.UserService{}, AuditService: &service.AuditService{}}
	global.Logger = logrus.New()
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	return db
}

func postToHandler(path, body string, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	handler(c)
	return rec
}

func seedPeer(t *testing.T, db *gorm.DB, peer model.Peer) model.Peer {
	t.Helper()
	assert(t, db.Create(&peer).Error == nil, "seed peer failed")
	return peer
}

func loadPeer(t *testing.T, db *gorm.DB, id string) model.Peer {
	t.Helper()
	var peer model.Peer
	assert(t, db.Where("id = ?", id).First(&peer).Error == nil, "peer %q not found", id)
	return peer
}

func countRows(t *testing.T, db *gorm.DB, dest any, want int64) {
	t.Helper()
	var n int64
	db.Model(dest).Count(&n)
	assert(t, n == want, "row count = %d, want %d", n, want)
}

func TestSysInfoClaimContinuity(t *testing.T) {
	cases := []struct {
		name   string
		seed   *model.Peer
		body   string
		wantOK bool
		check  func(t *testing.T, db *gorm.DB)
	}{
		{"anonymous create", nil, `{"id":"1001","uuid":"uuid-1","hostname":"host1"}`, true, func(t *testing.T, db *gorm.DB) {
			p := loadPeer(t, db, "1001")
			assert(t, p.Uuid == "uuid-1" && p.Hostname == "host1", "created peer = %+v", p)
		}},
		{"create with uuid bound to another id", &model.Peer{Id: "1001", Uuid: "uuid-1", Hostname: "orig"}, `{"id":"1002","uuid":"uuid-1","hostname":"evil"}`, false, func(t *testing.T, db *gorm.DB) {
			assert(t, loadPeer(t, db, "1001").Hostname == "orig", "existing peer changed")
			countRows(t, db, &model.Peer{}, 1)
		}},
		{"update with wrong uuid", &model.Peer{Id: "1001", Uuid: "uuid-1", Hostname: "orig", Cpu: "origcpu"}, `{"id":"1001","uuid":"uuid-other","hostname":"evil"}`, false, func(t *testing.T, db *gorm.DB) {
			p := loadPeer(t, db, "1001")
			assert(t, p.Uuid == "uuid-1" && p.Hostname == "orig" && p.Cpu == "origcpu", "peer overwritten by wrong uuid: %+v", p)
		}},
		{"update with correct uuid", &model.Peer{Id: "1001", Uuid: "uuid-1", Hostname: "orig"}, `{"id":"1001","uuid":"uuid-1","hostname":"newhost"}`, true, func(t *testing.T, db *gorm.DB) {
			p := loadPeer(t, db, "1001")
			assert(t, p.Uuid == "uuid-1" && p.Hostname == "newhost", "peer not updated: %+v", p)
		}},
		{"legacy empty uuid claim once", &model.Peer{Id: "1001", Uuid: "", Hostname: "orig"}, `{"id":"1001","uuid":"uuid-claim","hostname":"claimed"}`, true, func(t *testing.T, db *gorm.DB) {
			p := loadPeer(t, db, "1001")
			assert(t, p.Uuid == "uuid-claim" && p.Hostname == "claimed", "legacy peer not claimed: %+v", p)
			rec := postToHandler("/sysinfo", `{"id":"1001","uuid":"uuid-other","hostname":"evil"}`, (&Peer{}).SysInfo)
			assert(t, rec.Code == http.StatusBadRequest, "second claim overwrite not rejected: %d %s", rec.Code, rec.Body.String())
			p2 := loadPeer(t, db, "1001")
			assert(t, p2.Uuid == "uuid-claim" && p2.Hostname == "claimed", "peer overwritten after claim: %+v", p2)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := setupUnauthPeerTest(t)
			if tc.seed != nil {
				seedPeer(t, db, *tc.seed)
			}
			rec := postToHandler("/sysinfo", tc.body, (&Peer{}).SysInfo)
			if tc.wantOK {
				assert(t, rec.Code == http.StatusOK && rec.Body.String() == "SYSINFO_UPDATED", "want SYSINFO_UPDATED, got %d %s", rec.Code, rec.Body.String())
			} else {
				assert(t, rec.Code == http.StatusBadRequest && !strings.Contains(rec.Body.String(), "SYSINFO_UPDATED"), "want handled 400 rejection, got %d %s", rec.Code, rec.Body.String())
			}
			tc.check(t, db)
		})
	}
	for name, body := range map[string]string{
		"empty id": `{"id":"","uuid":"uuid-1"}`, "empty uuid": `{"id":"1001","uuid":""}`,
		"overlong uuid": `{"id":"1001","uuid":"` + strings.Repeat("a", 256) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			db := setupUnauthPeerTest(t)
			rec := postToHandler("/sysinfo", body, (&Peer{}).SysInfo)
			assert(t, rec.Code == http.StatusBadRequest, "want handled 400 rejection, got %d %s", rec.Code, rec.Body.String())
			countRows(t, db, &model.Peer{}, 0)
		})
	}
}

func TestHeartbeatRequiresMatchingUUID(t *testing.T) {
	db := setupUnauthPeerTest(t)
	old := time.Now().Unix() - 3600
	seedPeer(t, db, model.Peer{Id: "1001", Uuid: "uuid-1", LastOnlineTime: old, LastOnlineIp: "192.0.2.1"})
	seedPeer(t, db, model.Peer{Id: "1002", Uuid: "", LastOnlineTime: old})
	post := func(body string) *httptest.ResponseRecorder { return postToHandler("/heartbeat", body, (&Index{}).Heartbeat) }
	rec := post(`{"id":"1001","uuid":"wrong"}`)
	assert(t, rec.Code == http.StatusOK && rec.Body.String() == "{}", "wrong uuid heartbeat response: %d %s", rec.Code, rec.Body.String())
	p := loadPeer(t, db, "1001")
	assert(t, p.LastOnlineTime == old && p.LastOnlineIp == "192.0.2.1", "wrong uuid changed heartbeat fields: %+v", p)
	post(`{"id":"1001","uuid":"uuid-1"}`)
	assert(t, loadPeer(t, db, "1001").LastOnlineTime > old, "correct uuid did not refresh heartbeat")
	post(`{"id":"1002","uuid":"uuid-claim"}`)
	p2 := loadPeer(t, db, "1002")
	assert(t, p2.Uuid == "uuid-claim" && p2.LastOnlineTime > old, "legacy heartbeat claim failed: %+v", p2)
}

func TestAuditRequiresMatchingPeerUUID(t *testing.T) {
	db := setupUnauthPeerTest(t)
	conn := func(id, uuid, action, fromName string) *httptest.ResponseRecorder {
		body := `{"action":"` + action + `","id":"` + id + `","uuid":"` + uuid + `","conn_id":42,"peer":["9001","` + fromName + `"],"ip":"203.0.113.1","session_id":7,"type":0}`
		return postToHandler("/audit/conn", body, (&Audit{}).AuditConn)
	}
	wantSuccess := func(rec *httptest.ResponseRecorder) {
		assert(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"code":0`), "audit response = %d %s", rec.Code, rec.Body.String())
	}
	wantSuccess(conn("ghost", "uuid-x", "new", "nobody"))
	countRows(t, db, &model.AuditConn{}, 0)
	seedPeer(t, db, model.Peer{Id: "1001", Uuid: "uuid-1"})
	wantSuccess(conn("1001", "wrong", "new", "attacker"))
	countRows(t, db, &model.AuditConn{}, 0)
	wantSuccess(conn("1001", "uuid-1", "new", "orig"))
	countRows(t, db, &model.AuditConn{}, 1)
	var row model.AuditConn
	reloadRow := func() { assert(t, db.First(&row, row.Id).Error == nil, "reload audit conn failed") }
	assert(t, db.First(&row).Error == nil, "audit conn not created")
	wantSuccess(conn("1001", "wrong", "", "evil"))
	reloadRow()
	assert(t, row.FromName == "orig", "audit conn updated with wrong uuid: %+v", row)
	wantSuccess(conn("1001", "uuid-1", "", "updated"))
	reloadRow()
	assert(t, row.FromName == "updated", "audit conn not updated with matching pair: %+v", row)
	wantSuccess(conn("1001", "wrong", "close", "x"))
	reloadRow()
	assert(t, row.CloseTime == 0, "audit conn closed with wrong uuid: %+v", row)
	wantSuccess(conn("1001", "uuid-1", "close", "x"))
	reloadRow()
	assert(t, row.CloseTime != 0, "audit conn not closed with matching pair: %+v", row)

	file := func(id, uuid string) *httptest.ResponseRecorder {
		body := `{"id":"` + id + `","uuid":"` + uuid + `","peer_id":"9001","path":"/tmp/x","info":"{\"ip\":\"203.0.113.1\",\"name\":\"x\",\"num\":1}","is_file":true,"type":0}`
		return postToHandler("/audit/file", body, (&Audit{}).AuditFile)
	}
	wantSuccess(file("ghost", "uuid-x"))
	wantSuccess(file("1001", "wrong"))
	countRows(t, db, &model.AuditFile{}, 0)
	wantSuccess(file("1001", "uuid-1"))
	countRows(t, db, &model.AuditFile{}, 1)
}
