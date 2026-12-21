package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// heartbeatOverlayPeer seeds one matched device whose persisted presence is
// old, and returns its row id.
func heartbeatOverlayPeer(t *testing.T, db *gorm.DB, id string, seed byte) uint {
	t.Helper()
	guid := adminGuid(seed)
	createPeer(t, db, model.Peer{
		Id: id, Uuid: adminBase64Uuid(t, adminHexUuid(seed)), Guid: &guid,
		MatchState:     model.PeerMatchStateMatched,
		LastOnlineTime: 100, LastOnlineIp: "198.51.100.1",
	})
	var peer model.Peer
	if err := db.Where("id = ?", id).First(&peer).Error; err != nil {
		t.Fatalf("load peer %s: %v", id, err)
	}
	return peer.RowId
}

func TestPeerListOverlaysHeartbeatWithoutWriting(t *testing.T) {
	db, _ := setupPeerAdminController(t)
	heartbeatOverlayPeer(t, db, "device", 1)
	plane := service.NewHeartbeatPlane(service.HeartbeatPlaneConfig{})
	previousPlane := service.AllService.PeerService.Heartbeats
	t.Cleanup(func() { service.AllService.PeerService.Heartbeats = previousPlane })
	service.AllService.PeerService.Heartbeats = plane
	plane.Record("device", service.HeartbeatObservation{
		Uuid: adminHexUuid(1), Ip: "192.0.2.1", Observed: 200,
	})
	updates := 0
	if err := db.Callback().Update().Before("gorm:update").Register("test:list_no_writes", func(*gorm.DB) {
		updates++
	}); err != nil {
		t.Fatalf("register update counter: %v", err)
	}

	list := listPeersAt(t, "")
	if len(list.List) != 1 || list.List[0].LastOnlineTime != 200 {
		t.Fatalf("list = %+v, want the overlaid live time", list.List)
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

func TestPeerDetailPersistsHeartbeatOncePerWindow(t *testing.T) {
	db, _ := setupPeerAdminController(t)
	rowId := heartbeatOverlayPeer(t, db, "device", 1)
	plane := service.NewHeartbeatPlane(service.HeartbeatPlaneConfig{})
	previousPlane := service.AllService.PeerService.Heartbeats
	t.Cleanup(func() { service.AllService.PeerService.Heartbeats = previousPlane })
	service.AllService.PeerService.Heartbeats = plane
	detail := func() (int64, string) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(int(rowId))}}
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		(&Peer{}).Detail(c)
		payload := decodePeerEnvelope(t, w)
		if payload.Code != 0 {
			t.Fatalf("detail failed: %s", w.Body.String())
		}
		var data struct {
			LastOnlineTime int64  `json:"last_online_time"`
			LastOnlineIp   string `json:"last_online_ip"`
		}
		if err := json.Unmarshal(payload.Data, &data); err != nil {
			t.Fatalf("decode detail data: %v", err)
		}
		return data.LastOnlineTime, data.LastOnlineIp
	}
	stored := func() (int64, string) {
		t.Helper()
		var saved model.Peer
		if err := db.Where("row_id = ?", rowId).First(&saved).Error; err != nil {
			t.Fatalf("load peer: %v", err)
		}
		return saved.LastOnlineTime, saved.LastOnlineIp
	}

	plane.Record("device", service.HeartbeatObservation{Uuid: adminHexUuid(1), Ip: "192.0.2.1", Observed: 200})
	if got, ip := detail(); got != 200 || ip != "192.0.2.1" {
		t.Fatalf("detail = %d/%q, want the live 200/192.0.2.1", got, ip)
	}
	if online, ip := stored(); online != 200 || ip != "192.0.2.1" {
		t.Fatalf("stored = %d/%q, want the first lazy write", online, ip)
	}

	// A newer live value is shown but stays inside the persist window.
	plane.Record("device", service.HeartbeatObservation{Uuid: adminHexUuid(1), Ip: "192.0.2.2", Observed: 230})
	if got, ip := detail(); got != 230 || ip != "192.0.2.2" {
		t.Fatalf("detail = %d/%q, want the live 230/192.0.2.2", got, ip)
	}
	if online, _ := stored(); online != 200 {
		t.Fatalf("stored = %d, want the window to keep 200", online)
	}

	// One window later the detail write persists again.
	plane.Record("device", service.HeartbeatObservation{Uuid: adminHexUuid(1), Ip: "192.0.2.3", Observed: 260})
	if got, ip := detail(); got != 260 || ip != "192.0.2.3" {
		t.Fatalf("detail = %d/%q, want the live 260/192.0.2.3", got, ip)
	}
	if online, ip := stored(); online != 260 || ip != "192.0.2.3" {
		t.Fatalf("stored = %d/%q, want the second lazy write", online, ip)
	}
}
