package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// setupNativeListTestDB adds the directory tables used by the native list
// handlers to the existing address-book fixture.
func setupNativeListTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupAbPeersDB(t)
	if err := db.AutoMigrate(&model.Group{}, &model.User{}, &model.DeviceGroup{}, &model.Tag{}); err != nil {
		t.Fatalf("migrate native list tables: %v", err)
	}
	service.AllService.GroupService = &service.GroupService{}
	service.AllService.TagService = &service.TagService{}
	if err := db.Create(&model.Group{
		IdModel: model.IdModel{Id: 1}, Name: "default", Type: model.GroupTypeDefault,
	}).Error; err != nil {
		t.Fatalf("seed group: %v", err)
	}
	return db
}

func nativeListUser(id uint, role model.Role) *model.User {
	return &model.User{
		IdModel: model.IdModel{Id: id}, Username: fmt.Sprintf("user-%d", id),
		GroupId: 1, Role: role,
	}
}

func callNativeListHandler(t *testing.T, handler gin.HandlerFunc, method, target, guid string, caller *model.User) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(method, target, nil)
	c.Set("curUser", caller)
	if guid != "" {
		c.Params = gin.Params{{Key: "guid", Value: guid}}
	}
	handler(c)
	c.Writer.WriteHeaderNow()
	return recorder.Code, recorder.Body.String()
}

func failNativeListFind(t *testing.T, db *gorm.DB, dest any) {
	t.Helper()
	name := fmt.Sprintf("test:native_list_find_%T", dest)
	want := reflect.TypeOf(dest)
	if err := db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if reflect.TypeOf(tx.Statement.Dest) == want {
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

func assertNativeListError(t *testing.T, status int, body, wantError string) {
	t.Helper()
	if status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", status, body)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode error response %q: %v", body, err)
	}
	if len(payload) != 1 || payload["error"] != wantError {
		t.Fatalf("error payload = %v, want %q", payload, wantError)
	}
}

func TestNativeListHandlersReportStoreFailures(t *testing.T) {
	personal := nativeListUser(7, model.RoleSelfService)
	admin := nativeListUser(9, model.RoleAdmin)
	drop := func(value any) func(t *testing.T, db *gorm.DB) {
		return func(t *testing.T, db *gorm.DB) {
			t.Helper()
			if err := db.Migrator().DropTable(value); err != nil {
				t.Fatalf("drop table: %v", err)
			}
		}
	}
	seedPeer := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Create(&model.Peer{
			Id: "peer-1", UserId: personal.Id, MatchState: model.PeerMatchStateMatched,
			AssignmentState: model.PeerAssignmentStateVerified,
		}).Error; err != nil {
			t.Fatalf("seed peer: %v", err)
		}
	}
	seedDeviceGroup := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Create(&model.DeviceGroup{IdModel: model.IdModel{Id: 3}, Name: "lab"}).Error; err != nil {
			t.Fatalf("seed device group: %v", err)
		}
	}
	seedUser := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Create(nativeListUser(8, model.RoleSelfService)).Error; err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	shareGroup := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Model(&model.Group{}).Where("id = ?", 1).Update("type", model.GroupTypeShare).Error; err != nil {
			t.Fatalf("make group share: %v", err)
		}
	}
	seedTag := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		if err := db.Create(&model.Tag{Name: "alpha", UserId: personal.Id}).Error; err != nil {
			t.Fatalf("seed tag: %v", err)
		}
	}
	withSeed := func(seed func(*testing.T, *gorm.DB), dest any) func(t *testing.T, db *gorm.DB) {
		return func(t *testing.T, db *gorm.DB) {
			seed(t, db)
			failNativeListFind(t, db, dest)
		}
	}
	cases := []struct {
		name      string
		handler   gin.HandlerFunc
		method    string
		target    string
		guid      string
		caller    *model.User
		prepare   func(t *testing.T, db *gorm.DB)
		wantError string
	}{
		{"peers device-group count", (&Group{}).Peers, http.MethodGet, "/api/peers?page=1&pageSize=10", "", personal, drop(&model.DeviceGroup{}), "failed to load device groups"},
		{"peers device-group find", (&Group{}).Peers, http.MethodGet, "/api/peers?page=1&pageSize=10", "", personal, withSeed(seedDeviceGroup, (*[]*model.DeviceGroup)(nil)), "failed to load device groups"},
		{"peers count", (&Group{}).Peers, http.MethodGet, "/api/peers?page=1&pageSize=10", "", personal, drop(&model.Peer{}), "failed to load peers"},
		{"peers find", (&Group{}).Peers, http.MethodGet, "/api/peers?page=1&pageSize=10", "", personal, withSeed(seedPeer, (*[]*model.Peer)(nil)), "failed to load peers"},
		{"users share count", (&Group{}).Users, http.MethodGet, "/api/users?page=1&pageSize=10", "", personal, func(t *testing.T, db *gorm.DB) {
			shareGroup(t, db)
			if err := db.Migrator().DropTable(&model.User{}); err != nil {
				t.Fatalf("drop users: %v", err)
			}
		}, "failed to load users"},
		{"users share find", (&Group{}).Users, http.MethodGet, "/api/users?page=1&pageSize=10", "", personal, func(t *testing.T, db *gorm.DB) {
			shareGroup(t, db)
			seedUser(t, db)
			failNativeListFind(t, db, (*[]*model.User)(nil))
		}, "failed to load users"},
		{"peers admin user lookup", (&Group{}).Peers, http.MethodGet, "/api/peers?page=1&pageSize=10", "", admin, drop(&model.User{}), "failed to load users"},
		{"device count", (&Group{}).Device, http.MethodGet, "/api/device-group/accessible", "", admin, drop(&model.DeviceGroup{}), "failed to load device groups"},
		{"device find", (&Group{}).Device, http.MethodGet, "/api/device-group/accessible", "", admin, withSeed(seedDeviceGroup, (*[]*model.DeviceGroup)(nil)), "failed to load device groups"},
		{"tags count", (&Ab{}).PTags, http.MethodPost, "/api/ab/tags/1-7-0", "1-7-0", personal, drop(&model.Tag{}), "failed to load tags"},
		{"tags find", (&Ab{}).PTags, http.MethodPost, "/api/ab/tags/1-7-0", "1-7-0", personal, withSeed(seedTag, (*[]*model.Tag)(nil)), "failed to load tags"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := setupNativeListTestDB(t)
			tc.prepare(t, db)
			status, body := callNativeListHandler(t, tc.handler, tc.method, tc.target, tc.guid, tc.caller)
			assertNativeListError(t, status, body, tc.wantError)
		})
	}
}

func TestNativeListHandlersPreserveSuccessShapes(t *testing.T) {
	t.Run("peers", func(t *testing.T) {
		db := setupNativeListTestDB(t)
		if err := db.Create(&model.DeviceGroup{IdModel: model.IdModel{Id: 3}, Name: "lab"}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.Peer{
			Id: "peer-1", UserId: 7, GroupId: 3, Hostname: "host-1",
			MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		}).Error; err != nil {
			t.Fatal(err)
		}
		status, body := callNativeListHandler(t, (&Group{}).Peers, http.MethodGet,
			"/api/peers?page=1&pageSize=10", "", nativeListUser(7, model.RoleSelfService))
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, body)
		}
		var payload struct {
			Total uint `json:"total"`
			Data  []struct {
				Id              string `json:"id"`
				UserName        string `json:"user_name"`
				DeviceGroupName string `json:"device_group_name"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("decode peers response %q: %v", body, err)
		}
		if payload.Total != 1 || len(payload.Data) != 1 || payload.Data[0].Id != "peer-1" ||
			payload.Data[0].UserName != "user-7" || payload.Data[0].DeviceGroupName != "lab" {
			t.Fatalf("peers response = %+v, want the owned peer with group name", payload)
		}
	})

	t.Run("users share group", func(t *testing.T) {
		db := setupNativeListTestDB(t)
		if err := db.Model(&model.Group{}).Where("id = ?", 1).Update("type", model.GroupTypeShare).Error; err != nil {
			t.Fatal(err)
		}
		for _, user := range []*model.User{nativeListUser(7, model.RoleSelfService), nativeListUser(8, model.RoleSelfService)} {
			if err := db.Create(user).Error; err != nil {
				t.Fatal(err)
			}
		}
		status, body := callNativeListHandler(t, (&Group{}).Users, http.MethodGet,
			"/api/users?page=1&pageSize=10", "", nativeListUser(7, model.RoleSelfService))
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, body)
		}
		var payload struct {
			Total uint `json:"total"`
			Data  []struct {
				Name    string         `json:"name"`
				IsAdmin *bool          `json:"is_admin"`
				Info    map[string]any `json:"info"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("decode users response %q: %v", body, err)
		}
		names := make(map[string]bool, len(payload.Data))
		for _, item := range payload.Data {
			names[item.Name] = true
			if item.IsAdmin == nil || item.Info == nil {
				t.Fatalf("users response item = %+v, want is_admin and info fields", item)
			}
		}
		if payload.Total != 2 || len(payload.Data) != 2 || !names["user-7"] || !names["user-8"] {
			t.Fatalf("users response = %+v, want total 2 with user-7 and user-8", payload)
		}
	})

	t.Run("peers admin group", func(t *testing.T) {
		db := setupNativeListTestDB(t)
		if err := db.Create(&model.DeviceGroup{IdModel: model.IdModel{Id: 3}, Name: "lab"}).Error; err != nil {
			t.Fatal(err)
		}
		for _, user := range []*model.User{nativeListUser(7, model.RoleSelfService), nativeListUser(9, model.RoleAdmin)} {
			if err := db.Create(user).Error; err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Create(&model.Peer{
			Id: "peer-1", UserId: 7, GroupId: 3, Hostname: "host-1",
			MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		}).Error; err != nil {
			t.Fatal(err)
		}
		status, body := callNativeListHandler(t, (&Group{}).Peers, http.MethodGet,
			"/api/peers?page=1&pageSize=10", "", nativeListUser(9, model.RoleAdmin))
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, body)
		}
		var payload struct {
			Total uint `json:"total"`
			Data  []struct {
				Id              string `json:"id"`
				UserName        string `json:"user_name"`
				DeviceGroupName string `json:"device_group_name"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("decode admin peers response %q: %v", body, err)
		}
		if payload.Total != 1 || len(payload.Data) != 1 || payload.Data[0].Id != "peer-1" ||
			payload.Data[0].UserName != "user-7" || payload.Data[0].DeviceGroupName != "lab" {
			t.Fatalf("admin peers response = %+v, want the owned peer with group name", payload)
		}
	})

	t.Run("device groups", func(t *testing.T) {
		db := setupNativeListTestDB(t)
		if err := db.Create(&model.DeviceGroup{IdModel: model.IdModel{Id: 3}, Name: "lab"}).Error; err != nil {
			t.Fatal(err)
		}
		status, body := callNativeListHandler(t, (&Group{}).Device, http.MethodGet,
			"/api/device-group/accessible", "", nativeListUser(9, model.RoleAdmin))
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, body)
		}
		var payload struct {
			Total uint `json:"total"`
			Data  []struct {
				Name string `json:"name"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("decode device groups response %q: %v", body, err)
		}
		if payload.Total != 0 || len(payload.Data) != 1 || payload.Data[0].Name != "lab" {
			t.Fatalf("device groups response = %+v, want one group and total 0", payload)
		}
	})

	t.Run("tags", func(t *testing.T) {
		db := setupNativeListTestDB(t)
		for _, tag := range []*model.Tag{
			{Name: "beta", UserId: 7, Color: 2},
			{Name: "alpha", UserId: 7, Color: 1},
		} {
			if err := db.Create(tag).Error; err != nil {
				t.Fatal(err)
			}
		}
		status, body := callNativeListHandler(t, (&Ab{}).PTags, http.MethodPost,
			"/api/ab/tags/1-7-0", "1-7-0", nativeListUser(7, model.RoleSelfService))
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, body)
		}
		var tags []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(body), &tags); err != nil {
			t.Fatalf("decode tags response %q: %v", body, err)
		}
		if len(tags) != 2 || tags[0].Name != "alpha" || tags[1].Name != "beta" {
			t.Fatalf("tags response = %+v, want alpha then beta", tags)
		}
	})
}
