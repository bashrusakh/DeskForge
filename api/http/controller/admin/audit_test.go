package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// setupAuditAdminTest opens an isolated SQLite database and wires the service
// globals the admin audit list handlers read.
func setupAuditAdminTest(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "admin-audit.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
	previousDB, previousServices := service.DB, service.AllService
	service.DB = db
	service.AllService = &service.Service{AuditService: &service.AuditService{}}
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })
	return db
}

func callAdminAuditList(t *testing.T, handler func(*gin.Context), target string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, target, nil)
	handler(context)
	context.Writer.WriteHeaderNow()
	return recorder
}

func auditAdminGuidPtr(guid string) *string {
	return &guid
}

func TestAuditConnListFiltersByGuidAndSource(t *testing.T) {
	db := setupAuditAdminTest(t)
	firstGuid := "11111111111111111111111111111111"
	secondGuid := "22222222222222222222222222222222"
	for _, row := range []*model.AuditConn{
		{ConnId: 1, RegistrationGuid: auditAdminGuidPtr(firstGuid), Source: model.AuditSourceClient},
		{ConnId: 2, RegistrationGuid: auditAdminGuidPtr(firstGuid), Source: "legacy"},
		{ConnId: 3, RegistrationGuid: auditAdminGuidPtr(secondGuid), Source: model.AuditSourceClient},
		{ConnId: 4, Source: "legacy"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed audit conn: %v", err)
		}
	}

	for _, test := range []struct {
		query string
		want  int
	}{
		{query: "", want: 4},
		{query: "?guid=" + firstGuid, want: 2},
		{query: "?guid=" + strings.ToUpper(firstGuid), want: 2},
		{query: "?guid=" + firstGuid + "&source=client", want: 1},
		{query: "?guid=" + strings.ToUpper(firstGuid) + "&source=client", want: 1},
		{query: "?source=client", want: 2},
		{query: "?guid=" + secondGuid + "&source=legacy", want: 0},
	} {
		recorder := callAdminAuditList(t, (&Audit{}).ConnList, "/api/admin/audit_conn/list"+test.query)
		if recorder.Code != http.StatusOK {
			t.Fatalf("query %q status = %d, want 200", test.query, recorder.Code)
		}
		var envelope struct {
			Code int `json:"code"`
			Data struct {
				List []struct {
					Id uint `json:"id"`
				} `json:"list"`
				Total int64 `json:"total"`
			} `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode response %q: %v", test.query, err)
		}
		if envelope.Code != 0 || len(envelope.Data.List) != test.want ||
			int(envelope.Data.Total) != test.want {
			t.Fatalf("query %q returned %d rows (total %d), want %d: %s",
				test.query, len(envelope.Data.List), envelope.Data.Total, test.want,
				recorder.Body.String())
		}
	}
}

func TestAuditFileListFiltersByGuidAndSource(t *testing.T) {
	db := setupAuditAdminTest(t)
	guid := "33333333333333333333333333333333"
	for _, row := range []*model.AuditFile{
		{PeerId: "100", RegistrationGuid: auditAdminGuidPtr(guid), Source: model.AuditSourceClient},
		{PeerId: "101", RegistrationGuid: auditAdminGuidPtr(guid), Source: "legacy"},
		{PeerId: "102"},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed audit file: %v", err)
		}
	}
	recorder := callAdminAuditList(t, (&Audit{}).FileList, "/api/admin/audit_file/list?guid="+strings.ToUpper(guid)+"&source=client")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	var envelope struct {
		Code int `json:"code"`
		Data struct {
			List []struct {
				Id uint `json:"id"`
			} `json:"list"`
			Total int64 `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if envelope.Code != 0 || len(envelope.Data.List) != 1 || envelope.Data.Total != 1 {
		t.Fatalf("filtered file list = %+v: %s", envelope.Data, recorder.Body.String())
	}
}
