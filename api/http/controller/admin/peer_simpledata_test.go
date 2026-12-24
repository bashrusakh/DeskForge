package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/model"
)

func simpleDataRecorder(t *testing.T, caller *model.User, ids []string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"ids": ids})
	if err != nil {
		t.Fatalf("marshal simpleData ids: %v", err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/admin/peer/simpleData", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if caller != nil {
		c.Set("curUser", caller)
	}
	(&Peer{}).SimpleData(c)
	return w
}

func callSimpleData(t *testing.T, ids []string) ([]presenceItem, []map[string]any) {
	t.Helper()
	w := simpleDataRecorder(t, peerCaller(1, model.RoleOperator), ids)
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

type simpleDataScopeEnvelope struct {
	Code int `json:"code"`
	Data struct {
		List     json.RawMessage `json:"list"`
		Page     int64           `json:"page"`
		PageSize int64           `json:"page_size"`
		Total    int64           `json:"total"`
	} `json:"data"`
}

// TestSimpleDataRoleScope pins the caller boundary: admin and operator callers
// keep arbitrary lookups; every other role only receives ids in its own
// address-book rows, ignoring foreign or unowned ids and returning an empty
// list for a missing caller or an all-filtered request.
func TestSimpleDataRoleScope(t *testing.T) {
	const ownerID uint = 7
	adminCaller := peerCaller(1, model.RoleAdmin)
	operator := peerCaller(2, model.RoleOperator)
	selfService := peerCaller(ownerID, model.RoleSelfService)
	auditor := peerCaller(ownerID, model.RoleAuditor)
	unknownRole := peerCaller(ownerID, model.Role("legacy-role"))
	seed := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		guid := func(n int) *string {
			s := fmt.Sprintf("%032x", n)
			return &s
		}
		for _, peer := range []model.Peer{
			{Id: "owned-online", Version: "v-owned-online", MatchState: model.PeerMatchStateMatched, Guid: guid(1), HbbsOnline: true},
			{Id: "owned-gone", Version: "v-owned-gone", MatchState: model.PeerMatchStateRegistrationGone, Guid: guid(2)},
			{Id: "owned-dup", Version: "v-dup-1", MatchState: model.PeerMatchStateMatched, Guid: guid(3), HbbsOnline: true},
			{Id: "owned-dup", Version: "v-dup-2", MatchState: model.PeerMatchStateMatched, Guid: guid(4)},
			{Id: "foreign-only", Version: "v-foreign", MatchState: model.PeerMatchStateMatched, Guid: guid(5), HbbsOnline: true},
			{Id: "unowned", Version: "v-unowned", MatchState: model.PeerMatchStateMatched, Guid: guid(6)},
		} {
			createPeer(t, db, peer)
		}
		for _, book := range []model.AddressBook{
			{Id: "owned-online", UserId: 0, CollectionId: 0},
			{Id: "owned-online", UserId: ownerID, CollectionId: 0},
			{Id: "owned-online", UserId: ownerID, CollectionId: 5},
			{Id: "owned-gone", UserId: ownerID},
			{Id: "owned-dup", UserId: ownerID},
			{Id: "owned-missing-peer", UserId: ownerID},
			{Id: "foreign-only", UserId: ownerID + 1},
		} {
			if err := db.Create(&book).Error; err != nil {
				t.Fatalf("create address book %s: %v", book.Id, err)
			}
		}
	}
	requested := []string{
		"owned-online", "foreign-only", "owned-gone", "unowned",
		"owned-dup", "owned-missing-peer", "owned-online",
	}
	allVersions := []string{"v-owned-online", "v-owned-gone", "v-dup-1", "v-dup-2", "v-foreign", "v-unowned"}
	ownVersions := []string{"v-owned-online", "v-owned-gone", "v-dup-1", "v-dup-2"}
	presence := map[string]string{
		"v-owned-online": model.PeerPresenceOnline,
		"v-owned-gone":   "",
		"v-dup-1":        "",
		"v-dup-2":        "",
		"v-foreign":      model.PeerPresenceOnline,
		"v-unowned":      model.PeerPresenceOffline,
	}
	cases := []struct {
		name      string
		caller    *model.User
		ids       []string
		dropBooks bool
		want      []string
	}{
		{"admin is unrestricted without address book lookup", adminCaller, requested, true, allVersions},
		{"operator is unrestricted without address book lookup", operator, requested, true, allVersions},
		{"self-service is limited to own address book ids", selfService, requested, false, ownVersions},
		{"auditor is limited to own address book ids", auditor, requested, false, ownVersions},
		{"unknown role is limited to own address book ids", unknownRole, requested, false, ownVersions},
		{"missing caller fails closed with no allowed ids", nil, requested, false, nil},
		{"empty after ownership filter is an empty success", selfService, []string{"foreign-only", "unowned", "missing"}, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := setupPresenceAdminDB(t)
			seed(t, db)
			if tc.dropBooks {
				if err := db.Migrator().DropTable(&model.AddressBook{}); err != nil {
					t.Fatalf("drop address books: %v", err)
				}
			}
			w := simpleDataRecorder(t, tc.caller, tc.ids)
			var env simpleDataScopeEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || w.Code != http.StatusOK || env.Code != 0 {
				t.Fatalf("simpleData failed: HTTP %d body %s (%v)", w.Code, w.Body.String(), err)
			}
			if env.Data.Page != 1 || env.Data.PageSize != int64(admin.MaxBatchIDs) || env.Data.Total != int64(len(tc.want)) {
				t.Fatalf("pagination = page %d size %d total %d, want 1/%d/%d",
					env.Data.Page, env.Data.PageSize, env.Data.Total, admin.MaxBatchIDs, len(tc.want))
			}
			if len(tc.want) == 0 {
				if string(bytes.TrimSpace(env.Data.List)) != "[]" {
					t.Fatalf("empty list JSON = %s, want []", env.Data.List)
				}
				return
			}
			var items []presenceItem
			var rawRows []map[string]any
			if err := json.Unmarshal(env.Data.List, &items); err != nil {
				t.Fatalf("decode simpleData list: %v", err)
			}
			if err := json.Unmarshal(env.Data.List, &rawRows); err != nil {
				t.Fatalf("decode raw simpleData rows: %v", err)
			}
			seen := make(map[string]int, len(items))
			for _, item := range items {
				seen[item.Version]++
				want, ok := presence[item.Version]
				if !ok || item.Presence != want {
					t.Errorf("row %s presence = %q, want %q", item.Version, item.Presence, want)
				}
			}
			if len(items) != len(tc.want) {
				t.Fatalf("rows = %+v, want versions %v", items, tc.want)
			}
			for _, want := range tc.want {
				if seen[want] != 1 {
					t.Errorf("version %q returned %d times, want once", want, seen[want])
				}
			}
			for _, row := range rawRows {
				for field, zero := range map[string]any{"match_state": float64(0), "hbbs_online": false} {
					if got, ok := row[field]; ok && got != zero {
						t.Errorf("simpleData row %v exposes %s=%v, want %v", row["id"], field, got, zero)
					}
				}
			}
		})
	}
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
