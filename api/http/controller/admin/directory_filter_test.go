package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestDirectoryFiltersBeforePagination(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Group{}, &model.DeviceGroup{}, &model.User{}, &model.Peer{}, &model.PresenceSnapshot{}); err != nil { t.Fatal(err) }
	oldDB, oldService := service.DB, service.AllService
	oldGlobalDB := global.DB
	service.DB = db
	service.AllService = &service.Service{GroupService: &service.GroupService{}, PeerService: &service.PeerService{}, UserService: &service.UserService{}}
	global.DB = db
	t.Cleanup(func() { service.DB, service.AllService = oldDB, oldService; global.DB = oldGlobalDB })

	for _, item := range []interface{}{
		&model.Group{Name:"alpha"}, &model.Group{Name:"target"}, &model.Group{Name:"target-other"},
		&model.DeviceGroup{Name:"alpha"}, &model.DeviceGroup{Name:"target"}, &model.DeviceGroup{Name:"target-other"},
		&model.Peer{Id:"1", Alias:"office", GroupId:2, MatchState:model.PeerMatchStateMatched},
		&model.Peer{Id:"2", Alias:"office-other", GroupId:3, MatchState:model.PeerMatchStateMatched},
		&model.Peer{Id:"3", Alias:"lab", GroupId:2, MatchState:model.PeerMatchStateMatched},
		&model.Peer{Id:"4", Alias:"office", GroupId:0, MatchState:model.PeerMatchStateMatched},
		&model.User{Username:"alpha", Email:"other@example.test"},
		&model.User{Username:"beta", Email:"target@example.test"},
		&model.User{Username:"gamma", Email:"target-other@example.test"},
	} {
		if err := db.Create(item).Error; err != nil { t.Fatal(err) }
	}

	type item struct {
		Id json.RawMessage `json:"id"`
		Name string `json:"name"`
		Username string `json:"username"`
		Email string `json:"email"`
		GroupId uint `json:"group_id"`
		Alias string `json:"alias"`
	}
	call := func(handler func(*gin.Context), query string, total int) []item {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/?page=1&page_size=1&"+query, nil)
		handler(c)
		var payload struct {
			Code int `json:"code"`
			Data struct {
				Total int `json:"total"`
				List []item `json:"list"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload.Code != 0 || payload.Data.Total != total || len(payload.Data.List) != 1 {
			t.Fatalf("unexpected result for %q: %s (%v)", query, w.Body.String(), err)
		}
		return payload.Data.List
	}
	for _, handler := range []func(*gin.Context){(&Group{}).List, (&DeviceGroup{}).List} {
		if row := call(handler, "name=target&sort_by=name&sort_order=asc", 2)[0]; row.Name != "target" { t.Fatalf("wrong group: %+v", row) }
	}
	if row := call((&Peer{}).List, "alias=office&group_id=2", 1)[0]; row.GroupId != 2 || row.Alias != "office" { t.Fatalf("wrong peer: %+v", row) }
	if row := call((&Peer{}).List, "group_id=0", 1)[0]; row.GroupId != 0 { t.Fatalf("wrong ungrouped peer: %+v", row) }
	call((&Peer{}).List, "alias=office", 3)
	call((&Peer{}).List, "", 4)
	if row := call((&User{}).List, "email=target&sort_by=username&sort_order=asc", 2)[0]; row.Username != "beta" || row.Email != "target@example.test" { t.Fatalf("wrong user: %+v", row) }
	if row := call((&User{}).List, "email=target&username=gamma", 1)[0]; row.Username != "gamma" { t.Fatalf("wrong combined user filter: %+v", row) }
}
