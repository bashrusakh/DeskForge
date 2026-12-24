package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
)

const abPresenceNow int64 = 1_700_000_000

type abPresencePage struct {
	Data []struct {
		Id     string `json:"id"`
		Online bool   `json:"online"`
	} `json:"data"`
}

func setupAbPeersPresence(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupAbPeersDB(t)
	if err := db.Create(&model.PresenceSnapshot{Id: model.PresenceSnapshotID, SyncedAt: abPresenceNow}).Error; err != nil {
		t.Fatalf("create presence snapshot: %v", err)
	}
	previousNow := model.PeerPresenceNow
	t.Cleanup(func() { model.PeerPresenceNow = previousNow })
	model.PeerPresenceNow = func() int64 { return abPresenceNow }
	return db
}

func callAbPeersOnline(t *testing.T) map[string]bool {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/ab/peers?ab=1-7-0&current=1&pageSize=100", nil)
	c.Set("curUser", &model.User{IdModel: model.IdModel{Id: abPeersTestUserId}, GroupId: 1})
	(&Ab{}).Peers(c)
	c.Writer.WriteHeaderNow()
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST /api/ab/peers: status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var page abPresencePage
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode address book page: %v (body %s)", err, recorder.Body.String())
	}
	online := make(map[string]bool, len(page.Data))
	for _, item := range page.Data {
		online[item.Id] = item.Online
	}
	return online
}

// The native pull overrides the stored AddressBook.Online snapshot at
// response-build time only: true iff the Id has exactly one matched peer row
// whose computed presence is online at a fresh snapshot.
func TestAbPeersOnlineOverride(t *testing.T) {
	db := setupAbPeersPresence(t)
	guid := func(n int) *string {
		s := fmt.Sprintf("%032x", n)
		return &s
	}
	// Stored Online values deliberately disagree with the computed truth.
	entries := []model.AddressBook{
		{Id: "fresh-online", UserId: abPeersTestUserId, Tags: custom_types.AutoJson("[]"), Online: false},
		{Id: "fresh-offline", UserId: abPeersTestUserId, Tags: custom_types.AutoJson("[]"), Online: true},
		{Id: "gone-dev", UserId: abPeersTestUserId, Tags: custom_types.AutoJson("[]"), Online: true},
		{Id: "dup-dev", UserId: abPeersTestUserId, Tags: custom_types.AutoJson("[]"), Online: true},
		{Id: "no-row-dev", UserId: abPeersTestUserId, Tags: custom_types.AutoJson("[]"), Online: true},
		{Id: "quar-dev", UserId: abPeersTestUserId, Tags: custom_types.AutoJson("[]"), Online: true},
	}
	if err := db.Create(&entries).Error; err != nil {
		t.Fatalf("seed address book: %v", err)
	}
	peers := []model.Peer{
		{Id: "fresh-online", MatchState: model.PeerMatchStateMatched, Guid: guid(1), HbbsOnline: true},
		{Id: "fresh-offline", MatchState: model.PeerMatchStateMatched, Guid: guid(2)},
		{Id: "gone-dev", MatchState: model.PeerMatchStateRegistrationGone, Guid: guid(3), HbbsOnline: true},
		{Id: "dup-dev", MatchState: model.PeerMatchStateMatched, Guid: guid(4), HbbsOnline: true},
		{Id: "dup-dev", MatchState: model.PeerMatchStateMatched, Guid: guid(5)},
		{Id: "quar-dev", MatchState: model.PeerMatchStateQuarantined, HbbsOnline: true},
	}
	for i := range peers {
		if err := db.Create(&peers[i]).Error; err != nil {
			t.Fatalf("seed peer %s: %v", peers[i].Id, err)
		}
	}

	online := callAbPeersOnline(t)
	want := map[string]bool{
		"fresh-online":  true,
		"fresh-offline": false,
		"gone-dev":      false,
		"dup-dev":       false,
		"no-row-dev":    false,
		"quar-dev":      false,
	}
	for id, wantOnline := range want {
		got, ok := online[id]
		if !ok {
			t.Fatalf("entry %s missing from native page %v", id, online)
		}
		if got != wantOnline {
			t.Errorf("%s online = %v, want %v", id, got, wantOnline)
		}
	}

	// The override is response-only: stored snapshots are untouched.
	storedOnline := func(id string) *bool {
		var stored model.AddressBook
		if err := db.Where("id = ?", id).First(&stored).Error; err != nil {
			t.Fatalf("load stored entry %s: %v", id, err)
		}
		return &stored.Online
	}
	if stored := storedOnline("fresh-offline"); !*stored {
		t.Fatal("stored fresh-offline Online was rewritten by the native pull")
	}
	if stored := storedOnline("fresh-online"); *stored {
		t.Fatal("stored fresh-online Online was rewritten by the native pull")
	}

	// A stale snapshot makes every computed presence unknown, so no entry
	// reports online, including the sole matched online registration.
	if err := db.Model(&model.PresenceSnapshot{}).
		Where("id = ?", model.PresenceSnapshotID).
		Update("synced_at", abPresenceNow-model.PeerPresenceWindowSeconds-1).Error; err != nil {
		t.Fatalf("age presence snapshot: %v", err)
	}
	for id, got := range callAbPeersOnline(t) {
		if got {
			t.Errorf("stale snapshot: %s online = true, want false", id)
		}
	}
}
