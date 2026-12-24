package my

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// The personal list overlays the live heartbeat plane on its response rows and
// never writes: sorting and filtering above ran in SQL on persisted values.
func TestMyPeerListOverlaysHeartbeatWithoutWriting(t *testing.T) {
	db, caller := newMyPeerTest(t)
	peer := &model.Peer{
		Id: "device", Uuid: deviceUuidBase64(1), UserId: caller.Id,
		MatchState:      model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
		LastOnlineTime:  100, LastOnlineIp: "198.51.100.1",
	}
	if err := db.Create(peer).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}
	plane := service.NewHeartbeatPlane(service.HeartbeatPlaneConfig{})
	previousPlane := service.AllService.PeerService.Heartbeats
	t.Cleanup(func() { service.AllService.PeerService.Heartbeats = previousPlane })
	service.AllService.PeerService.Heartbeats = plane
	plane.Record("device", service.HeartbeatObservation{
		Uuid: deviceUuidHex(1), Ip: "192.0.2.1", Observed: 200,
	})
	updates := 0
	if err := db.Callback().Update().Before("gorm:update").Register("test:my_list_no_writes", func(*gorm.DB) {
		updates++
	}); err != nil {
		t.Fatalf("register update counter: %v", err)
	}

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/?page=1&page_size=100", nil)
	context.Set("curUser", caller)
	(&Peer{}).List(context)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			List []struct {
				LastOnlineTime int64  `json:"last_online_time"`
				LastOnlineIp   string `json:"last_online_ip"`
			} `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	if payload.Code != 0 || len(payload.Data.List) != 1 ||
		payload.Data.List[0].LastOnlineTime != 200 || payload.Data.List[0].LastOnlineIp != "192.0.2.1" {
		t.Fatalf("personal list = code %d list %+v, want the overlaid live presence",
			payload.Code, payload.Data.List)
	}
	if updates != 0 {
		t.Fatalf("list performed %d writes, want 0", updates)
	}
	var saved model.Peer
	if err := db.Where("id = ?", "device").First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.LastOnlineTime != 100 || saved.LastOnlineIp != "198.51.100.1" {
		t.Fatalf("list persisted the overlay: %+v", saved)
	}
}
