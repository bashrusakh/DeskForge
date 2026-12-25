package api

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

// Native GET /api/peers is an end-user catalog: legacy unverified assignments
// are excluded for a personal listing and for a share-group listing across
// every member, and the reported total matches the filtered rows.
func TestGroupPeersExcludesUnverifiedAssignments(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Group{}, &model.User{}, &model.DeviceGroup{}, &model.Peer{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	previousDB, previousServices := service.DB, service.AllService
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })
	service.DB = db
	service.AllService = &service.Service{
		UserService:  &service.UserService{},
		GroupService: &service.GroupService{},
		PeerService:  &service.PeerService{},
	}

	shareGroup := &model.Group{Name: "share", Type: model.GroupTypeShare}
	personalGroup := &model.Group{Name: "personal", Type: model.GroupTypeDefault}
	for _, group := range []*model.Group{shareGroup, personalGroup} {
		if err := db.Create(group).Error; err != nil {
			t.Fatalf("create group: %v", err)
		}
	}
	shareCaller := &model.User{Username: "share-caller", GroupId: shareGroup.Id, Role: model.RoleSelfService}
	sharePeer := &model.User{Username: "share-peer", GroupId: shareGroup.Id, Role: model.RoleSelfService}
	personalCaller := &model.User{Username: "personal-caller", GroupId: personalGroup.Id, Role: model.RoleSelfService}
	for _, user := range []*model.User{shareCaller, sharePeer, personalCaller} {
		if err := db.Create(user).Error; err != nil {
			t.Fatalf("create user: %v", err)
		}
	}
	peers := []*model.Peer{
		{Id: "share-verified", UserId: shareCaller.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "share-unverified", UserId: shareCaller.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateUnverified},
		{Id: "peer-verified", UserId: sharePeer.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "peer-unverified", UserId: sharePeer.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateUnverified},
		{Id: "personal-verified", UserId: personalCaller.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified},
		{Id: "personal-unverified", UserId: personalCaller.Id, MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateUnverified},
	}
	for _, peer := range peers {
		if err := db.Create(peer).Error; err != nil {
			t.Fatalf("create peer: %v", err)
		}
	}

	call := func(caller *model.User) (uint, map[string]bool) {
		t.Helper()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/peers?page=1&pageSize=100", nil)
		c.Set("curUser", caller)
		(&Group{}).Peers(c)
		c.Writer.WriteHeaderNow()
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /api/peers status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Total uint `json:"total"`
			Data  []struct {
				Id string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode /api/peers %q: %v", recorder.Body.String(), err)
		}
		ids := make(map[string]bool, len(payload.Data))
		for _, row := range payload.Data {
			ids[row.Id] = true
		}
		if int(payload.Total) != len(payload.Data) {
			t.Fatalf("total = %d, rows = %d", payload.Total, len(payload.Data))
		}
		return payload.Total, ids
	}

	total, ids := call(shareCaller)
	if total != 2 || len(ids) != 2 || !ids["share-verified"] || !ids["peer-verified"] {
		t.Fatalf("share-group /api/peers = total %d ids %v, want the two verified peers", total, ids)
	}
	total, ids = call(personalCaller)
	if total != 1 || len(ids) != 1 || !ids["personal-verified"] {
		t.Fatalf("personal /api/peers = total %d ids %v, want only the caller's verified peer", total, ids)
	}
}
