package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	requestapi "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func postAuditConn(t *testing.T, body string) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/audit/conn", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	(&Audit{}).AuditConn(c)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":0`) {
		t.Fatalf("audit conn request failed: %s", rec.Body.String())
	}
}

// The audit row stores a bounded peer_id, so the close/session updates must
// look it up with the same bounded value; hbbs now permits ids of up to 255
// bytes and the raw id no longer matches the stored key.
func TestAuditConnUpdatesMatchBoundedPeerID(t *testing.T) {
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
	if err := db.AutoMigrate(&model.AuditConn{}); err != nil {
		t.Fatal(err)
	}
	prevDB, prevServices := service.DB, service.AllService
	service.DB = db
	service.AllService = &service.Service{AuditService: &service.AuditService{}}
	t.Cleanup(func() { service.DB, service.AllService = prevDB, prevServices })

	cases := []struct{ name, id string }{
		{"short id", "peer-short"},
		{"id longer than the stored bound", strings.Repeat("ab", 100)},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			connID := i + 1
			base := `"id":` + strconv.Quote(tc.id) + `,"conn_id":` + strconv.Itoa(connID)
			postAuditConn(t, `{"action":"new",`+base+`}`)
			postAuditConn(t, `{"action":"close",`+base+`}`)
			postAuditConn(t, `{"action":"",`+base+`,"peer":["from-peer","from-name"],"session_id":123}`)

			var rows []model.AuditConn
			if err := db.Where("conn_id = ?", connID).Find(&rows).Error; err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(rows))
			}
			row := rows[0]
			if row.CloseTime == 0 {
				t.Fatal("close update did not match the stored row")
			}
			if row.FromPeer != "from-peer" || row.FromName != "from-name" || row.SessionId != "123" {
				t.Fatalf("session update did not match the stored row: %+v", row)
			}
			if len(row.PeerId) > requestapi.AuditPeerIDMaxLen || !strings.HasPrefix(tc.id, row.PeerId) {
				t.Fatalf("stored peer_id = %q (len %d), want a prefix of the id bounded by %d",
					row.PeerId, len(row.PeerId), requestapi.AuditPeerIDMaxLen)
			}
		})
	}
}

// TestAuditStoreErrorIsLogged: a failed audit insert must appear in the log
// instead of being dropped silently. audit_files is deliberately not migrated,
// so the insert fails.
func TestAuditStoreErrorIsLogged(t *testing.T) {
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

	var logs bytes.Buffer
	logger := logrus.New()
	logger.SetOutput(&logs)
	prevDB, prevServices, prevLogger := service.DB, service.AllService, global.Logger
	service.DB = db
	service.AllService = &service.Service{AuditService: &service.AuditService{}}
	global.Logger = logger
	t.Cleanup(func() { service.DB, service.AllService, global.Logger = prevDB, prevServices, prevLogger })

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/audit/file",
		strings.NewReader(`{"id":"peer","info":"{}","path":"/x"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	(&Audit{}).AuditFile(c)

	if !strings.Contains(logs.String(), "audit file create failed") ||
		!strings.Contains(logs.String(), "peer_id=peer") {
		t.Fatalf("audit insert error was not logged: %q", logs.String())
	}
}
