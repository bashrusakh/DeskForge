package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

func TestSharedPeerRejectsMalformedRequests(t *testing.T) {
	for _, body := range []string{"{", "{}", "null", `{"share_token":null}`, `{"share_token":123}`, `{"share_token":""}`} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/shared-peer", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		(&WebClient{}).SharedPeer(c)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "share_token is required") {
			t.Fatalf("malformed request not rejected: %s", rec.Body.String())
		}
	}
}

func TestSharedPeerRejectsInvalidLegacyExpiry(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ShareRecord{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices := service.DB, service.AllService
	service.DB = db
	service.AllService = &service.Service{AddressBookService: &service.AddressBookService{}}
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })

	for _, tc := range []struct {
		token string
		seconds int64
	}{
		{"negative", -1},
		{"overflow", model.MaxShareExpirySeconds + 1},
		{"expired", 1},
	} {
		record := &model.ShareRecord{ShareToken: tc.token, Expire: tc.seconds,
			TimeModel: model.TimeModel{CreatedAt: custom_types.AutoTime(time.Now().Add(-time.Hour))}}
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/shared-peer", strings.NewReader(`{"share_token":"`+tc.token+`"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		(&WebClient{}).SharedPeer(c)
		var result struct {
			Code int `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Code != 101 || result.Message != "share expired" {
			t.Fatalf("legacy share %s not rejected: %s (%v)", tc.token, rec.Body.String(), err)
		}
	}
}
