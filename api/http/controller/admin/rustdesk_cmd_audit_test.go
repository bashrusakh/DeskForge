package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

type cmdAuditResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		List []struct {
			Id uint `json:"id"`
		} `json:"list"`
		Page     int64 `json:"page"`
		PageSize int64 `json:"page_size"`
		Total    int64 `json:"total"`
	} `json:"data"`
}

func setupCmdAuditListTest(t *testing.T) *gorm.DB {
	t.Helper()
	db, _ := setupServerCmdTest(t, 0, 0)
	if err := db.AutoMigrate(&model.ServerCmdAudit{}); err != nil {
		t.Fatalf("migrate cmd audit: %v", err)
	}
	previous := global.DB
	global.DB = db
	t.Cleanup(func() { global.DB = previous })
	return db
}

func callCmdAuditList(t *testing.T, query string) (int, cmdAuditResponse) {
	t.Helper()
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/admin/rustdesk/cmdAuditList"+query, nil)
	(&Rustdesk{}).CmdAuditList(context)
	var response cmdAuditResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return recorder.Code, response
}

func TestCmdAuditListNormalizesPaginationBounds(t *testing.T) {
	db := setupCmdAuditListTest(t)
	for i := 0; i < 5; i++ {
		if err := db.Create(&model.ServerCmdAudit{Path: fmt.Sprintf("/cmd/%d", i)}).Error; err != nil {
			t.Fatalf("seed audit: %v", err)
		}
	}
	maxPage := int64(uint64(^uint(0)>>1) / 10)
	for _, tc := range []struct {
		query     string
		wantPage  int64
		wantSize  int64
		wantRows  int
		wantFirst uint
	}{
		{"?page=0&page_size=2", 1, 2, 2, 5},
		{"?page=2&page_size=2", 2, 2, 2, 3},
		{"?page=1&page_size=999999", 1, int64(model.MaxPageSize), 5, 5},
		{"?page=0&page_size=0", 1, int64(model.DefaultPageSize), 5, 5},
		{"?page=" + fmt.Sprint(uint64(^uint(0))) + "&page_size=10", maxPage, 10, 0, 0},
	} {
		status, response := callCmdAuditList(t, tc.query)
		if status != http.StatusOK || response.Code != 0 {
			t.Fatalf("%s: HTTP %d code %d message %q", tc.query, status, response.Code, response.Message)
		}
		data := response.Data
		if data.Page != tc.wantPage || data.PageSize != tc.wantSize || data.Total != 5 || len(data.List) != tc.wantRows {
			t.Fatalf("%s: page=%d size=%d total=%d rows=%d, want %d/%d/5/%d",
				tc.query, data.Page, data.PageSize, data.Total, len(data.List), tc.wantPage, tc.wantSize, tc.wantRows)
		}
		if tc.wantRows > 0 && data.List[0].Id != tc.wantFirst {
			t.Fatalf("%s: first row id = %d, want newest id %d", tc.query, data.List[0].Id, tc.wantFirst)
		}
	}
}

func TestCmdAuditListReportsDatabaseErrors(t *testing.T) {
	t.Run("count failure", func(t *testing.T) {
		db := setupCmdAuditListTest(t)
		if err := db.Migrator().DropTable(&model.ServerCmdAudit{}); err != nil {
			t.Fatalf("drop table: %v", err)
		}
		status, response := callCmdAuditList(t, "?page=1&page_size=10")
		if status != http.StatusInternalServerError || response.Code != 500 || response.Message == "" {
			t.Fatalf("HTTP %d code %d message %q", status, response.Code, response.Message)
		}
	})
	t.Run("find failure", func(t *testing.T) {
		db := setupCmdAuditListTest(t)
		if err := db.Create(&model.ServerCmdAudit{Path: "/cmd"}).Error; err != nil {
			t.Fatalf("seed audit: %v", err)
		}
		callbackName := "test:cmd_audit_find_failure"
		if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]*model.ServerCmdAudit); ok {
				_ = tx.AddError(errors.New("find failed"))
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}
		t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
		status, response := callCmdAuditList(t, "?page=1&page_size=10")
		if status != http.StatusInternalServerError || response.Code != 500 || response.Message == "" {
			t.Fatalf("HTTP %d code %d message %q", status, response.Code, response.Message)
		}
	})
}
