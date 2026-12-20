package service

import (
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// HTTP heartbeat contract
//
// POST /api/heartbeat is a stock-protocol diagnostic report. The request path
// only validates the claimed id/UUID shape and records an observation in a
// bounded in-memory plane: it performs no HBBS lookup and no database I/O, so
// it always answers the stock empty 200 (the shared 64 KiB body limit stays
// the only non-200 answer). A single background writer, started only in
// server mode, drains the plane and coalesces the observations into at most
// one presence write per device per flush interval.
//
// The only columns written are last_online_time and last_online_ip. They are
// diagnostics: peer presence (model.PeerPresenceAt) and authorization never
// read them. A heartbeat never creates a projection row and never changes
// identity, owner, group, alias, note, projection state, HBBS status or HBBS
// presence.

const (
	// DefaultHeartbeatShards is the plane's shard count. Sharding bounds lock
	// contention on the request path without coordinating writers.
	DefaultHeartbeatShards = 16
	// DefaultHeartbeatCapacity bounds the observations held between flushes
	// (2048 per shard).
	DefaultHeartbeatCapacity = 32 * 1024
	// DefaultHeartbeatFlushInterval is how often the writer drains the plane.
	// It matches the previous per-device presence window, so a device costs at
	// most two presence writes per minute per API replica. Replicas share the
	// row through the monotonic guard: only a newer observation updates it, so
	// concurrent writers stay last-writer-wins by observed time.
	DefaultHeartbeatFlushInterval = 30 * time.Second
	// DefaultHeartbeatObservationTTL is how long an observation may stay in a
	// full shard before it is evictable. It is two flush intervals: an entry
	// that old came from a stopped writer or is about to be retried.
	DefaultHeartbeatObservationTTL = 2 * DefaultHeartbeatFlushInterval
	// DefaultHeartbeatBatchSize bounds the ids in one flush transaction. It
	// keeps the projection read and the transaction portable across SQLite,
	// MySQL and PostgreSQL parameter limits.
	DefaultHeartbeatBatchSize = 500
	// DefaultHeartbeatMaxAttempts bounds a failed observation's retries. The
	// observation is dropped after this many failed writes, so a database
	// outage never grows buffered work without limit.
	DefaultHeartbeatMaxAttempts = 5
	// DefaultHeartbeatStopTimeout bounds how long Stop waits for the final
	// flush before shutdown proceeds.
	DefaultHeartbeatStopTimeout = 5 * time.Second
	// maxHeartbeatIPBytes bounds one stored client address. A textual IP
	// address, including an IPv6 zone, is far shorter.
	maxHeartbeatIPBytes = 64
)

// HeartbeatObservation is the coalesced state of one device id: the newest
// claim seen since the plane last handed it to the writer.
type HeartbeatObservation struct {
	// Uuid is the claimed UUID normalized to canonical lower-case hex.
	Uuid string
	// Ip is the client address the API observed.
	Ip string
	// Observed is the server unix second of the observation.
	Observed int64
	// Attempts counts failed writes already tried for this observation.
	Attempts uint8
}

// HeartbeatPlaneConfig configures the bounded observation plane. Zero values
// select the documented defaults.
type HeartbeatPlaneConfig struct {
	Shards   int
	Capacity int
	TTL      time.Duration
	Now      func() time.Time
}

// DefaultHeartbeatPlaneConfig is the plane shape the API serves with.
func DefaultHeartbeatPlaneConfig() HeartbeatPlaneConfig {
	return HeartbeatPlaneConfig{
		Shards:   DefaultHeartbeatShards,
		Capacity: DefaultHeartbeatCapacity,
		TTL:      DefaultHeartbeatObservationTTL,
	}
}

type heartbeatOrderItem struct {
	id  string
	seq uint64
}

type heartbeatEntry struct {
	observation HeartbeatObservation
	seq         uint64
}

// heartbeatShard is one independently locked slice of the plane. order keeps
// insertion order for oldest-first eviction; seq lets an order item notice that
// its id was evicted and reinserted since it was queued.
type heartbeatShard struct {
	mu      sync.Mutex
	entries map[string]heartbeatEntry
	order   []heartbeatOrderItem
	head    int
	seq     uint64
}

// HeartbeatPlane is the sharded, strictly bounded buffer between the HTTP
// heartbeat handler and the coalescing writer. Record never blocks on I/O and
// never grows the plane past its configured capacity.
type HeartbeatPlane struct {
	shards   []*heartbeatShard
	capacity int
	ttl      int64
	now      func() time.Time
	dropped  atomic.Uint64
}

// NewHeartbeatPlane builds a plane. Capacity is split evenly across shards and
// rounded down, so the plane holds at most Capacity observations in total.
func NewHeartbeatPlane(cfg HeartbeatPlaneConfig) *HeartbeatPlane {
	if cfg.Shards <= 0 {
		cfg.Shards = DefaultHeartbeatShards
	}
	if cfg.Capacity <= 0 {
		cfg.Capacity = DefaultHeartbeatCapacity
	}
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultHeartbeatObservationTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	// Every shard holds at least one observation, so more shards than capacity
	// would let the plane exceed Capacity. Sharding only bounds lock
	// contention: clamping it to Capacity keeps the documented total bound.
	if cfg.Shards > cfg.Capacity {
		cfg.Shards = cfg.Capacity
	}
	capacity := cfg.Capacity / cfg.Shards
	if capacity < 1 {
		capacity = 1
	}
	ttl := int64(cfg.TTL / time.Second)
	if ttl < 1 {
		ttl = 1
	}
	shards := make([]*heartbeatShard, cfg.Shards)
	for i := range shards {
		shards[i] = &heartbeatShard{entries: make(map[string]heartbeatEntry)}
	}
	return &HeartbeatPlane{
		shards:   shards,
		capacity: capacity,
		ttl:      ttl,
		now:      cfg.Now,
	}
}

// heartbeatShardIndex is FNV-1a over the id: stable across processes,
// allocation-free and independent of map iteration order.
func heartbeatShardIndex(id string, shards int) int {
	const (
		offset64 = uint64(14695981039346656037)
		prime64  = uint64(1099511628211)
	)
	hash := offset64
	for i := 0; i < len(id); i++ {
		hash ^= uint64(id[i])
		hash *= prime64
	}
	return int(hash % uint64(shards))
}

// heartbeatRecordOutcome is what one recording did with an observation.
type heartbeatRecordOutcome uint8

const (
	// heartbeatRecordStored inserted the observation or coalesced it into
	// the entry's newer state.
	heartbeatRecordStored heartbeatRecordOutcome = iota
	// heartbeatRecordSuperseded discarded an older observation because the
	// plane already holds a newer one for the same id.
	heartbeatRecordSuperseded
	// heartbeatRecordRefused dropped the observation: the shard was full of
	// unexpired entries.
	heartbeatRecordRefused
)

// Record stores the newest observation for id. It never blocks on I/O and
// never grows a shard past its cap: the oldest expired entry in a bounded
// queue window is evicted, otherwise the observation is refused and counted.
// It reports whether the plane accepted the observation: stored, or already
// covered by a newer one.
func (p *HeartbeatPlane) Record(id string, observation HeartbeatObservation) bool {
	return p.record(id, observation) != heartbeatRecordRefused
}

// record is Record with the outcome kept for callers that distinguish an
// obsolete observation from a refused one. Only a refusal counts as a drop.
func (p *HeartbeatPlane) record(id string, observation HeartbeatObservation) heartbeatRecordOutcome {
	shard := p.shards[heartbeatShardIndex(id, len(p.shards))]
	now := p.now().Unix()
	shard.mu.Lock()
	outcome := shard.recordLocked(id, observation, now, p.ttl, p.capacity)
	shard.mu.Unlock()
	if outcome == heartbeatRecordRefused {
		p.dropped.Add(1)
	}
	return outcome
}

// Drain swaps every shard's contents out under its lock and returns the
// coalesced observations. Recording continues into the fresh maps while the
// writer persists the drained batch, so the request path never waits for the
// database.
func (p *HeartbeatPlane) Drain() map[string]HeartbeatObservation {
	drained := make(map[string]HeartbeatObservation)
	for _, shard := range p.shards {
		shard.mu.Lock()
		for id, entry := range shard.entries {
			drained[id] = entry.observation
		}
		clear(shard.entries)
		clear(shard.order)
		shard.order = shard.order[:0]
		shard.head = 0
		shard.mu.Unlock()
	}
	return drained
}

// Len reports the observations currently buffered.
func (p *HeartbeatPlane) Len() int {
	total := 0
	for _, shard := range p.shards {
		shard.mu.Lock()
		total += len(shard.entries)
		shard.mu.Unlock()
	}
	return total
}

// Dropped reports observations dropped since the plane was created.
func (p *HeartbeatPlane) Dropped() uint64 {
	return p.dropped.Load()
}

// TakeDropped returns and resets the drop counter.
func (p *HeartbeatPlane) TakeDropped() uint64 {
	return p.dropped.Swap(0)
}

// recordLocked stores or coalesces one observation. An update keeps the entry's
// queue position and never regresses to an older Observed value: an older
// observation is reported as superseded. A new entry at the cap may evict one
// expired entry from a bounded queue window, otherwise it is refused.
func (s *heartbeatShard) recordLocked(id string, observation HeartbeatObservation, now, ttl int64, capacity int) heartbeatRecordOutcome {
	if entry, ok := s.entries[id]; ok {
		if observation.Observed < entry.observation.Observed {
			return heartbeatRecordSuperseded
		}
		if entry.observation.Attempts > observation.Attempts {
			observation.Attempts = entry.observation.Attempts
		}
		entry.observation = observation
		s.entries[id] = entry
		return heartbeatRecordStored
	}
	if len(s.entries) >= capacity {
		s.evictExpiredLocked(now, ttl)
	}
	if len(s.entries) >= capacity {
		return heartbeatRecordRefused
	}
	s.seq++
	s.entries[id] = heartbeatEntry{observation: observation, seq: s.seq}
	if s.head > 64 && s.head*2 > len(s.order) {
		s.order = append(s.order[:0], s.order[s.head:]...)
		s.head = 0
	}
	s.order = append(s.order, heartbeatOrderItem{id: id, seq: s.seq})
	return heartbeatRecordStored
}

// heartbeatEvictionScan bounds one eviction pass over the insertion queue. A
// refreshed oldest entry keeps its queue position, so the pass looks past
// fresh entries instead of stopping at the first one; the bound keeps the
// insert path's worst case constant.
const heartbeatEvictionScan = 64

// evictExpiredLocked discards at most one live entry: the oldest expired one
// found in a bounded window from the queue head. A refreshed head does not
// stop the scan, so it cannot pin expired entries behind it. Stale order items
// (their id was evicted and reinserted with a new sequence) are skipped as they
// are passed.
func (s *heartbeatShard) evictExpiredLocked(now, ttl int64) {
	scanned := 0
	for i := s.head; i < len(s.order) && scanned < heartbeatEvictionScan; i++ {
		item := s.order[i]
		entry, ok := s.entries[item.id]
		if !ok || entry.seq != item.seq {
			if i == s.head {
				s.head++
			}
			continue
		}
		scanned++
		if now-entry.observation.Observed < ttl {
			continue
		}
		delete(s.entries, item.id)
		if i != s.head {
			// Keep the queue hole-free: the live head item takes the expired
			// item's place before the head moves past it, so a long-lived
			// fresh head cannot make the queue grow without bound.
			s.order[i] = s.order[s.head]
		}
		s.head++
		return
	}
}

// defaultHeartbeatPlane is the process-wide plane: the HTTP handler records
// into it and the server-mode writer drains it.
var defaultHeartbeatPlane = NewHeartbeatPlane(DefaultHeartbeatPlaneConfig())

// DefaultHeartbeatPlane returns the process-wide observation plane.
func DefaultHeartbeatPlane() *HeartbeatPlane {
	return defaultHeartbeatPlane
}

// heartbeatPlane returns the injected plane or the process-wide one. A nil
// PeerService (possible while the embedded service is unset) is safe.
func (ps *PeerService) heartbeatPlane() *HeartbeatPlane {
	if ps != nil && ps.Heartbeats != nil {
		return ps.Heartbeats
	}
	return defaultHeartbeatPlane
}

// ObserveHeartbeat validates a client heartbeat claim and records it for the
// coalescing writer. It performs no HBBS lookup and no database I/O; an invalid
// claim returns the claim error and is otherwise dropped silently, because the
// stock client contract has one empty answer.
func (ps *PeerService) ObserveHeartbeat(id, uuid, ip string, at int64) error {
	normalized, err := validatePeerClaim(id, uuid)
	if err != nil {
		return err
	}
	if len(ip) > maxHeartbeatIPBytes {
		ip = ip[:maxHeartbeatIPBytes]
	}
	ps.heartbeatPlane().Record(id, HeartbeatObservation{Uuid: normalized, Ip: ip, Observed: at})
	return nil
}

// HeartbeatWriterConfig configures the single coalescing writer. Zero values
// select the documented defaults.
type HeartbeatWriterConfig struct {
	Plane       *HeartbeatPlane
	DB          *gorm.DB
	Logger      *slog.Logger
	Interval    time.Duration
	BatchSize   int
	MaxAttempts int
	StopTimeout time.Duration
}

// HeartbeatFlushResult summarizes one drain-and-write pass.
type HeartbeatFlushResult struct {
	Observations int
	Written      int
	Skipped      int
	Retried      int
	Dropped      int
}

// HeartbeatWriter drains the observation plane and writes coalesced presence
// diagnostics. Exactly one runs per API process, started only in server mode.
type HeartbeatWriter struct {
	plane       *HeartbeatPlane
	db          *gorm.DB
	logger      *slog.Logger
	interval    time.Duration
	batchSize   int
	maxAttempts int
	stopTimeout time.Duration
	stop        chan struct{}
	done        chan struct{}
	stopOnce    sync.Once
}

// NewHeartbeatWriter builds a writer without starting it. Tests use it to drive
// Flush directly.
func NewHeartbeatWriter(cfg HeartbeatWriterConfig) *HeartbeatWriter {
	if cfg.Plane == nil {
		cfg.Plane = defaultHeartbeatPlane
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultHeartbeatFlushInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultHeartbeatBatchSize
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultHeartbeatMaxAttempts
	}
	if cfg.StopTimeout <= 0 {
		cfg.StopTimeout = DefaultHeartbeatStopTimeout
	}
	return &HeartbeatWriter{
		plane:       cfg.Plane,
		db:          cfg.DB,
		logger:      cfg.Logger,
		interval:    cfg.Interval,
		batchSize:   cfg.BatchSize,
		maxAttempts: cfg.MaxAttempts,
		stopTimeout: cfg.StopTimeout,
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
	}
}

// StartHeartbeatWriter starts the single coalescing writer. It is called only by
// the serving command, never by a CLI maintenance command. Without a database
// it logs and returns an already-stopped writer, so the API still serves.
func StartHeartbeatWriter(cfg HeartbeatWriterConfig) *HeartbeatWriter {
	writer := NewHeartbeatWriter(cfg)
	if writer.db == nil {
		if writer.logger != nil {
			writer.logger.Error("heartbeat writer not started: no database")
		}
		close(writer.done)
		return writer
	}
	go writer.run()
	return writer
}

func (w *HeartbeatWriter) run() {
	defer close(w.done)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			w.flushAndLog()
		case <-w.stop:
			w.flushAndLog()
			return
		}
	}
}

// Stop signals the writer and waits, bounded by the configured timeout, for
// its final flush.
func (w *HeartbeatWriter) Stop() {
	w.stopOnce.Do(func() { close(w.stop) })
	timer := time.NewTimer(w.stopTimeout)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
		if w.logger != nil {
			w.logger.Warn("heartbeat writer did not stop within the timeout")
		}
	}
}

func (w *HeartbeatWriter) flushAndLog() {
	result := w.Flush()
	if w.logger == nil {
		return
	}
	if dropped := w.plane.TakeDropped(); dropped > 0 {
		w.logger.Warn(fmt.Sprintf(
			"heartbeat plane dropped %d observations (capacity or retry limit)", dropped,
		))
	}
	if result.Written == 0 && result.Skipped == 0 && result.Retried == 0 && result.Dropped == 0 {
		return
	}
	w.logger.Debug(fmt.Sprintf(
		"heartbeat flush: %d observed, %d written, %d skipped, %d retried, %d dropped",
		result.Observations, result.Written, result.Skipped, result.Retried, result.Dropped,
	))
}

// Flush drains the plane once and writes it in batches of at most BatchSize
// ids. Each batch is one projection read and one transaction.
func (w *HeartbeatWriter) Flush() HeartbeatFlushResult {
	var result HeartbeatFlushResult
	if w.db == nil {
		return result
	}
	drained := w.plane.Drain()
	result.Observations = len(drained)
	if len(drained) == 0 {
		return result
	}
	batch := make(map[string]HeartbeatObservation, w.batchSize)
	for id, observation := range drained {
		batch[id] = observation
		if len(batch) < w.batchSize {
			continue
		}
		w.flushBatch(batch, &result)
		clear(batch)
	}
	if len(batch) > 0 {
		w.flushBatch(batch, &result)
	}
	return result
}

// heartbeatProjectionRow is the correlation read: only the identity needed to
// decide whether an observation belongs to a catalog device.
type heartbeatProjectionRow struct {
	RowId uint   `gorm:"column:row_id"`
	Id    string `gorm:"column:id"`
	Uuid  string `gorm:"column:uuid"`
	Guid  string `gorm:"column:guid"`
}

type heartbeatTarget struct {
	id          string
	rowId       uint
	uuid        string
	guid        string
	observation HeartbeatObservation
}

// flushBatch correlates one batch with the projection and writes it in one
// transaction: one query for the matching rows, then one conditional update per
// matched row, so the batch costs one commit (one fsync). The update re-checks
// row id, UUID, GUID and the monotonic time, so a concurrent projection rewrite
// cannot attribute the presence write to a different identity.
func (w *HeartbeatWriter) flushBatch(batch map[string]HeartbeatObservation, result *HeartbeatFlushResult) {
	ids := make([]string, 0, len(batch))
	for id := range batch {
		ids = append(ids, id)
	}
	var rows []heartbeatProjectionRow
	err := w.db.Model(&model.Peer{}).
		Select("row_id", "id", "uuid", "guid").
		Where("id IN ? AND guid IS NOT NULL", ids).
		Find(&rows).Error
	if err != nil {
		w.retryBatch(batch, result)
		w.logf("heartbeat projection read failed, retrying: %v", err)
		return
	}
	rowsById := make(map[string][]heartbeatProjectionRow, len(rows))
	for _, row := range rows {
		rowsById[row.Id] = append(rowsById[row.Id], row)
	}
	targets := make([]heartbeatTarget, 0, len(batch))
	for id, observation := range batch {
		for _, row := range rowsById[id] {
			normalized, err := normalizePeerUuid(row.Uuid)
			if err != nil || normalized == "" || normalized != observation.Uuid {
				continue
			}
			targets = append(targets, heartbeatTarget{
				id: id, rowId: row.RowId, uuid: row.Uuid, guid: row.Guid,
				observation: observation,
			})
		}
	}
	if len(targets) == 0 {
		result.Skipped += len(batch)
		return
	}
	writtenIds := make(map[string]bool, len(batch))
	err = w.db.Transaction(func(tx *gorm.DB) error {
		for _, target := range targets {
			res := tx.Model(&model.Peer{}).
				Where(
					"row_id = ? AND last_online_time < ? AND uuid = ? AND guid = ?",
					target.rowId, target.observation.Observed, target.uuid, target.guid,
				).
				UpdateColumns(map[string]any{
					"last_online_time": target.observation.Observed,
					"last_online_ip":   target.observation.Ip,
				})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected > 0 {
				writtenIds[target.id] = true
			}
		}
		return nil
	})
	if err != nil {
		w.retryBatch(batch, result)
		w.logf("heartbeat presence write failed, retrying: %v", err)
		return
	}
	for id := range batch {
		if writtenIds[id] {
			result.Written++
		} else {
			// No matching row, or the monotonic guard kept the stored value.
			result.Skipped++
		}
	}
}

// retryBatch returns a failed batch to the plane with one more attempt. An
// observation over the attempt bound, or one the bounded plane refuses, is
// dropped; one superseded by a newer buffered observation is skipped because
// there is nothing left to retry.
func (w *HeartbeatWriter) retryBatch(batch map[string]HeartbeatObservation, result *HeartbeatFlushResult) {
	for id, observation := range batch {
		observation.Attempts++
		if int(observation.Attempts) >= w.maxAttempts {
			result.Dropped++
			continue
		}
		switch w.plane.record(id, observation) {
		case heartbeatRecordStored:
			result.Retried++
		case heartbeatRecordSuperseded:
			result.Skipped++
		default:
			result.Dropped++
		}
	}
}

func (w *HeartbeatWriter) logf(format string, args ...any) {
	if w.logger != nil {
		w.logger.Warn(fmt.Sprintf(format, args...))
	}
}
