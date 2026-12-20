package service

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// heartbeatObservation builds a valid observation for a seed-derived UUID.
func heartbeatObservation(seed byte, observed int64) HeartbeatObservation {
	return HeartbeatObservation{
		Uuid:     projectionHexUuid(seed),
		Ip:       "192.0.2.1",
		Observed: observed,
	}
}

// heartbeatPeer seeds one catalog row whose stored UUID is the client base64
// form of seed.
func heartbeatPeer(t *testing.T, db *gorm.DB, id string, seed byte, lastOnline int64) model.Peer {
	t.Helper()
	guid := projectionGuid(seed)
	peer := model.Peer{
		Id: id, Uuid: projectionBase64Uuid(seed), Guid: &guid,
		MatchState:     model.PeerMatchStateMatched,
		LastOnlineTime: lastOnline,
	}
	mustCreatePeer(t, db, &peer)
	return peer
}

// useHeartbeatDB installs db as the process database for the test.
func useHeartbeatDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
}

func TestObserveHeartbeatValidatesAndCoalesces(t *testing.T) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	ps := &PeerService{Heartbeats: plane}
	if err := ps.ObserveHeartbeat("100", projectionBase64Uuid(1), "192.0.2.1", 1000); err != nil {
		t.Fatalf("valid heartbeat: %v", err)
	}
	if err := ps.ObserveHeartbeat("100", projectionBase64Uuid(1), "192.0.2.2", 1010); err != nil {
		t.Fatalf("update heartbeat: %v", err)
	}
	if err := ps.ObserveHeartbeat("100", projectionBase64Uuid(1), "192.0.2.3", 1005); err != nil {
		t.Fatalf("older heartbeat: %v", err)
	}
	if err := ps.ObserveHeartbeat("bad id", projectionBase64Uuid(1), "192.0.2.1", 1000); !errors.Is(err, ErrPeerClaimInvalid) {
		t.Fatalf("invalid id error = %v, want ErrPeerClaimInvalid", err)
	}
	if err := ps.ObserveHeartbeat("101", "!!!", "192.0.2.1", 1000); !errors.Is(err, ErrPeerClaimInvalid) {
		t.Fatalf("invalid uuid error = %v, want ErrPeerClaimInvalid", err)
	}
	observation, ok := plane.Lookup("100")
	if !ok {
		t.Fatal("valid claim was not recorded")
	}
	if observation.Uuid != projectionHexUuid(1) || observation.Ip != "192.0.2.2" ||
		observation.Observed != 1010 {
		t.Fatalf("observation = %+v, want the newest claim", observation)
	}
	if _, ok := plane.Lookup("101"); ok {
		t.Fatal("invalid claim was recorded")
	}
}

// A full shard evicts only an expired oldest entry; with fresh entries the
// observation is dropped, and the plane never grows past its cap.
func TestHeartbeatPlaneCapEvictsExpiredAndDropsFresh(t *testing.T) {
	now := int64(1000)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{
		Shards:   1,
		Capacity: 2,
		TTL:      10 * time.Second,
		Now:      func() time.Time { return time.Unix(now, 0) },
	})
	if !plane.Record("a", heartbeatObservation(1, 1000)) ||
		!plane.Record("b", heartbeatObservation(1, 1000)) {
		t.Fatal("fill up to the cap failed")
	}
	if plane.Record("c", heartbeatObservation(1, 1000)) {
		t.Fatal("fresh overflow observation was stored")
	}
	if got := plane.Dropped(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
	}
	if got := plane.Len(); got != 2 {
		t.Fatalf("len = %d, want 2", got)
	}
	now = 1015
	if !plane.Record("c", heartbeatObservation(1, 1015)) {
		t.Fatal("expired entry was not evicted")
	}
	if _, ok := plane.Lookup("a"); ok {
		t.Fatal("expired entry a survived")
	}
	observation, ok := plane.Lookup("c")
	if !ok || observation.Observed != 1015 {
		t.Fatalf("lookup c = %+v, %v; want the new observation", observation, ok)
	}
}

// With fewer capacity slots than shards, the plane must still never hold more
// than Capacity observations: the shard count is clamped to the capacity.
func TestHeartbeatPlaneTotalCapacityWhenBelowShardCount(t *testing.T) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{
		Shards:   16,
		Capacity: 2,
		TTL:      time.Minute,
		Now:      func() time.Time { return time.Unix(1000, 0) },
	})
	for i := 0; i < 32; i++ {
		plane.Record(fmt.Sprintf("peer-%d", i), heartbeatObservation(1, 1000))
		if got := plane.Len(); got > 2 {
			t.Fatalf("after %d records the plane holds %d, want at most 2", i+1, got)
		}
	}
	if got := plane.Len(); got != 2 {
		t.Fatalf("len = %d, want 2", got)
	}
	if got := plane.Dropped(); got != 30 {
		t.Fatalf("dropped = %d, want 30", got)
	}
}

// A continuously refreshed oldest entry keeps its queue position; eviction must
// still find expired entries behind it within the bounded scan window.
func TestHeartbeatPlaneEvictsBehindRefreshedHead(t *testing.T) {
	now := int64(1000)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{
		Shards:   1,
		Capacity: 2,
		TTL:      10 * time.Second,
		Now:      func() time.Time { return time.Unix(now, 0) },
	})
	if !plane.Record("hot", heartbeatObservation(1, 1000)) ||
		!plane.Record("cold", heartbeatObservation(2, 1000)) {
		t.Fatal("fill up to the cap failed")
	}
	now = 1010
	if !plane.Record("hot", heartbeatObservation(1, 1010)) {
		t.Fatal("refreshing the head failed")
	}
	now = 1015 // hot is fresh (1010), cold is expired (1000)
	if !plane.Record("new", heartbeatObservation(3, 1015)) {
		t.Fatal("expired entry behind a refreshed head was not evicted")
	}
	if _, ok := plane.Lookup("cold"); ok {
		t.Fatal("expired entry cold survived")
	}
	if hot, ok := plane.Lookup("hot"); !ok || hot.Observed != 1010 {
		t.Fatalf("hot = %+v, %v; want the refreshed observation", hot, ok)
	}
	if fresh, ok := plane.Lookup("new"); !ok || fresh.Observed != 1015 {
		t.Fatalf("new = %+v, %v; want the new observation", fresh, ok)
	}
}

// Recording and looking up run concurrently: each shard is locked for both, so
// no observation is lost and every looked-up value is the one recorded.
func TestHeartbeatPlaneConcurrentRecordAndLookup(t *testing.T) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{Shards: 4, Capacity: 16384})
	const producers, perProducer = 8, 200
	ids := make([]string, 0, producers*perProducer)
	for p := 0; p < producers; p++ {
		for i := 0; i < perProducer; i++ {
			ids = append(ids, fmt.Sprintf("peer-%d-%d", p, i))
		}
	}
	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				plane.Record(
					fmt.Sprintf("peer-%d-%d", p, i),
					heartbeatObservation(byte(p), int64(i)),
				)
			}
		}(p)
	}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for round := 0; round < 20; round++ {
			for _, id := range ids {
				plane.Lookup(id)
			}
		}
	}()
	wg.Wait()
	<-readerDone
	if got := plane.Dropped(); got != 0 {
		t.Fatalf("dropped = %d, want 0", got)
	}
	if got := plane.Len(); got != producers*perProducer {
		t.Fatalf("len = %d, want %d", got, producers*perProducer)
	}
	for p := 0; p < producers; p++ {
		for i := 0; i < perProducer; i++ {
			id := fmt.Sprintf("peer-%d-%d", p, i)
			observation, ok := plane.Lookup(id)
			if !ok || observation != heartbeatObservation(byte(p), int64(i)) {
				t.Fatalf("lookup %s = %+v, %v; want the recorded observation", id, observation, ok)
			}
		}
	}
}

// Concurrent refreshes of the same ids never regress: after all producers
// finish, each id holds the newest observed second any producer recorded.
func TestHeartbeatPlaneConcurrentRefreshKeepsNewest(t *testing.T) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{Shards: 4, Capacity: 64})
	const ids, producers, rounds = 8, 8, 200
	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for round := 0; round < rounds; round++ {
				plane.Record(fmt.Sprintf("peer-%d", (p+round)%ids), heartbeatObservation(1, int64(round)))
			}
		}(p)
	}
	wg.Wait()
	if got := plane.Len(); got != ids {
		t.Fatalf("len = %d, want %d", got, ids)
	}
	for i := 0; i < ids; i++ {
		id := fmt.Sprintf("peer-%d", i)
		observation, ok := plane.Lookup(id)
		if !ok || observation.Observed != rounds-1 {
			t.Fatalf("%s observed = %d, %v; want the newest %d", id, observation.Observed, ok, rounds-1)
		}
	}
}

// Memory is authoritative for the live diagnostic: a matching plane entry
// replaces the persisted time and address.
func TestOverlayHeartbeatPresencePrefersMemory(t *testing.T) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	ps := &PeerService{Heartbeats: plane}
	peer := &model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(1),
		LastOnlineTime: 100, LastOnlineIp: "198.51.100.1",
	}
	plane.Record("100", heartbeatObservation(1, 200))
	if !ps.OverlayHeartbeatPresence(peer) {
		t.Fatal("matching observation was not overlaid")
	}
	if peer.LastOnlineTime != 200 || peer.LastOnlineIp != "192.0.2.1" {
		t.Fatalf("overlaid peer = %+v, want the live observation", peer)
	}
}

// A UUID mismatch or a missing entry keeps the persisted history: the plane is
// never allowed to attribute another device's observation to a row.
func TestOverlayHeartbeatPresenceKeepsPersistedValue(t *testing.T) {
	cases := []struct {
		name    string
		rowUuid string
		setup   func(plane *HeartbeatPlane)
	}{
		{"uuid mismatch", projectionBase64Uuid(1), func(plane *HeartbeatPlane) {
			plane.Record("100", heartbeatObservation(2, 200))
		}},
		{"no entry", projectionBase64Uuid(1), func(*HeartbeatPlane) {}},
		{"plane older", projectionBase64Uuid(1), func(plane *HeartbeatPlane) {
			plane.Record("100", heartbeatObservation(1, 50))
		}},
		{"plane equal", projectionBase64Uuid(1), func(plane *HeartbeatPlane) {
			plane.Record("100", heartbeatObservation(1, 100))
		}},
		{"undecodable row uuid", "!!!", func(plane *HeartbeatPlane) {
			plane.Record("100", heartbeatObservation(1, 200))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
			ps := &PeerService{Heartbeats: plane}
			tc.setup(plane)
			row := model.Peer{
				Id: "100", Uuid: tc.rowUuid,
				LastOnlineTime: 100, LastOnlineIp: "198.51.100.1",
			}
			if ps.OverlayHeartbeatPresence(&row) {
				t.Fatalf("overlaid without a matching identity: %+v", row)
			}
			if row.LastOnlineTime != 100 || row.LastOnlineIp != "198.51.100.1" {
				t.Fatalf("persisted value changed: %+v", row)
			}
		})
	}
}

// An entry evicted under capacity pressure is gone from the live view, so the
// row falls back to its persisted history.
func TestOverlayHeartbeatPresenceKeepsPersistedValueWhenEvicted(t *testing.T) {
	now := int64(1000)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{
		Shards: 1, Capacity: 1, TTL: 10 * time.Second,
		Now: func() time.Time { return time.Unix(now, 0) },
	})
	ps := &PeerService{Heartbeats: plane}
	plane.Record("100", heartbeatObservation(1, 1000))
	now = 1015
	if !plane.Record("101", heartbeatObservation(2, 1015)) {
		t.Fatal("expired entry was not evicted")
	}
	peer := &model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(1),
		LastOnlineTime: 100, LastOnlineIp: "198.51.100.1",
	}
	if ps.OverlayHeartbeatPresence(peer) {
		t.Fatal("evicted observation was overlaid")
	}
	if peer.LastOnlineTime != 100 || peer.LastOnlineIp != "198.51.100.1" {
		t.Fatalf("persisted value changed: %+v", peer)
	}
}

// The lazy detail write is a single guarded statement: identity must still
// match, the value must be newer, and the stored second must be a persist
// window old, so one device is written at most once per minute.
func TestPersistHeartbeatPresenceWritesOncePerWindow(t *testing.T) {
	db := newPeerProjectionDB(t)
	useHeartbeatDB(t, db)
	peer := heartbeatPeer(t, db, "100", 0x45, 1000)
	if err := db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).Updates(map[string]any{
		"alias": "office", "note": "kept note", "hbbs_status": 1, "hbbs_status_at": 55,
	}).Error; err != nil {
		t.Fatalf("seed metadata: %v", err)
	}
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	ps := &PeerService{Heartbeats: plane}
	for _, tc := range []struct {
		observed int64
		stored   int64
	}{
		{1059, 1000}, // 59 s newer: inside the persist window
		{1060, 1060}, // 60 s newer: the boundary persists
		{1061, 1060}, // never regresses to a value inside the window
		{1119, 1060}, // 59 s after the stored value
		{1120, 1120}, // 60 s after the stored value
	} {
		plane.Record("100", heartbeatObservation(0x45, tc.observed))
		view := loadPeer(t, db, peer.RowId)
		if !ps.OverlayHeartbeatPresence(&view) {
			t.Fatalf("observed %d: overlay missed", tc.observed)
		}
		if err := ps.PersistHeartbeatPresence(&view); err != nil {
			t.Fatalf("observed %d: persist: %v", tc.observed, err)
		}
		if saved := loadPeer(t, db, peer.RowId); saved.LastOnlineTime != tc.stored {
			t.Fatalf("observed %d: last_online_time = %d, want %d", tc.observed, saved.LastOnlineTime, tc.stored)
		}
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.LastOnlineIp != "192.0.2.1" || saved.Alias != "office" || saved.Note != "kept note" ||
		saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt != 55 {
		t.Fatalf("lazy persist changed another column: %+v", saved)
	}
}

// The identity and monotonic guards are part of the statement, so a stale view
// or a concurrently rewritten row is never written.
func TestPersistHeartbeatPresenceGuardsIdentityAndTime(t *testing.T) {
	db := newPeerProjectionDB(t)
	useHeartbeatDB(t, db)
	peer := heartbeatPeer(t, db, "100", 0x46, 1000)
	ps := &PeerService{Heartbeats: NewHeartbeatPlane(HeartbeatPlaneConfig{})}
	cases := []struct {
		name   string
		mutate func(*model.Peer)
	}{
		{"row id", func(view *model.Peer) { view.RowId++ }},
		{"uuid", func(view *model.Peer) { view.Uuid = projectionBase64Uuid(0x47) }},
		{"guid", func(view *model.Peer) { guid := projectionGuid(0x47); view.Guid = &guid }},
		{"nil guid", func(view *model.Peer) { view.Guid = nil }},
		{"monotonic", func(view *model.Peer) { view.LastOnlineTime = 999 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := loadPeer(t, db, peer.RowId)
			view.LastOnlineTime = 1200
			view.LastOnlineIp = "192.0.2.9"
			tc.mutate(&view)
			if err := ps.PersistHeartbeatPresence(&view); err != nil {
				t.Fatalf("persist: %v", err)
			}
			if saved := loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 1000 {
				t.Fatalf("guarded row was written: %+v", saved)
			}
		})
	}
	// The same view without a violated guard is written.
	view := loadPeer(t, db, peer.RowId)
	view.LastOnlineTime = 1200
	view.LastOnlineIp = "192.0.2.9"
	if err := ps.PersistHeartbeatPresence(&view); err != nil {
		t.Fatalf("persist: %v", err)
	}
	if saved := loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 1200 || saved.LastOnlineIp != "192.0.2.9" {
		t.Fatalf("eligible row not written: %+v", saved)
	}
}

// Lazy persistence is an update of an existing row: an unknown row id matches
// nothing and is never inserted.
func TestPersistHeartbeatPresenceNeverInserts(t *testing.T) {
	db := newPeerProjectionDB(t)
	useHeartbeatDB(t, db)
	existing := heartbeatPeer(t, db, "100", 0x52, 100)
	guid := projectionGuid(0x53)
	missing := &model.Peer{
		RowId: 9999, Id: "404", Uuid: projectionBase64Uuid(0x53), Guid: &guid,
		LastOnlineTime: 200, LastOnlineIp: "192.0.2.1",
	}
	ps := &PeerService{Heartbeats: NewHeartbeatPlane(HeartbeatPlaneConfig{})}
	if err := ps.PersistHeartbeatPresence(missing); err != nil {
		t.Fatalf("persist missing row: %v", err)
	}
	var count int64
	if err := db.Model(&model.Peer{}).Count(&count).Error; err != nil {
		t.Fatalf("count peers: %v", err)
	}
	if count != 1 {
		t.Fatalf("peer count = %d, want the one existing row", count)
	}
	if saved := loadPeer(t, db, existing.RowId); saved.LastOnlineTime != 100 {
		t.Fatalf("existing row changed: %+v", saved)
	}
}

// The overlay is the per-row read added to every admin list response: it must
// cost one shard lock plus a UUID normalization and never touch the database.
func BenchmarkOverlayHeartbeatPresence(b *testing.B) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	plane.Record("peer-0001", heartbeatObservation(1, 1000))
	ps := &PeerService{Heartbeats: plane}
	peer := &model.Peer{Id: "peer-0001", Uuid: projectionBase64Uuid(1)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !ps.OverlayHeartbeatPresence(peer) {
			b.Fatal("overlay missed")
		}
	}
}

func BenchmarkHeartbeatPlaneRecord(b *testing.B) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	ids := make([]string, 1024)
	for i := range ids {
		ids[i] = fmt.Sprintf("peer-%04d", i)
	}
	observation := heartbeatObservation(1, 1000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !plane.Record(ids[i%len(ids)], observation) {
			b.Fatal("unexpected drop")
		}
	}
}

func BenchmarkObserveHeartbeat(b *testing.B) {
	ps := &PeerService{Heartbeats: NewHeartbeatPlane(HeartbeatPlaneConfig{})}
	ids := make([]string, 1024)
	for i := range ids {
		ids[i] = fmt.Sprintf("peer-%04d", i)
	}
	uuid := projectionBase64Uuid(1)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := ps.ObserveHeartbeat(ids[i%len(ids)], uuid, "192.0.2.1", int64(1000+i)); err != nil {
			b.Fatal(err)
		}
	}
}
