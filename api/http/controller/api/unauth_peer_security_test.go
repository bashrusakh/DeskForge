package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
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
		{"new id with uuid held elsewhere migrates the peer row", &model.Peer{Id: "1001", Uuid: "uuid-1", Hostname: "orig", UserId: 7}, `{"id":"1002","uuid":"uuid-1","hostname":"newhost"}`, true, func(t *testing.T, db *gorm.DB) {
			countRows(t, db, &model.Peer{}, 1)
			p := loadPeer(t, db, "1002")
			assert(t, p.RowId == 1 && p.Uuid == "uuid-1" && p.Hostname == "newhost" && p.UserId == 7, "migrated peer = %+v", p)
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
	t.Run("update assigns login-log user when peer unowned", func(t *testing.T) {
		db := setupUnauthPeerTest(t)
		seedPeer(t, db, model.Peer{Id: "1001", Uuid: "uuid-1"})
		assert(t, db.Create(&model.LoginLog{UserId: 9, DeviceId: "1001", Uuid: "uuid-1"}).Error == nil, "seed login log failed")
		postToHandler("/sysinfo", `{"id":"1001","uuid":"uuid-1","hostname":"h"}`, (&Peer{}).SysInfo)
		assert(t, loadPeer(t, db, "1001").UserId == 9, "login-log user not assigned on update")
	})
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
	post := func(body string) *httptest.ResponseRecorder {
		return postToHandler("/heartbeat", body, (&Index{}).Heartbeat)
	}
	rec := post(`{"id":"1001","uuid":"wrong"}`)
	assert(t, rec.Code == http.StatusOK && rec.Body.String() == "{}", "wrong uuid heartbeat response: %d %s", rec.Code, rec.Body.String())
	p := loadPeer(t, db, "1001")
	assert(t, p.LastOnlineTime == old && p.LastOnlineIp == "192.0.2.1", "wrong uuid changed heartbeat fields: %+v", p)
	post(`{"id":"1001","uuid":"uuid-1"}`)
	assert(t, loadPeer(t, db, "1001").LastOnlineTime > old, "correct uuid did not refresh heartbeat")
	post(`{"id":"1002","uuid":"uuid-claim"}`)
	p2 := loadPeer(t, db, "1002")
	assert(t, p2.Uuid == "uuid-claim" && p2.LastOnlineTime > old, "legacy heartbeat claim failed: %+v", p2)
	// The 30s throttle defers a legacy claim: a peer stamped moments ago
	// keeps its stamp and empty uuid until the window passes.
	recent := time.Now().Unix()
	seedPeer(t, db, model.Peer{Id: "1003", Uuid: "", LastOnlineTime: recent, LastOnlineIp: "192.0.2.3"})
	post(`{"id":"1003","uuid":"uuid-later"}`)
	p3 := loadPeer(t, db, "1003")
	assert(t, p3.Uuid == "" && p3.LastOnlineTime == recent, "throttled legacy heartbeat claimed early: %+v", p3)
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
	// Update/close must also match the stored row's uuid: a planted row
	// bound to another uuid stays untouched even when the peer gate passes.
	planted := model.AuditConn{ConnId: 99, PeerId: "1001", Uuid: "other-uuid", FromName: "planted"}
	assert(t, db.Create(&planted).Error == nil, "seed planted audit row failed")
	raw := func(body string) *httptest.ResponseRecorder {
		return postToHandler("/audit/conn", body, (&Audit{}).AuditConn)
	}
	wantSuccess(raw(`{"action":"","id":"1001","uuid":"uuid-1","conn_id":99,"peer":["9001","evil"],"ip":"203.0.113.1","session_id":7,"type":0}`))
	wantSuccess(raw(`{"action":"close","id":"1001","uuid":"uuid-1","conn_id":99,"peer":["9001","x"],"ip":"203.0.113.1","session_id":7,"type":0}`))
	var plantedRow model.AuditConn
	assert(t, db.First(&plantedRow, planted.Id).Error == nil, "reload planted audit row failed")
	assert(t, plantedRow.FromName == "planted" && plantedRow.CloseTime == 0, "audit row with mismatched stored uuid changed: %+v", plantedRow)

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

func TestSysInfoIDMigrationRepointsAuditRows(t *testing.T) {
	db := setupUnauthPeerTest(t)
	seeded := seedPeer(t, db, model.Peer{Id: "1001", Uuid: "uuid-1", Hostname: "orig", UserId: 7})
	assert(t, db.Create(&model.AuditConn{ConnId: 1, PeerId: "1001", Uuid: "uuid-1", FromName: "mine"}).Error == nil, "seed audit conn failed")
	assert(t, db.Create(&model.AuditConn{ConnId: 2, PeerId: "1001", Uuid: "other-uuid", FromName: "not-mine"}).Error == nil, "seed foreign audit conn failed")
	assert(t, db.Create(&model.AuditFile{PeerId: "1001", Uuid: "uuid-1", Path: "/tmp/mine"}).Error == nil, "seed audit file failed")
	rec := postToHandler("/sysinfo", `{"id":"1002","uuid":"uuid-1","hostname":"newhost"}`, (&Peer{}).SysInfo)
	assert(t, rec.Code == http.StatusOK && rec.Body.String() == "SYSINFO_UPDATED", "id migration sysinfo = %d %s", rec.Code, rec.Body.String())
	countRows(t, db, &model.Peer{}, 1)
	p := loadPeer(t, db, "1002")
	assert(t, p.RowId == seeded.RowId && p.UserId == 7 && p.Hostname == "newhost", "migrated peer lost identity/owner: %+v", p)
	var conn model.AuditConn
	assert(t, db.Where("conn_id = ?", 1).First(&conn).Error == nil, "reload migrated audit conn failed")
	assert(t, conn.PeerId == "1002", "matching audit conn not re-pointed: %+v", conn)
	var foreign model.AuditConn
	assert(t, db.Where("conn_id = ?", 2).First(&foreign).Error == nil, "reload foreign audit conn failed")
	assert(t, foreign.PeerId == "1001", "foreign-uuid audit conn re-pointed: %+v", foreign)
	var file model.AuditFile
	assert(t, db.First(&file).Error == nil, "reload migrated audit file failed")
	assert(t, file.PeerId == "1002", "matching audit file not re-pointed: %+v", file)
	// A close under the new id finds the re-pointed row.
	postToHandler("/audit/conn", `{"action":"close","id":"1002","uuid":"uuid-1","conn_id":1,"peer":["9001","x"],"ip":"203.0.113.1","session_id":7,"type":0}`, (&Audit{}).AuditConn)
	var closed model.AuditConn
	assert(t, db.Where("conn_id = ?", 1).First(&closed).Error == nil, "reload closed audit conn failed")
	assert(t, closed.CloseTime != 0, "re-pointed audit conn not closed under new id: %+v", closed)
	// A legacy empty-uuid peer cannot claim a uuid held by another peer.
	seedPeer(t, db, model.Peer{Id: "1003", Uuid: "", Hostname: "legacy"})
	rec = postToHandler("/sysinfo", `{"id":"1003","uuid":"uuid-1","hostname":"evil"}`, (&Peer{}).SysInfo)
	assert(t, rec.Code == http.StatusBadRequest, "legacy claim of held uuid accepted: %d %s", rec.Code, rec.Body.String())
	assert(t, loadPeer(t, db, "1003").Uuid == "", "legacy peer claimed held uuid")
}

func setupConcurrentUnauthPeerTest(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "peers.db")
	db, err := gorm.Open(sqlite.Open("file:"+path+"?_txlock=immediate&_busy_timeout=5000"), &gorm.Config{})
	assert(t, err == nil, "%v", err)
	sqlDB, err := db.DB()
	assert(t, err == nil, "%v", err)
	sqlDB.SetMaxOpenConns(4)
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
	global.Logger.SetOutput(&bytes.Buffer{})
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	return db
}

func TestSysInfoConcurrentClaims(t *testing.T) {
	const n = 6
	runConcurrent := func(t *testing.T, seed *model.Peer, bodies []string) ([]int, *gorm.DB) {
		t.Helper()
		db := setupConcurrentUnauthPeerTest(t)
		if seed != nil {
			seedPeer(t, db, *seed)
		}
		codes := make([]int, len(bodies))
		var wg sync.WaitGroup
		for i, body := range bodies {
			wg.Add(1)
			go func(i int, body string) {
				defer wg.Done()
				codes[i] = postToHandler("/sysinfo", body, (&Peer{}).SysInfo).Code
			}(i, body)
		}
		wg.Wait()
		return codes, db
	}
	successes := func(codes []int) int {
		total := 0
		for _, code := range codes {
			if code == http.StatusOK {
				total++
			}
		}
		return total
	}
	t.Run("same new id competing uuids", func(t *testing.T) {
		bodies := make([]string, n)
		for i := range bodies {
			bodies[i] = `{"id":"1001","uuid":"uuid-` + string(rune('a'+i)) + `","hostname":"host"}`
		}
		codes, db := runConcurrent(t, nil, bodies)
		assert(t, successes(codes) == 1, "successes = %d, codes = %v", successes(codes), codes)
		countRows(t, db, &model.Peer{}, 1)
	})
	t.Run("legacy empty uuid single claim", func(t *testing.T) {
		bodies := make([]string, n)
		for i := range bodies {
			bodies[i] = `{"id":"1001","uuid":"uuid-` + string(rune('a'+i)) + `","hostname":"host"}`
		}
		codes, db := runConcurrent(t, &model.Peer{Id: "1001", Uuid: "", Hostname: "orig"}, bodies)
		assert(t, successes(codes) == 1, "successes = %d, codes = %v", successes(codes), codes)
		countRows(t, db, &model.Peer{}, 1)
		winner := -1
		for i, code := range codes {
			if code == http.StatusOK {
				winner = i
			}
		}
		p := loadPeer(t, db, "1001")
		assert(t, p.Uuid == "uuid-"+string(rune('a'+winner)), "stored uuid %q is not the winner's", p.Uuid)
	})
	t.Run("same uuid new ids leaves one row", func(t *testing.T) {
		bodies := make([]string, n)
		for i := range bodies {
			bodies[i] = `{"id":"200` + string(rune('0'+i)) + `","uuid":"uuid-shared","hostname":"host-` + string(rune('0'+i)) + `"}`
		}
		_, db := runConcurrent(t, nil, bodies)
		countRows(t, db, &model.Peer{}, 1)
		var p model.Peer
		assert(t, db.First(&p).Error == nil, "load migrated peer failed")
		assert(t, p.Uuid == "uuid-shared", "migrated peer uuid = %q", p.Uuid)
		assert(t, p.Hostname == "host-"+strings.TrimPrefix(p.Id, "200"), "peer fields incoherent: id=%q hostname=%q", p.Id, p.Hostname)
	})
}

func TestUnauthPeerDBErrorsFailClosed(t *testing.T) {
	db := setupUnauthPeerTest(t)
	var logs bytes.Buffer
	global.Logger.SetOutput(&logs)
	seedPeer(t, db, model.Peer{Id: "1001", Uuid: "uuid-1"})
	assert(t, db.Exec("DROP TABLE peers").Error == nil, "drop peers table failed")
	rec := postToHandler("/sysinfo", `{"id":"1001","uuid":"uuid-1","hostname":"x"}`, (&Peer{}).SysInfo)
	assert(t, rec.Code != http.StatusOK || rec.Body.String() != "SYSINFO_UPDATED", "sysinfo claimed success on DB error: %d %s", rec.Code, rec.Body.String())
	rec = postToHandler("/heartbeat", `{"id":"1001","uuid":"uuid-1"}`, (&Index{}).Heartbeat)
	assert(t, rec.Code == http.StatusOK && rec.Body.String() == "{}", "heartbeat on DB error = %d %s", rec.Code, rec.Body.String())
	rec = postToHandler("/audit/conn", `{"action":"new","id":"1001","uuid":"uuid-1","conn_id":42,"peer":["9001","n"],"ip":"203.0.113.1","session_id":7,"type":0}`, (&Audit{}).AuditConn)
	assert(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"code":0`), "audit on DB error = %d %s", rec.Code, rec.Body.String())
	countRows(t, db, &model.AuditConn{}, 0)
	assert(t, strings.Contains(logs.String(), "peer_id=1001"), "audit drop not observable in logs: %q", logs.String())
	assert(t, !strings.Contains(logs.String(), "uuid-1"), "audit drop log leaked uuid: %q", logs.String())
}

func TestAuditStoredUUIDMissAndCreateErrorLogged(t *testing.T) {
	db := setupUnauthPeerTest(t)
	var logs bytes.Buffer
	global.Logger.SetOutput(&logs)
	seedPeer(t, db, model.Peer{Id: "1001", Uuid: "uuid-1"})
	planted := model.AuditConn{ConnId: 99, PeerId: "1001", Uuid: "other-uuid", FromName: "planted"}
	assert(t, db.Create(&planted).Error == nil, "seed planted audit row failed")
	// Peer gate passes, stored-row uuid misses: logged (peer id only), success shape kept.
	rec := postToHandler("/audit/conn", `{"action":"","id":"1001","uuid":"uuid-1","conn_id":99,"peer":["9001","evil"],"ip":"203.0.113.1","session_id":7,"type":0}`, (&Audit{}).AuditConn)
	assert(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"code":0`), "audit miss response = %d %s", rec.Code, rec.Body.String())
	assert(t, strings.Contains(logs.String(), "peer_id=1001"), "stored-uuid miss not logged: %q", logs.String())
	assert(t, strings.Contains(logs.String(), "no stored audit row"), "stored-uuid miss log reason missing: %q", logs.String())
	assert(t, !strings.Contains(logs.String(), "uuid-1") && !strings.Contains(logs.String(), "other-uuid"), "audit miss log leaked uuid: %q", logs.String())
	var row model.AuditConn
	assert(t, db.First(&row, planted.Id).Error == nil, "reload planted audit row failed")
	assert(t, row.FromName == "planted", "planted audit row changed on miss: %+v", row)
	// Forced create error (dropped audit table): logged with the error, success shape kept.
	logs.Reset()
	assert(t, db.Exec("DROP TABLE audit_conns").Error == nil, "drop audit_conns failed")
	rec = postToHandler("/audit/conn", `{"action":"new","id":"1001","uuid":"uuid-1","conn_id":42,"peer":["9001","n"],"ip":"203.0.113.1","session_id":7,"type":0}`, (&Audit{}).AuditConn)
	assert(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"code":0`), "audit create-error response = %d %s", rec.Code, rec.Body.String())
	assert(t, strings.Contains(logs.String(), "peer_id=1001"), "audit create error not logged: %q", logs.String())
	assert(t, strings.Contains(logs.String(), "audit conn create failed"), "audit create error reason missing: %q", logs.String())
	assert(t, !strings.Contains(logs.String(), "uuid-1"), "audit create error log leaked uuid: %q", logs.String())
}
