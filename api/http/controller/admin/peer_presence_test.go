package admin

import (
	"encoding/json"
	"fmt"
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

// presenceTestNow is the fixed server instant of the presence list and
// dashboard tests. The singleton snapshot is written at the same instant
// unless a test moves or removes it.
const presenceTestNow int64 = 1_700_000_000

// setupPresenceAdminDB installs one SQLite database as the admin list and
// dashboard database, writes the presence singleton and pins the shared
// presence clock.
func setupPresenceAdminDB(t *testing.T) *gorm.DB {
	t.Helper()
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
	if err := db.AutoMigrate(
		&model.User{}, &model.Group{}, &model.LoginLog{}, &model.Peer{}, &model.PresenceSnapshot{},
		&model.AddressBook{}, &model.DeviceDeployment{}, &model.Organization{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Create(&model.PresenceSnapshot{Id: model.PresenceSnapshotID, SyncedAt: presenceTestNow}).Error; err != nil {
		t.Fatalf("create presence snapshot: %v", err)
	}
	previousDB, previousServices := service.DB, service.AllService
	previousGlobalDB := global.DB
	previousNow := model.PeerPresenceNow
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.DB = previousGlobalDB
		model.PeerPresenceNow = previousNow
	})
	service.DB = db
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
		PeerService:        &service.PeerService{},
	}
	global.DB = db
	model.PeerPresenceNow = func() int64 { return presenceTestNow }
	return db
}

// setPresenceSnapshot replaces the singleton with syncedAt, or removes it when
// syncedAt is 0.
func setPresenceSnapshot(t *testing.T, db *gorm.DB, syncedAt int64) {
	t.Helper()
	if err := db.Where("id = ?", model.PresenceSnapshotID).Delete(&model.PresenceSnapshot{}).Error; err != nil {
		t.Fatalf("clear presence snapshot: %v", err)
	}
	if syncedAt == 0 {
		return
	}
	if err := db.Create(&model.PresenceSnapshot{Id: model.PresenceSnapshotID, SyncedAt: syncedAt}).Error; err != nil {
		t.Fatalf("create presence snapshot: %v", err)
	}
}

type presenceItem struct {
	Id             string `json:"id"`
	Version        string `json:"version"`
	Presence       string `json:"presence"`
	MatchState     int    `json:"match_state"`
	LastOnlineTime int64  `json:"last_online_time"`
	LastSysinfoAt  int64  `json:"last_sysinfo_at"`
	HbbsOnline     bool   `json:"hbbs_online"`
	LastHbbsSeen   int64  `json:"last_hbbs_seen"`
	Alias          string `json:"alias"`
	Note           string `json:"note"`
}

type presenceList struct {
	Total                 int64          `json:"total"`
	SnapshotAt            int64          `json:"snapshot_at"`
	PresenceWindowSeconds int64          `json:"presence_window_seconds"`
	List                  []presenceItem `json:"list"`
}

func listPeersAt(t *testing.T, query string) presenceList {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/?page=1&page_size=100&"+query, nil)
	(&Peer{}).List(c)
	var payload struct {
		Code int          `json:"code"`
		Data presenceList `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload.Code != 0 {
		t.Fatalf("list %q failed: %s (%v)", query, w.Body.String(), err)
	}
	return payload.Data
}

type dashboardPresence struct {
	SnapshotAt            int64 `json:"snapshot_at"`
	PresenceWindowSeconds int64 `json:"presence_window_seconds"`
	TotalPeers            int64 `json:"total_peers"`
	OnlinePeers           int64 `json:"online_peers"`
	OfflinePeers          int64 `json:"offline_peers"`
	UnknownPeers          int64 `json:"unknown_peers"`
}

func dashboardPresenceNow(t *testing.T) dashboardPresence {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	(&Dashboard{}).Stats(c)
	var payload struct {
		Code int               `json:"code"`
		Data dashboardPresence `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload.Code != 0 {
		t.Fatalf("dashboard stats failed: %s (%v)", w.Body.String(), err)
	}
	return payload.Data
}

func presenceCounts(items []presenceItem) map[string]int {
	counts := map[string]int{
		model.PeerPresenceOnline:  0,
		model.PeerPresenceOffline: 0,
		model.PeerPresenceUnknown: 0,
	}
	for _, item := range items {
		counts[item.Presence]++
	}
	return counts
}

func createPeer(t *testing.T, db *gorm.DB, peer model.Peer) {
	t.Helper()
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("create peer %s: %v", peer.Id, err)
	}
}

// The device directory and the dashboard aggregates are the same snapshot:
// 12 registrations, 9 online and 3 offline, with inventory and API heartbeats
// on unrelated rows. Both report 12/9/3/0, and every list filter total equals
// the matching aggregate.
func TestPeerCatalogPresenceListAndDashboardAgree(t *testing.T) {
	db := setupPresenceAdminDB(t)
	for i := 0; i < 12; i++ {
		guid := fmt.Sprintf("%032x", i+1)
		row := model.Peer{
			Id:           fmt.Sprintf("device-%02d", i),
			Uuid:         fmt.Sprintf("uuid-%02d", i),
			MatchState:   model.PeerMatchStateMatched,
			Guid:         &guid,
			HbbsOnline:   i < 9,
			LastHbbsSeen: presenceTestNow - int64(i),
		}
		if i < 3 {
			// Inventory on rows unrelated to presence.
			row.Hostname, row.Os, row.Cpu = "host", "os", "cpu"
		}
		if i == 9 {
			// A recent API heartbeat on an offline registration.
			row.LastOnlineTime = presenceTestNow
		}
		if i == 0 {
			// An online registration without any API activity, carrying the
			// administrator-owned metadata the list JSON exposes.
			row.LastOnlineTime = 0
			row.LastSysinfoAt = 0
			row.Alias = "office"
			row.Note = "rack 4"
		}
		createPeer(t, db, row)
	}
	// Operator-resolution rows are not catalog devices.
	goneGuid := fmt.Sprintf("%032x", 99)
	createPeer(t, db, model.Peer{
		Id: "gone", MatchState: model.PeerMatchStateRegistrationGone, Guid: &goneGuid, HbbsOnline: true,
	})
	createPeer(t, db, model.Peer{
		Id: "api-only", MatchState: model.PeerMatchStateQuarantined,
		QuarantineReason: service.PeerQuarantineReasonUnregistered,
	})
	createPeer(t, db, model.Peer{Id: "unreconciled", MatchState: model.PeerMatchStateUnreconciled})

	all := listPeersAt(t, "")
	if all.Total != 12 || len(all.List) != 12 {
		t.Fatalf("catalog total = %d rows = %d, want 12", all.Total, len(all.List))
	}
	if all.SnapshotAt != presenceTestNow || all.PresenceWindowSeconds != model.PeerPresenceWindowSeconds {
		t.Fatalf("snapshot = %d/%d", all.SnapshotAt, all.PresenceWindowSeconds)
	}
	counts := presenceCounts(all.List)
	if counts[model.PeerPresenceOnline] != 9 || counts[model.PeerPresenceOffline] != 3 ||
		counts[model.PeerPresenceUnknown] != 0 {
		t.Fatalf("list presence = %v, want 9 online / 3 offline / 0 unknown", counts)
	}
	for _, item := range all.List {
		switch item.Id {
		case "device-09":
			// A recent API heartbeat does not make a transport-offline row
			// online, and inventory is not consulted.
			if item.Presence != model.PeerPresenceOffline || item.LastOnlineTime != presenceTestNow {
				t.Fatalf("heartbeat-only row = %+v", item)
			}
		case "device-00":
			if item.Presence != model.PeerPresenceOnline || item.LastOnlineTime != 0 {
				t.Fatalf("online row without API activity = %+v", item)
			}
			if item.Alias != "office" || item.Note != "rack 4" {
				t.Fatalf("list JSON lost administrator metadata: %+v", item)
			}
		}
	}

	stats := dashboardPresenceNow(t)
	if stats.SnapshotAt != presenceTestNow || stats.PresenceWindowSeconds != model.PeerPresenceWindowSeconds {
		t.Fatalf("dashboard snapshot = %d/%d", stats.SnapshotAt, stats.PresenceWindowSeconds)
	}
	if stats.TotalPeers != 12 || stats.OnlinePeers != 9 || stats.OfflinePeers != 3 || stats.UnknownPeers != 0 {
		t.Fatalf("dashboard presence = %+v, want 12/9/3/0", stats)
	}
	for state, want := range map[string]int64{
		model.PeerPresenceOnline:  stats.OnlinePeers,
		model.PeerPresenceOffline: stats.OfflinePeers,
		model.PeerPresenceUnknown: stats.UnknownPeers,
	} {
		filtered := listPeersAt(t, "presence="+state)
		if filtered.Total != want {
			t.Fatalf("presence=%s list total = %d, dashboard = %d", state, filtered.Total, want)
		}
		for _, item := range filtered.List {
			if item.Presence != state {
				t.Fatalf("presence=%s list contains %+v", state, item)
			}
		}
	}
}

func TestPeerCatalogPaginationAndExplicitMatchState(t *testing.T) {
	db := setupPresenceAdminDB(t)
	for i := 0; i < 12; i++ {
		guid := fmt.Sprintf("%032x", i+1)
		createPeer(t, db, model.Peer{
			Id: fmt.Sprintf("device-%02d", i), MatchState: model.PeerMatchStateMatched,
			Guid: &guid,
		})
	}
	createPeer(t, db, model.Peer{Id: "quarantined", MatchState: model.PeerMatchStateQuarantined})

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/?page=2&page_size=5", nil)
	(&Peer{}).List(c)
	var page struct {
		Data presenceList `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	if page.Data.Total != 12 || len(page.Data.List) != 5 {
		t.Fatalf("page 2 = %d rows of %d, want 5 of 12", len(page.Data.List), page.Data.Total)
	}
	if page.Data.List[0].Id != "device-05" {
		t.Fatalf("page 2 starts at %q, want device-05", page.Data.List[0].Id)
	}

	// An explicit match state is the operator view of one state, without the
	// catalog restriction.
	quarantined := listPeersAt(t, "match_state=2")
	if quarantined.Total != 1 || quarantined.List[0].Id != "quarantined" {
		t.Fatalf("match_state=2 rows = %+v", quarantined.List)
	}
	if matched := listPeersAt(t, "match_state=1"); matched.Total != 12 {
		t.Fatalf("match_state=1 total = %d, want 12", matched.Total)
	}
}

// Presence is a snapshot with a defined freshness: per-row staleness follows
// the singleton. Exactly one window after the snapshot every row is unknown,
// not offline; without a new HBBS snapshot even an online registration ages
// into unknown.
func TestPeerPresenceSnapshotFreshnessBoundary(t *testing.T) {
	db := setupPresenceAdminDB(t)
	for i, peer := range []model.Peer{
		{Id: "online", HbbsOnline: true},
		{Id: "offline"},
	} {
		peer.MatchState = model.PeerMatchStateMatched
		guid := fmt.Sprintf("%032x", i+1)
		peer.Guid = &guid
		createPeer(t, db, peer)
	}

	states := func() map[string]string {
		byId := map[string]string{}
		for _, item := range listPeersAt(t, "").List {
			byId[item.Id] = item.Presence
		}
		return byId
	}
	got := states()
	if got["online"] != model.PeerPresenceOnline || got["offline"] != model.PeerPresenceOffline {
		t.Fatalf("presence at the snapshot = %v", got)
	}

	// One second before the window ends the snapshot is still fresh.
	model.PeerPresenceNow = func() int64 { return presenceTestNow + model.PeerPresenceWindowSeconds - 1 }
	if got := states(); got["online"] != model.PeerPresenceOnline || got["offline"] != model.PeerPresenceOffline {
		t.Fatalf("presence just inside the window = %v", got)
	}

	// No new snapshot: at exactly one window every row is unknown, and the
	// response still reports the snapshot actually used.
	model.PeerPresenceNow = func() int64 { return presenceTestNow + model.PeerPresenceWindowSeconds }
	list := listPeersAt(t, "")
	if list.SnapshotAt != presenceTestNow {
		t.Fatalf("snapshot_at = %d, want the singleton time %d", list.SnapshotAt, presenceTestNow)
	}
	for id, state := range states() {
		if state != model.PeerPresenceUnknown {
			t.Fatalf("%s = %q after a stale snapshot, want unknown", id, state)
		}
	}
	stats := dashboardPresenceNow(t)
	if stats.TotalPeers != 2 || stats.OnlinePeers != 0 || stats.OfflinePeers != 0 || stats.UnknownPeers != 2 {
		t.Fatalf("dashboard after a stale snapshot = %+v", stats)
	}

	// No snapshot at all (for example the first run never completed) is
	// unknown too, with snapshot_at 0.
	setPresenceSnapshot(t, db, 0)
	list = listPeersAt(t, "")
	if list.SnapshotAt != 0 {
		t.Fatalf("snapshot_at without a snapshot = %d, want 0", list.SnapshotAt)
	}
	for id, state := range states() {
		if state != model.PeerPresenceUnknown {
			t.Fatalf("%s = %q without a snapshot, want unknown", id, state)
		}
	}
}

// A matched registration keeps its derived presence across unrelated row
// changes (metadata, assignment). The API has no device-disable marker: an
// HBBS-disabled registration is simply not online in the snapshot and keeps
// its last_seen.
func TestPeerPresenceSurvivesUnrelatedRowChanges(t *testing.T) {
	db := setupPresenceAdminDB(t)
	guid := fmt.Sprintf("%032x", 1)
	managed := model.Peer{
		Id: "managed", MatchState: model.PeerMatchStateMatched, Guid: &guid,
		AssignmentState: model.PeerAssignmentStateVerified,
		HbbsOnline:      true,
		LastHbbsSeen:    presenceTestNow - 5,
	}
	createPeer(t, db, managed)
	if err := db.Where("id = ?", "managed").First(&managed).Error; err != nil {
		t.Fatalf("load created row: %v", err)
	}
	if err := db.Model(&model.Peer{}).Where("row_id = ?", managed.RowId).
		UpdateColumns(map[string]any{"alias": "office", "assignment_state": model.PeerAssignmentStateVerified}).Error; err != nil {
		t.Fatalf("update metadata: %v", err)
	}
	var reloaded model.Peer
	if err := db.First(&reloaded, managed.RowId).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.HbbsOnline != managed.HbbsOnline || reloaded.LastHbbsSeen != managed.LastHbbsSeen {
		t.Fatalf("metadata update changed presence: %+v", reloaded)
	}
	got := listPeersAt(t, "")
	if got.Total != 1 || got.List[0].Presence != model.PeerPresenceOnline {
		t.Fatalf("managed row presence = %+v", got.List)
	}
}
