use crate::api_policy::{registration_allowed, DeployDecision, RegistrationPolicy};
use crate::common::*;
use crate::database;
use hbb_common::{
    bytes::Bytes,
    log,
    rendezvous_proto::*,
    tokio::{
        sync::{Mutex, OwnedMutexGuard, RwLock},
        time::{interval, MissedTickBehavior},
    },
    ResultType,
};
use libsodium_rs::utils::bin2hex;
use serde_derive::{Deserialize, Serialize};
use std::{
    collections::HashMap,
    collections::HashSet,
    net::SocketAddr,
    ops::Deref,
    sync::{
        atomic::{AtomicU64, AtomicUsize, Ordering},
        Arc, Mutex as StdMutex,
    },
    time::{Duration, Instant},
};

type IpBlockMap = HashMap<String, ((u32, Instant), (HashSet<String>, Instant))>;
type IpChangesMap = HashMap<String, (Instant, HashMap<String, i32>)>;
lazy_static::lazy_static! {
    pub(crate) static ref IP_BLOCKER: Mutex<IpBlockMap> = Default::default();
    pub(crate) static ref IP_CHANGES: Mutex<IpChangesMap> = Default::default();
}
pub const IP_CHANGE_DUR: u64 = 180;
pub const IP_CHANGE_DUR_X2: u64 = IP_CHANGE_DUR * 2;
pub const DAY_SECONDS: u64 = 3600 * 24;
pub const IP_BLOCK_DUR: u64 = 60;

// Registration field bounds. They are protective infrastructure limits, not
// commercial quotas, and are checked before anything is stored.

/// Shortest accepted peer id; the server has always required at least this.
pub(crate) const MIN_ID_BYTES: usize = 6;
/// Longest accepted peer id. Auto-generated ids are at most 10 digits, but
/// hbb_common uses the hostname as the id when `allow-hostname-as-id` is set,
/// and an OS hostname can be up to 255 bytes (the DNS hostname limit on macOS
/// and Windows; Linux caps it at 64). The peer table's declared
/// `id varchar(100)` is not enforced by SQLite, so 255 keeps real clients
/// accepted while still bounding the value. The id must remain printable
/// ASCII; a longer or binary id is refused.
pub(crate) const MAX_ID_BYTES: usize = 255;
/// Machine UIDs are at most ~36 bytes on the platforms hbb_common supports
/// (32-hex machine-id, 36-char MachineGuid/IOPlatformUUID, 32-byte key-pair
/// fallback). 64 leaves headroom and is the one bound shared with the loopback
/// policy channel (`api_policy::MAX_UUID_BYTES`, raw bytes) and the Go
/// projection (`maxPeerUuidHexBytes = 128`, the hex form): a UUID accepted at
/// registration is always queryable and representable downstream.
pub(crate) const MAX_UUID_BYTES: usize = 64;
/// A RustDesk pk is a 32-byte curve25519 public key; 64 leaves room for an
/// alternate key encoding while refusing unbounded blobs.
pub(crate) const MAX_PK_BYTES: usize = 64;
/// `PeerInfo` is written by the server itself and holds only the source IP
/// (at most 45 bytes of text) and the optional canonical v1 deployment receipt
/// (at most 142 bytes); 256 bounds it against a corrupted database row.
pub(crate) const MAX_PEER_INFO_BYTES: usize = 256;

/// Default cap on `IP_BLOCKER`/`IP_CHANGES` entries. Each entry is one source
/// IP or one peer id active inside the 24 h / 6 min windows; 100000 covers a
/// large fleet and its NAT addresses with headroom.
pub(crate) const DEFAULT_MAX_TRACKED_IPS: usize = 100_000;

/// Default cap on `PeerMap` entries. A normal fleet only keeps online peers
/// plus peers touched since they went offline; 100000 leaves an order of
/// magnitude of headroom over the thousands of devices a self-hosted
/// deployment serves while bounding the map to a few tens of MiB.
pub(crate) const DEFAULT_MAX_PEERS_IN_MEMORY: usize = 100_000;

/// Minimum interval between two cap-triggered sweeps of `PeerMap`, so a flood
/// of registrations at the cap cannot turn every attempt into an O(cap) scan.
const SWEEP_INTERVAL: Duration = Duration::from_secs(1);

/// A registration is live for this long; the same window decides when a cached
/// peer may be evicted from memory. The rendezvous server derives its
/// `REG_TIMEOUT` from it.
pub(crate) const REG_TIMEOUT_MS: u128 = 30_000;

/// Cadence of the background sweep of the IP tracking maps.
pub(crate) const IP_TRACKING_SWEEP_SECS: u64 = 60;

/// Most distinct IPs remembered per peer id in `IP_CHANGES` within one change
/// window. The map is diagnostic input, not a full history.
const MAX_IPS_PER_ID: usize = 64;

/// Cap on tracked source IPs / peer ids for `IP_BLOCKER` and `IP_CHANGES`,
/// set once from the environment at startup.
static MAX_TRACKED_IPS: AtomicUsize = AtomicUsize::new(DEFAULT_MAX_TRACKED_IPS);

pub(crate) fn set_max_tracked_ips(cap: usize) {
    MAX_TRACKED_IPS.store(cap, Ordering::Relaxed);
}

pub(crate) fn max_tracked_ips() -> usize {
    MAX_TRACKED_IPS.load(Ordering::Relaxed)
}

fn secs_since(now: Instant, time: Instant) -> u64 {
    now.saturating_duration_since(time).as_secs()
}

/// Drop `IP_BLOCKER` entries whose 60 s attempt window and 24 h id-set window
/// are both over. An entry stays while either window is still open.
pub(crate) fn prune_ip_blocker(map: &mut IpBlockMap, now: Instant) {
    map.retain(|_, (attempt, ids)| {
        secs_since(now, attempt.1) <= IP_BLOCK_DUR || secs_since(now, ids.1) <= DAY_SECONDS
    });
}

/// Evict the least recently active `IP_BLOCKER` entries until at most `cap`
/// remain.
pub(crate) fn enforce_ip_blocker_cap(map: &mut IpBlockMap, cap: usize) {
    while map.len() > cap {
        let Some(oldest) = map
            .iter()
            .min_by_key(|(_, (attempt, ids))| attempt.1.max(ids.1))
            .map(|(ip, _)| ip.clone())
        else {
            break;
        };
        map.remove(&oldest);
    }
}

/// Drop `IP_CHANGES` entries whose last change is older than
/// `IP_CHANGE_DUR_X2`.
pub(crate) fn prune_ip_changes(map: &mut IpChangesMap, now: Instant) {
    map.retain(|_, (changed, _)| secs_since(now, *changed) < IP_CHANGE_DUR_X2);
}

/// Evict the least recently changed `IP_CHANGES` entries until at most `cap`
/// remain.
pub(crate) fn enforce_ip_changes_cap(map: &mut IpChangesMap, cap: usize) {
    while map.len() > cap {
        let Some(oldest) = map
            .iter()
            .min_by_key(|(_, (changed, _))| *changed)
            .map(|(id, _)| id.clone())
        else {
            break;
        };
        map.remove(&oldest);
    }
}

/// Periodic maintenance for the IP tracking maps: drop entries whose windows
/// are over and keep both maps under their cap.
pub(crate) async fn sweep_ip_tracking() {
    let now = Instant::now();
    let cap = max_tracked_ips();
    {
        let mut blocker = IP_BLOCKER.lock().await;
        prune_ip_blocker(&mut blocker, now);
        enforce_ip_blocker_cap(&mut blocker, cap);
    }
    {
        let mut changes = IP_CHANGES.lock().await;
        prune_ip_changes(&mut changes, now);
        enforce_ip_changes_cap(&mut changes, cap);
    }
}

/// Apply the per-source-IP registration limit to `ip`/`id`, pruning and
/// bounding the map on first sight of a new source. Returns false when the
/// source is over its limit.
pub(crate) fn ip_blocker_allow(
    map: &mut IpBlockMap,
    ip: &str,
    id: &str,
    now: Instant,
    cap: usize,
    max_burst: u32,
    max_ids: usize,
) -> bool {
    if let Some(old) = map.get_mut(ip) {
        let counter = &mut old.0;
        if secs_since(now, counter.1) > IP_BLOCK_DUR {
            counter.0 = 0;
        }
        // The limit is the number of registrations allowed, so the check
        // runs against the count already made.
        if counter.0 >= max_burst {
            return false;
        }
        counter.0 += 1;
        counter.1 = now;

        let counter = &mut old.1;
        let is_new = counter.0.get(id).is_none();
        if secs_since(now, counter.1) > DAY_SECONDS {
            counter.0.clear();
        } else if counter.0.len() >= max_ids {
            return !is_new;
        }
        if is_new {
            counter.0.insert(id.to_owned());
        }
        counter.1 = now;
        true
    } else {
        // The first attempt counts too, like every later one: burst 1 and
        // the id already in its set, so the limit is exact.
        map.insert(
            ip.to_owned(),
            ((1, now), (HashSet::from([id.to_owned()]), now)),
        );
        if map.len() > cap {
            prune_ip_blocker(map, now);
            enforce_ip_blocker_cap(map, cap);
        }
        true
    }
}

/// Track one IP change of `id` in `IP_CHANGES`, pruning and bounding the map.
pub(crate) fn record_ip_change_locked(
    map: &mut IpChangesMap,
    id: &str,
    ip: &str,
    now: Instant,
    cap: usize,
) {
    if let Some((tm, ips)) = map.get_mut(id) {
        if secs_since(now, *tm) > IP_CHANGE_DUR {
            *tm = now;
            ips.clear();
            ips.insert(ip.to_owned(), 1);
        } else if let Some(v) = ips.get_mut(ip) {
            *v += 1;
        } else if ips.len() < MAX_IPS_PER_ID {
            ips.insert(ip.to_owned(), 1);
        }
    } else {
        map.insert(id.to_owned(), (now, HashMap::from([(ip.to_owned(), 1)])));
        if map.len() > cap {
            prune_ip_changes(map, now);
            enforce_ip_changes_cap(map, cap);
        }
    }
}

pub(crate) async fn record_ip_change(id: &str, ip: &str) {
    let mut lock = IP_CHANGES.lock().await;
    record_ip_change_locked(&mut lock, id, ip, Instant::now(), max_tracked_ips());
}

#[derive(Debug, Default, Serialize, Deserialize, Clone)]
pub(crate) struct PeerInfo {
    #[serde(default)]
    pub(crate) ip: String,
    /// Canonical v1 deployment receipt binding the registration GUID to its
    /// organization claim/assignment grant. Serialized only when present so a
    /// registration without a grant keeps the historical `{"ip":"..."}` shape.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(crate) deploy_receipt: Option<String>,
}

pub(crate) struct Peer {
    pub(crate) socket_addr: SocketAddr,
    /// The online predicate of the registration. The eviction sweep must not
    /// reuse it: a peer can be idle for a punch without being online.
    pub(crate) last_reg_time: Instant,
    /// Lock-free state shared with the map entry; see [`PeerStamp`].
    pub(crate) stamp: Arc<PeerStamp>,
    pub(crate) guid: Vec<u8>,
    pub(crate) uuid: Bytes,
    pub(crate) pk: Bytes,
    /// Raw `peer.status` marker: NULL or zero is enabled, anything else is
    /// disabled.
    pub(crate) status: Option<i64>,
    /// When `status` was last read from the persisted row. Bounds how long a
    /// cached marker may be reused by the admission paths.
    pub(crate) status_checked: Instant,
    pub(crate) info: PeerInfo,
    pub(crate) reg_pk: (u32, Instant), // how often register_pk
    /// When the persisted `last_seen` was last written. The database
    /// conditional update enforces the actual bound; this only keeps a
    /// registration packet from running that statement every time.
    pub(crate) last_seen_written: Instant,
}

impl Default for Peer {
    fn default() -> Self {
        Self {
            socket_addr: "0.0.0.0:0".parse().unwrap(),
            last_reg_time: get_expired_time(),
            stamp: Default::default(),
            guid: Vec::new(),
            uuid: Bytes::new(),
            pk: Bytes::new(),
            status: None,
            status_checked: get_expired_time(),
            info: Default::default(),
            reg_pk: (0, get_expired_time()),
            last_seen_written: get_expired_time(),
        }
    }
}

/// How long a cached `status` marker may be reused before it is re-read from
/// the database. Registration and admission paths refresh within this bound,
/// so a persisted Disable or Enable is observed shortly after the change
/// without one query per packet.
pub(crate) const STATUS_REFRESH_INTERVAL: Duration = Duration::from_secs(1);

/// `peer.status` mapping shared with the registration projections: NULL or
/// zero means enabled, any other marker means disabled.
pub(crate) fn is_status_disabled(status: Option<i64>) -> bool {
    !matches!(status, None | Some(0))
}

/// Current unix time in seconds, the unit of [`PeerStamp::last_access`].
fn unix_seconds() -> u64 {
    (hbb_common::get_time() / 1000) as u64
}

impl Peer {
    pub(crate) fn is_disabled(&self) -> bool {
        is_status_disabled(self.status)
    }
}

/// The part of a cached peer readable without the peer lock: last access and
/// the eviction state stamp. Shared between [`Peer`] (updated while its write
/// lock is held) and [`PeerEntry`] (read by the sweep and fast paths).
pub(crate) struct PeerStamp {
    /// Unix seconds of the last access. Targeted operations that use a
    /// registration refresh it (`get`, `get_or`, `get_pk`, punch/relay
    /// resolution, rename, `update_addr`, `update_pk`); online-state queries
    /// (`online_count`, `is_peer_online`, `peers_online_state`) and
    /// administrative projections deliberately do not, because they scan many
    /// entries and a monitor would keep every listed id alive forever.
    pub(crate) last_access: AtomicU64,
    /// State stamp: bumped by every mutation of the identity, online, status
    /// or access fields. The sweep re-reads it under the map write lock
    /// without taking the peer lock, so a peer changed in place after the
    /// sweep's read is not evicted.
    pub(crate) generation: AtomicU64,
}

impl Default for PeerStamp {
    fn default() -> Self {
        Self {
            last_access: AtomicU64::new(unix_seconds()),
            generation: AtomicU64::new(0),
        }
    }
}

impl PeerStamp {
    /// Bump the state stamp. Every mutation of the registration, online,
    /// status or access fields must call it while the peer write lock is held
    /// (or through [`PeerStamp::touch_access`]).
    fn mark_changed(&self) {
        self.generation.fetch_add(1, Ordering::AcqRel);
    }

    /// Record an access without the peer lock: `last_access` is the only
    /// field this may change.
    pub(crate) fn touch_access(&self) {
        self.last_access.store(unix_seconds(), Ordering::Relaxed);
        self.mark_changed();
    }
}

/// One cached peer: the locked registration state plus the atomics that the
/// eviction sweep and read-only fast paths may touch without it.
///
/// It derefs to the state lock, so every existing `peer.read()`/`peer.write()`
/// keeps working, while `peer.stamp` needs no guard.
pub(crate) struct PeerEntry {
    state: RwLock<Peer>,
    pub(crate) stamp: Arc<PeerStamp>,
}

impl Deref for PeerEntry {
    type Target = RwLock<Peer>;

    fn deref(&self) -> &Self::Target {
        &self.state
    }
}

impl Default for PeerEntry {
    fn default() -> Self {
        let stamp = Arc::new(PeerStamp::default());
        Self {
            state: RwLock::new(Peer {
                stamp: stamp.clone(),
                ..Default::default()
            }),
            stamp,
        }
    }
}

impl PeerEntry {
    /// Refresh the last access of this cached peer without taking its lock.
    pub(crate) fn touch_access(&self) {
        self.stamp.touch_access();
    }
}

pub(crate) type LockPeer = Arc<PeerEntry>;

/// Cadence of the batched `last_seen` flush. With the 30 s per-device write
/// interval, a persisted `last_seen` is at most the write interval plus this
/// flush interval behind a device that keeps registering, and a restart
/// between two flushes loses at most that same window.
pub(crate) const LAST_SEEN_FLUSH_INTERVAL: Duration = Duration::from_secs(1);

/// Registrations whose `last_seen` is marked but not yet persisted. Bounded by
/// the registrations that can hold a peer entry: one entry per id, and a later
/// mark overwrites the instant.
#[derive(Default)]
pub(crate) struct LastSeenPending {
    entries: StdMutex<HashMap<String, i64>>,
}

impl LastSeenPending {
    fn mark(&self, id: &str, now: i64) {
        let mut entries = self
            .entries
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        entries.insert(id.to_owned(), now);
    }

    /// Take the pending marks, leaving the map empty.
    fn take(&self) -> Vec<(String, i64)> {
        let mut entries = self
            .entries
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        std::mem::take(&mut *entries).into_iter().collect()
    }

    #[cfg(test)]
    fn len(&self) -> usize {
        self.entries.lock().unwrap().len()
    }
}

/// Test-only pause between the persisted pre-read and the insert of a new
/// registration. It lets a test interleave an administrative lifecycle
/// command exactly inside the window the peer write lock closes.
#[cfg(test)]
pub(crate) struct PreReadPause {
    pub(crate) reached: hbb_common::tokio::sync::mpsc::UnboundedSender<()>,
    pub(crate) resume: hbb_common::tokio::sync::oneshot::Receiver<()>,
}

type RegistrationLock = Arc<Mutex<()>>;

/// How many acquisitions pass between registration-lock prune sweeps.
///
/// A sweep is a full map scan, so running it on every registration made the
/// cost grow with the number of ids. Between two sweeps at most this many
/// entries are added, and a sweep removes every entry that no registration
/// holds or waits on: the map stays bounded by the registrations in flight
/// plus this interval, and cleanup is O(1) amortized.
pub(crate) const REGISTRATION_LOCK_PRUNE_EVERY: usize = 64;

#[derive(Default)]
struct RegistrationLocks {
    map: HashMap<String, RegistrationLock>,
    since_prune: usize,
}

/// Why [`PeerMap::get_or`] could not hand out a registration slot.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum GetOrError {
    /// The map is at its entry cap and holds nothing evictable.
    AtCapacity,
    /// The persisted registration could not be read. The id's state is
    /// unknown: it must not be treated as unregistered.
    Database,
}

/// Marker for an in-flight registration: its peer-map entry is never evicted
/// until the guard is dropped. Pins are reference counted because two
/// registrations for the same id may overlap.
pub(crate) struct RegistrationPin {
    pinned: Arc<StdMutex<HashMap<String, usize>>>,
    id: String,
}

impl Drop for RegistrationPin {
    fn drop(&mut self) {
        let mut pinned = self
            .pinned
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if let Some(count) = pinned.get_mut(&self.id) {
            *count -= 1;
            if *count == 0 {
                pinned.remove(&self.id);
            }
        }
    }
}

pub(crate) static PEER_MAP_REJECTIONS: DropCounter =
    DropCounter::new("peer map (nothing evictable at the cap)");
pub(crate) static REGISTERED_PEER_REJECTIONS: DropCounter = DropCounter::new("registered peer cap");

#[derive(Clone)]
pub(crate) struct PeerMap {
    map: Arc<RwLock<HashMap<String, LockPeer>>>,
    // Serializes registrations per id; see `lock_registration`.
    registration_locks: Arc<Mutex<RegistrationLocks>>,
    // Rotating start of the eviction sweep window; see `sweep`.
    sweep_cursor: Arc<AtomicUsize>,
    /// Ids with a registration in flight. Such an entry is never evicted:
    /// dropping it would make a successful registration unreachable.
    pinned: Arc<StdMutex<HashMap<String, usize>>>,
    max_peers: usize,
    /// 0 means unlimited. An operator policy, not a commercial quota.
    max_registered_peers: usize,
    /// Last cap-triggered sweep, to keep sweeps at the cap from amplifying load.
    last_cap_sweep: Arc<StdMutex<Option<Instant>>>,
    cap_sweep_interval: Duration,
    /// `last_seen` marks waiting for the next batched flush.
    last_seen: Arc<LastSeenPending>,
    /// Test-only count of peer-presence locks taken by online listings, so a
    /// test can prove a page touches only its own records.
    #[cfg(test)]
    presence_locks: Arc<AtomicUsize>,
    pub(crate) db: database::Database,
    #[cfg(test)]
    pre_read_pause: Arc<std::sync::Mutex<Option<PreReadPause>>>,
}

/// How many cached peers one sweep may process: peer locks and cloned
/// entries are bounded by this, not by the map size.
pub(crate) const PEER_SWEEP_BATCH: usize = 1000;

/// How many map entries one sweep may inspect while selecting its candidates.
/// The selection rotates, so a full pass over a larger map takes several
/// sweeps instead of holding the read lock over the whole map.
pub(crate) const PEER_SWEEP_SCAN_BUDGET: usize = 100_000;

/// How often HBBS sweeps the peer cache.
pub(crate) const PEER_SWEEP_INTERVAL: Duration = Duration::from_secs(60);

/// Minimum idle age before a sweep may evict a cached registration. The
/// database is authoritative and reloads it on demand.
///
/// This is not a residency bound. The sweep rotates through a bounded scan,
/// so a full pass over a large map can take many sweeps; and an entry is kept
/// while it is online no matter how old its access is. The memory bound is
/// therefore "one entry per registered id plus rate-limited placeholders",
/// not a hard cap: no cap that always keeps online peers exists, because an
/// online registration must stay cached to answer punches.
pub(crate) const PEER_TTL: Duration = Duration::from_secs(600);

/// Minimum idle age before a sweep may evict an unused placeholder. It
/// carries no persisted state and a refused registration leaves one behind,
/// so it expires sooner than a registration.
pub(crate) const PEER_PLACEHOLDER_TTL: Duration = Duration::from_secs(60);

/// One eviction candidate: the map key and allocation seen during the scan,
/// plus its state stamp at that moment.
struct SweepCandidate {
    id: String,
    peer: LockPeer,
    generation: u64,
}

/// Tunables of one eviction sweep. Production uses [`SweepLimits::default`],
/// which is the constants above; tests and the memory measurement inject
/// shorter TTLs or smaller bounds without changing those defaults.
#[derive(Clone, Copy)]
pub(crate) struct SweepLimits {
    /// Most candidates one sweep processes.
    pub(crate) batch: usize,
    /// Most map entries one sweep inspects.
    pub(crate) scan: usize,
    /// Minimum idle age of a cached registration.
    pub(crate) ttl: Duration,
    /// Minimum idle age of an empty placeholder.
    pub(crate) placeholder_ttl: Duration,
}

impl Default for SweepLimits {
    fn default() -> Self {
        Self {
            batch: PEER_SWEEP_BATCH,
            scan: PEER_SWEEP_SCAN_BUDGET,
            ttl: PEER_TTL,
            placeholder_ttl: PEER_PLACEHOLDER_TTL,
        }
    }
}

/// Parse the optional persisted-registration cap.
///
/// Unset or empty means unlimited (`0`). An explicitly invalid value aborts
/// startup instead of silently becoming unlimited: an operator who set a cap
/// must never end up with none.
fn registered_peer_limit(raw: Option<String>) -> ResultType<usize> {
    match raw {
        None => Ok(0),
        Some(raw) => {
            let value = raw.trim();
            if value.is_empty() {
                return Ok(0);
            }
            value.parse::<usize>().map_err(|_| {
                hbb_common::anyhow::anyhow!(
                    "Invalid HBBS_MAX_REGISTERED_PEERS={raw:?}: use 0 for unlimited or a positive integer"
                )
            })
        }
    }
}

impl PeerMap {
    #[cfg(test)]
    pub(crate) fn with_db(db: database::Database) -> Self {
        Self::for_test(db, DEFAULT_MAX_PEERS_IN_MEMORY, 0)
    }

    /// Number of registration-lock entries, for tests of the prune bound.
    #[cfg(test)]
    pub(crate) async fn registration_lock_count(&self) -> usize {
        self.registration_locks.lock().await.map.len()
    }

    /// Serialize registrations of one id without a global registration lock.
    ///
    /// Hold the returned guard for the whole registration transaction
    /// (identity check, persistence, publication of the confirmed state).
    /// Different ids get different guards and stay independent. Entries are
    /// pruned every [`REGISTRATION_LOCK_PRUNE_EVERY`] acquisitions once no
    /// registration holds or waits on them, so the map stays bounded by the
    /// registrations actually in flight plus that interval.
    #[inline]
    pub(crate) async fn lock_registration(&self, id: &str) -> OwnedMutexGuard<()> {
        let lock = {
            let mut state = self.registration_locks.lock().await;
            let lock = state
                .map
                .entry(id.to_owned())
                .or_insert_with(|| Arc::new(Mutex::new(())))
                .clone();
            state.since_prune += 1;
            if state.since_prune >= REGISTRATION_LOCK_PRUNE_EVERY {
                state.since_prune = 0;
                // `lock` keeps this id's entry alive. An entry whose only owner
                // is the map has no holder and no waiter left.
                state.map.retain(|_, v| Arc::strong_count(v) > 1);
            }
            lock
        };
        lock.lock_owned().await
    }

    /// Pin `id` for the duration of an in-flight registration. Pinned entries
    /// are never evicted from the peer map.
    ///
    /// The map read lock is taken while the pin is recorded, in the same
    /// map-then-pinned order the eviction path uses. That closes the window in
    /// which a sweep could have decided to evict an entry just before its
    /// registration pinned it: a sweep needs the map write lock.
    pub(crate) async fn pin_registration(&self, id: &str) -> RegistrationPin {
        let pinned = {
            let _map = self.map.read().await;
            let mut pinned = self
                .pinned
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            *pinned.entry(id.to_owned()).or_insert(0) += 1;
            pinned
        };
        drop(pinned);
        RegistrationPin {
            pinned: self.pinned.clone(),
            id: id.to_owned(),
        }
    }

    /// Whether a registration for `id` is in flight.
    fn is_pinned(&self, id: &str) -> bool {
        self.pinned
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
            .get(id)
            .copied()
            .unwrap_or(0)
            > 0
    }

    /// Whether an entry can be dropped without making a reachable peer
    /// vanish. A fresh registration is live; a placeholder is kept while a
    /// registration attempt (successful or not) is recent; a cached database
    /// peer is authoritative in the database and reloads on demand.
    fn evictable(peer: &Peer) -> bool {
        let stale = |time: Instant| time.elapsed().as_millis() >= REG_TIMEOUT_MS;
        if !stale(peer.last_reg_time) {
            return false;
        }
        if peer.guid.is_empty() {
            stale(peer.reg_pk.1)
        } else {
            true
        }
    }

    /// Drop stale entries to make room at the cap. Called with the map write
    /// lock held; the pinned map and the sweep mark are short-lived standard
    /// mutexes, never held across an await.
    fn sweep_capacity_locked(&self, map: &mut HashMap<String, LockPeer>) {
        {
            let mut last = self
                .last_cap_sweep
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            if last
                .map(|time| time.elapsed() < self.cap_sweep_interval)
                .unwrap_or(false)
            {
                return;
            }
            *last = Some(Instant::now());
        }
        let pinned = self
            .pinned
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let stale: Vec<String> = map
            .iter()
            .filter(|(id, peer)| {
                pinned.get(*id).copied().unwrap_or(0) == 0
                    && peer
                        .try_read()
                        .map(|peer| Self::evictable(&peer))
                        .unwrap_or(false)
            })
            .map(|(id, _)| id.clone())
            .collect();
        for id in stale {
            // Re-check under the write lock: a registration may have refreshed
            // the entry after the read-only check above. `try_write` fails
            // instead of waiting when someone is using the entry, and a failed
            // acquire keeps it.
            let Some(peer) = map.get(&id).cloned() else {
                continue;
            };
            if pinned.get(&id).copied().unwrap_or(0) > 0 {
                continue;
            }
            let Ok(peer) = peer.try_write() else {
                continue;
            };
            if Self::evictable(&peer) {
                map.remove(&id);
            }
        }
    }

    /// Insert `id` unless the map is full of entries that must be kept.
    /// Stale entries are swept first; returns false when nothing is evictable.
    fn insert_locked(&self, map: &mut HashMap<String, LockPeer>, id: &str, peer: LockPeer) -> bool {
        if map.contains_key(id) {
            map.insert(id.to_owned(), peer);
            return true;
        }
        if map.len() >= self.max_peers {
            self.sweep_capacity_locked(map);
            if map.len() >= self.max_peers {
                return false;
            }
        }
        map.insert(id.to_owned(), peer);
        true
    }

    pub(crate) async fn new() -> ResultType<Self> {
        let db = std::env::var("DB_URL").unwrap_or({
            let mut db = "db_v2.sqlite3".to_owned();
            #[cfg(all(windows, not(debug_assertions)))]
            {
                if let Some(path) = hbb_common::config::Config::icon_path().parent() {
                    db = format!("{}\\{}", path.to_str().unwrap_or("."), db);
                }
            }
            #[cfg(not(windows))]
            {
                db = format!("./{db}");
            }
            db
        });
        log::info!("DB_URL={}", db);
        let max_peers = positive_usize_or_default(
            "HBBS_MAX_PEERS_IN_MEMORY",
            env_with_dash_alias("HBBS_MAX_PEERS_IN_MEMORY"),
            DEFAULT_MAX_PEERS_IN_MEMORY,
        );
        let max_registered_peers =
            registered_peer_limit(env_with_dash_alias("HBBS_MAX_REGISTERED_PEERS"))?;
        log::info!(
            "HBBS_MAX_PEERS_IN_MEMORY={}, HBBS_MAX_REGISTERED_PEERS={}",
            max_peers,
            max_registered_peers
        );
        let pm = Self {
            map: Default::default(),
            registration_locks: Default::default(),
            sweep_cursor: Default::default(),
            pinned: Default::default(),
            max_peers,
            max_registered_peers,
            last_cap_sweep: Default::default(),
            cap_sweep_interval: SWEEP_INTERVAL,
            last_seen: Default::default(),
            #[cfg(test)]
            presence_locks: Default::default(),
            db: database::Database::new(&db).await?,
            #[cfg(test)]
            pre_read_pause: Default::default(),
        };
        Ok(pm)
    }

    /// Construct a map around an existing database with the default caps.
    #[cfg(test)]
    pub(crate) fn with_database(db: database::Database) -> Self {
        Self::for_test(db, DEFAULT_MAX_PEERS_IN_MEMORY, 0)
    }

    /// Construct a map around an existing database with explicit caps.
    #[cfg(test)]
    pub(crate) fn for_test(
        db: database::Database,
        max_peers: usize,
        max_registered_peers: usize,
    ) -> Self {
        Self {
            map: Default::default(),
            registration_locks: Default::default(),
            sweep_cursor: Default::default(),
            pinned: Default::default(),
            max_peers,
            max_registered_peers,
            last_cap_sweep: Default::default(),
            // Tests must not depend on wall-clock time between operations.
            cap_sweep_interval: Duration::ZERO,
            last_seen: Default::default(),
            #[cfg(test)]
            presence_locks: Default::default(),
            db,
            pre_read_pause: Default::default(),
        }
    }

    /// Arm a one-shot pause between the persisted pre-read and the insert of a
    /// new registration. Test-only.
    #[cfg(test)]
    pub(crate) fn install_pre_read_pause(&self, pause: PreReadPause) {
        *self.pre_read_pause.lock().unwrap() = Some(pause);
    }

    /// Re-read one cached registration's `status` marker when the bounded
    /// interval elapsed. The caller holds the peer write lock.
    pub(crate) async fn refresh_status_locked(&self, id: &str, peer: &mut Peer) {
        if peer.status_checked.elapsed() < STATUS_REFRESH_INTERVAL {
            return;
        }
        // Advance before reading so a failing database is retried at the same
        // bounded rate instead of on every packet.
        peer.status_checked = Instant::now();
        match self.db.get_peer(id).await {
            Ok(Some(row)) => peer.status = row.status,
            Ok(None) => {}
            Err(err) => log::error!("db.get_peer({}) failed: {}", id, err),
        }
        peer.stamp.mark_changed();
    }

    /// Refresh one cached peer's `status` within its bound.
    pub(crate) async fn refresh_status(&self, id: &str, peer: &LockPeer) {
        let mut p = peer.write().await;
        self.refresh_status_locked(id, &mut p).await;
    }

    /// Apply a confirmed persisted `status` marker to every cached
    /// registration carrying `guid` and refresh its stamp, so admission uses
    /// the new marker immediately instead of after the bounded interval.
    pub(crate) async fn apply_cached_status(&self, guid: &[u8], status: Option<i64>) {
        self.apply_cached_status_to(guid, status, None).await;
    }

    /// Apply a confirmed persisted `status` marker to every cached
    /// registration carrying `guid` except `skip`, whose marker the caller
    /// already applied under its write lock. Re-locking `skip` here could
    /// overwrite a newer confirmed marker with this stale sweep.
    pub(crate) async fn apply_cached_status_except(
        &self,
        guid: &[u8],
        status: Option<i64>,
        skip: &LockPeer,
    ) {
        self.apply_cached_status_to(guid, status, Some(skip)).await;
    }

    async fn apply_cached_status_to(
        &self,
        guid: &[u8],
        status: Option<i64>,
        skip: Option<&LockPeer>,
    ) {
        let peers: Vec<LockPeer> = self.map.read().await.values().cloned().collect();
        for peer in peers {
            if skip.is_some_and(|skip| Arc::ptr_eq(&peer, skip)) {
                continue;
            }
            let mut p = peer.write().await;
            if p.guid == guid {
                p.status = status;
                p.status_checked = Instant::now();
                p.stamp.mark_changed();
            }
        }
    }

    /// Drop every cached registration carrying `guid` after its persisted row
    /// was deleted. A later registration for the same id starts from a fresh
    /// placeholder instead of inheriting the deleted identity.
    ///
    /// The map lock is not held while a peer lock is awaited: a peer lock held
    /// across a policy exchange would otherwise stall every map access. The
    /// snapshot is revalidated by identity before removal, so an id
    /// re-registered in between is not removed by this sweep.
    pub(crate) async fn remove_cached_by_guid(&self, guid: &[u8]) {
        let peers: Vec<(String, LockPeer)> = self
            .map
            .read()
            .await
            .iter()
            .map(|(id, peer)| (id.clone(), peer.clone()))
            .collect();
        let mut stale = Vec::new();
        for (id, peer) in peers {
            let matches = peer.read().await.guid == guid;
            if matches {
                stale.push((id, peer));
            }
        }
        if stale.is_empty() {
            return;
        }
        let mut map = self.map.write().await;
        for (id, peer) in stale {
            if map
                .get(&id)
                .is_some_and(|current| Arc::ptr_eq(current, &peer))
            {
                map.remove(&id);
            }
        }
    }

    /// Refresh one cached peer's last access so the eviction sweep keeps it.
    /// Only the peer's atomics change, so no lock is taken.
    pub(crate) fn touch(&self, peer: &LockPeer) {
        peer.touch_access();
    }

    /// Evict up to `limits.batch` cached peers that are offline and have been
    /// unused for their TTL ([`SweepLimits::ttl`], or
    /// [`SweepLimits::placeholder_ttl`] for a peer with no persisted
    /// identity). Returns how many entries were removed.
    ///
    /// The map lock is never held while a peer lock is awaited: the candidate
    /// window is snapshotted under the read lock and released first, so a peer
    /// lock held by a slow registration cannot stall map access. An entry is
    /// removed only when the map still holds the same allocation
    /// (`Arc::ptr_eq`) and its state stamp is unchanged, so a peer reloaded,
    /// renamed or re-registered in place meanwhile is not removed.
    ///
    /// The window rotates across sweeps and is capped by `limits.scan`, so a
    /// permanently online population in front of the map cannot starve the
    /// rest of the cache and the read lock is never held over an unbounded
    /// scan.
    pub(crate) async fn sweep(&self, online_timeout_ms: u128, limits: SweepLimits) -> usize {
        let stale = self.sweep_candidates(online_timeout_ms, limits).await;
        self.evict_candidates(stale).await
    }

    /// Select up to `limits.batch` eviction candidates by scanning at most
    /// `limits.scan` map entries from the rotation cursor (wrapping once).
    ///
    /// `last_access` is read atomically first, so only entries idle for at
    /// least the shortest TTL take a peer read lock. The state stamp is read
    /// under that lock and travels with the candidate for the removal phase.
    async fn sweep_candidates(
        &self,
        online_timeout_ms: u128,
        limits: SweepLimits,
    ) -> Vec<SweepCandidate> {
        let now = unix_seconds();
        let mut snapshot = Vec::new();
        {
            let map = self.map.read().await;
            let len = map.len();
            if len == 0 || limits.batch == 0 || limits.scan == 0 {
                return Vec::new();
            }
            let batch = limits.batch.min(len);
            let scan = limits.scan.min(len);
            // A partial window advances by its whole span; a full window
            // advances by the processed batch so the selection still rotates.
            let step = if scan < len { scan } else { batch };
            let start = self.sweep_cursor.fetch_add(step, Ordering::Relaxed) % len;
            // Positions are relative to the cursor and wrap once. std HashMap
            // has no positional access, so reaching the cursor costs O(start)
            // pointer steps, but nothing is allocated and at most `scan`
            // entries are inspected.
            for (id, peer) in map.iter().skip(start).chain(map.iter()).take(scan) {
                if snapshot.len() == batch {
                    break;
                }
                if now.saturating_sub(peer.stamp.last_access.load(Ordering::Relaxed))
                    < limits.placeholder_ttl.as_secs()
                {
                    continue;
                }
                snapshot.push((id.clone(), peer.clone()));
            }
        }
        // Peer locks are taken with the map lock released.
        let mut stale = Vec::new();
        for (id, peer) in snapshot {
            // A registration in flight must never be evicted: dropping its
            // entry would make a successful registration unreachable.
            if self.is_pinned(&id) {
                continue;
            }
            let (expired, generation) = {
                let p = peer.read().await;
                let ttl = if p.guid.is_empty() {
                    limits.placeholder_ttl
                } else {
                    limits.ttl
                };
                (
                    !is_online(&p, online_timeout_ms)
                        && now.saturating_sub(peer.stamp.last_access.load(Ordering::Relaxed))
                            >= ttl.as_secs(),
                    peer.stamp.generation.load(Ordering::Acquire),
                )
            };
            if expired {
                stale.push(SweepCandidate {
                    id,
                    peer,
                    generation,
                });
            }
        }
        stale
    }

    /// Remove the candidates that are still the map's allocation and have not
    /// changed since their read. The state stamp is re-read under the map
    /// write lock without a peer lock or an await.
    async fn evict_candidates(&self, stale: Vec<SweepCandidate>) -> usize {
        if stale.is_empty() {
            return 0;
        }
        let mut removed = 0;
        let mut map = self.map.write().await;
        for candidate in stale {
            // Re-check the pin under the map write lock: a registration that
            // pinned after the candidate was selected must keep its entry.
            if self.is_pinned(&candidate.id) {
                continue;
            }
            let unchanged = map.get(&candidate.id).is_some_and(|current| {
                Arc::ptr_eq(current, &candidate.peer)
                    && current.stamp.generation.load(Ordering::Acquire) == candidate.generation
            });
            if unchanged {
                map.remove(&candidate.id);
                removed += 1;
            }
        }
        removed
    }

    /// Mark `last_seen` for a persisted registration at the current time.
    /// The caller holds the peer write lock; this only touches memory, the
    /// next [`PeerMap::flush_last_seen`] persists the marks in one batch.
    pub(crate) fn touch_last_seen(&self, id: &str, peer: &mut Peer) -> bool {
        self.touch_last_seen_at(id, peer, hbb_common::get_time() / 1000)
    }

    /// Mark `last_seen` for a persisted registration at `now` (unix seconds).
    /// The persisted value is written at most once per
    /// [`database::LAST_SEEN_WRITE_INTERVAL_SECONDS`] per device (the database
    /// statement also enforces that condition), and the mark is flushed within
    /// [`LAST_SEEN_FLUSH_INTERVAL`]. Returns whether a mark was queued.
    pub(crate) fn touch_last_seen_at(&self, id: &str, peer: &mut Peer, now: i64) -> bool {
        if peer.guid.is_empty()
            || peer.last_seen_written.elapsed()
                < Duration::from_secs(database::LAST_SEEN_WRITE_INTERVAL_SECONDS as u64)
        {
            return false;
        }
        // Advance before queuing so a failing database is retried at the same
        // bounded rate instead of on every packet.
        peer.last_seen_written = Instant::now();
        self.last_seen.mark(id, now);
        true
    }

    /// Persist the queued `last_seen` marks in as few transactions as their
    /// count requires. Returns the number of rows actually written. A failed
    /// flush drops the batch and is logged: the next mark for a device comes
    /// after the write interval, exactly like a synchronous retry.
    pub(crate) async fn flush_last_seen(&self) -> usize {
        let batch = self.last_seen.take();
        if batch.is_empty() {
            return 0;
        }
        match self.db.touch_peers_last_seen(&batch).await {
            Ok(written) => written,
            Err(err) => {
                log::error!(
                    "db.touch_peers_last_seen failed for {} registrations: {}",
                    batch.len(),
                    err
                );
                0
            }
        }
    }

    /// Flush queued `last_seen` marks once per [`LAST_SEEN_FLUSH_INTERVAL`] on
    /// a background task, off the rendezvous loop.
    pub(crate) fn spawn_last_seen_flusher(&self) -> hbb_common::tokio::task::JoinHandle<()> {
        let pm = self.clone();
        hbb_common::tokio::spawn(async move {
            let mut timer = interval(LAST_SEEN_FLUSH_INTERVAL);
            // A slow database delays the next flush instead of bursting.
            timer.set_missed_tick_behavior(MissedTickBehavior::Delay);
            loop {
                timer.tick().await;
                pm.flush_last_seen().await;
            }
        })
    }

    /// Insert a new registration for `id` and publish it in memory. The
    /// caller holds the peer write lock and has cleared any inherited
    /// identity, so a deleted registration is not resurrected with its old
    /// GUID or assignments.
    async fn insert_registration(
        &self,
        id: &str,
        peer: &LockPeer,
        addr: SocketAddr,
        uuid: Bytes,
        pk: Bytes,
        mut info: PeerInfo,
        policy: &dyn RegistrationPolicy,
    ) -> register_pk_response::Result {
        use register_pk_response::Result::{
            ID_EXISTS, INVALID_ID_FORMAT, NOT_DEPLOYED, NOT_SUPPORT, OK, SERVER_ERROR,
            UUID_MISMATCH,
        };

        enum NewRegistration {
            Existing,
            Allow,
            Grant { guid: [u8; 16], receipt: String },
        }

        // Only a genuinely new registration consumes a deployment
        // authorization. A persisted row means this request updates or adopts
        // an existing identity, which the continuity checks below decide and
        // which never queries the deployment policy. Same-id registrations are
        // serialized by the caller's registration guard, so at most one asks.
        let new_registration = match self.db.get_peer(id).await {
            Ok(None) => {
                let uuid_hex = if uuid.is_empty() {
                    "-".to_owned()
                } else {
                    bin2hex(&uuid)
                };
                let pk_hex = bin2hex(&pk);
                match policy.deploy_consume(id, &uuid_hex, &pk_hex).await {
                    Some(DeployDecision::Allow) => NewRegistration::Allow,
                    Some(DeployDecision::Grant { guid, receipt }) => {
                        NewRegistration::Grant { guid, receipt }
                    }
                    Some(DeployDecision::Deny) | None => {
                        // A deny and an undetermined answer are the same
                        // refusal: nothing is inserted and the in-memory peer
                        // stays a placeholder. The client re-runs deployment
                        // and retries.
                        log::info!("registration of {} is not deployed", id);
                        return NOT_DEPLOYED;
                    }
                }
            }
            Ok(Some(_)) => NewRegistration::Existing,
            Err(err) => {
                log::error!("db.get_peer failed: {}", err);
                return SERVER_ERROR;
            }
        };

        // Test-only: let a test interleave an administrative lifecycle command
        // between the pre-read and the insert.
        #[cfg(test)]
        {
            let pause = self.pre_read_pause.lock().unwrap().take();
            if let Some(pause) = pause {
                let _ = pause.reached.send(());
                let _ = pause.resume.await;
            }
        }

        let insert_outcome = match &new_registration {
            NewRegistration::Grant { guid, receipt } => {
                info.deploy_receipt = Some(receipt.clone());
                let Some(info_str) = peer_info_str(&info, id) else {
                    return INVALID_ID_FORMAT;
                };
                self.db
                    .insert_peer_bounded_with_guid(
                        guid,
                        id,
                        &uuid,
                        &pk,
                        &info_str,
                        self.max_registered_peers,
                    )
                    .await
            }
            NewRegistration::Allow | NewRegistration::Existing => {
                info.deploy_receipt = None;
                let Some(info_str) = peer_info_str(&info, id) else {
                    return INVALID_ID_FORMAT;
                };
                self.db
                    .insert_peer_bounded(id, &uuid, &pk, &info_str, self.max_registered_peers)
                    .await
            }
        };

        match insert_outcome {
            Ok(database::InsertPeerOutcome::Inserted(guid)) => {
                {
                    let mut w = peer.write().await;
                    w.guid = guid;
                    w.uuid = uuid;
                    w.pk = pk;
                    w.status = None;
                    w.status_checked = Instant::now();
                    w.info = info;
                    w.socket_addr = addr;
                    w.last_reg_time = Instant::now();
                    w.stamp.touch_access();
                    self.touch_last_seen(id, &mut w);
                }
                OK
            }
            Ok(database::InsertPeerOutcome::IdExists) => {
                // Another request won the insert, or the generated/grant GUID
                // collided. Adopt the persisted row for this id only when it
                // carries the same identity; a GUID collision under another id
                // has no row here and is a server error, never a substituted
                // identity or receipt.
                let persisted = match self.db.get_peer(id).await {
                    Ok(Some(row)) => row,
                    Ok(None) => {
                        log::error!("id {} is taken but has no persisted row", id);
                        return SERVER_ERROR;
                    }
                    Err(err) => {
                        log::error!("db.get_peer failed: {}", err);
                        return SERVER_ERROR;
                    }
                };
                if persisted.uuid.as_slice() != uuid.as_ref() {
                    // The id genuinely belongs to another identity.
                    return ID_EXISTS;
                }
                // The id already carries this identity with another key, so
                // adopting it replaces the key like a normal registration.
                // HBBS-local registration mutations are serialized by the
                // registration guard, but API-side assignment changes are not
                // distributed-locked with HBBS: the policy answer is a
                // snapshot. The residual window is bounded by the check
                // before and the revalidation after the write, and
                // fail-closed: no OK while the last observed policy is
                // managed or unavailable.
                let persisted_uuid = Bytes::from(persisted.uuid.clone());
                let key_change = persisted.pk.as_slice() != pk.as_ref();
                if key_change
                    && !registration_allowed(policy, &persisted.guid, &persisted_uuid).await
                {
                    return NOT_SUPPORT;
                }
                let persisted_info = parse_peer_info(&persisted.info);
                if persisted_info.ip != info.ip && key_change {
                    return UUID_MISMATCH;
                }
                // The persisted row's info (including its deployment receipt)
                // wins over the losing request; only the accepted IP changes.
                let mut adopted_info = persisted_info.clone();
                adopted_info.ip = info.ip.clone();
                let Some(adopted_info_str) = peer_info_str(&adopted_info, id) else {
                    return INVALID_ID_FORMAT;
                };
                match self
                    .db
                    .update_pk(&persisted.guid, id, &pk, &adopted_info_str)
                    .await
                {
                    Ok(database::UpdatePkOutcome::Updated(status)) => {
                        if key_change && !registration_allowed(policy, &persisted.guid, &uuid).await
                        {
                            let old_pk = Bytes::from(persisted.pk.clone());
                            return self
                                .revalidate_key_write(
                                    id,
                                    &persisted.guid,
                                    &old_pk,
                                    &persisted_info,
                                    &pk,
                                    &adopted_info,
                                    peer,
                                )
                                .await;
                        }
                        {
                            let mut w = peer.write().await;
                            // The cached peer for this id may be a placeholder
                            // or the losing registration; publish the adopted
                            // persisted identity.
                            w.guid = persisted.guid;
                            w.uuid = uuid;
                            w.pk = pk;
                            w.status = status;
                            w.status_checked = Instant::now();
                            w.info = adopted_info;
                            w.socket_addr = addr;
                            w.last_reg_time = Instant::now();
                            w.stamp.touch_access();
                            self.touch_last_seen(id, &mut w);
                        }
                        OK
                    }
                    Ok(database::UpdatePkOutcome::NotFound) => SERVER_ERROR,
                    Err(err) if database::is_unique_violation_err(&err) => ID_EXISTS,
                    Err(err) => {
                        log::error!("db.update_pk failed: {}", err);
                        SERVER_ERROR
                    }
                }
            }
            Ok(database::InsertPeerOutcome::Full) => {
                REGISTERED_PEER_REJECTIONS.record_with(|total| {
                    format!(
                        "registered peer cap {} reached, rejecting new registration of {}, {} so far",
                        self.max_registered_peers, id, total
                    )
                });
                register_pk_response::Result::TOO_FREQUENT
            }
            Err(err) => {
                log::error!("db.insert_peer failed: {}", err);
                SERVER_ERROR
            }
        }
    }

    /// Persist a RegisterPk registration and publish the confirmed state.
    ///
    /// The caller holds the id's registration guard, so no other registration
    /// of this id can interleave between the identity decision and this write.
    /// The peer lock is only taken for short in-memory sections, never across
    /// a policy or database await: a delayed write must not block other work
    /// on the peer (or the network loop).
    ///
    /// A changed public key is revalidated after the write: the policy answer
    /// taken before it is only a snapshot. See
    /// [`PeerMap::revalidate_key_write`].
    #[inline]
    pub(crate) async fn update_pk(
        &self,
        id: String,
        peer: &LockPeer,
        addr: SocketAddr,
        uuid: Bytes,
        pk: Bytes,
        ip: String,
        policy: &dyn RegistrationPolicy,
        prev_socket_addr: SocketAddr,
    ) -> register_pk_response::Result {
        use register_pk_response::Result::{
            ID_EXISTS, INVALID_ID_FORMAT, NOT_SUPPORT, OK, SERVER_ERROR, UUID_MISMATCH,
        };

        log::info!("update_pk {} {:?} {:?} {:?}", id, addr, uuid, pk);
        let (guid, cur_uuid, cur_pk, cur_info) = {
            let w = peer.read().await;
            (w.guid.clone(), w.uuid.clone(), w.pk.clone(), w.info.clone())
        };
        if guid.is_empty() {
            // A placeholder registration never carries a previous receipt.
            let info = PeerInfo {
                ip: ip.clone(),
                deploy_receipt: None,
            };
            return self
                .insert_registration(&id, peer, addr, uuid, pk, info, policy)
                .await;
        }
        let mut info = cur_info.clone();
        info.ip = ip.clone();
        let Some(info_str) = peer_info_str(&info, &id) else {
            return INVALID_ID_FORMAT;
        };
        // A changed key for an existing identity is a continuity decision
        // first. HBBS-local registration mutations are serialized by the
        // registration guard, but API-side assignment changes are not
        // distributed-locked with HBBS: the answer is a snapshot. The residual
        // window is bounded by this check and the revalidation after the
        // write, and fail-closed: no OK while the last observed policy is
        // managed or unavailable. A managed (or undetermined) registration
        // gets the stable NOT_SUPPORT refusal, which the client does not treat
        // as an identity rotation; an administrator clears the assignment or
        // disable through the management plane and the device then registers
        // normally.
        let key_change = cur_pk != pk;
        if cur_uuid == uuid && key_change && !registration_allowed(policy, &guid, &cur_uuid).await {
            return NOT_SUPPORT;
        }
        // Re-apply the stock identity checks against the snapshot: a
        // concurrent request may have registered this id since the caller
        // checked.
        if !cur_uuid.is_empty() && (cur_uuid != uuid || (cur_info.ip != ip && key_change)) {
            return UUID_MISMATCH;
        }
        match self.db.update_pk(&guid, &id, &pk, &info_str).await {
            Ok(database::UpdatePkOutcome::Updated(status)) => {
                if key_change && !registration_allowed(policy, &guid, &uuid).await {
                    return self
                        .revalidate_key_write(&id, &guid, &cur_pk, &cur_info, &pk, &info, peer)
                        .await;
                }
                {
                    let mut w = peer.write().await;
                    // A RegisterPeer may have refreshed the address while the
                    // write was in flight. Keep that newer address only when it
                    // belongs to the accepted registration IP (a newer port of
                    // the same device); an address of any other IP must not
                    // survive the publication, or socket_addr, info.ip and the
                    // persisted row would disagree, and later registrations
                    // from that IP would see no change and could never repair
                    // it.
                    if w.socket_addr == prev_socket_addr || w.socket_addr.ip() != addr.ip() {
                        w.socket_addr = addr;
                    }
                    w.uuid = uuid;
                    w.pk = pk;
                    w.status = status;
                    w.status_checked = Instant::now();
                    w.info = info;
                    w.last_reg_time = Instant::now();
                    w.stamp.touch_access();
                    self.touch_last_seen(&id, &mut w);
                }
                OK
            }
            Ok(database::UpdatePkOutcome::NotFound) => {
                // The row no longer matches the id this request was built
                // for. Re-read it by GUID instead of inserting a second
                // registration for the same identity.
                match self.db.get_peer_record_by_guid(&guid).await {
                    Ok(Some(row)) if row.id != id => {
                        log::warn!("update_pk {}: guid now carries id {}, refusing", id, row.id);
                        SERVER_ERROR
                    }
                    Ok(Some(_)) => {
                        log::error!("update_pk {}: row exists but update matched nothing", id);
                        SERVER_ERROR
                    }
                    Ok(None) => {
                        // The registration was deleted: follow the
                        // new-registration path with a new GUID and no
                        // inherited assignments, info or deployment receipt.
                        log::warn!("update_pk {}: registration deleted, re-inserting", id);
                        {
                            let mut w = peer.write().await;
                            w.guid.clear();
                            w.uuid.clear();
                            w.pk.clear();
                            w.status = None;
                            w.status_checked = get_expired_time();
                            w.info = PeerInfo::default();
                            w.stamp.mark_changed();
                        }
                        let fresh_info = PeerInfo {
                            ip: ip.clone(),
                            deploy_receipt: None,
                        };
                        self.insert_registration(&id, peer, addr, uuid, pk, fresh_info, policy)
                            .await
                    }
                    Err(err) => {
                        log::error!(
                            "update_pk {}: db.get_peer_record_by_guid failed: {}",
                            id,
                            err
                        );
                        SERVER_ERROR
                    }
                }
            }
            Err(err) if database::is_unique_violation_err(&err) => ID_EXISTS,
            Err(err) => {
                log::error!("db.update_pk failed: {}", err);
                SERVER_ERROR
            }
        }
    }

    /// Revert a key write the policy no longer allows and publish the reverted
    /// state.
    ///
    /// The policy may change between the check before the write and the write
    /// itself (an API-side assignment or disable is not distributed-locked
    /// with HBBS). The registration guard keeps same-id registrations apart;
    /// a concurrent administrative change can still race, so the published
    /// state mirrors what the database confirmed rather than guessing.
    async fn revalidate_key_write(
        &self,
        id: &str,
        guid: &[u8],
        old_pk: &Bytes,
        old_info: &PeerInfo,
        new_pk: &Bytes,
        new_info: &PeerInfo,
        peer: &LockPeer,
    ) -> register_pk_response::Result {
        use register_pk_response::Result::{NOT_SUPPORT, SERVER_ERROR};

        let old_info_str = serde_json::to_string(old_info).unwrap_or_default();
        match self.db.update_pk(guid, id, old_pk, &old_info_str).await {
            Ok(database::UpdatePkOutcome::Updated(status)) => {
                let mut w = peer.write().await;
                w.pk = old_pk.clone();
                w.info = old_info.clone();
                w.status = status;
                w.status_checked = Instant::now();
                w.stamp.mark_changed();
                NOT_SUPPORT
            }
            Ok(database::UpdatePkOutcome::NotFound) => {
                // The row no longer matches this GUID and id. Re-read the
                // persisted row so the map reflects the database instead of
                // guessing.
                log::error!("revalidate {}: revert matched no row", id);
                let row = self.db.get_peer(id).await.ok().flatten();
                let mut w = peer.write().await;
                match row {
                    Some(row) => {
                        w.guid = row.guid;
                        w.uuid = row.uuid.into();
                        w.pk = row.pk.into();
                        w.status = row.status;
                        w.status_checked = Instant::now();
                        w.info = parse_peer_info(&row.info);
                        w.stamp.mark_changed();
                    }
                    None => {
                        w.pk = new_pk.clone();
                        w.info = new_info.clone();
                        w.stamp.mark_changed();
                    }
                }
                SERVER_ERROR
            }
            Err(err) => {
                // The new key stays persisted because the revert failed.
                // Mirror it in memory so the map and the database agree, and
                // let the caller report the failure.
                log::error!("revalidate {}: revert failed: {}", id, err);
                let mut w = peer.write().await;
                w.pk = new_pk.clone();
                w.info = new_info.clone();
                w.stamp.mark_changed();
                SERVER_ERROR
            }
        }
    }

    pub(crate) async fn rename(
        &self,
        old_id: &str,
        new_id: &str,
        uuid: &Bytes,
        policy: &dyn RegistrationPolicy,
    ) -> register_pk_response::Result {
        use register_pk_response::Result::{ID_EXISTS, NOT_SUPPORT, OK, SERVER_ERROR};

        // Resolve the old registration (cached or persisted); a missing one is
        // a server error, never a client identity rotation.
        let old_peer = match self.get(old_id).await {
            Ok(Some(peer)) => peer,
            Ok(None) => {
                log::warn!("rename {} -> {}: unknown old id", old_id, new_id);
                return SERVER_ERROR;
            }
            Err(err) => {
                log::error!("rename {} -> {}: db read failed: {}", old_id, new_id, err);
                return SERVER_ERROR;
            }
        };
        let mut w = old_peer.write().await;
        // Any rename attempt used this registration; refresh before the
        // identity decision so failures count as an access too.
        w.stamp.touch_access();
        if w.guid.is_empty() || w.uuid.as_ref() != uuid.as_ref() {
            log::warn!("rename {} -> {}: identity mismatch", old_id, new_id);
            return SERVER_ERROR;
        }
        let guid = w.guid.clone();
        let persisted = match self.db.get_peer_record_by_guid(&guid).await {
            Ok(Some(row)) => row,
            Ok(None) => {
                log::warn!("rename {} -> {}: guid has no row", old_id, new_id);
                return SERVER_ERROR;
            }
            Err(err) => {
                log::error!("rename {} -> {}: db read failed: {}", old_id, new_id, err);
                return SERVER_ERROR;
            }
        };
        if persisted.id != old_id || persisted.uuid.as_slice() != uuid.as_ref() {
            log::warn!(
                "rename {} -> {}: persisted row is {} with a different identity",
                old_id,
                new_id,
                persisted.id
            );
            return SERVER_ERROR;
        }
        // Check the new id owner through the database; locking another peer
        // here could deadlock against a concurrent reverse rename.
        match self.db.get_peer_record(new_id).await {
            Ok(Some(row)) if row.guid != guid => return ID_EXISTS,
            Ok(_) => {}
            Err(err) => {
                log::error!("rename {} -> {}: db read failed: {}", old_id, new_id, err);
                return SERVER_ERROR;
            }
        }
        // An assigned registration keeps its identity: refuse the rename
        // under the same lock that guards the database rename below, and fail
        // closed when the policy is undetermined. An administrator clears the
        // assignment or disable through the management plane to authorize
        // the rename again.
        if !registration_allowed(policy, &guid, uuid).await {
            log::warn!("rename {} -> {}: managed registration", old_id, new_id);
            return NOT_SUPPORT;
        }
        match self.db.rename_peer(&guid, old_id, new_id).await {
            Ok(database::RenamePeerOutcome::Renamed) => {}
            Ok(database::RenamePeerOutcome::NotFound) => {
                log::warn!("rename {} -> {}: row moved concurrently", old_id, new_id);
                return SERVER_ERROR;
            }
            Ok(database::RenamePeerOutcome::IdExists) => return ID_EXISTS,
            Err(err) => {
                log::error!(
                    "rename {} -> {}: db.rename_peer failed: {}",
                    old_id,
                    new_id,
                    err
                );
                return SERVER_ERROR;
            }
        }
        w.status = persisted.status;
        w.status_checked = Instant::now();
        // Post-rename revalidation: the device may have been assigned while
        // the rename was in flight. Undo the id move under the same lock.
        if !registration_allowed(policy, &guid, uuid).await {
            match self.db.rename_peer(&guid, new_id, old_id).await {
                Ok(database::RenamePeerOutcome::Renamed) => {
                    log::warn!(
                        "rename {} -> {}: managed after rename, reverted",
                        old_id,
                        new_id
                    );
                    drop(w);
                    // The policy query ran without the map lock: a concurrent
                    // `get(new_id)` may have published a second entry for this
                    // GUID. The row is old_id again, so restore one canonical
                    // key.
                    self.reconcile_rename_map(old_id, new_id, &guid, &old_peer)
                        .await;
                    return NOT_SUPPORT;
                }
                Ok(database::RenamePeerOutcome::IdExists) => {
                    log::error!(
                        "rename {} -> {}: managed after rename and {} was taken again",
                        old_id,
                        new_id,
                        old_id
                    );
                }
                Ok(database::RenamePeerOutcome::NotFound) => {
                    log::error!(
                        "rename {} -> {}: managed after rename, revert matched no row",
                        old_id,
                        new_id
                    );
                }
                Err(err) => {
                    log::error!(
                        "rename {} -> {}: managed after rename, revert failed: {}",
                        old_id,
                        new_id,
                        err
                    );
                }
            }
            // The revert did not restore the old id. Publish the entry under
            // the id the database actually keeps so the map matches it.
            let persisted_id = match self.db.get_peer_record_by_guid(&guid).await {
                Ok(Some(row)) => row.id,
                Ok(None) | Err(_) => new_id.to_owned(),
            };
            drop(w);
            self.reconcile_rename_map(&persisted_id, old_id, &guid, &old_peer)
                .await;
            return SERVER_ERROR;
        }
        drop(w);
        // Defensive reconciliation of the success path as well: the same
        // concurrent `get` can have published the old id's row under a second
        // key while the post-check was in flight.
        self.reconcile_rename_map(new_id, old_id, &guid, &old_peer)
            .await;
        OK
    }

    /// Reconcile the in-memory map with the persisted owner after a rename.
    ///
    /// The policy queries of [`PeerMap::rename`] run under the peer write
    /// lock but not under the map write lock, so a concurrent `get` can
    /// publish the other id for the same GUID meanwhile. Under the map write
    /// lock this installs the canonical entry under `canonical_id` and drops
    /// `stale_id` only when it is a placeholder (empty GUID) or carries the
    /// renamed GUID; a key that belongs to another persisted registration is
    /// kept.
    async fn reconcile_rename_map(
        &self,
        canonical_id: &str,
        stale_id: &str,
        guid: &[u8],
        canonical: &LockPeer,
    ) {
        let mut map = self.map.write().await;
        if stale_id != canonical_id {
            let stale = match map.get(stale_id) {
                Some(entry) => {
                    let entry_guid = entry.read().await.guid.clone();
                    entry_guid.is_empty() || entry_guid == guid
                }
                None => false,
            };
            if stale {
                map.remove(stale_id);
            }
        }
        map.insert(canonical_id.to_owned(), canonical.clone());
    }

    #[inline]
    pub(crate) async fn get(&self, id: &str) -> ResultType<Option<LockPeer>> {
        if let Some(p) = self.map.read().await.get(id).cloned() {
            // A cache hit is an access: only the peer's atomics change, so
            // this needs no peer lock.
            p.touch_access();
            return Ok(Some(p));
        }
        let Some(peer) = self.load(id).await? else {
            return Ok(None);
        };
        Ok(self.publish(id, peer).await)
    }

    /// Read one registration from the database into a fresh in-memory peer
    /// without publishing it.
    async fn load(&self, id: &str) -> ResultType<Option<LockPeer>> {
        let Some(v) = self.db.get_peer(id).await? else {
            return Ok(None);
        };
        let stamp = Arc::new(PeerStamp::default());
        Ok(Some(Arc::new(PeerEntry {
            state: RwLock::new(Peer {
                guid: v.guid,
                uuid: v.uuid.into(),
                pk: v.pk.into(),
                status: v.status,
                status_checked: Instant::now(),
                stamp: stamp.clone(),
                info: parse_peer_info(&v.info),
                ..Default::default()
            }),
            stamp,
        })))
    }

    /// Publish one database-loaded peer.
    ///
    /// The map write lock serializes this with [`PeerMap::rename`], which
    /// moves an entry to another id. Re-checking the id alone is not enough:
    /// the read in [`PeerMap::load`] may predate a rename that already
    /// published the same GUID under its new id, and inserting then would
    /// cache two keys for one GUID. The persisted row for the GUID names the
    /// id that currently owns it, so a stale load is discarded (or the
    /// existing entry reused) instead of inserted.
    ///
    /// No database I/O runs under the map write lock: the persisted owner is
    /// read first, then re-checked under the lock. A rename publishes its map
    /// move just after its database rename, so a stale observation retries a
    /// bounded number of times instead of inserting a second key. A database
    /// error returns the loaded peer as a cache miss (usable, not cached)
    /// rather than discarding it.
    async fn publish(&self, id: &str, peer: LockPeer) -> Option<LockPeer> {
        /// A rename's database write may be visible before its map move.
        const ATTEMPTS: usize = 3;
        let guid = peer.read().await.guid.clone();
        for _ in 0..ATTEMPTS {
            let owner = self.db.get_peer_record_by_guid(&guid).await;
            let mut map = self.map.write().await;
            if let Some(existing) = map.get(id) {
                return Some(existing.clone());
            }
            match owner {
                Ok(Some(row)) if row.id != id => {
                    if let Some(existing) = map.get(&row.id) {
                        return Some(existing.clone());
                    }
                    // The rename has committed its row but not its map move.
                    drop(map);
                    hbb_common::tokio::task::yield_now().await;
                }
                Ok(Some(_)) => {
                    if !self.insert_locked(&mut map, id, peer.clone()) {
                        log::debug!("peer map at capacity, {} not cached", id);
                    }
                    return Some(peer);
                }
                Ok(None) => return None,
                Err(err) => {
                    log::error!("db.get_peer_record_by_guid failed: {}", err);
                    return Some(peer);
                }
            }
        }
        log::warn!("publish {}: persisted owner kept moving, not cached", id);
        // Cache miss: the caller still gets the loaded peer, and `get_or`
        // does not create a placeholder for an id whose row exists elsewhere.
        Some(peer)
    }

    #[inline]
    pub(crate) async fn get_or(&self, id: &str) -> Result<LockPeer, GetOrError> {
        match self.get(id).await {
            Ok(Some(p)) => return Ok(p),
            Ok(None) => {}
            Err(err) => {
                // A failed read does not prove the id is unregistered.
                log::error!("db.get_peer({}) failed: {}", id, err);
                return Err(GetOrError::Database);
            }
        }
        let mut w = self.map.write().await;
        if let Some(p) = w.get(id) {
            return Ok(p.clone());
        }
        let tmp = LockPeer::default();
        if !self.insert_locked(&mut w, id, tmp.clone()) {
            PEER_MAP_REJECTIONS.record_with(|total| {
                format!(
                    "peer map at its {}-entry cap with nothing evictable, rejecting {}, {} so far",
                    self.max_peers, id, total
                )
            });
            return Err(GetOrError::AtCapacity);
        }
        Ok(tmp)
    }

    // The map also contains cached offline peers and unregistered placeholders.
    // Count only persisted registrations that are still fresh. This aggregate
    // scan deliberately does not refresh `last_access`: a monitor polling it
    // would otherwise keep every cached peer alive forever.
    pub(crate) async fn online_count(&self, timeout_ms: u128) -> usize {
        let peers: Vec<_> = self.map.read().await.values().cloned().collect();
        let mut count = 0;
        for peer in peers {
            #[cfg(test)]
            self.presence_locks.fetch_add(1, Ordering::Relaxed);
            if is_online(&*peer.read().await, timeout_ms) {
                count += 1;
            }
        }
        count
    }

    /// Whether the in-memory registration for `id` satisfies the same
    /// freshness predicate used for admission. Cached offline peers and
    /// unregistered placeholders are not online.
    pub(crate) async fn is_peer_online(&self, id: &str, timeout_ms: u128) -> bool {
        let peer = self.map.read().await.get(id).cloned();
        match peer {
            Some(peer) => {
                #[cfg(test)]
                self.presence_locks.fetch_add(1, Ordering::Relaxed);
                is_online(&*peer.read().await, timeout_ms)
            }
            None => false,
        }
    }

    /// Test-only: reset the presence-lock counter.
    #[cfg(test)]
    pub(crate) fn reset_presence_locks(&self) {
        self.presence_locks.store(0, Ordering::Relaxed);
    }

    /// Test-only: presence locks taken since the last reset.
    #[cfg(test)]
    pub(crate) fn presence_locks(&self) -> usize {
        self.presence_locks.load(Ordering::Relaxed)
    }

    #[inline]
    pub(crate) async fn get_in_memory(&self, id: &str) -> Option<LockPeer> {
        self.map.read().await.get(id).cloned()
    }

    #[inline]
    pub(crate) async fn is_in_memory(&self, id: &str) -> bool {
        self.map.read().await.contains_key(id)
    }

    /// Number of cached peer entries (registrations and placeholders).
    pub(crate) async fn in_memory_count(&self) -> usize {
        self.map.read().await.len()
    }

    /// The configured cap on in-memory peer-cache entries.
    pub(crate) fn max_peers(&self) -> usize {
        self.max_peers
    }

    /// The configured cap on persisted registrations; 0 is unlimited.
    pub(crate) fn max_registered_peers(&self) -> usize {
        self.max_registered_peers
    }
}

/// The single admission/reachability predicate: a persisted, fresh, enabled
/// registration with key material.
pub(crate) fn is_online(peer: &Peer, timeout_ms: u128) -> bool {
    !peer.is_disabled()
        && !peer.guid.is_empty()
        && !peer.pk.is_empty()
        && peer.last_reg_time.elapsed().as_millis() < timeout_ms
}

/// Serialize one [`PeerInfo`] and enforce the shared size bound. A value over
/// the bound is refused with the caller's existing failure path.
fn peer_info_str(info: &PeerInfo, id: &str) -> Option<String> {
    let info_str = serde_json::to_string(info).unwrap_or_default();
    if info_str.len() > MAX_PEER_INFO_BYTES {
        log::warn!(
            "Peer {} registration info is too large ({} bytes)",
            id,
            info_str.len()
        );
        return None;
    }
    Some(info_str)
}

/// Parse one persisted `peer.info` JSON value. Oversized or malformed values
/// yield the empty default; a structurally invalid deployment receipt is
/// dropped so no corrupt field can ever become a claim proof.
pub(crate) fn parse_peer_info(info: &str) -> PeerInfo {
    if info.len() > MAX_PEER_INFO_BYTES {
        log::warn!("Ignoring oversized peer info ({} bytes)", info.len());
        return Default::default();
    }
    let mut parsed = serde_json::from_str::<PeerInfo>(info).unwrap_or_default();
    if let Some(receipt) = parsed.deploy_receipt.as_deref() {
        if crate::api_policy::parse_deploy_receipt_guid(receipt).is_none() {
            parsed.deploy_receipt = None;
        }
    }
    parsed
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api_policy::test_support::{DeployCall, FakePolicy};
    use async_trait::async_trait;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use std::time::Duration;

    #[tokio::test]
    async fn counts_include_registered_key_only_peers() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-counts-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let pm = PeerMap {
            map: Default::default(),
            registration_locks: Default::default(),
            sweep_cursor: Default::default(),
            pinned: Default::default(),
            max_peers: DEFAULT_MAX_PEERS_IN_MEMORY,
            max_registered_peers: 0,
            last_cap_sweep: Default::default(),
            cap_sweep_interval: Duration::ZERO,
            last_seen: Default::default(),
            #[cfg(test)]
            presence_locks: Default::default(),
            db,
            pre_read_pause: Default::default(),
        };
        let peer = pm.get_or("123456789").await.unwrap();
        assert_eq!(pm.db.count_peers().await.unwrap(), 0);
        assert_eq!(pm.online_count(30_000).await, 0);
        assert!(!pm.is_peer_online("123456789", 30_000).await);
        let prev_socket_addr = peer.read().await.socket_addr;
        let result = pm
            .update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk"),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                prev_socket_addr,
            )
            .await;
        assert_eq!(result, register_pk_response::Result::OK);
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert_eq!(pm.online_count(30_000).await, 1);
        assert!(pm.is_peer_online("123456789", 30_000).await);
        assert!(!pm.is_peer_online("unknown", 30_000).await);
        peer.write().await.last_reg_time = Instant::now() - Duration::from_secs(31);
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert_eq!(pm.online_count(30_000).await, 0);
        assert!(!pm.is_peer_online("123456789", 30_000).await);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[test]
    fn online_count_excludes_placeholders_and_expired_registrations() {
        let mut peer = Peer {
            last_reg_time: Instant::now(),
            ..Default::default()
        };
        assert!(!is_online(&peer, 30_000));
        peer.guid = vec![1];
        peer.pk = Bytes::from_static(b"pk");
        assert!(is_online(&peer, 30_000));
        peer.status = Some(1);
        assert!(!is_online(&peer, 30_000));
        peer.status = Some(0);
        assert!(is_online(&peer, 30_000));
        peer.last_reg_time = Instant::now() - Duration::from_secs(31);
        assert!(!is_online(&peer, 30_000));
    }

    async fn test_peer_map() -> (PeerMap, std::path::PathBuf) {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-registration-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        (PeerMap::with_database(db), path)
    }

    async fn register(
        pm: &PeerMap,
        id: &str,
        uuid: &Bytes,
        pk: &Bytes,
        addr: &str,
        ip: &str,
    ) -> register_pk_response::Result {
        register_with(pm, &FakePolicy::unmanaged(), id, uuid, pk, addr, ip).await
    }

    async fn register_with(
        pm: &PeerMap,
        policy: &dyn RegistrationPolicy,
        id: &str,
        uuid: &Bytes,
        pk: &Bytes,
        addr: &str,
        ip: &str,
    ) -> register_pk_response::Result {
        let peer = pm.get_or(id).await.unwrap();
        let prev_socket_addr = peer.read().await.socket_addr;
        pm.update_pk(
            id.to_owned(),
            &peer,
            addr.parse().unwrap(),
            uuid.clone(),
            pk.clone(),
            ip.to_owned(),
            policy,
            prev_socket_addr,
        )
        .await
    }

    fn receipt_for(guid: &[u8; 16], org: u64, row: u64) -> String {
        format!("v1:{}:{org}:{row}:{}", bin2hex(guid), "b".repeat(64))
    }

    fn grant_for(guid: [u8; 16], org: u64, row: u64) -> DeployDecision {
        DeployDecision::Grant {
            guid,
            receipt: receipt_for(&guid, org, row),
        }
    }

    #[tokio::test]
    async fn rename_moves_the_id_and_keeps_the_guid() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-rename");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            register_pk_response::Result::OK
        );
        let peer = pm.get_in_memory("123456789").await.unwrap();
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &FakePolicy::unmanaged())
                .await,
            register_pk_response::Result::OK
        );
        assert!(pm.db.get_peer("123456789").await.unwrap().is_none());
        let renamed = pm.db.get_peer("987654321").await.unwrap().unwrap();
        assert_eq!(renamed.guid, guid);
        assert_eq!(renamed.uuid, uuid.to_vec());
        assert!(pm.get_in_memory("123456789").await.is_none());
        assert!(pm
            .get_in_memory("987654321")
            .await
            .is_some_and(|p| Arc::ptr_eq(&p, &peer)));
        assert!(pm.get("123456789").await.unwrap().is_none());
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn rename_to_a_taken_id_is_rejected() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let other = Bytes::from_static(b"uuid-b");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "111111111", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        register(&pm, "222222222", &other, &pk, "127.0.0.1:1001", "127.0.0.1").await;
        let first = pm.db.get_peer("111111111").await.unwrap().unwrap();
        let second = pm.db.get_peer("222222222").await.unwrap().unwrap();
        assert_eq!(
            pm.rename("111111111", "222222222", &uuid, &FakePolicy::unmanaged())
                .await,
            register_pk_response::Result::ID_EXISTS
        );
        assert_eq!(
            pm.db.get_peer("111111111").await.unwrap().unwrap().guid,
            first.guid
        );
        assert_eq!(
            pm.db.get_peer("222222222").await.unwrap().unwrap().guid,
            second.guid
        );
        assert!(pm.get_in_memory("111111111").await.is_some());
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn rename_checks_the_old_registration_identity() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        // A rename carries no failure field the stock client would rotate an
        // identity on: every identity/row problem is a logged server error.
        assert_eq!(
            pm.rename(
                "123456789",
                "987654321",
                &Bytes::from_static(b"wrong"),
                &FakePolicy::unmanaged()
            )
            .await,
            register_pk_response::Result::SERVER_ERROR
        );
        assert_eq!(
            pm.rename("unknown-id", "987654321", &uuid, &FakePolicy::unmanaged())
                .await,
            register_pk_response::Result::SERVER_ERROR
        );
        assert!(pm.db.get_peer("987654321").await.unwrap().is_none());
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().guid,
            guid
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn rename_database_failure_keeps_the_old_id() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        pm.db.close_for_test();
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &FakePolicy::unmanaged())
                .await,
            register_pk_response::Result::SERVER_ERROR
        );
        assert!(pm.get_in_memory("123456789").await.is_some());
        assert!(pm.get_in_memory("987654321").await.is_none());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn insert_conflict_adopts_the_persisted_row() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        // Placeholders cached before the rows exist, so the insert conflicts.
        let matching = pm.get_or("111111111").await.unwrap();
        let mismatching = pm.get_or("222222222").await.unwrap();
        let database::InsertPeerOutcome::Inserted(guid) = pm
            .db
            .insert_peer("111111111", &uuid, &pk, "{}")
            .await
            .unwrap()
        else {
            panic!("unexpected insert outcome");
        };
        pm.db
            .insert_peer("222222222", &uuid, &pk, "{}")
            .await
            .unwrap();

        assert_eq!(
            pm.update_pk(
                "111111111".to_owned(),
                &matching,
                "127.0.0.1:1000".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&matching).await,
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(matching.read().await.guid, guid);
        assert!(is_online(&*matching.read().await, 30_000));
        assert_eq!(pm.db.count_peers().await.unwrap(), 2);

        assert_eq!(
            pm.update_pk(
                "222222222".to_owned(),
                &mismatching,
                "127.0.0.1:1000".parse().unwrap(),
                Bytes::from_static(b"other"),
                pk,
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&mismatching).await,
            )
            .await,
            // The id genuinely belongs to another identity.
            register_pk_response::Result::ID_EXISTS
        );
        assert!(mismatching.read().await.guid.is_empty());
        assert!(!is_online(&*mismatching.read().await, 30_000));
        assert_eq!(pm.db.count_peers().await.unwrap(), 2);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_registration_keeps_one_row() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"same-uuid");
        let pk = Bytes::from_static(b"pk");
        let mut tasks = Vec::new();
        for i in 0..8 {
            let pm = pm.clone();
            let uuid = uuid.clone();
            let pk = pk.clone();
            tasks.push(tokio::spawn(async move {
                register(
                    &pm,
                    "123456789",
                    &uuid,
                    &pk,
                    &format!("127.0.0.{i}:1000"),
                    &format!("127.0.0.{i}"),
                )
                .await
            }));
        }
        let mut results = Vec::new();
        for task in tasks {
            results.push(task.await.unwrap());
        }
        assert!(
            results
                .iter()
                .all(|r| *r == register_pk_response::Result::OK),
            "{results:?}"
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert!(pm.is_peer_online("123456789", 30_000).await);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_registration_with_different_uuids_has_one_winner() {
        let (pm, path) = test_peer_map().await;
        let pk = Bytes::from_static(b"pk");
        let mut tasks = Vec::new();
        for i in 0..4u8 {
            let pm = pm.clone();
            let pk = pk.clone();
            tasks.push(tokio::spawn(async move {
                let uuid = Bytes::from(vec![i; 4]);
                // Production holds the per-id registration guard around the
                // whole registration.
                let _registration = pm.lock_registration("123456789").await;
                register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await
            }));
        }
        let mut results = Vec::new();
        for task in tasks {
            results.push(task.await.unwrap());
        }
        use register_pk_response::Result::{OK, UUID_MISMATCH};
        assert_eq!(
            results.iter().filter(|r| **r == OK).count(),
            1,
            "{results:?}"
        );
        assert!(
            results.iter().all(|r| matches!(*r, OK | UUID_MISMATCH)),
            "{results:?}"
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn database_failure_does_not_publish_a_registration() {
        let (pm, path) = test_peer_map().await;
        let peer = pm.get_or("123456789").await.unwrap();
        pm.db.close_for_test();
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:1000".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk"),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&peer).await,
            )
            .await,
            register_pk_response::Result::SERVER_ERROR
        );
        {
            let p = peer.read().await;
            assert!(p.guid.is_empty());
            assert!(p.uuid.is_empty());
            assert!(p.pk.is_empty());
            assert!(!is_online(&p, 30_000));
        }
        assert_eq!(pm.online_count(30_000).await, 0);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn matching_identity_registration_succeeds() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid");
        let pk = Bytes::from_static(b"pk");
        use register_pk_response::Result::{OK, UUID_MISMATCH};
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1001", "127.0.0.1").await,
            OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        // same uuid, new key, same address is an allowed key update
        assert_eq!(
            register(
                &pm,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            OK
        );
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            b"pk2".to_vec()
        );
        // a different uuid is rejected without a write
        assert_eq!(
            register(
                &pm,
                "123456789",
                &Bytes::from_static(b"other"),
                &pk,
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            UUID_MISMATCH
        );
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            b"pk2".to_vec()
        );
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn status_is_loaded_from_the_database() {
        let (pm, path) = test_peer_map().await;
        pm.db
            .insert_peer("111111111", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        pm.db
            .set_peer_status_for_test("111111111", Some(1))
            .await
            .unwrap();
        pm.db
            .insert_peer("222222222", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        pm.db
            .set_peer_status_for_test("222222222", Some(0))
            .await
            .unwrap();

        let disabled = pm.get("111111111").await.unwrap().unwrap();
        {
            let mut p = disabled.write().await;
            p.last_reg_time = Instant::now();
            assert!(p.is_disabled());
            assert!(!is_online(&p, 30_000));
        }
        let enabled = pm.get("222222222").await.unwrap().unwrap();
        {
            let mut p = enabled.write().await;
            p.last_reg_time = Instant::now();
            assert!(!p.is_disabled());
            assert!(is_online(&p, 30_000));
        }
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// Current address of a cached peer. The read guard is dropped before the
    /// caller takes any other lock.
    async fn socket_addr_of(peer: &LockPeer) -> SocketAddr {
        let addr = peer.read().await.socket_addr;
        addr
    }

    /// Every cached registration must be keyed by its persisted id and one
    /// GUID may appear at most once.
    async fn assert_map_matches_db(pm: &PeerMap) {
        let entries: Vec<(String, LockPeer)> = pm
            .map
            .read()
            .await
            .iter()
            .map(|(id, peer)| (id.clone(), peer.clone()))
            .collect();
        let mut guids = HashSet::new();
        for (id, peer) in entries {
            let (guid, uuid) = {
                let p = peer.read().await;
                (p.guid.clone(), p.uuid.clone())
            };
            if guid.is_empty() {
                continue;
            }
            assert!(guids.insert(guid.clone()), "guid cached twice ({id})");
            let row = pm
                .db
                .get_peer(&id)
                .await
                .unwrap()
                .unwrap_or_else(|| panic!("no persisted row for map key {id}"));
            assert_eq!(row.guid, guid, "map key {id} does not match the row");
            assert_eq!(row.uuid, uuid.to_vec());
        }
    }

    #[tokio::test]
    async fn concurrent_renames_of_one_guid_keep_one_identity() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;

        let mut tasks = Vec::new();
        for new_id in ["987654321", "987654322"] {
            let pm = pm.clone();
            let uuid = uuid.clone();
            tasks.push(tokio::spawn(async move {
                pm.rename("123456789", new_id, &uuid, &FakePolicy::unmanaged())
                    .await
            }));
        }
        let mut results = Vec::new();
        for task in tasks {
            results.push(task.await.unwrap());
        }
        use register_pk_response::Result::{OK, SERVER_ERROR};
        assert_eq!(
            results.iter().filter(|r| **r == OK).count(),
            1,
            "{results:?}"
        );
        assert!(
            results.iter().all(|r| matches!(*r, OK | SERVER_ERROR)),
            "{results:?}"
        );

        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert!(pm.get_in_memory("123456789").await.is_none());
        let rows = [
            pm.db.get_peer("987654321").await.unwrap(),
            pm.db.get_peer("987654322").await.unwrap(),
        ];
        let existing: Vec<_> = rows.into_iter().flatten().collect();
        assert_eq!(existing.len(), 1);
        assert_eq!(existing[0].guid, guid);
        assert_eq!(pm.map.read().await.len(), 1);
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn stale_in_flight_registration_after_rename_creates_no_second_row() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        // The Arc a request captured before the rename.
        let in_flight = pm.get_or("123456789").await.unwrap();
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &FakePolicy::unmanaged())
                .await,
            register_pk_response::Result::OK
        );
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                &in_flight,
                "127.0.0.1:1000".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&in_flight).await,
            )
            .await,
            register_pk_response::Result::SERVER_ERROR
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert!(pm.db.get_peer("123456789").await.unwrap().is_none());
        assert_eq!(
            pm.db.get_peer("987654321").await.unwrap().unwrap().guid,
            guid
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registration_after_deletion_gets_a_new_guid() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let peer = pm.get_in_memory("123456789").await.unwrap();
        let old_guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        pm.db.delete_peer_for_test("123456789").await.unwrap();

        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:1001".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.2".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&peer).await,
            )
            .await,
            register_pk_response::Result::OK
        );
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_ne!(row.guid, old_guid);
        assert_eq!(row.uuid, uuid.to_vec());
        assert_eq!(peer.read().await.guid, row.guid);
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn last_seen_is_marked_on_registration_paths_and_flushed_in_a_batch() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        // Registration only marks; the batched flush persists it.
        assert_eq!(pm.flush_last_seen().await, 1);
        let stored = stored_last_seen(&pm).await;
        assert!(stored > 0);

        // The cached instant keeps a second registration from queuing a mark.
        let peer = pm.get_in_memory("123456789").await.unwrap();
        {
            let mut p = peer.write().await;
            assert!(!pm.touch_last_seen_at("123456789", &mut p, stored + 31));
        }
        assert_eq!(pm.flush_last_seen().await, 0);
        assert_eq!(stored_last_seen(&pm).await, stored);

        // The database condition bounds the write even when a mark is queued:
        // inside the interval the flush writes nothing ...
        {
            let mut p = peer.write().await;
            p.last_seen_written = get_expired_time();
            assert!(pm.touch_last_seen_at("123456789", &mut p, stored + 10));
        }
        assert_eq!(pm.flush_last_seen().await, 0);
        assert_eq!(stored_last_seen(&pm).await, stored);
        // ... and past it the row is written once.
        {
            let mut p = peer.write().await;
            p.last_seen_written = get_expired_time();
            assert!(pm.touch_last_seen_at("123456789", &mut p, stored + 31));
        }
        assert_eq!(pm.flush_last_seen().await, 1);
        assert_eq!(stored_last_seen(&pm).await, stored + 31);

        // A placeholder has no persisted registration to touch.
        let placeholder = pm.get_or("987654321").await.unwrap();
        {
            let mut p = placeholder.write().await;
            assert!(!pm.touch_last_seen_at("987654321", &mut p, stored + 100));
        }

        // The RegisterPk update path marks as well.
        pm.db
            .set_peer_last_seen_for_test("123456789", 0)
            .await
            .unwrap();
        {
            let mut p = peer.write().await;
            p.last_seen_written = get_expired_time();
        }
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:1001".parse().unwrap(),
                uuid,
                pk,
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&peer).await,
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(pm.flush_last_seen().await, 1);
        assert!(stored_last_seen(&pm).await > 0);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn one_flush_writes_every_marked_registration() {
        let (pm, path) = test_peer_map().await;
        let pk = Bytes::from_static(b"pk");
        for id in ["111111111", "222222222", "333333333"] {
            register(
                &pm,
                id,
                &Bytes::from(id.as_bytes()),
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await;
        }
        assert_eq!(pm.last_seen.len(), 3);
        // One transaction writes all three rows.
        assert_eq!(pm.flush_last_seen().await, 3);
        assert_eq!(pm.last_seen.len(), 0);
        for id in ["111111111", "222222222", "333333333"] {
            let record = pm.db.get_peer_record(id).await.unwrap().unwrap();
            assert!(record.last_seen > 0, "{id} was not persisted");
        }
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// A flush that cannot reach the database drops its batch (the next mark
    /// comes after the write interval) instead of retrying every second.
    #[tokio::test]
    async fn a_failed_flush_drops_the_batch_without_retrying() {
        let (pm, path) = test_peer_map().await;
        register(
            &pm,
            "123456789",
            &Bytes::from_static(b"uuid-a"),
            &Bytes::from_static(b"pk"),
            "127.0.0.1:1000",
            "127.0.0.1",
        )
        .await;
        assert_eq!(pm.last_seen.len(), 1);
        pm.db.close_for_test();
        assert_eq!(pm.flush_last_seen().await, 0);
        // Drained, not kept: no unbounded retry queue.
        assert_eq!(pm.last_seen.len(), 0);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    async fn stored_last_seen(pm: &PeerMap) -> i64 {
        pm.db
            .get_peer_record("123456789")
            .await
            .unwrap()
            .unwrap()
            .last_seen
    }

    #[tokio::test]
    async fn status_refresh_is_bounded_and_update_pk_always_rereads() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let peer = pm.get_in_memory("123456789").await.unwrap();
        assert!(!peer.read().await.is_disabled());

        pm.db
            .set_peer_status_for_test("123456789", Some(1))
            .await
            .unwrap();
        // Inside the bound the cached marker is reused.
        pm.refresh_status("123456789", &peer).await;
        assert!(!peer.read().await.is_disabled());
        // After the bound the admission path sees the persisted marker.
        peer.write().await.status_checked = get_expired_time();
        pm.refresh_status("123456789", &peer).await;
        assert!(peer.read().await.is_disabled());
        assert!(!is_online(&*peer.read().await, 30_000));

        // A registration always re-reads the persisted row.
        pm.db
            .set_peer_status_for_test("123456789", Some(0))
            .await
            .unwrap();
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:1001".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&peer).await,
            )
            .await,
            register_pk_response::Result::OK
        );
        assert!(!peer.read().await.is_disabled());
        assert!(is_online(&*peer.read().await, 30_000));
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn lifecycle_helpers_touch_only_the_matching_guid() {
        let (pm, path) = test_peer_map().await;
        let pk = Bytes::from_static(b"pk");
        register(
            &pm,
            "111111111",
            &Bytes::from_static(b"uuid-a"),
            &pk,
            "127.0.0.1:1000",
            "127.0.0.1",
        )
        .await;
        register(
            &pm,
            "222222222",
            &Bytes::from_static(b"uuid-b"),
            &pk,
            "127.0.0.1:1001",
            "127.0.0.1",
        )
        .await;
        let first_guid = pm.db.get_peer("111111111").await.unwrap().unwrap().guid;
        let second_guid = pm.db.get_peer("222222222").await.unwrap().unwrap().guid;

        pm.apply_cached_status(&first_guid, Some(1)).await;
        let first = pm.get_in_memory("111111111").await.unwrap();
        let second = pm.get_in_memory("222222222").await.unwrap();
        assert!(first.read().await.is_disabled());
        assert!(!second.read().await.is_disabled());
        assert!(first.read().await.status_checked.elapsed() < STATUS_REFRESH_INTERVAL);

        pm.remove_cached_by_guid(&first_guid).await;
        assert!(pm.get_in_memory("111111111").await.is_none());
        assert!(pm.get_in_memory("222222222").await.is_some());
        // The persisted rows are untouched by the cache helpers.
        assert!(pm.db.get_peer("111111111").await.unwrap().is_some());
        assert_eq!(
            pm.db.get_peer("222222222").await.unwrap().unwrap().guid,
            second_guid
        );
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// The sweep must release the map lock before waiting for a peer lock: a
    /// peer lock held across a policy exchange would otherwise stall every
    /// map access, including the admission path that needs the map.
    #[tokio::test]
    async fn remove_cached_by_guid_releases_the_map_before_waiting_on_a_peer() {
        use hbb_common::tokio::time::timeout;

        let (pm, path) = test_peer_map().await;
        let pk = Bytes::from_static(b"pk");
        register(
            &pm,
            "111111111",
            &Bytes::from_static(b"uuid-a"),
            &pk,
            "127.0.0.1:1000",
            "127.0.0.1",
        )
        .await;
        register(
            &pm,
            "222222222",
            &Bytes::from_static(b"uuid-b"),
            &pk,
            "127.0.0.1:1001",
            "127.0.0.1",
        )
        .await;
        let guid = pm.db.get_peer("111111111").await.unwrap().unwrap().guid;
        let first = pm.get_in_memory("111111111").await.unwrap();

        // Hold the peer lock the way a policy exchange would.
        let held = first.write().await;
        let mut sweep = Box::pin(pm.remove_cached_by_guid(&guid));
        // Let the sweep reach the peer-lock wait while we still hold it.
        assert!(timeout(Duration::from_millis(200), &mut sweep)
            .await
            .is_err());
        // The rest of the map stays usable meanwhile.
        assert!(
            timeout(Duration::from_millis(500), pm.get_in_memory("222222222"))
                .await
                .unwrap()
                .is_some()
        );
        drop(held);
        timeout(Duration::from_secs(5), &mut sweep)
            .await
            .expect("the sweep never finished");
        drop(sweep);
        assert!(pm.get_in_memory("111111111").await.is_none());
        assert!(pm.get_in_memory("222222222").await.is_some());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// Age one cached peer past `access` and off the online window by
    /// `registration`.
    async fn age_peer(peer: &LockPeer, access: Duration, registration: Duration) {
        peer.stamp.last_access.store(
            unix_seconds().saturating_sub(access.as_secs()),
            Ordering::Relaxed,
        );
        peer.write().await.last_reg_time = Instant::now() - registration;
    }

    #[tokio::test]
    async fn sweep_evicts_an_idle_offline_registration() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-sweep");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let peer = pm.get_in_memory("123456789").await.unwrap();
        age_peer(
            &peer,
            PEER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        assert_eq!(pm.sweep(30_000, SweepLimits::default()).await, 1);
        assert!(pm.get_in_memory("123456789").await.is_none());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_keeps_an_online_registration() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-sweep");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let peer = pm.get_in_memory("123456789").await.unwrap();
        // Old access, but the registration itself is fresh: online.
        peer.stamp.last_access.store(
            unix_seconds().saturating_sub((PEER_TTL + Duration::from_secs(1)).as_secs()),
            Ordering::Relaxed,
        );
        assert_eq!(pm.sweep(30_000, SweepLimits::default()).await, 0);
        assert!(pm.get_in_memory("123456789").await.is_some());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_keeps_a_freshly_used_offline_registration() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-sweep");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let peer = pm.get_in_memory("123456789").await.unwrap();
        age_peer(
            &peer,
            PEER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        pm.touch(&peer);
        assert_eq!(pm.sweep(30_000, SweepLimits::default()).await, 0);
        assert!(pm.get_in_memory("123456789").await.is_some());
        // Once the touch ages out the entry is evicted.
        age_peer(
            &peer,
            PEER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        assert_eq!(pm.sweep(30_000, SweepLimits::default()).await, 1);
        assert!(pm.get_in_memory("123456789").await.is_none());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_expires_placeholders_sooner_than_registrations() {
        let (pm, path) = test_peer_map().await;
        let placeholder = pm.get_or("987654321").await.unwrap();
        assert!(placeholder.read().await.guid.is_empty());
        placeholder.stamp.last_access.store(
            unix_seconds()
                .saturating_sub((PEER_PLACEHOLDER_TTL + Duration::from_secs(1)).as_secs()),
            Ordering::Relaxed,
        );
        let uuid = Bytes::from_static(b"uuid-sweep");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let registered = pm.get_in_memory("123456789").await.unwrap();
        age_peer(
            &registered,
            PEER_PLACEHOLDER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        assert_eq!(pm.sweep(30_000, SweepLimits::default()).await, 1);
        assert!(pm.get_in_memory("987654321").await.is_none());
        assert!(pm.get_in_memory("123456789").await.is_some());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_reload_preserves_the_registration_and_is_not_online() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-reload");
        let pk = Bytes::from_static(b"pk-reload");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        let peer = pm.get_in_memory("123456789").await.unwrap();
        age_peer(
            &peer,
            PEER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        assert_eq!(pm.sweep(30_000, SweepLimits::default()).await, 1);
        assert!(pm.get_in_memory("123456789").await.is_none());
        // A later get reloads the persisted registration instead of losing it.
        let reloaded = pm.get("123456789").await.unwrap().unwrap();
        {
            let p = reloaded.read().await;
            assert_eq!(p.guid, row.guid);
            assert_eq!(p.uuid, Bytes::from(row.uuid));
            assert_eq!(p.pk, Bytes::from(row.pk));
            assert!(!is_online(&p, 30_000));
        }
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// The sweep must release the map lock before waiting for a peer lock, or
    /// a slow registration holding a peer lock would stall every map access.
    #[tokio::test]
    async fn sweep_releases_the_map_before_waiting_on_a_peer() {
        use hbb_common::tokio::time::timeout;

        let (pm, path) = test_peer_map().await;
        let pk = Bytes::from_static(b"pk");
        register(
            &pm,
            "111111111",
            &Bytes::from_static(b"uuid-a"),
            &pk,
            "127.0.0.1:1000",
            "127.0.0.1",
        )
        .await;
        register(
            &pm,
            "222222222",
            &Bytes::from_static(b"uuid-b"),
            &pk,
            "127.0.0.1:1001",
            "127.0.0.1",
        )
        .await;
        let first = pm.get_in_memory("111111111").await.unwrap();
        age_peer(
            &first,
            PEER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        let held = first.write().await;
        let mut sweep = Box::pin(pm.sweep(30_000, SweepLimits::default()));
        // Let the sweep reach the peer-lock wait while we still hold it.
        assert!(timeout(Duration::from_millis(200), &mut sweep)
            .await
            .is_err());
        // The rest of the map stays usable meanwhile.
        assert!(
            timeout(Duration::from_millis(500), pm.get_in_memory("222222222"))
                .await
                .unwrap()
                .is_some()
        );
        drop(held);
        timeout(Duration::from_secs(5), &mut sweep)
            .await
            .expect("the sweep never finished");
        drop(sweep);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_does_not_remove_an_entry_replaced_while_it_waits() {
        use hbb_common::tokio::time::timeout;

        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let old = pm.get_in_memory("123456789").await.unwrap();
        age_peer(
            &old,
            PEER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        let held = old.write().await;
        let mut sweep = Box::pin(pm.sweep(30_000, SweepLimits::default()));
        assert!(timeout(Duration::from_millis(200), &mut sweep)
            .await
            .is_err());
        // A reload publishes a fresh entry for the same id while the sweep
        // waits for the old allocation.
        let fresh = LockPeer::default();
        pm.map
            .write()
            .await
            .insert("123456789".to_owned(), fresh.clone());
        drop(held);
        assert_eq!(
            timeout(Duration::from_secs(5), &mut sweep)
                .await
                .expect("the sweep never finished"),
            0
        );
        assert!(pm
            .get_in_memory("123456789")
            .await
            .is_some_and(|p| Arc::ptr_eq(&p, &fresh)));
        drop(sweep);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_processes_at_most_one_batch() {
        let (pm, path) = test_peer_map().await;
        for i in 0..5 {
            let peer = pm.get_or(&format!("placeholder-{i}")).await.unwrap();
            peer.stamp.last_access.store(
                unix_seconds().saturating_sub(PEER_PLACEHOLDER_TTL.as_secs() + 1),
                Ordering::Relaxed,
            );
        }
        // One sweep inspects a bounded window, not the whole map.
        assert_eq!(
            pm.sweep(
                30_000,
                SweepLimits {
                    batch: 2,
                    ..Default::default()
                }
            )
            .await,
            2
        );
        assert_eq!(pm.map.read().await.len(), 3);
        // The window advances, so later sweeps reach the remaining entries.
        assert_eq!(
            pm.sweep(
                30_000,
                SweepLimits {
                    batch: 2,
                    ..Default::default()
                }
            )
            .await,
            2
        );
        assert_eq!(pm.map.read().await.len(), 1);
        assert_eq!(
            pm.sweep(
                30_000,
                SweepLimits {
                    batch: 2,
                    ..Default::default()
                }
            )
            .await,
            1
        );
        assert!(pm.map.read().await.is_empty());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_keeps_a_fresh_placeholder() {
        let (pm, path) = test_peer_map().await;
        let placeholder = pm.get_or("987654321").await.unwrap();
        assert_eq!(pm.sweep(30_000, SweepLimits::default()).await, 0);
        assert!(pm
            .get_in_memory("987654321")
            .await
            .is_some_and(|p| Arc::ptr_eq(&p, &placeholder)));
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// The removal phase must re-read the state stamp: a registration that
    /// refreshed the same allocation in place after the sweep's read would
    /// otherwise be evicted.
    #[tokio::test]
    async fn sweep_keeps_a_peer_re_registered_in_place_after_its_read() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-in-place");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let peer = pm.get_in_memory("123456789").await.unwrap();
        age_peer(
            &peer,
            PEER_TTL + Duration::from_secs(1),
            Duration::from_secs(31),
        )
        .await;
        // The scan reads the candidate and its stamp ...
        let stale = pm.sweep_candidates(30_000, SweepLimits::default()).await;
        assert_eq!(stale.len(), 1);
        let generation = stale[0].generation;
        // ... a registration refreshes the same allocation in place ...
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:1001".parse().unwrap(),
                uuid,
                pk,
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                socket_addr_of(&peer).await,
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_ne!(peer.stamp.generation.load(Ordering::Acquire), generation);
        // ... and the removal phase must notice the changed stamp.
        assert_eq!(pm.evict_candidates(stale).await, 0);
        assert!(pm.get_in_memory("123456789").await.is_some());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// A fixed window would keep inspecting the fresh entries in front and
    /// never reach the stale one; the rotation cursor must move on.
    #[tokio::test]
    async fn sweep_rotates_the_scan_window() {
        let (pm, path) = test_peer_map().await;
        for i in 0..10 {
            pm.get_or(&format!("fresh-{i}")).await.unwrap();
        }
        let stale = pm.get_or("stale-id").await.unwrap();
        stale.stamp.last_access.store(
            unix_seconds().saturating_sub(PEER_PLACEHOLDER_TTL.as_secs() + 1),
            Ordering::Relaxed,
        );
        // A two-entry scan window is far smaller than the map.
        for _ in 0..25 {
            let stale = pm
                .sweep_candidates(
                    30_000,
                    SweepLimits {
                        batch: 1,
                        scan: 2,
                        ..Default::default()
                    },
                )
                .await;
            pm.evict_candidates(stale).await;
        }
        assert!(pm.get_in_memory("stale-id").await.is_none());
        // The fresh entries are still within their TTL.
        assert_eq!(pm.map.read().await.len(), 10);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// Process RSS in KiB from `/proc/self/status` (0 where unavailable).
    fn rss_kb() -> u64 {
        let status = std::fs::read_to_string("/proc/self/status").unwrap_or_default();
        status
            .lines()
            .find_map(|line| line.strip_prefix("VmRSS:"))
            .and_then(|value| value.split_whitespace().next())
            .and_then(|value| value.parse().ok())
            .unwrap_or(0)
    }

    /// Measurement, not part of the normal suite: memory held by the peer
    /// cache before and after eviction, and the growth side with the TTL out
    /// of reach.
    ///
    /// Run with `cargo test --offline memory -- --ignored --nocapture`.
    /// RSS is a whole-process upper bound: the SQLite page cache and
    /// allocator retention are included, so `rss_per_entry_bytes` bounds the
    /// retained per-entry cost from above, it is not an exact allocation
    /// size. Requires `/proc` (Linux) for the RSS figures.
    #[tokio::test]
    #[ignore = "measurement, not part of the normal suite"]
    async fn eviction_memory_measurement() {
        const COUNT: usize = 100_000;
        const ONLINE: usize = 5;
        let (pm, path) = test_peer_map().await;

        // One transaction for the bulk load: 100k autocommits would dominate.
        let mut tx = pm.db.pool.begin().await.unwrap();
        for i in 0..COUNT {
            sqlx::query("insert into peer(guid, id, uuid, pk, info) values(?, ?, ?, ?, '{}')")
                .bind(uuid::Uuid::new_v4().as_bytes().to_vec())
                .bind(format!("peer-{i:06}"))
                .bind(vec![0u8; 16])
                .bind(vec![1u8; 32])
                .execute(&mut *tx)
                .await
                .unwrap();
        }
        tx.commit().await.unwrap();

        // Load every registration into the cache.
        for i in 0..COUNT {
            assert!(pm.get(&format!("peer-{i:06}")).await.unwrap().is_some());
        }
        // A handful stay online for the whole measurement.
        let online: Vec<String> = (0..ONLINE).map(|i| format!("peer-{i:06}")).collect();
        for id in &online {
            let peer = pm.get_in_memory(id).await.unwrap();
            peer.write().await.last_reg_time = Instant::now();
            peer.touch_access();
        }

        let entries_before = pm.map.read().await.len();
        let rss_before = rss_kb();

        // Growth side: with the TTL out of reach nothing is evicted.
        let keep = SweepLimits {
            ttl: Duration::from_secs(86_400),
            placeholder_ttl: Duration::from_secs(86_400),
            ..Default::default()
        };
        for _ in 0..4 {
            assert_eq!(pm.sweep(30_000, keep).await, 0);
        }
        assert_eq!(
            pm.map.read().await.len(),
            COUNT,
            "a TTL-disabled sweep evicted entries"
        );

        // Keep the online entries inside the online window while sweeping.
        for id in &online {
            let peer = pm.get_in_memory(id).await.unwrap();
            peer.write().await.last_reg_time = Instant::now();
            peer.touch_access();
        }
        // Eviction side: every idle registration goes, online ones stay.
        let short = SweepLimits {
            ttl: Duration::ZERO,
            placeholder_ttl: Duration::ZERO,
            ..Default::default()
        };
        let mut evicted = 0;
        loop {
            let removed = pm.sweep(30_000, short).await;
            if removed == 0 {
                break;
            }
            evicted += removed;
        }

        let entries_after = pm.map.read().await.len();
        let rss_after = rss_kb();
        for id in &online {
            assert!(
                pm.get_in_memory(id).await.is_some(),
                "online peer {id} was evicted"
            );
        }
        assert_eq!(entries_after, ONLINE);
        assert_eq!(evicted, COUNT - ONLINE);
        let rss_per_entry_bytes = rss_before.saturating_sub(rss_after) * 1024 / evicted as u64;
        println!(
            "EVICTION_MEASUREMENT entries_before={entries_before} rss_before_kb={rss_before} entries_after={entries_after} rss_after_kb={rss_after} evicted={evicted} rss_per_entry_bytes={rss_per_entry_bytes}"
        );
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn managed_key_change_is_refused_without_rotating_the_registration() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let policy = FakePolicy::managed();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            register_pk_response::Result::NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 1);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            pk.to_vec()
        );
        assert_eq!(
            pm.get_in_memory("123456789")
                .await
                .unwrap()
                .read()
                .await
                .pk
                .to_vec(),
            pk.to_vec()
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn unmanaged_key_change_on_the_same_ip_is_allowed() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let policy = FakePolicy::unmanaged();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            register_pk_response::Result::OK
        );
        // One answer before the write and one revalidation after it.
        assert_eq!(policy.calls(), 2);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            b"pk2".to_vec()
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn unmanaged_key_change_on_another_ip_is_a_uuid_mismatch() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let policy = FakePolicy::unmanaged();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.2:1001",
                "127.0.0.2"
            )
            .await,
            register_pk_response::Result::UUID_MISMATCH
        );
        assert_eq!(policy.calls(), 1);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            pk.to_vec()
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn unavailable_policy_refuses_a_key_change() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let policy = FakePolicy::unavailable();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            register_pk_response::Result::NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 1);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            pk.to_vec()
        );
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn identical_key_refresh_does_not_consult_the_policy() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let policy = FakePolicy::managed();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(policy.calls(), 0);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn managed_adoption_conflict_is_refused() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        // A placeholder cached before the row exists makes the insert conflict.
        let placeholder = pm.get_or("123456789").await.unwrap();
        pm.db
            .insert_peer("123456789", &uuid, &pk, "{}")
            .await
            .unwrap();
        let policy = FakePolicy::managed();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1000",
                "127.0.0.1"
            )
            .await,
            register_pk_response::Result::NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 1);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            pk.to_vec()
        );
        assert!(placeholder.read().await.guid.is_empty());
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn new_registration_queries_deployment_with_the_claimed_identity() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"\x01\xfe");
        let pk = Bytes::from(vec![0xab; 32]);
        let policy = FakePolicy::unmanaged();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1"
            )
            .await,
            OK
        );
        // An empty UUID is presented as "-".
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "987654321",
                &Bytes::new(),
                &pk,
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            OK
        );
        assert_eq!(
            policy.deploy_calls(),
            vec![
                DeployCall {
                    id: "123456789".to_owned(),
                    uuid_hex: "01fe".to_owned(),
                    pk_hex: "ab".repeat(32),
                },
                DeployCall {
                    id: "987654321".to_owned(),
                    uuid_hex: "-".to_owned(),
                    pk_hex: "ab".repeat(32),
                }
            ]
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 2);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn denied_deployment_creates_no_registration() {
        use register_pk_response::Result::NOT_DEPLOYED;
        let (pm, path) = test_peer_map().await;
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &Bytes::from_static(b"uuid-a"),
                &Bytes::from_static(b"pk"),
                "127.0.0.1:1000",
                "127.0.0.1"
            )
            .await,
            NOT_DEPLOYED
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        assert_eq!(pm.db.count_peers().await.unwrap(), 0);
        // The cached entry stays an unpublished placeholder.
        let peer = pm.get_in_memory("123456789").await.unwrap();
        {
            let p = peer.read().await;
            assert!(p.guid.is_empty());
            assert!(p.pk.is_empty());
            assert!(!is_online(&p, 30_000));
        }
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn unavailable_deployment_fails_closed() {
        use register_pk_response::Result::NOT_DEPLOYED;
        let (pm, path) = test_peer_map().await;
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(None);
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &Bytes::from_static(b"uuid-a"),
                &Bytes::from_static(b"pk"),
                "127.0.0.1:1000",
                "127.0.0.1"
            )
            .await,
            NOT_DEPLOYED
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        assert_eq!(pm.db.count_peers().await.unwrap(), 0);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn existing_registration_refresh_makes_no_deploy_call() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let policy = FakePolicy::unmanaged();
        register_with(
            &pm,
            &policy,
            "123456789",
            &uuid,
            &pk,
            "127.0.0.1:1000",
            "127.0.0.1",
        )
        .await;
        assert_eq!(policy.deploy_calls().len(), 1);
        // A later deny cannot affect a registration that already exists. A
        // changed key reaches the real update path instead of an unchanged
        // tuple.
        policy.set_deploy(Some(DeployDecision::Deny));
        let pk2 = Bytes::from_static(b"pk2");
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk2,
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            OK
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            pk2.to_vec()
        );
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn retry_after_deployment_flips_to_allow_registers() {
        use register_pk_response::Result::{NOT_DEPLOYED, OK};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let policy = FakePolicy::unmanaged();
        // One deny, then an allow: the retry after deployment succeeds.
        policy.script_deploy(&[Some(DeployDecision::Deny), Some(DeployDecision::Allow)]);
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1"
            )
            .await,
            NOT_DEPLOYED
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 0);
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1"
            )
            .await,
            OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert_eq!(policy.deploy_calls().len(), 2);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn rename_queries_no_deployment() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let policy = FakePolicy::unmanaged();
        register_with(
            &pm,
            &policy,
            "123456789",
            &uuid,
            &pk,
            "127.0.0.1:1000",
            "127.0.0.1",
        )
        .await;
        assert_eq!(policy.deploy_calls().len(), 1);
        policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &policy).await,
            OK
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn uuid_mismatch_queries_no_deployment() {
        use register_pk_response::Result::{OK, UUID_MISMATCH};
        let (pm, path) = test_peer_map().await;
        let policy = FakePolicy::unmanaged();
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &Bytes::from_static(b"uuid-a"),
                &Bytes::from_static(b"pk"),
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await,
            OK
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &Bytes::from_static(b"uuid-b"),
                &Bytes::from_static(b"pk"),
                "127.0.0.1:1000",
                "127.0.0.1"
            )
            .await,
            UUID_MISMATCH
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn insert_conflict_never_queries_deployment() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        // A placeholder cached before the row exists makes the insert conflict.
        let placeholder = pm.get_or("123456789").await.unwrap();
        pm.db
            .insert_peer("123456789", &uuid, &pk, "{}")
            .await
            .unwrap();
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                &placeholder,
                "127.0.0.1:1000".parse().unwrap(),
                uuid,
                pk,
                "127.0.0.1".to_owned(),
                &policy,
                socket_addr_of(&placeholder).await,
            )
            .await,
            OK
        );
        assert!(policy.deploy_calls().is_empty());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_new_registrations_query_deployment_once() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let guid = [0x44u8; 16];
        let receipt = receipt_for(&guid, 9, 77);
        let policy = std::sync::Arc::new(FakePolicy::unmanaged());
        policy.set_deploy(Some(grant_for(guid, 9, 77)));
        let uuid = Bytes::from_static(b"same-uuid");
        let pk = Bytes::from(vec![0xab; 32]);
        let mut tasks = Vec::new();
        for i in 0..8 {
            let pm = pm.clone();
            let policy = policy.clone();
            let uuid = uuid.clone();
            let pk = pk.clone();
            tasks.push(tokio::spawn(async move {
                // Production holds the per-id registration guard around the
                // whole registration, so only the first asks deployment.
                let _registration = pm.lock_registration("123456789").await;
                register_with(
                    &pm,
                    policy.as_ref(),
                    "123456789",
                    &uuid,
                    &pk,
                    &format!("127.0.0.{i}:1000"),
                    "127.0.0.1",
                )
                .await
            }));
        }
        let mut results = Vec::new();
        for task in tasks {
            results.push(task.await.unwrap());
        }
        assert!(results.iter().all(|r| *r == OK), "{results:?}");
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        // The peer write lock serializes first registrations: only the one
        // that inserted consumed a deployment authorization, and its grant
        // (GUID + receipt) is what persisted.
        assert_eq!(policy.deploy_calls().len(), 1);
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid, guid);
        assert_eq!(
            parse_peer_info(&row.info).deploy_receipt.as_deref(),
            Some(receipt.as_str())
        );
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn granted_registration_persists_exact_guid_and_receipt_across_reload() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        let guid = [0x42u8; 16];
        let receipt = receipt_for(&guid, 9, 77);
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(Some(grant_for(guid, 9, 77)));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await,
            OK
        );
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid, guid);
        let stored = parse_peer_info(&row.info);
        assert_eq!(stored.ip, "127.0.0.1");
        assert_eq!(stored.deploy_receipt.as_deref(), Some(receipt.as_str()));
        {
            let cached = pm.get_in_memory("123456789").await.unwrap();
            let p = cached.read().await;
            assert_eq!(p.guid, guid);
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(receipt.as_str()));
        }
        assert_map_matches_db(&pm).await;
        pm.db.pool.close().await;
        drop(pm);

        // A restart loads the same GUID and receipt from SQLite.
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let restarted = PeerMap::with_database(db);
        let loaded = restarted.get("123456789").await.unwrap().unwrap();
        {
            let p = loaded.read().await;
            assert_eq!(p.guid, guid);
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(receipt.as_str()));
        }
        restarted.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn max_length_receipt_and_ipv6_fit_peer_info() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let guid = [0x7fu8; 16];
        // The longest canonical v1 receipt is 142 bytes: "v1:" + 32-hex GUID
        // + ":" + 20-digit u64 org + ":" + 20-digit u64 row + ":" + 64-hex
        // fingerprint.
        let receipt = format!(
            "v1:{}:18446744073709551615:18446744073709551615:{}",
            bin2hex(&guid),
            "f".repeat(64)
        );
        assert_eq!(receipt.len(), 142);
        assert_eq!(
            crate::api_policy::parse_deploy_receipt_guid(&receipt),
            Some(guid)
        );
        let ip = "ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255";
        assert_eq!(ip.len(), 45);
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(Some(DeployDecision::Grant {
            guid,
            receipt: receipt.clone(),
        }));
        let uuid = Bytes::from_static(b"uuid-max-info");
        let pk = Bytes::from(vec![0xab; 32]);
        assert_eq!(
            register_with(&pm, &policy, "123456789", &uuid, &pk, "127.0.0.1:1000", ip).await,
            OK
        );
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid, guid);
        assert!(row.info.len() <= MAX_PEER_INFO_BYTES);
        let parsed = parse_peer_info(&row.info);
        assert_eq!(parsed.ip, ip);
        assert_eq!(parsed.deploy_receipt.as_deref(), Some(receipt.as_str()));
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn allow_without_grant_keeps_the_legacy_info_shape() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(Some(DeployDecision::Allow));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await,
            OK
        );
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid.len(), 16);
        // A random UUID v4 GUID.
        assert_eq!(row.guid[6] & 0xf0, 0x40);
        assert_eq!(row.guid[8] & 0xc0, 0x80);
        assert_eq!(row.info, r#"{"ip":"127.0.0.1"}"#);
        assert_eq!(parse_peer_info(&row.info).deploy_receipt, None);
        assert_eq!(
            pm.get_in_memory("123456789")
                .await
                .unwrap()
                .read()
                .await
                .info
                .deploy_receipt,
            None
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn existing_updates_and_rename_preserve_receipt_without_consume() {
        use register_pk_response::Result::OK;
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let guid = [0x33u8; 16];
        let receipt = receipt_for(&guid, 9, 77);
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(Some(grant_for(guid, 9, 77)));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await,
            OK
        );
        assert_eq!(policy.deploy_calls().len(), 1);

        policy.set_deploy(Some(DeployDecision::Deny));
        // An IP-only update keeps the receipt.
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.2:1001",
                "127.0.0.2",
            )
            .await,
            OK
        );
        // A key-only update on the accepted IP keeps the receipt too.
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.2:1002",
                "127.0.0.2",
            )
            .await,
            OK
        );
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid, guid);
        assert_eq!(row.pk, b"pk2".to_vec());
        let stored = parse_peer_info(&row.info);
        assert_eq!(stored.ip, "127.0.0.2");
        assert_eq!(stored.deploy_receipt.as_deref(), Some(receipt.as_str()));
        let cached = pm.get_in_memory("123456789").await.unwrap();
        {
            let p = cached.read().await;
            assert_eq!(p.info.ip, "127.0.0.2");
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(receipt.as_str()));
        }
        assert_eq!(policy.deploy_calls().len(), 1);

        // Rename keeps the same GUID and receipt without another consume.
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &policy).await,
            OK
        );
        let renamed = pm.db.get_peer("987654321").await.unwrap().unwrap();
        assert_eq!(renamed.guid, guid);
        assert_eq!(
            parse_peer_info(&renamed.info).deploy_receipt.as_deref(),
            Some(receipt.as_str())
        );
        {
            let p = cached.read().await;
            assert_eq!(p.guid, guid);
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(receipt.as_str()));
        }
        assert_eq!(policy.deploy_calls().len(), 1);
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn revalidate_rollback_and_failed_revert_preserve_receipt() {
        use register_pk_response::Result::{NOT_SUPPORT, OK, SERVER_ERROR};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let guid = [0x34u8; 16];
        let receipt = receipt_for(&guid, 9, 77);
        let grant_policy = FakePolicy::unmanaged();
        grant_policy.set_deploy(Some(grant_for(guid, 9, 77)));
        assert_eq!(
            register_with(
                &pm,
                &grant_policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await,
            OK
        );

        // Post-write managed answer: the old key and info, including the
        // receipt, are restored and published.
        let rollback = FakePolicy::unmanaged();
        rollback.script(&[Some(false), Some(true)]);
        assert_eq!(
            register_with(
                &pm,
                &rollback,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1",
            )
            .await,
            NOT_SUPPORT
        );
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.pk, pk.to_vec());
        assert_eq!(
            parse_peer_info(&row.info).deploy_receipt.as_deref(),
            Some(receipt.as_str())
        );
        {
            let cached = pm.get_in_memory("123456789").await.unwrap();
            let p = cached.read().await;
            assert_eq!(p.pk, pk);
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(receipt.as_str()));
        }

        // A failed revert mirrors the persisted new info, receipt included.
        let failed_revert = CloseOnSecondQuery {
            db: pm.db.clone(),
            calls: AtomicUsize::new(0),
        };
        assert_eq!(
            register_with(
                &pm,
                &failed_revert,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk3"),
                "127.0.0.1:1002",
                "127.0.0.1",
            )
            .await,
            SERVER_ERROR
        );
        {
            let cached = pm.get_in_memory("123456789").await.unwrap();
            let p = cached.read().await;
            assert_eq!(p.pk, Bytes::from_static(b"pk3"));
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(receipt.as_str()));
        }
        let check = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let row = check.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.pk, b"pk3".to_vec());
        assert_eq!(
            parse_peer_info(&row.info).deploy_receipt.as_deref(),
            Some(receipt.as_str())
        );
        check.pool.close().await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn id_exists_adopts_the_persisted_receipt_and_rejects_uuid_mismatch() {
        use hbb_common::tokio::sync::{mpsc, oneshot};
        use register_pk_response::Result::{ID_EXISTS, OK};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        let winner_guid = [0x51u8; 16];
        let winner_receipt = receipt_for(&winner_guid, 9, 1);
        let loser_guid = [0x52u8; 16];
        let loser_receipt = receipt_for(&loser_guid, 9, 2);
        let policy = std::sync::Arc::new(FakePolicy::unmanaged());
        policy.set_deploy(Some(DeployDecision::Grant {
            guid: loser_guid,
            receipt: loser_receipt.clone(),
        }));

        let (reached_tx, mut reached_rx) = mpsc::unbounded_channel();
        let (resume_tx, resume_rx) = oneshot::channel();
        pm.install_pre_read_pause(PreReadPause {
            reached: reached_tx,
            resume: resume_rx,
        });
        let pm_reg = pm.clone();
        let uuid_reg = uuid.clone();
        let pk_reg = pk.clone();
        let policy_reg = policy.clone();
        let registration = tokio::spawn(async move {
            register_with(
                &pm_reg,
                policy_reg.as_ref(),
                "123456789",
                &uuid_reg,
                &pk_reg,
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await
        });
        reached_rx.recv().await.unwrap();
        let winner_info = format!(r#"{{"ip":"127.0.0.1","deploy_receipt":"{winner_receipt}"}}"#);
        assert!(matches!(
            pm.db
                .insert_peer_bounded_with_guid(
                    &winner_guid,
                    "123456789",
                    &uuid,
                    &pk,
                    &winner_info,
                    0,
                )
                .await
                .unwrap(),
            database::InsertPeerOutcome::Inserted(_)
        ));
        resume_tx.send(()).unwrap();
        assert_eq!(registration.await.unwrap(), OK);
        assert_eq!(policy.deploy_calls().len(), 1);
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid, winner_guid);
        let stored = parse_peer_info(&row.info);
        assert_eq!(
            stored.deploy_receipt.as_deref(),
            Some(winner_receipt.as_str())
        );
        assert!(!row.info.contains(&loser_receipt));
        {
            let cached = pm.get_in_memory("123456789").await.unwrap();
            let p = cached.read().await;
            assert_eq!(p.guid, winner_guid);
            assert_eq!(
                p.info.deploy_receipt.as_deref(),
                Some(winner_receipt.as_str())
            );
        }
        assert_map_matches_db(&pm).await;

        // A persisted row with a different UUID is ID_EXISTS and keeps its own
        // info; the losing grant is never written.
        let other_uuid = Bytes::from_static(b"uuid-b");
        let (reached_tx, mut reached_rx) = mpsc::unbounded_channel();
        let (resume_tx, resume_rx) = oneshot::channel();
        pm.install_pre_read_pause(PreReadPause {
            reached: reached_tx,
            resume: resume_rx,
        });
        let pm_reg = pm.clone();
        let other_uuid_reg = other_uuid.clone();
        let pk_reg = pk.clone();
        let policy_reg = policy.clone();
        let registration = tokio::spawn(async move {
            register_with(
                &pm_reg,
                policy_reg.as_ref(),
                "222222222",
                &other_uuid_reg,
                &pk_reg,
                "127.0.0.2:1000",
                "127.0.0.2",
            )
            .await
        });
        reached_rx.recv().await.unwrap();
        let mismatch_guid = [0x53u8; 16];
        let mismatch_receipt = receipt_for(&mismatch_guid, 9, 3);
        let mismatch_info =
            format!(r#"{{"ip":"127.0.0.2","deploy_receipt":"{mismatch_receipt}"}}"#);
        assert!(matches!(
            pm.db
                .insert_peer_bounded_with_guid(
                    &mismatch_guid,
                    "222222222",
                    &uuid,
                    &pk,
                    &mismatch_info,
                    0,
                )
                .await
                .unwrap(),
            database::InsertPeerOutcome::Inserted(_)
        ));
        resume_tx.send(()).unwrap();
        assert_eq!(registration.await.unwrap(), ID_EXISTS);
        assert_eq!(policy.deploy_calls().len(), 2);
        let row = pm.db.get_peer("222222222").await.unwrap().unwrap();
        assert_eq!(row.guid, mismatch_guid);
        assert_eq!(row.info, mismatch_info);
        assert!(!row.info.contains(&loser_receipt));
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn grant_guid_collision_is_server_error_without_substitution() {
        use register_pk_response::Result::SERVER_ERROR;
        let (pm, path) = test_peer_map().await;
        let uuid_a = Bytes::from_static(b"uuid-a");
        let uuid_b = Bytes::from_static(b"uuid-b");
        let pk = Bytes::from_static(b"pk");
        let existing_guid = [0x61u8; 16];
        let existing_receipt = receipt_for(&existing_guid, 9, 1);
        let existing_info = format!(r#"{{"ip":"10.0.0.1","deploy_receipt":"{existing_receipt}"}}"#);
        assert!(matches!(
            pm.db
                .insert_peer_bounded_with_guid(
                    &existing_guid,
                    "111111111",
                    &uuid_a,
                    &pk,
                    &existing_info,
                    0,
                )
                .await
                .unwrap(),
            database::InsertPeerOutcome::Inserted(_)
        ));
        let policy = FakePolicy::unmanaged();
        let collision_receipt = receipt_for(&existing_guid, 9, 2);
        policy.set_deploy(Some(DeployDecision::Grant {
            guid: existing_guid,
            receipt: collision_receipt.clone(),
        }));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "222222222",
                &uuid_b,
                &pk,
                "10.0.0.2:1000",
                "10.0.0.2",
            )
            .await,
            SERVER_ERROR
        );
        assert_eq!(policy.deploy_calls().len(), 1);
        assert!(pm.db.get_peer("222222222").await.unwrap().is_none());
        let row = pm.db.get_peer("111111111").await.unwrap().unwrap();
        assert_eq!(row.guid, existing_guid);
        assert_eq!(row.info, existing_info);
        assert!(!row.info.contains(&collision_receipt));
        if let Some(peer) = pm.get_in_memory("222222222").await {
            let p = peer.read().await;
            assert!(p.guid.is_empty());
            assert!(p.info.deploy_receipt.is_none());
        }
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn deleted_registration_reinsertion_consumes_fresh_and_drops_old_receipt() {
        use register_pk_response::Result::{NOT_DEPLOYED, OK};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let old_guid = [0x71u8; 16];
        let old_receipt = receipt_for(&old_guid, 9, 1);
        let policy = FakePolicy::unmanaged();
        policy.set_deploy(Some(grant_for(old_guid, 9, 1)));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.1:1000",
                "127.0.0.1",
            )
            .await,
            OK
        );
        assert!(matches!(
            pm.db.delete_peer_by_guid(&old_guid).await.unwrap(),
            database::PeerLifecycleOutcome::Applied
        ));
        let peer = pm.get_in_memory("123456789").await.unwrap();
        {
            let p = peer.read().await;
            assert_eq!(p.guid, old_guid);
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(old_receipt.as_str()));
        }

        // Deny: the deleted registration is not re-inserted and the cached
        // old info/receipt is cleared.
        policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.2:1001",
                "127.0.0.2",
            )
            .await,
            NOT_DEPLOYED
        );
        assert_eq!(policy.deploy_calls().len(), 2);
        assert!(pm.db.get_peer("123456789").await.unwrap().is_none());
        {
            let p = peer.read().await;
            assert!(p.guid.is_empty());
            assert!(p.info.ip.is_empty());
            assert_eq!(p.info.deploy_receipt, None);
        }

        // Allow without grant: a new random GUID and no receipt.
        policy.set_deploy(Some(DeployDecision::Allow));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.2:1001",
                "127.0.0.2",
            )
            .await,
            OK
        );
        assert_eq!(policy.deploy_calls().len(), 3);
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_ne!(row.guid, old_guid);
        assert_eq!(row.info, r#"{"ip":"127.0.0.2"}"#);
        assert!(!row.info.contains(&old_receipt));

        // A fresh grant binds a new GUID and receipt, never the old pair.
        let new_guid = [0x72u8; 16];
        let new_receipt = receipt_for(&new_guid, 9, 2);
        assert!(matches!(
            pm.db.delete_peer_by_guid(&row.guid).await.unwrap(),
            database::PeerLifecycleOutcome::Applied
        ));
        policy.set_deploy(Some(DeployDecision::Grant {
            guid: new_guid,
            receipt: new_receipt.clone(),
        }));
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &pk,
                "127.0.0.3:1002",
                "127.0.0.3",
            )
            .await,
            OK
        );
        assert_eq!(policy.deploy_calls().len(), 4);
        let row = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid, new_guid);
        let stored = parse_peer_info(&row.info);
        assert_eq!(stored.ip, "127.0.0.3");
        assert_eq!(stored.deploy_receipt.as_deref(), Some(new_receipt.as_str()));
        assert!(!row.info.contains(&old_receipt));
        {
            let p = peer.read().await;
            assert_eq!(p.guid, new_guid);
            assert_eq!(p.info.deploy_receipt.as_deref(), Some(new_receipt.as_str()));
        }
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn eviction_and_reload_keep_the_receipt() {
        let (pm, path) = capped_peer_map(1, 0).await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let guid = [0x22u8; 16];
        let receipt = receipt_for(&guid, 9, 77);
        let info = format!(r#"{{"ip":"127.0.0.1","deploy_receipt":"{receipt}"}}"#);
        assert!(matches!(
            pm.db
                .insert_peer_bounded_with_guid(&guid, "111111111", &uuid, &pk, &info, 0)
                .await
                .unwrap(),
            database::InsertPeerOutcome::Inserted(_)
        ));
        let cached = pm.get("111111111").await.unwrap().unwrap();
        assert_eq!(
            cached.read().await.info.deploy_receipt.as_deref(),
            Some(receipt.as_str())
        );
        // Another placeholder evicts the cached offline peer.
        assert!(pm.get_or("222222").await.is_ok());
        assert!(!pm.is_in_memory("111111111").await);
        let reloaded = pm.get("111111111").await.unwrap().unwrap();
        assert_eq!(
            reloaded.read().await.info.deploy_receipt.as_deref(),
            Some(receipt.as_str())
        );
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[test]
    fn parse_peer_info_keeps_only_a_structurally_valid_receipt() {
        let guid = [0x81u8; 16];
        let receipt = receipt_for(&guid, 9, 77);
        let legacy = parse_peer_info(r#"{"ip":"127.0.0.1"}"#);
        assert_eq!(legacy.ip, "127.0.0.1");
        assert_eq!(legacy.deploy_receipt, None);
        let valid = parse_peer_info(&format!(
            r#"{{"ip":"127.0.0.1","deploy_receipt":"{receipt}"}}"#
        ));
        assert_eq!(valid.ip, "127.0.0.1");
        assert_eq!(valid.deploy_receipt.as_deref(), Some(receipt.as_str()));
        // A syntactically valid object with a malformed receipt drops only
        // the receipt field.
        let bad_receipt = parse_peer_info(r#"{"ip":"127.0.0.1","deploy_receipt":"v1:bad"}"#);
        assert_eq!(bad_receipt.ip, "127.0.0.1");
        assert_eq!(bad_receipt.deploy_receipt, None);
        // Corrupt JSON, wrong field types and oversized values yield no proof
        // and never panic.
        for bad in [
            "not json".to_owned(),
            r#"{"ip":"127.0.0.1","deploy_receipt":123}"#.to_owned(),
            r#"{"ip":"127.0.0.1","deploy_receipt":{"v":1}}"#.to_owned(),
            format!(
                r#"{{"ip":"127.0.0.1","deploy_receipt":"{receipt}"}}{}"#,
                " ".repeat(MAX_PEER_INFO_BYTES)
            ),
        ] {
            let parsed = parse_peer_info(&bad);
            assert_eq!(parsed.deploy_receipt, None, "{bad:?}");
        }
        let corrupt = parse_peer_info("not json");
        assert!(corrupt.ip.is_empty() && corrupt.deploy_receipt.is_none());
        let oversized = parse_peer_info(&"x".repeat(MAX_PEER_INFO_BYTES + 1));
        assert!(oversized.ip.is_empty() && oversized.deploy_receipt.is_none());
    }

    #[tokio::test]
    async fn get_during_rename_leaves_a_single_map_key_per_guid() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        pm.db
            .insert_peer("123456789", &uuid, &pk, "{}")
            .await
            .unwrap();
        // A `get` reads the persisted row ...
        let loaded = pm.load("123456789").await.unwrap().unwrap();
        // ... a concurrent rename moves the published entry ...
        let published = pm.get("123456789").await.unwrap().unwrap();
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &FakePolicy::unmanaged())
                .await,
            register_pk_response::Result::OK
        );
        // ... and the stale load publishes afterwards. It must reuse the
        // renamed entry instead of caching a second key for the GUID.
        let reused = pm.publish("123456789", loaded).await.unwrap();
        let renamed = pm.get_in_memory("987654321").await.unwrap();
        assert!(Arc::ptr_eq(&published, &renamed));
        assert!(Arc::ptr_eq(&reused, &renamed));
        assert_eq!(pm.map.read().await.len(), 1);
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn publish_database_error_returns_the_loaded_peer_without_caching() {
        let (pm, path) = test_peer_map().await;
        pm.db
            .insert_peer("123456789", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        let loaded = pm.load("123456789").await.unwrap().unwrap();
        pm.db.close_for_test();
        // A cache miss still serves the loaded peer, but publishes nothing.
        let returned = pm.publish("123456789", loaded.clone()).await.unwrap();
        assert!(Arc::ptr_eq(&returned, &loaded));
        assert!(pm.get_in_memory("123456789").await.is_none());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn publish_gives_up_when_the_owner_row_moved_without_a_map_entry() {
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        let database::InsertPeerOutcome::Inserted(guid) = pm
            .db
            .insert_peer("123456789", &uuid, &pk, "{}")
            .await
            .unwrap()
        else {
            panic!("unexpected insert outcome");
        };
        let loaded = pm.load("123456789").await.unwrap().unwrap();
        // The row moved without a corresponding map entry (as another
        // process on the same database could do).
        assert!(matches!(
            pm.db
                .rename_peer(&guid, "123456789", "987654321")
                .await
                .unwrap(),
            database::RenamePeerOutcome::Renamed
        ));
        // The bounded retries never see the new key, so nothing is cached,
        // but the loaded peer is still returned as a cache miss.
        let returned = pm.publish("123456789", loaded.clone()).await.unwrap();
        assert!(Arc::ptr_eq(&returned, &loaded));
        assert!(pm.get_in_memory("123456789").await.is_none());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn post_write_managed_answer_reverts_the_key() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        // The answer flips to managed after the write.
        let policy = FakePolicy::unmanaged();
        policy.script(&[Some(false), Some(true)]);
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 2);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            pk.to_vec()
        );
        assert_eq!(
            pm.get_in_memory("123456789").await.unwrap().read().await.pk,
            pk
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn post_write_unavailable_answer_reverts_the_key() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        // The revalidation cannot reach the policy: fail closed and revert.
        let policy = FakePolicy::unmanaged();
        policy.script(&[Some(false), None]);
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 2);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().pk,
            pk.to_vec()
        );
        assert_eq!(
            pm.get_in_memory("123456789").await.unwrap().read().await.pk,
            pk
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// Answers `unmanaged` once, then makes the revert unreachable.
    struct CloseOnSecondQuery {
        db: database::Database,
        calls: AtomicUsize,
    }

    #[async_trait]
    impl RegistrationPolicy for CloseOnSecondQuery {
        async fn is_managed(&self, _guid: &[u8], _uuid: &Bytes) -> Option<bool> {
            if self.calls.fetch_add(1, Ordering::SeqCst) == 0 {
                Some(false)
            } else {
                self.db.close_for_test();
                None
            }
        }

        async fn admission(
            &self,
            _guid: &[u8],
            _operator_id: u32,
            _route: crate::api_policy::AdmissionRoute,
            _token: Option<&str>,
            _switch_code: Option<&str>,
        ) -> Option<crate::api_policy::AdmissionDecision> {
            None
        }

        // Deployment is not modeled by this double.
        async fn deploy_consume(
            &self,
            _id: &str,
            _uuid_hex: &str,
            _pk_hex: &str,
        ) -> Option<DeployDecision> {
            Some(DeployDecision::Allow)
        }
    }

    #[tokio::test]
    async fn failed_revert_keeps_the_map_equal_to_the_persisted_key() {
        use register_pk_response::Result::{OK, SERVER_ERROR};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        let policy = CloseOnSecondQuery {
            db: pm.db.clone(),
            calls: AtomicUsize::new(0),
        };
        assert_eq!(
            register_with(
                &pm,
                &policy,
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            SERVER_ERROR
        );
        // The revert failed, so the persisted new key is mirrored in memory.
        assert_eq!(
            pm.get_in_memory("123456789").await.unwrap().read().await.pk,
            Bytes::from_static(b"pk2")
        );
        let check = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        assert_eq!(
            check.get_peer("123456789").await.unwrap().unwrap().pk,
            b"pk2".to_vec()
        );
        drop(check);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn failed_revert_reread_refreshes_the_guid() {
        use register_pk_response::Result::{OK, SERVER_ERROR};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        let peer = pm.get_in_memory("123456789").await.unwrap();
        let stale_guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        // A concurrent lifecycle operation removes the registration and the id
        // is registered again with a fresh GUID and identity. The map still
        // carries the stale GUID.
        assert!(matches!(
            pm.db.delete_peer_by_guid(&stale_guid).await.unwrap(),
            database::PeerLifecycleOutcome::Applied
        ));
        let refreshed_guid = [0x91u8; 16];
        let refreshed_receipt = receipt_for(&refreshed_guid, 9, 3);
        let refreshed_info =
            format!(r#"{{"ip":"10.0.0.1","deploy_receipt":"{refreshed_receipt}"}}"#);
        assert!(matches!(
            pm.db
                .insert_peer_bounded_with_guid(
                    &refreshed_guid,
                    "123456789",
                    b"uuid-b",
                    b"pk-b",
                    &refreshed_info,
                    0,
                )
                .await
                .unwrap(),
            database::InsertPeerOutcome::Inserted(_)
        ));
        let persisted = pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(persisted.guid, refreshed_guid);
        assert_ne!(persisted.guid, stale_guid);

        let before = Instant::now();
        // The revert is addressed to the stale GUID, so it matches no row; the
        // re-read must refresh every persisted field, GUID included.
        assert_eq!(
            pm.revalidate_key_write(
                "123456789",
                &stale_guid,
                &pk,
                &PeerInfo::default(),
                &Bytes::from_static(b"pk2"),
                &PeerInfo::default(),
                &peer,
            )
            .await,
            SERVER_ERROR
        );
        let w = peer.read().await;
        assert_eq!(w.guid, persisted.guid);
        assert_eq!(w.uuid, Bytes::from(persisted.uuid));
        assert_eq!(w.pk, Bytes::from(persisted.pk));
        assert_eq!(w.status, persisted.status);
        assert!(w.status_checked >= before);
        assert_eq!(w.info.ip, "10.0.0.1");
        assert_eq!(
            w.info.deploy_receipt.as_deref(),
            Some(refreshed_receipt.as_str())
        );
        drop(w);
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn rename_post_write_managed_answer_reverts_the_id() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        // The answer flips to managed after the rename.
        let policy = FakePolicy::unmanaged();
        policy.script(&[Some(false), Some(true)]);
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &policy).await,
            NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 2);
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().guid,
            guid
        );
        assert!(pm.db.get_peer("987654321").await.unwrap().is_none());
        assert!(pm.get_in_memory("123456789").await.is_some());
        assert!(pm.get_in_memory("987654321").await.is_none());
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// Answers `unmanaged` once, then publishes `new_id` (as a concurrent
    /// `get` would) and answers `managed`.
    struct PublishNewIdOnSecondQuery {
        pm: PeerMap,
        new_id: String,
        calls: AtomicUsize,
    }

    impl PublishNewIdOnSecondQuery {
        fn calls(&self) -> usize {
            self.calls.load(Ordering::SeqCst)
        }
    }

    #[async_trait]
    impl RegistrationPolicy for PublishNewIdOnSecondQuery {
        async fn is_managed(&self, _guid: &[u8], _uuid: &Bytes) -> Option<bool> {
            if self.calls.fetch_add(1, Ordering::SeqCst) == 0 {
                Some(false)
            } else {
                // The rename holds the peer write lock, not the map lock, so
                // this publishes a second Arc for the same GUID.
                assert!(self.pm.get(&self.new_id).await.unwrap().is_some());
                Some(true)
            }
        }

        async fn admission(
            &self,
            _guid: &[u8],
            _operator_id: u32,
            _route: crate::api_policy::AdmissionRoute,
            _token: Option<&str>,
            _switch_code: Option<&str>,
        ) -> Option<crate::api_policy::AdmissionDecision> {
            None
        }

        // Deployment is not modeled by this double.
        async fn deploy_consume(
            &self,
            _id: &str,
            _uuid_hex: &str,
            _pk_hex: &str,
        ) -> Option<DeployDecision> {
            Some(DeployDecision::Allow)
        }
    }

    #[tokio::test]
    async fn rename_revert_reconciles_a_concurrently_published_new_id() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        let canonical = pm.get_in_memory("123456789").await.unwrap();
        let policy = PublishNewIdOnSecondQuery {
            pm: pm.clone(),
            new_id: "987654321".to_owned(),
            calls: AtomicUsize::new(0),
        };
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &policy).await,
            NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 2);
        // The id was reverted ...
        assert_eq!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().guid,
            guid
        );
        assert!(pm.db.get_peer("987654321").await.unwrap().is_none());
        // ... and exactly one map key resolves the GUID, with the canonical
        // Arc restored under old_id.
        let entries: Vec<LockPeer> = pm.map.read().await.values().cloned().collect();
        let mut matching = 0;
        for entry in entries {
            if entry.read().await.guid == guid {
                matching += 1;
            }
        }
        assert_eq!(matching, 1);
        assert!(pm.get_in_memory("987654321").await.is_none());
        assert!(Arc::ptr_eq(
            &pm.get_in_memory("123456789").await.unwrap(),
            &canonical
        ));
        // new_id is not poisoned for later registrations: a normal key update
        // on old_id still succeeds.
        assert_eq!(
            register_with(
                &pm,
                &FakePolicy::unmanaged(),
                "123456789",
                &uuid,
                &Bytes::from_static(b"pk2"),
                "127.0.0.1:1001",
                "127.0.0.1"
            )
            .await,
            OK
        );
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    /// Answers `unmanaged` once, then takes the old id so the rename revert
    /// conflicts.
    struct TakeOldIdOnSecondQuery {
        db: database::Database,
        old_id: String,
        calls: AtomicUsize,
    }

    impl TakeOldIdOnSecondQuery {
        fn calls(&self) -> usize {
            self.calls.load(Ordering::SeqCst)
        }
    }

    #[async_trait]
    impl RegistrationPolicy for TakeOldIdOnSecondQuery {
        async fn is_managed(&self, _guid: &[u8], _uuid: &Bytes) -> Option<bool> {
            if self.calls.fetch_add(1, Ordering::SeqCst) == 0 {
                Some(false)
            } else {
                self.db
                    .insert_peer(&self.old_id, b"other-uuid", b"other-pk", "{}")
                    .await
                    .unwrap();
                Some(true)
            }
        }

        async fn admission(
            &self,
            _guid: &[u8],
            _operator_id: u32,
            _route: crate::api_policy::AdmissionRoute,
            _token: Option<&str>,
            _switch_code: Option<&str>,
        ) -> Option<crate::api_policy::AdmissionDecision> {
            None
        }

        // Deployment is not modeled by this double.
        async fn deploy_consume(
            &self,
            _id: &str,
            _uuid_hex: &str,
            _pk_hex: &str,
        ) -> Option<DeployDecision> {
            Some(DeployDecision::Allow)
        }
    }

    #[tokio::test]
    async fn rename_revert_conflict_publishes_the_persisted_id() {
        use register_pk_response::Result::{OK, SERVER_ERROR};
        let (pm, path) = test_peer_map().await;
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await,
            OK
        );
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        let peer = pm.get_in_memory("123456789").await.unwrap();
        let policy = TakeOldIdOnSecondQuery {
            db: pm.db.clone(),
            old_id: "123456789".to_owned(),
            calls: AtomicUsize::new(0),
        };
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid, &policy).await,
            SERVER_ERROR
        );
        assert_eq!(policy.calls(), 2);
        // The old id now belongs to another registration; ours stayed at the
        // new id and the map agrees with the persisted id.
        assert_ne!(
            pm.db.get_peer("123456789").await.unwrap().unwrap().guid,
            guid
        );
        assert_eq!(
            pm.db.get_peer("987654321").await.unwrap().unwrap().guid,
            guid
        );
        assert!(pm.get_in_memory("123456789").await.is_none());
        assert!(pm
            .get_in_memory("987654321")
            .await
            .is_some_and(|p| Arc::ptr_eq(&p, &peer)));
        assert_map_matches_db(&pm).await;
        drop(pm);
        let _ = std::fs::remove_file(path);
    }
    use hbb_common::{futures::poll, tokio};

    fn ids(values: &[&str]) -> HashSet<String> {
        values.iter().map(|value| value.to_string()).collect()
    }

    #[test]
    fn ip_blocker_prune_keeps_an_entry_while_either_window_is_open() {
        let base = Instant::now();
        let now = base + Duration::from_secs(DAY_SECONDS + 120);
        let mut map = IpBlockMap::new();
        // The 60 s attempt window is exactly at its boundary: still kept.
        map.insert(
            "attempt".into(),
            (
                (1, base + Duration::from_secs(DAY_SECONDS + 60)),
                (ids(&["a"]), base),
            ),
        );
        // The 24 h id window is open although the attempt window is long over.
        map.insert(
            "ids".into(),
            (
                (1, base),
                (ids(&["a"]), base + Duration::from_secs(DAY_SECONDS)),
            ),
        );
        // Both windows are over: removable.
        map.insert("expired".into(), ((1, base), (ids(&["a"]), base)));
        prune_ip_blocker(&mut map, now);
        assert!(map.contains_key("attempt"));
        assert!(map.contains_key("ids"));
        assert!(!map.contains_key("expired"));
    }

    #[test]
    fn ip_blocker_cap_evicts_oldest_first() {
        let base = Instant::now();
        let at = |secs| base + Duration::from_secs(secs);
        let mut map = IpBlockMap::new();
        for (ip, age) in [("old", 0), ("mid", 10), ("new", 20)] {
            map.insert(ip.into(), ((1, at(age)), (ids(&["a"]), at(age))));
        }
        enforce_ip_blocker_cap(&mut map, 2);
        assert!(!map.contains_key("old"));
        assert!(map.contains_key("mid"));
        assert!(map.contains_key("new"));
    }

    #[test]
    fn ip_changes_prune_at_the_double_window_boundary() {
        let base = Instant::now();
        let now = base + Duration::from_secs(IP_CHANGE_DUR_X2);
        let mut map = IpChangesMap::new();
        // Exactly two windows old: removed (matches the admin CLI's `<` keep).
        map.insert(
            "expired".into(),
            (base, HashMap::from([("a".to_owned(), 1)])),
        );
        map.insert(
            "kept".into(),
            (
                base + Duration::from_secs(1),
                HashMap::from([("a".to_owned(), 1)]),
            ),
        );
        prune_ip_changes(&mut map, now);
        assert!(!map.contains_key("expired"));
        assert!(map.contains_key("kept"));
    }

    #[test]
    fn ip_changes_cap_evicts_oldest_first() {
        let base = Instant::now();
        let at = |secs| base + Duration::from_secs(secs);
        let mut map = IpChangesMap::new();
        for (id, age) in [("old", 0), ("mid", 10), ("new", 20)] {
            map.insert(id.into(), (at(age), HashMap::from([("a".to_owned(), 1)])));
        }
        enforce_ip_changes_cap(&mut map, 2);
        assert!(!map.contains_key("old"));
        assert!(map.contains_key("mid"));
        assert!(map.contains_key("new"));
    }

    #[test]
    fn ip_blocker_access_keeps_the_map_at_its_cap() {
        let mut map = IpBlockMap::new();
        let base = Instant::now();
        for i in 0..5 {
            assert!(ip_blocker_allow(
                &mut map,
                &format!("192.0.2.{}", i + 1),
                "123456",
                base + Duration::from_secs(i),
                2,
                30,
                300
            ));
        }
        assert_eq!(map.len(), 2);
        assert!(map.contains_key("192.0.2.4"));
        assert!(map.contains_key("192.0.2.5"));
    }

    #[test]
    fn ip_blocker_still_blocks_after_the_attempt_limit() {
        let mut map = IpBlockMap::new();
        let now = Instant::now();
        let mut allowed = 0;
        while ip_blocker_allow(&mut map, "192.0.2.1", "123456", now, 100, 30, 300) {
            allowed += 1;
            assert!(allowed < 100, "the attempt limit must block");
        }
        // The configured burst is the number of registrations allowed.
        assert_eq!(allowed, 30);
        // The 60 s window resets the attempt counter.
        assert!(ip_blocker_allow(
            &mut map,
            "192.0.2.1",
            "123456",
            now + Duration::from_secs(IP_BLOCK_DUR + 1),
            100,
            30,
            300
        ));
    }

    #[test]
    fn ip_change_tracking_bounds_the_ips_per_id() {
        let mut map = IpChangesMap::new();
        let now = Instant::now();
        for i in 0..(MAX_IPS_PER_ID + 10) {
            record_ip_change_locked(
                &mut map,
                "id",
                &format!("198.51.{}.{}", i / 250, i % 250 + 1),
                now,
                1000,
            );
        }
        assert_eq!(map.get("id").unwrap().1.len(), MAX_IPS_PER_ID);
    }

    #[test]
    fn ip_change_tracking_keeps_the_map_at_its_cap() {
        let mut map = IpChangesMap::new();
        let base = Instant::now();
        for i in 0..5 {
            record_ip_change_locked(
                &mut map,
                &format!("id{}", i),
                "198.51.100.1",
                base + Duration::from_secs(i),
                2,
            );
        }
        assert_eq!(map.len(), 2);
        assert!(map.contains_key("id3"));
        assert!(map.contains_key("id4"));
    }

    #[tokio::test]
    async fn oversized_stored_peer_info_is_ignored_on_load() {
        let (pm, path) = test_peer_map().await;
        pm.db
            .insert_peer(
                "111111",
                b"uuid",
                b"pk",
                &"x".repeat(MAX_PEER_INFO_BYTES + 1),
            )
            .await
            .unwrap();
        let peer = pm.get("111111").await.unwrap().unwrap();
        assert!(peer.read().await.info.ip.is_empty());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_load_returns_the_same_cached_peer() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-concurrent-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        db.insert_peer("123456789", b"uuid", b"pk", "")
            .await
            .unwrap();
        let pm = PeerMap {
            map: Default::default(),
            registration_locks: Default::default(),
            sweep_cursor: Default::default(),
            pinned: Default::default(),
            max_peers: DEFAULT_MAX_PEERS_IN_MEMORY,
            max_registered_peers: 0,
            last_cap_sweep: Default::default(),
            cap_sweep_interval: Duration::ZERO,
            last_seen: Default::default(),
            #[cfg(test)]
            presence_locks: Default::default(),
            db,
            pre_read_pause: Default::default(),
        };
        // Both loads miss the cache and race to populate it: the second must
        // reconcile with the first entry instead of replacing it.
        let (a, b) =
            hbb_common::futures::future::join(pm.get("123456789"), pm.get("123456789")).await;
        let (a, b) = (a.unwrap().unwrap(), b.unwrap().unwrap());
        assert!(Arc::ptr_eq(&a, &b));
        assert!(Arc::ptr_eq(
            &a,
            &pm.get_in_memory("123456789").await.unwrap()
        ));
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn database_outage_does_not_cache_placeholders() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-outage-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let database::InsertPeerOutcome::Inserted(guid) = db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap()
        else {
            panic!("unexpected insert outcome");
        };
        let pm = PeerMap {
            map: Default::default(),
            registration_locks: Default::default(),
            sweep_cursor: Default::default(),
            pinned: Default::default(),
            max_peers: DEFAULT_MAX_PEERS_IN_MEMORY,
            max_registered_peers: 0,
            last_cap_sweep: Default::default(),
            cap_sweep_interval: Duration::ZERO,
            last_seen: Default::default(),
            #[cfg(test)]
            presence_locks: Default::default(),
            db,
            pre_read_pause: Default::default(),
        };
        // The registered peer is loaded from the database into the cache.
        let peer = pm.get_or("123456789").await.unwrap();
        assert_eq!(peer.read().await.guid, guid);
        assert!(pm.is_in_memory("123456789").await);

        // Simulate a database outage by closing the pool.
        pm.db.pool.close().await;

        // Cached peers keep working while the database is unavailable.
        let cached = pm.get_or("123456789").await.unwrap();
        assert!(Arc::ptr_eq(&peer, &cached));
        // An uncached id surfaces the error and is not cached as a placeholder.
        assert!(pm.get_or("987654321").await.is_err());
        assert!(pm.get_in_memory("987654321").await.is_none());
        // A registration that cannot be persisted reports the protocol error and
        // leaves the in-memory peer unchanged.
        let prev_socket_addr = peer.read().await.socket_addr;
        let result = pm
            .update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:23456".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                prev_socket_addr,
            )
            .await;
        assert_eq!(result, register_pk_response::Result::SERVER_ERROR);
        {
            let r = peer.read().await;
            assert_eq!(r.uuid, Bytes::from_static(b"uuid"));
            assert_eq!(r.pk, Bytes::from_static(b"pk"));
            assert_eq!(r.info.ip, "127.0.0.1");
        }

        // The failed write left the persisted registration intact.
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let row = db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.guid, guid);
        assert_eq!(row.uuid, b"uuid".to_vec());
        assert_eq!(row.pk, b"pk".to_vec());
        db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registration_locks_do_not_grow_with_completed_registrations() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-lock-prune-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let pm = PeerMap::with_db(db);
        for i in 0..(REGISTRATION_LOCK_PRUNE_EVERY * 3) {
            drop(pm.lock_registration(&format!("peer-{i}")).await);
        }
        // Every registration completed, so all but the amortized interval's
        // tail has been pruned: the map does not grow with the count.
        assert!(pm.registration_lock_count().await <= REGISTRATION_LOCK_PRUNE_EVERY);
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn pruning_keeps_a_lock_that_is_held_or_awaited() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-lock-held-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let pm = PeerMap::with_db(db);
        let held = pm.lock_registration("held-id").await;
        // A second registration of the same id waits behind the guard.
        let mut waiting = Box::pin(pm.lock_registration("held-id"));
        assert!(poll!(waiting.as_mut()).is_pending());
        // Enough unrelated registrations to run several prune sweeps.
        for i in 0..(REGISTRATION_LOCK_PRUNE_EVERY * 2) {
            drop(pm.lock_registration(&format!("other-{i}")).await);
        }
        // The held entry survived: the waiter is still serialized instead of
        // locking a fresh mutex for the same id.
        assert!(poll!(waiting.as_mut()).is_pending());
        // A new attempt must also queue behind the held lock. The waiter above
        // cannot prove that on its own: it holds its own Arc, so it stays
        // pending even when the map entry was pruned. A fresh attempt would
        // lock a newly created mutex and complete immediately.
        let mut fresh = Box::pin(pm.lock_registration("held-id"));
        assert!(
            poll!(fresh.as_mut()).is_pending(),
            "a held registration lock must survive the prune sweep"
        );
        drop(held);
        drop(waiting.await);
        drop(fresh.await);
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    // ---- In-memory residency cap ----

    async fn capped_peer_map(
        max_peers: usize,
        max_registered: usize,
    ) -> (PeerMap, std::path::PathBuf) {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-cap-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        (PeerMap::for_test(db, max_peers, max_registered), path)
    }

    async fn make_online(peer: &LockPeer) {
        let mut peer = peer.write().await;
        peer.guid = vec![1];
        peer.pk = Bytes::from_static(b"pk");
        peer.last_reg_time = Instant::now();
        peer.stamp.mark_changed();
    }

    async fn insert_peer_row(
        pm: &PeerMap,
        id: &str,
        uuid: &[u8],
        pk: &[u8],
        info: &str,
    ) -> Vec<u8> {
        match pm.db.insert_peer(id, uuid, pk, info).await.unwrap() {
            database::InsertPeerOutcome::Inserted(guid) => guid,
            _ => panic!("insert_peer did not insert"),
        }
    }

    #[tokio::test]
    async fn peer_map_evicts_a_stale_placeholder_to_make_room() {
        let (pm, path) = capped_peer_map(2, 0).await;
        let _first = pm.get_or("111111").await.unwrap();
        let second = pm.get_or("222222").await.unwrap();
        make_online(&second).await;

        assert!(pm.get_or("333333").await.is_ok());
        assert!(!pm.is_in_memory("111111").await);
        assert!(pm.is_in_memory("222222").await);
        assert!(pm.is_in_memory("333333").await);
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_rejects_when_every_entry_is_online() {
        let (pm, path) = capped_peer_map(1, 0).await;
        let online = pm.get_or("111111").await.unwrap();
        make_online(&online).await;

        assert!(matches!(
            pm.get_or("222222").await,
            Err(GetOrError::AtCapacity)
        ));
        // The live entry is untouched and still usable.
        assert!(pm.is_in_memory("111111").await);
        assert_eq!(pm.online_count(REG_TIMEOUT_MS).await, 1);
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_cap_serves_an_existing_registration_instead_of_rejecting() {
        let (pm, path) = capped_peer_map(1, 0).await;
        // A live entry occupies the only slot, so nothing is evictable.
        let live = pm.get_or("111111").await.unwrap();
        make_online(&live).await;
        // The peer is already registered in the database.
        insert_peer_row(&pm, "222222", b"uuid", b"pk", "{\"ip\":\"127.0.0.1\"}").await;
        let peer = pm
            .get_or("222222")
            .await
            .expect("an existing registration must not be rejected at the cap");
        {
            let peer = peer.read().await;
            // The database row, not a default placeholder.
            assert!(!peer.guid.is_empty());
            assert_eq!(peer.uuid, Bytes::from_static(b"uuid"));
        }
        // No room to cache it, and the live entry is untouched.
        assert!(!pm.is_in_memory("222222").await);
        assert!(pm.is_in_memory("111111").await);
        // Completing the registration updates the existing row instead of
        // inserting a duplicate id, which would fail with a UNIQUE violation.
        let prev_socket_addr = peer.read().await.socket_addr;
        assert_eq!(
            pm.update_pk(
                "222222".to_owned(),
                &peer,
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                prev_socket_addr,
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn pinned_registration_is_never_evicted() {
        let (pm, path) = capped_peer_map(1, 0).await;
        let _peer = pm.get_or("111111").await.unwrap();
        let pin = pm.pin_registration("111111").await;
        assert!(matches!(
            pm.get_or("222222").await,
            Err(GetOrError::AtCapacity)
        ));
        drop(pin);
        // Unpinned and stale, it makes room for the next registration.
        assert!(pm.get_or("222222").await.is_ok());
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registered_peer_cap_rejects_new_ids_but_updates_existing_ones() {
        let (pm, path) = capped_peer_map(100, 1).await;
        let peer = pm.get_or("111111").await.unwrap();
        let addr = "127.0.0.1:12345".parse().unwrap();
        let prev = peer.read().await.socket_addr;
        assert_eq!(
            pm.update_pk(
                "111111".to_owned(),
                &peer,
                addr,
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk"),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                prev,
            )
            .await,
            register_pk_response::Result::OK
        );
        let other = pm.get_or("222222").await.unwrap();
        let prev = other.read().await.socket_addr;
        assert_eq!(
            pm.update_pk(
                "222222".to_owned(),
                &other,
                addr,
                Bytes::from_static(b"uuid2"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                prev,
            )
            .await,
            register_pk_response::Result::TOO_FREQUENT
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        // Updating the existing registration still works at the cap.
        let prev = peer.read().await.socket_addr;
        assert_eq!(
            pm.update_pk(
                "111111".to_owned(),
                &peer,
                addr,
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
                &FakePolicy::unmanaged(),
                prev,
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_does_not_remove_an_entry_that_is_concurrently_locked() {
        let (pm, path) = capped_peer_map(1, 0).await;
        let first = pm.get_or("111111").await.unwrap();
        // An unregistered placeholder is evictable once its attempt is stale.
        first.write().await.reg_pk.1 = Instant::now() - Duration::from_secs(31);
        // A concurrent reader holds the entry while the sweep runs.
        let guard = first.read().await;
        assert!(matches!(
            pm.get_or("222222").await,
            Err(GetOrError::AtCapacity)
        ));
        assert!(pm.is_in_memory("111111").await);
        drop(guard);
        // Released, it is evictable again.
        assert!(pm.get_or("222222").await.is_ok());
        assert!(!pm.is_in_memory("111111").await);
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_evicts_an_offline_cached_peer_and_reloads_it() {
        let (pm, path) = capped_peer_map(1, 0).await;
        pm.db
            .insert_peer("111111", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        let cached = pm.get("111111").await.unwrap().unwrap();
        assert!(pm.is_in_memory("111111").await);

        assert!(pm.get_or("222222").await.is_ok());
        assert!(!pm.is_in_memory("111111").await);
        // The peer is still persisted and is re-read on demand.
        assert!(!cached.read().await.guid.is_empty());
        assert!(pm.get("111111").await.unwrap().is_some());
        pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[test]
    fn registered_peer_limit_never_turns_an_explicit_value_into_unlimited() {
        assert_eq!(registered_peer_limit(None).unwrap(), 0);
        assert_eq!(registered_peer_limit(Some("".into())).unwrap(), 0);
        assert_eq!(registered_peer_limit(Some(" 0 ".into())).unwrap(), 0);
        assert_eq!(registered_peer_limit(Some("12".into())).unwrap(), 12);
        for raw in ["-1", "abc", "1.5"] {
            assert!(
                registered_peer_limit(Some(raw.into())).is_err(),
                "{raw} must abort startup"
            );
        }
    }
}
