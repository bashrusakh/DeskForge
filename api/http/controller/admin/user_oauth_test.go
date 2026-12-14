package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestMyOauthReportsQueryFailures(t *testing.T) {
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
	if err := db.AutoMigrate(&model.Oauth{}, &model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices := service.DB, service.AllService
	t.Cleanup(func() {
		service.DB, service.AllService = oldDB, oldServices
	})
	service.DB = db
	service.AllService = &service.Service{UserService: &service.UserService{}, OauthService: &service.OauthService{}}

	type item struct {
		Op     string `json:"op"`
		Status int    `json:"status"`
	}
	call := func(wantHTTP int) (int, []item) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		c.Set("curUser", &model.User{IdModel: model.IdModel{Id: 1}})
		(&User{}).MyOauth(c)
		if w.Code != wantHTTP {
			t.Fatalf("HTTP %d, want %d: %s", w.Code, wantHTTP, w.Body.String())
		}
		var payload struct {
			Code int    `json:"code"`
			Data []item `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		return payload.Code, payload.Data
	}

	if code, data := call(http.StatusOK); code != 0 || data == nil || len(data) != 0 {
		t.Fatalf("empty list should be a successful array: code=%d data=%#v", code, data)
	}
	for _, op := range []string{"github", "google"} {
		if err := db.Create(&model.Oauth{Op: op, OauthType: op}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []model.UserThird{
		{UserId: 1, Op: "github", OauthUser: model.OauthUser{OpenId: "mine"}},
		{UserId: 2, Op: "google", OauthUser: model.OauthUser{OpenId: "other"}},
	} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	code, data := call(http.StatusOK)
	statuses := map[string]int{}
	for _, row := range data {
		statuses[row.Op] = row.Status
	}
	if code != 0 || len(data) != 2 || statuses["github"] != 1 || statuses["google"] != 0 {
		t.Fatalf("unexpected provider bindings: code=%d data=%#v", code, data)
	}
	if err := db.Migrator().DropTable(&model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	if code, data := call(http.StatusInternalServerError); code == 0 || data != nil {
		t.Fatalf("binding query failure was masked: code=%d data=%#v", code, data)
	}
	if err := db.AutoMigrate(&model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.Oauth{}); err != nil {
		t.Fatal(err)
	}
	if code, data := call(http.StatusInternalServerError); code == 0 || data != nil {
		t.Fatalf("provider query failure was masked: code=%d data=%#v", code, data)
	}
}
