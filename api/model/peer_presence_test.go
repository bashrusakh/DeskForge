package model

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const presenceNow int64 = 1_700_000_000

func presenceTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "presence.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&Peer{}, &PresenceSnapshot{}); err != nil {
		t.Fatalf("migrate presence tables: %v", err)
	}
	return db
}

func TestPresenceSyncedAtSingleton(t *testing.T) {
	db := presenceTestDB(t)
	if got, err := PresenceSyncedAt(db); err != nil || got != 0 {
		t.Fatalf("PresenceSyncedAt without a snapshot = %d, %v; want 0, nil", got, err)
	}
	if err := db.Create(&PresenceSnapshot{Id: PresenceSnapshotID, SyncedAt: presenceNow}).Error; err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	if got, err := PresenceSyncedAt(db); err != nil || got != presenceNow {
		t.Fatalf("PresenceSyncedAt = %d, %v; want %d", got, err, presenceNow)
	}
}

func TestPeerPresenceAtBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		peer     Peer
		syncedAt int64
		want     string
	}{
		{"online from a fresh snapshot", Peer{HbbsOnline: true}, presenceNow, PeerPresenceOnline},
		{"offline from a fresh snapshot", Peer{}, presenceNow, PeerPresenceOffline},
		{
			"snapshot one second inside the window is fresh",
			Peer{HbbsOnline: true}, presenceNow - PeerPresenceWindowSeconds + 1, PeerPresenceOnline,
		},
		{
			"snapshot exactly one window old is unknown, even when online",
			Peer{HbbsOnline: true}, presenceNow - PeerPresenceWindowSeconds, PeerPresenceUnknown,
		},
		{
			"stale snapshot is unknown, never offline",
			Peer{}, presenceNow - PeerPresenceWindowSeconds - 1, PeerPresenceUnknown,
		},
		{"no snapshot", Peer{HbbsOnline: true}, 0, PeerPresenceUnknown},
		{
			"API heartbeat and inventory are not presence",
			Peer{LastOnlineTime: presenceNow, LastSysinfoAt: presenceNow}, 0, PeerPresenceUnknown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PeerPresenceAt(tc.peer, tc.syncedAt, presenceNow); got != tc.want {
				t.Fatalf("PeerPresenceAt(%+v, %d) = %q, want %q", tc.peer, tc.syncedAt, got, tc.want)
			}
		})
	}
}

// Every state scope must select exactly the rows the row contract classifies
// as that state: the list filters and the dashboard aggregates share them.
func TestPeerPresenceScopeMatchesTheRowContract(t *testing.T) {
	db := presenceTestDB(t)
	rows := []Peer{
		{Id: "online", HbbsOnline: true},
		{Id: "offline"},
		{Id: "api-only", LastOnlineTime: presenceNow, LastSysinfoAt: presenceNow},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("create row: %v", err)
		}
	}

	for _, syncedAt := range []int64{presenceNow, presenceNow - PeerPresenceWindowSeconds} {
		seen := map[string]int{}
		for _, state := range []string{PeerPresenceOnline, PeerPresenceOffline, PeerPresenceUnknown} {
			var ids []uint
			if err := db.Model(&Peer{}).
				Scopes(PeerPresenceScope(state, syncedAt, presenceNow)).
				Order("row_id ASC").
				Pluck("row_id", &ids).Error; err != nil {
				t.Fatalf("%s scope: %v", state, err)
			}
			var want []uint
			for _, row := range rows {
				if PeerPresenceAt(row, syncedAt, presenceNow) == state {
					want = append(want, row.RowId)
				}
			}
			if len(ids) != len(want) {
				t.Fatalf("snapshot %d: %s scope rows = %v, want %v", syncedAt, state, ids, want)
			}
			for i := range want {
				if ids[i] != want[i] {
					t.Fatalf("snapshot %d: %s scope rows = %v, want %v", syncedAt, state, ids, want)
				}
			}
			seen[state] = len(ids)
		}
		if seen[PeerPresenceOnline]+seen[PeerPresenceOffline]+seen[PeerPresenceUnknown] != len(rows) {
			t.Fatalf("snapshot %d: states do not partition the rows: %v", syncedAt, seen)
		}
	}
}

// The aggregate is one statement and partitions the catalog exactly like the
// list filters, so a sync commit cannot land between four independent counts.
func TestCountPeerPresenceMatchesTheListFiltersInOneQuery(t *testing.T) {
	db := presenceTestDB(t)
	matched := []Peer{
		{Id: "online", MatchState: PeerMatchStateMatched, HbbsOnline: true},
		{Id: "offline", MatchState: PeerMatchStateMatched},
		{Id: "offline-2", MatchState: PeerMatchStateMatched},
	}
	for i := range matched {
		if err := db.Create(&matched[i]).Error; err != nil {
			t.Fatalf("create row: %v", err)
		}
	}
	// Non-catalog rows are outside every count.
	if err := db.Create(&Peer{Id: "quarantined", MatchState: PeerMatchStateQuarantined, HbbsOnline: true}).Error; err != nil {
		t.Fatalf("create quarantined row: %v", err)
	}

	queries := 0
	if err := db.Callback().Row().Before("gorm:row").Register("test:count_presence_queries", func(tx *gorm.DB) {
		queries++
	}); err != nil {
		t.Fatalf("register query counter: %v", err)
	}

	for _, syncedAt := range []int64{presenceNow, presenceNow - PeerPresenceWindowSeconds} {
		queries = 0
		counts, err := CountPeerPresence(db, syncedAt, presenceNow)
		if err != nil {
			t.Fatalf("aggregate: %v", err)
		}
		if queries != 1 {
			t.Fatalf("CountPeerPresence ran %d queries, want one aggregate statement", queries)
		}
		if counts.Total != int64(len(matched)) ||
			counts.Total != counts.Online+counts.Offline+counts.Unknown {
			t.Fatalf("snapshot %d: aggregate %+v is not a partition of %d", syncedAt, counts, len(matched))
		}
		for state, want := range map[string]int64{
			PeerPresenceOnline:  counts.Online,
			PeerPresenceOffline: counts.Offline,
			PeerPresenceUnknown: counts.Unknown,
		} {
			var listTotal int64
			if err := db.Model(&Peer{}).
				Scopes(PeerCatalogScope(), PeerPresenceScope(state, syncedAt, presenceNow)).
				Count(&listTotal).Error; err != nil {
				t.Fatalf("list filter %s: %v", state, err)
			}
			if listTotal != want {
				t.Fatalf("snapshot %d: %s list total = %d, aggregate = %d", syncedAt, state, listTotal, want)
			}
		}
	}
}

func TestPeerCatalogScopeExcludesNonCatalogRows(t *testing.T) {
	db := presenceTestDB(t)
	matchedGuid := "abababababababababababababababab"
	goneGuid := "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
	for _, row := range []Peer{
		{Id: "matched", MatchState: PeerMatchStateMatched, Guid: &matchedGuid},
		{Id: "quarantined", MatchState: PeerMatchStateQuarantined, QuarantineReason: "unregistered"},
		{Id: "unreconciled", MatchState: PeerMatchStateUnreconciled},
		{Id: "gone", MatchState: PeerMatchStateRegistrationGone, Guid: &goneGuid},
	} {
		if err := db.Create(&row).Error; err != nil {
			t.Fatalf("create row: %v", err)
		}
	}
	var ids []string
	if err := db.Model(&Peer{}).
		Scopes(PeerCatalogScope()).
		Order("row_id ASC").
		Pluck("id", &ids).Error; err != nil {
		t.Fatalf("catalog scope: %v", err)
	}
	if len(ids) != 1 || ids[0] != "matched" {
		t.Fatalf("catalog rows = %v, want only the matched registration", ids)
	}
}

// A status is known only when both the marker and its confirmation instant
// exist: NULL and a zero instant are both unknown, never enabled.
func TestPeerHbbsStatusKnown(t *testing.T) {
	enabled, disabled := 0, 1
	for _, test := range []struct {
		name string
		peer Peer
		want bool
	}{
		{"never projected", Peer{}, false},
		{"marker without instant", Peer{HbbsStatus: &enabled}, false},
		{"instant without marker", Peer{HbbsStatusAt: presenceNow}, false},
		{"enabled", Peer{HbbsStatus: &enabled, HbbsStatusAt: presenceNow}, true},
		{"disabled", Peer{HbbsStatus: &disabled, HbbsStatusAt: presenceNow}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.peer.HbbsStatusKnown(); got != test.want {
				t.Fatalf("HbbsStatusKnown() = %v, want %v", got, test.want)
			}
		})
	}
}
