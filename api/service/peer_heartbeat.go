package service

import (
	"sync"
	"sync/atomic"
	"time"

	"rustdesk-server/api/model"
)

// HTTP heartbeat contract
//
// POST /api/heartbeat is a stock-protocol diagnostic report. The request path
// only validates the claimed id/UUID shape and records an observation in a
// bounded in-memory plane: it performs no HBBS lookup and no database I/O, so
// it always answers the stock empty 200 (the shared 64 KiB body limit stays
// the only non-200 answer).
//
// The plane is authoritative for the live presence diagnostic. Peer list and
// detail responses overlay its newest observation on the persisted row when
// the plane entry's normalized UUID equals the row's normalized UUID; a UUID
// mismatch, or an entry lost to eviction or a restart, keeps the persisted
// value. An administrator opening a device detail lazily persists that one
// row, guarded by row id, stored UUID, GUID and a monotonic 60-second window.
// No background writer exists, so heartbeats never pay for presence writes
// and the plane keeps only recent activity at scale.
//
// The only columns written are last_online_time and last_online_ip. They are
// diagnostics: peer presence (model.PeerPresenceAt) and authorization never
// read them. A heartbeat never creates a projection row and never changes
// identity, owner, group, alias, note, projection state, HBBS status or HBBS
// presence.

const (
	// DefaultHeartbeatShards is the plane's shard count. Sharding bounds lock
	// contention on the request path without coordinating readers.
	DefaultHeartbeatShards = 16
	// DefaultHeartbeatCapacity bounds the live observations (2048 per shard).
	// At 1M devices only recent activity fits: older devices show their
	// persisted history instead of a live value.
	DefaultHeartbeatCapacity = 32 * 1024
	// DefaultHeartbeatObservationTTL is how long an observation may stay in a
	// full shard before it is evictable. A minute matches the persist window:
	// an older live value adds nothing over the stored history.
	DefaultHeartbeatObservationTTL = time.Minute
	// heartbeatPersistSeconds is the per-device persist window. A detail view
	// writes a row only when its stored time is at least this much older than
	// the observation, so opening one device costs at most one presence write
	// per minute and the stored value stays monotonic.
	heartbeatPersistSeconds int64 = 60
	// maxHeartbeatIPBytes bounds one stored client address. A textual IP
	// address, including an IPv6 zone, is far shorter.
	maxHeartbeatIPBytes = 64
)

// HeartbeatObservation is the newest claim seen for one device id.
type HeartbeatObservation struct {
	// Uuid is the claimed UUID normalized to canonical lower-case hex.
	Uuid string
	// Ip is the client address the API observed.
	Ip string
	// Observed is the server unix second of the observation.
	Observed int64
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

// HeartbeatPlane is the sharded, strictly bounded in-memory record of recent
// heartbeat observations. Record never blocks on I/O and never grows the plane
// past its configured capacity; Lookup is the live-presence read.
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

// Record stores the newest observation for id. It never blocks on I/O and
// never grows a shard past its cap: the oldest expired entry in a bounded
// queue window is evicted, otherwise the observation is refused and counted.
// It reports whether the plane holds the observation afterwards: stored, or
// already covered by a newer one.
func (p *HeartbeatPlane) Record(id string, observation HeartbeatObservation) bool {
	shard := p.shards[heartbeatShardIndex(id, len(p.shards))]
	now := p.now().Unix()
	shard.mu.Lock()
	accepted := shard.recordLocked(id, observation, now, p.ttl, p.capacity)
	shard.mu.Unlock()
	if !accepted {
		p.dropped.Add(1)
	}
	return accepted
}

// Lookup returns the newest observation held for id.
func (p *HeartbeatPlane) Lookup(id string) (HeartbeatObservation, bool) {
	shard := p.shards[heartbeatShardIndex(id, len(p.shards))]
	shard.mu.Lock()
	entry, ok := shard.entries[id]
	shard.mu.Unlock()
	if !ok {
		return HeartbeatObservation{}, false
	}
	return entry.observation, true
}

// Len reports the observations currently held.
func (p *HeartbeatPlane) Len() int {
	total := 0
	for _, shard := range p.shards {
		shard.mu.Lock()
		total += len(shard.entries)
		shard.mu.Unlock()
	}
	return total
}

// Dropped reports observations refused since the plane was created.
func (p *HeartbeatPlane) Dropped() uint64 {
	return p.dropped.Load()
}

// recordLocked stores or coalesces one observation. An update keeps the entry's
// queue position and never regresses to an older Observed value: an older
// observation is already covered and reported as accepted. A new entry at the
// cap may evict one expired entry from a bounded queue window, otherwise it is
// refused.
func (s *heartbeatShard) recordLocked(id string, observation HeartbeatObservation, now, ttl int64, capacity int) bool {
	if entry, ok := s.entries[id]; ok {
		if observation.Observed < entry.observation.Observed {
			return true
		}
		entry.observation = observation
		s.entries[id] = entry
		return true
	}
	if len(s.entries) >= capacity {
		s.evictExpiredLocked(now, ttl)
	}
	if len(s.entries) >= capacity {
		return false
	}
	s.seq++
	s.entries[id] = heartbeatEntry{observation: observation, seq: s.seq}
	if s.head > 64 && s.head*2 > len(s.order) {
		s.order = append(s.order[:0], s.order[s.head:]...)
		s.head = 0
	}
	s.order = append(s.order, heartbeatOrderItem{id: id, seq: s.seq})
	return true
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
// into it and the admin surfaces read it.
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

// ObserveHeartbeat validates a client heartbeat claim and records it in the
// observation plane. It performs no HBBS lookup and no database I/O; an invalid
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

// OverlayHeartbeatPresence replaces peer's API presence diagnostics with the
// plane's live observation. It applies only when the plane holds an entry for
// the same device id, its normalized UUID equals the row's normalized UUID, and
// its time is newer than the persisted one; a missing entry (evicted or
// restarted), a UUID mismatch or an older observation keeps the persisted
// value. The address is overlaid only together with the winning time, so the
// response never shows an address newer than its timestamp. It reports whether
// the row was overlaid.
func (ps *PeerService) OverlayHeartbeatPresence(peer *model.Peer) bool {
	if peer == nil {
		return false
	}
	observation, ok := ps.heartbeatPlane().Lookup(peer.Id)
	if !ok {
		return false
	}
	stored, err := normalizePeerUuid(peer.Uuid)
	if err != nil || stored == "" || stored != observation.Uuid {
		return false
	}
	// Another replica may have persisted a newer observation than this
	// process holds: max(plane, persisted) keeps the display monotonic.
	if observation.Observed <= peer.LastOnlineTime {
		return false
	}
	peer.LastOnlineTime = observation.Observed
	peer.LastOnlineIp = observation.Ip
	return true
}

// PersistHeartbeatPresence lazily writes one overlaid presence back to its row.
// The statement re-checks the row id, the stored UUID and GUID, and the
// monotonic 60-second window, so a concurrent projection rewrite or another
// replica's newer value is never overwritten. It writes only
// last_online_time and last_online_ip and never inserts a row. List responses
// do not call it: sorting and filtering in SQL still use the persisted value.
func (ps *PeerService) PersistHeartbeatPresence(peer *model.Peer) error {
	if peer == nil || peer.RowId == 0 || peer.Guid == nil || peer.LastOnlineTime <= 0 {
		return nil
	}
	return DB.Model(&model.Peer{}).
		Where(
			"row_id = ? AND uuid = ? AND guid = ? AND last_online_time < ? AND last_online_time <= ?",
			peer.RowId, peer.Uuid, *peer.Guid, peer.LastOnlineTime, peer.LastOnlineTime-heartbeatPersistSeconds,
		).
		UpdateColumns(map[string]any{
			"last_online_time": peer.LastOnlineTime,
			"last_online_ip":   peer.LastOnlineIp,
		}).Error
}
