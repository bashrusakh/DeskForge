package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestServerAuditBatchDeleteBoundaryAndRejection(t *testing.T) {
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
	if err := db.AutoMigrate(&model.ServerAudit{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := service.DB, service.AllService
	t.Cleanup(func() { service.DB, service.AllService = oldDB, oldServices })
	service.DB = db
	service.AllService = &service.Service{ServerAuditService: &service.ServerAuditService{}}

	ids := make([]uint, admin.MaxBatchIDs)
	for i := range ids {
		ids[i] = uint(i + 1)
	}
	call := func(ids []uint) (code int, message string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"ids": ids})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		(&ServerAudit{}).BatchDelete(c)
		var payload struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("invalid envelope %q: %v", w.Body.String(), err)
		}
		return payload.Code, payload.Message
	}

	if code, message := call(ids); code != 0 {
		t.Fatalf("boundary batch rejected: code=%d message=%s", code, message)
	}
	ids = append(ids, 5000)
	code, message := call(ids)
	if code != 101 {
		t.Fatalf("over-limit batch code = %d, want 101", code)
	}
	if !strings.Contains(message, "maximum 1000") {
		t.Fatalf("over-limit message = %q, want the stated maximum", message)
	}
}
