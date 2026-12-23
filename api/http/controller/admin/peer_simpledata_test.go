package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/model"
)

func callSimpleData(t *testing.T, ids []string) ([]presenceItem, []map[string]any) {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"ids": ids})
	if err != nil {
		t.Fatalf("marshal simpleData ids: %v", err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/admin/peer/simpleData", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	(&Peer{}).SimpleData(c)
	var payload struct {
		Code int `json:"code"`
		Data struct {
			List []presenceItem `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil || payload.Code != 0 {
		t.Fatalf("simpleData failed: %s (%v)", w.Body.String(), err)
	}
	// Decode the rows untyped as well: the wire contract is checked on the
	// JSON values, not only on the fields presenceItem happens to model.
	var raw struct {
		Data struct {
			List []map[string]any `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode simpleData rows: %s (%v)", w.Body.String(), err)
	}
	return payload.Data.List, raw.Data.List
}

// simpleData keeps returning the version of every requested row, and adds
// presence only on the sole matched row of an Id at a fresh snapshot.
func TestSimpleDataPresence(t *testing.T) {
	db := setupPresenceAdminDB(t)
	guid := func(n int) *string {
		s := fmt.Sprintf("%032x", n)
		return &s
	}
	rows := []model.Peer{
		{Id: "online-dev", Version: "v-online", MatchState: model.PeerMatchStateMatched, Guid: guid(1), HbbsOnline: true},
		{Id: "offline-dev", Version: "v-offline", MatchState: model.PeerMatchStateMatched, Guid: guid(2)},
		{Id: "gone-dev", Version: "v-gone", MatchState: model.PeerMatchStateRegistrationGone, Guid: guid(3), HbbsOnline: true},
		{Id: "dup-dev", Version: "v-dup-1", MatchState: model.PeerMatchStateMatched, Guid: guid(4), HbbsOnline: true},
		{Id: "dup-dev", Version: "v-dup-2", MatchState: model.PeerMatchStateMatched, Guid: guid(5)},
		{Id: "mixed-dev", Version: "v-mixed-matched", MatchState: model.PeerMatchStateMatched, Guid: guid(6), HbbsOnline: true},
		{Id: "mixed-dev", Version: "v-mixed-quarantined", MatchState: model.PeerMatchStateQuarantined, HbbsOnline: true},
		{Id: "quar-dev", Version: "v-quar", MatchState: model.PeerMatchStateQuarantined, HbbsOnline: true},
	}
	for _, row := range rows {
		createPeer(t, db, row)
	}
	ids := []string{"online-dev", "offline-dev", "gone-dev", "dup-dev", "mixed-dev", "quar-dev", "missing-dev"}
	list, rawRows := callSimpleData(t, ids)
	// match_state and hbbs_online are selected only to classify presence;
	// they are internal projection columns, so every row must serialize them
	// at their zero value (or omit them). Only id, version and presence are
	// populated.
	for _, row := range rawRows {
		for field, zero := range map[string]any{"match_state": float64(0), "hbbs_online": false} {
			if got, ok := row[field]; ok && got != zero {
				t.Errorf("simpleData row %v exposes %s=%v, want %v", row["id"], field, got, zero)
			}
		}
	}
	find := func(id, version string) *presenceItem {
		for i := range list {
			if list[i].Id == id && list[i].Version == version {
				return &list[i]
			}
		}
		return nil
	}
	wantPresence := map[string]string{
		"v-online":            model.PeerPresenceOnline,
		"v-offline":           model.PeerPresenceOffline,
		"v-gone":              "",
		"v-dup-1":             "",
		"v-dup-2":             "",
		"v-mixed-matched":     model.PeerPresenceOnline,
		"v-mixed-quarantined": "",
		"v-quar":              "",
	}
	for version, want := range wantPresence {
		var item *presenceItem
		for i := range list {
			if list[i].Version == version {
				item = &list[i]
			}
		}
		if item == nil {
			t.Fatalf("version %q missing from simpleData rows %+v", version, list)
		}
		if item.Presence != want {
			t.Errorf("version %q presence = %q, want %q", version, item.Presence, want)
		}
	}
	if item := find("missing-dev", ""); item != nil {
		t.Fatalf("missing-dev unexpectedly returned: %+v", list)
	}
	if len(list) != len(rows) {
		t.Fatalf("simpleData rows = %d, want %d existing rows", len(list), len(rows))
	}

	// A snapshot older than the window classifies the sole matched row
	// unknown, never online or offline.
	setPresenceSnapshot(t, db, presenceTestNow-model.PeerPresenceWindowSeconds-1)
	stale, _ := callSimpleData(t, []string{"online-dev", "offline-dev", "gone-dev"})
	for _, item := range stale {
		want := model.PeerPresenceUnknown
		if item.Id == "gone-dev" {
			want = ""
		}
		if item.Presence != want {
			t.Errorf("stale %s presence = %q, want %q", item.Id, item.Presence, want)
		}
	}
}

// The version rows are one page of MaxBatchIDs, so an Id's matched rows can be
// split by the page boundary. Presence must follow the complete matched set:
// the row in the page carries none when its Id has a second matched row beyond
// it. The fixture is order-independent: 999 single-row Ids that precede the
// ambiguous Id in every scan order, then its two matched rows, so a 1000-row
// page always contains exactly one of them.
func TestSimpleDataPresenceNotInventedByPagination(t *testing.T) {
	db := setupPresenceAdminDB(t)
	guid := func(n int) *string {
		s := fmt.Sprintf("%032x", n)
		return &s
	}
	const before = 999
	rows := make([]model.Peer, 0, before+2)
	ids := make([]string, 0, before+1)
	for i := 0; i < before; i++ {
		id := fmt.Sprintf("a-%04d", i)
		ids = append(ids, id)
		rows = append(rows, model.Peer{
			Id: id, Version: "v-filler", MatchState: model.PeerMatchStateMatched,
			Guid: guid(i + 1), HbbsOnline: true,
		})
	}
	ids = append(ids, "zz-ambiguous")
	rows = append(rows,
		model.Peer{
			Id: "zz-ambiguous", Version: "v-amb-online", MatchState: model.PeerMatchStateMatched,
			Guid: guid(before + 1), HbbsOnline: true,
		},
		model.Peer{
			Id: "zz-ambiguous", Version: "v-amb-offline", MatchState: model.PeerMatchStateMatched,
			Guid: guid(before + 2),
		},
	)
	if err := db.CreateInBatches(&rows, 250).Error; err != nil {
		t.Fatalf("create page fixture: %v", err)
	}
	list, _ := callSimpleData(t, ids)
	ambiguous := 0
	for _, item := range list {
		if item.Id != "zz-ambiguous" {
			continue
		}
		ambiguous++
		if item.Presence != "" {
			t.Errorf("%s presence = %q, want none: its Id has two matched rows", item.Version, item.Presence)
		}
	}
	if ambiguous != 1 {
		t.Fatalf("page holds %d ambiguous rows, want exactly 1 (fixture no longer splits the Id)", ambiguous)
	}
}
