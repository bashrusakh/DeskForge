package service

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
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
	drained := plane.Drain()
	if len(drained) != 1 {
		t.Fatalf("drained %d observations, want 1", len(drained))
	}
	observation := drained["100"]
	if observation.Uuid != projectionHexUuid(1) || observation.Ip != "192.0.2.2" ||
		observation.Observed != 1010 {
		t.Fatalf("observation = %+v, want the newest claim", observation)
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
	drained := plane.Drain()
	if _, kept := drained["a"]; kept {
		t.Fatal("expired entry a survived")
	}
	if len(drained) != 2 || drained["c"].Observed != 1015 {
		t.Fatalf("drained = %+v, want b and the new c", drained)
	}
}

// Recording and draining run concurrently: Drain swaps each shard under its
// lock, so no observation is lost or duplicated.
func TestHeartbeatPlaneConcurrentRecordAndDrain(t *testing.T) {
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{Shards: 4, Capacity: 4096})
	const producers, perProducer = 8, 200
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
	collected := map[string]HeartbeatObservation{}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for i := 0; i < 100; i++ {
			for id, observation := range plane.Drain() {
				collected[id] = observation
			}
		}
	}()
	wg.Wait()
	<-drained
	for id, observation := range plane.Drain() {
		collected[id] = observation
	}
	if got := plane.Dropped(); got != 0 {
		t.Fatalf("dropped = %d, want 0", got)
	}
	if len(collected) != producers*perProducer {
		t.Fatalf("collected %d observations, want %d", len(collected), producers*perProducer)
	}
}

func TestHeartbeatWriterWritesOnlyPresenceColumns(t *testing.T) {
	db := newPeerProjectionDB(t)
	guid := projectionGuid(0x41)
	status := 1
	peer := model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(41), Guid: &guid,
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		Alias: "office", Note: "kept note", GroupId: 4, UserId: 8,
		Hostname: "host", LastOnlineTime: 100, LastOnlineIp: "192.0.2.1",
		LastSysinfoAt: 33, HbbsOnline: true, LastHbbsSeen: 77,
		HbbsStatus: &status, HbbsStatusAt: 55,
	}
	mustCreatePeer(t, db, &peer)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db})
	plane.Record("100", heartbeatObservation(41, 200))

	result := writer.Flush()
	if result.Observations != 1 || result.Written != 1 || result.Skipped != 0 {
		t.Fatalf("flush result = %+v, want one written", result)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.LastOnlineTime != 200 || saved.LastOnlineIp != "192.0.2.1" {
		t.Fatalf("presence not written: %+v", saved)
	}
	if saved.Id != peer.Id || saved.Uuid != peer.Uuid || saved.Guid == nil || *saved.Guid != guid ||
		saved.MatchState != peer.MatchState || saved.AssignmentState != peer.AssignmentState ||
		saved.Alias != peer.Alias || saved.Note != peer.Note || saved.GroupId != peer.GroupId ||
		saved.UserId != peer.UserId || saved.Hostname != peer.Hostname ||
		saved.LastSysinfoAt != peer.LastSysinfoAt || saved.HbbsOnline != peer.HbbsOnline ||
		saved.LastHbbsSeen != peer.LastHbbsSeen || saved.HbbsStatus == nil ||
		*saved.HbbsStatus != status || saved.HbbsStatusAt != peer.HbbsStatusAt {
		t.Fatalf("heartbeat wrote a non-presence column: %+v", saved)
	}
}

func TestHeartbeatWriterSkipsUnknownAndMismatchedIdentity(t *testing.T) {
	db := newPeerProjectionDB(t)
	matched := heartbeatPeer(t, db, "100", 0x42, 10)
	// A quarantined row has no established HBBS identity (NULL guid).
	quarantined := model.Peer{Id: "200", Uuid: projectionBase64Uuid(43)}
	mustCreatePeer(t, db, &quarantined)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db})
	plane.Record("100", heartbeatObservation(44, 200)) // UUID mismatch
	plane.Record("200", heartbeatObservation(43, 200)) // NULL guid
	plane.Record("404", heartbeatObservation(42, 200)) // unknown id

	result := writer.Flush()
	if result.Written != 0 || result.Skipped != 3 {
		t.Fatalf("flush result = %+v, want three skipped", result)
	}
	if saved := loadPeer(t, db, matched.RowId); saved.LastOnlineTime != 10 || saved.LastOnlineIp != "" {
		t.Fatalf("mismatch wrote: %+v", saved)
	}
	if saved := loadPeer(t, db, quarantined.RowId); saved.LastOnlineTime != 0 {
		t.Fatalf("quarantined row wrote: %+v", saved)
	}
	if count := countPeers(t, db); count != 2 {
		t.Fatalf("peer count = %d, want no row created", count)
	}
}

// The conditional update is the monotonic guard: an observed second that is
// not newer than the stored one writes nothing.
func TestHeartbeatWriterMonotonicGuard(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := heartbeatPeer(t, db, "100", 0x45, 1000)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db})
	for _, observed := range []int64{1000, 999} {
		plane.Record("100", heartbeatObservation(0x45, observed))
		result := writer.Flush()
		if result.Written != 0 || result.Skipped != 1 {
			t.Fatalf("observed %d: flush result = %+v, want one skipped", observed, result)
		}
	}
	if saved := loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 1000 {
		t.Fatalf("guard regressed the row: %+v", saved)
	}
	plane.Record("100", heartbeatObservation(0x45, 1001))
	if result := writer.Flush(); result.Written != 1 {
		t.Fatalf("newer observation not written: %+v", result)
	}
	if saved := loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 1001 {
		t.Fatalf("newer observation not stored: %+v", saved)
	}
}

// One flush splits into batches of at most BatchSize ids, one projection read
// per batch.
func TestHeartbeatWriterSplitsBatches(t *testing.T) {
	db := newPeerProjectionDB(t)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db, BatchSize: 2})
	const devices = 5
	for i := 0; i < devices; i++ {
		heartbeatPeer(t, db, fmt.Sprintf("%d", 300+i), byte(0x50+i), 0)
		plane.Record(fmt.Sprintf("%d", 300+i), heartbeatObservation(byte(0x50+i), 200))
	}
	queries := 0
	if err := db.Callback().Query().Before("gorm:query").Register("test:heartbeat_batch_queries", func(*gorm.DB) {
		queries++
	}); err != nil {
		t.Fatalf("register query counter: %v", err)
	}

	result := writer.Flush()
	if result.Written != devices {
		t.Fatalf("flush result = %+v, want %d written", result, devices)
	}
	if queries != 3 {
		t.Fatalf("projection queries = %d, want 3 batches of at most 2", queries)
	}
}

// A failing store keeps the observations for retry, and a bounded number of
// failures drops them instead of growing buffered work.
func TestHeartbeatWriterRetriesThenDrops(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := heartbeatPeer(t, db, "100", 0x46, 0)
	failing := true
	if err := db.Callback().Update().Before("gorm:update").Register("test:heartbeat_failing_updates", func(tx *gorm.DB) {
		if failing {
			tx.AddError(errors.New("database is locked"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{
		Plane: plane, DB: db, MaxAttempts: 3,
	})
	plane.Record("100", heartbeatObservation(0x46, 200))
	for attempt := 1; attempt <= 2; attempt++ {
		result := writer.Flush()
		if result.Retried != 1 || plane.Len() != 1 {
			t.Fatalf("attempt %d: result = %+v len = %d, want one retried", attempt, result, plane.Len())
		}
	}
	result := writer.Flush()
	if result.Dropped != 1 || plane.Len() != 0 {
		t.Fatalf("attempt 3: result = %+v len = %d, want dropped", result, plane.Len())
	}
	failing = false
	if saved := loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 0 {
		t.Fatalf("failed observation wrote: %+v", saved)
	}
	// The writer recovers: a new observation is written.
	plane.Record("100", heartbeatObservation(0x46, 300))
	if result := writer.Flush(); result.Written != 1 {
		t.Fatalf("recovered flush = %+v, want one written", result)
	}
	if saved := loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 300 {
		t.Fatalf("recovered observation not stored: %+v", saved)
	}
}

// A registration deleted between observation and flush is never recreated and
// never written.
func TestHeartbeatWriterDeletedRegistrationWritesNothing(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := heartbeatPeer(t, db, "100", 0x47, 0)
	if err := db.Delete(&peer).Error; err != nil {
		t.Fatalf("delete peer: %v", err)
	}
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db})
	plane.Record("100", heartbeatObservation(0x47, 200))
	if result := writer.Flush(); result.Written != 0 || result.Skipped != 1 {
		t.Fatalf("flush result = %+v, want one skipped", result)
	}
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no recreated row", count)
	}
}

func TestHeartbeatWriterNeverInserts(t *testing.T) {
	db := newPeerProjectionDB(t)
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db})
	plane.Record("100", heartbeatObservation(48, 200))
	writer.Flush()
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no inserted row", count)
	}
}

// The writer drains while producers record: observations made during a flush
// stay in the plane and are written by a later flush, never lost.
func TestHeartbeatWriterConcurrentFlushAndObservations(t *testing.T) {
	db := newPeerProjectionDB(t)
	const devices = 50
	for i := 0; i < devices; i++ {
		heartbeatPeer(t, db, fmt.Sprintf("peer-%02d", i), byte(i), 0)
	}
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{Shards: 4, Capacity: 1024})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db, BatchSize: 7})
	var producers sync.WaitGroup
	for p := 0; p < 4; p++ {
		producers.Add(1)
		go func(p int) {
			defer producers.Done()
			for round := 0; round < 20; round++ {
				device := (p*20 + round) % devices
				plane.Record(
					fmt.Sprintf("peer-%02d", device),
					heartbeatObservation(byte(device), int64(100+round)),
				)
			}
		}(p)
	}
	flusher := make(chan struct{})
	go func() {
		defer close(flusher)
		for i := 0; i < 50; i++ {
			writer.Flush()
		}
	}()
	producers.Wait()
	<-flusher
	writer.Flush()
	var unobserved int64
	if err := db.Model(&model.Peer{}).Where("last_online_time = 0").Count(&unobserved).Error; err != nil {
		t.Fatalf("count unobserved peers: %v", err)
	}
	if unobserved != 0 {
		t.Fatalf("%d observed devices were not written", unobserved)
	}
}

// newHeartbeatBenchmarkDB opens a real file-backed SQLite database: the flush
// benchmark must include the commit (fsync), not an in-memory shortcut.
func newHeartbeatBenchmarkDB(b *testing.B) *gorm.DB {
	b.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(b.TempDir(), "heartbeat.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{},
	)
	if err != nil {
		b.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		b.Fatalf("get sqlite handle: %v", err)
	}
	b.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Peer{}); err != nil {
		b.Fatalf("migrate peer table: %v", err)
	}
	return db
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

func benchmarkHeartbeatFlush(b *testing.B, devices int) {
	db := newHeartbeatBenchmarkDB(b)
	rows := make([]model.Peer, devices)
	for i := range rows {
		guid := fmt.Sprintf("%032x", i+1)
		rows[i] = model.Peer{
			Id:   fmt.Sprintf("peer-%05d", i),
			Uuid: projectionBase64Uuid(byte(i)),
			Guid: &guid, MatchState: model.PeerMatchStateMatched,
		}
	}
	if err := db.CreateInBatches(&rows, 500).Error; err != nil {
		b.Fatalf("seed peers: %v", err)
	}
	plane := NewHeartbeatPlane(HeartbeatPlaneConfig{Capacity: devices * 2})
	writer := NewHeartbeatWriter(HeartbeatWriterConfig{Plane: plane, DB: db})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		for j, row := range rows {
			plane.Record(row.Id, heartbeatObservation(byte(j), int64(1000+i)))
		}
		b.StartTimer()
		if result := writer.Flush(); result.Written != devices {
			b.Fatalf("flush = %+v, want %d written", result, devices)
		}
	}
}

func BenchmarkHeartbeatFlush500(b *testing.B) {
	benchmarkHeartbeatFlush(b, 500)
}

func BenchmarkHeartbeatFlush5000(b *testing.B) {
	benchmarkHeartbeatFlush(b, 5000)
}
