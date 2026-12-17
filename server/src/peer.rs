use crate::common::*;
use crate::database;
use hbb_common::{
    bytes::Bytes,
    log,
    rendezvous_proto::*,
    tokio::sync::{Mutex, OwnedMutexGuard, RwLock},
    ResultType,
};
use serde_derive::{Deserialize, Serialize};
use std::{
    collections::{HashMap, HashSet},
    net::SocketAddr,
    sync::{
        atomic::{AtomicUsize, Ordering},
        Arc, Mutex as StdMutex,
    },
    time::{Duration, Instant},
};

pub(crate) type IpBlockMap = HashMap<String, ((u32, Instant), (HashSet<String>, Instant))>;
type UserStatusMap = HashMap<Vec<u8>, Arc<(Option<Vec<u8>>, bool)>>;
pub(crate) type IpChangesMap = HashMap<String, (Instant, HashMap<String, i32>)>;
lazy_static::lazy_static! {
    pub(crate) static ref IP_BLOCKER: Mutex<IpBlockMap> = Default::default();
    pub(crate) static ref USER_STATUS: RwLock<UserStatusMap> = Default::default();
    pub(crate) static ref IP_CHANGES: Mutex<IpChangesMap> = Default::default();
}
pub const IP_CHANGE_DUR: u64 = 180;
pub const IP_CHANGE_DUR_X2: u64 = IP_CHANGE_DUR * 2;
pub const DAY_SECONDS: u64 = 3600 * 24;
pub const IP_BLOCK_DUR: u64 = 60;

/// A registration is live for this long; the same window decides when a cached
/// peer may be evicted from memory.
pub(crate) const REG_TIMEOUT_MS: u128 = 30_000;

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
/// Machine UIDs are 32-40 bytes on the platforms hbb_common supports
/// (machine-id, MachineGuid, IOPlatformUUID); 128 tolerates platform variants.
pub(crate) const MAX_UUID_BYTES: usize = 128;
/// A RustDesk pk is a 32-byte curve25519 public key; 64 leaves room for an
/// alternate key encoding while refusing unbounded blobs.
pub(crate) const MAX_PK_BYTES: usize = 64;
/// `PeerInfo` is written by the server itself and holds only the source IP
/// (at most 45 bytes of text); 256 bounds it against a corrupted database row.
pub(crate) const MAX_PEER_INFO_BYTES: usize = 256;

/// Default cap on `PeerMap` entries. A normal fleet only keeps online peers
/// plus peers touched since they went offline; 100000 leaves an order of
/// magnitude of headroom over the thousands of devices a self-hosted
/// deployment serves while bounding the map to a few tens of MiB.
pub(crate) const DEFAULT_MAX_PEERS_IN_MEMORY: usize = 100_000;

/// Default cap on `IP_BLOCKER`/`IP_CHANGES` entries. Each entry is one source
/// IP or one peer id active inside the 24 h / 6 min windows; 100000 covers a
/// large fleet and its NAT addresses with headroom.
pub(crate) const DEFAULT_MAX_TRACKED_IPS: usize = 100_000;

/// Minimum interval between full stale sweeps of `PeerMap`, so a flood of
/// registrations at the cap cannot turn every attempt into an O(cap) scan.
const SWEEP_INTERVAL: Duration = Duration::from_secs(1);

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

pub(crate) static PEER_MAP_REJECTIONS: DropCounter =
    DropCounter::new("peer map capacity rejection");
pub(crate) static REGISTERED_PEER_REJECTIONS: DropCounter =
    DropCounter::new("registered peer cap rejection");

#[derive(Debug, Default, Serialize, Deserialize, Clone)]
pub(crate) struct PeerInfo {
    #[serde(default)]
    pub(crate) ip: String,
}

pub(crate) struct Peer {
    pub(crate) socket_addr: SocketAddr,
    pub(crate) last_reg_time: Instant,
    pub(crate) guid: Vec<u8>,
    pub(crate) uuid: Bytes,
    pub(crate) pk: Bytes,
    // pub(crate) user: Option<Vec<u8>>,
    pub(crate) info: PeerInfo,
    // pub(crate) disabled: bool,
    pub(crate) reg_pk: (u32, Instant), // how often register_pk
}

impl Default for Peer {
    fn default() -> Self {
        Self {
            socket_addr: "0.0.0.0:0".parse().unwrap(),
            last_reg_time: get_expired_time(),
            guid: Vec::new(),
            uuid: Bytes::new(),
            pk: Bytes::new(),
            info: Default::default(),
            // user: None,
            // disabled: false,
            reg_pk: (0, get_expired_time()),
        }
    }
}

pub(crate) type LockPeer = Arc<RwLock<Peer>>;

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

/// Serializes the identity check and durable write of one id's registration.
/// Released (and its id forgotten when nobody else waits) on drop.
pub(crate) struct RegistrationLock {
    locks: Arc<StdMutex<HashMap<String, Arc<Mutex<()>>>>>,
    id: String,
    guard: Option<OwnedMutexGuard<()>>,
}

impl Drop for RegistrationLock {
    fn drop(&mut self) {
        // Release the id first, then forget it if no other registration is
        // waiting or running: the lock state stays bounded by in-flight
        // registrations instead of growing with every id ever seen.
        self.guard.take();
        let mut locks = self
            .locks
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if locks
            .get(&self.id)
            .map(|lock| Arc::strong_count(lock) == 1)
            .unwrap_or(false)
        {
            locks.remove(&self.id);
        }
    }
}

#[derive(Clone)]
pub(crate) struct PeerMap {
    map: Arc<RwLock<HashMap<String, LockPeer>>>,
    /// Ids with a registration in flight. Such an entry is never evicted:
    /// dropping it would make a successful registration unreachable.
    pinned: Arc<StdMutex<HashMap<String, usize>>>,
    /// One async mutex per id with a registration in flight, so the identity
    /// check and the durable write cannot interleave for the same id.
    registration_locks: Arc<StdMutex<HashMap<String, Arc<Mutex<()>>>>>,
    max_peers: usize,
    /// 0 means unlimited. An operator policy, not a commercial quota.
    max_registered_peers: usize,
    /// Last full stale sweep, to keep sweeps at the cap from amplifying load.
    last_sweep: Arc<StdMutex<Option<Instant>>>,
    sweep_interval: Duration,
    pub(crate) db: database::Database,
}

impl PeerMap {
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
        let max_registered_peers = usize_or_default(
            "HBBS_MAX_REGISTERED_PEERS",
            env_with_dash_alias("HBBS_MAX_REGISTERED_PEERS"),
            0,
        );
        log::info!(
            "HBBS_MAX_PEERS_IN_MEMORY={}, HBBS_MAX_REGISTERED_PEERS={}",
            max_peers,
            max_registered_peers
        );
        let pm = Self {
            map: Default::default(),
            pinned: Default::default(),
            registration_locks: Default::default(),
            max_peers,
            max_registered_peers,
            last_sweep: Default::default(),
            sweep_interval: SWEEP_INTERVAL,
            db: database::Database::new(&db).await?,
        };
        Ok(pm)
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
            pinned: Default::default(),
            registration_locks: Default::default(),
            max_peers,
            max_registered_peers,
            last_sweep: Default::default(),
            // Tests must not depend on wall-clock time between operations.
            sweep_interval: Duration::ZERO,
            db,
        }
    }

    /// Serialize registrations of `id`. The guard is held across the identity
    /// check and the durable write, so two overlapping registrations of the
    /// same id cannot both decide it is new and then overwrite each other.
    pub(crate) async fn lock_registration(&self, id: &str) -> RegistrationLock {
        let lock = {
            let mut locks = self
                .registration_locks
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            locks
                .entry(id.to_owned())
                .or_insert_with(|| Arc::new(Mutex::new(())))
                .clone()
        };
        let guard = lock.lock_owned().await;
        RegistrationLock {
            locks: self.registration_locks.clone(),
            id: id.to_owned(),
            guard: Some(guard),
        }
    }

    /// Pin `id` for the duration of an in-flight registration. Pinned entries
    /// are never evicted from the peer map.
    pub(crate) fn pin_registration(&self, id: &str) -> RegistrationPin {
        let mut pinned = self
            .pinned
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        *pinned.entry(id.to_owned()).or_insert(0) += 1;
        drop(pinned);
        RegistrationPin {
            pinned: self.pinned.clone(),
            id: id.to_owned(),
        }
    }

    /// Whether an entry can be dropped without making a reachable peer vanish.
    fn evictable(peer: &Peer) -> bool {
        let stale = |time: Instant| time.elapsed().as_millis() >= REG_TIMEOUT_MS;
        if !stale(peer.last_reg_time) {
            // Live: an online peer or one currently registering.
            return false;
        }
        if peer.guid.is_empty() {
            // A placeholder was never persisted; keep it while a registration
            // attempt (successful or not) is still recent.
            stale(peer.reg_pk.1)
        } else {
            // A cached database peer: re-read on demand when it is needed.
            true
        }
    }

    /// Drop stale entries. Called with the map write lock held.
    fn sweep_locked(&self, map: &mut HashMap<String, LockPeer>) {
        {
            let mut last = self
                .last_sweep
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            if last
                .map(|time| time.elapsed() < self.sweep_interval)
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
            self.sweep_locked(map);
            if map.len() >= self.max_peers {
                return false;
            }
        }
        map.insert(id.to_owned(), peer);
        true
    }

    #[inline]
    pub(crate) async fn update_pk(
        &mut self,
        id: String,
        peer: LockPeer,
        addr: SocketAddr,
        uuid: Bytes,
        pk: Bytes,
        ip: String,
    ) -> register_pk_response::Result {
        log::info!("update_pk {} {:?} {:?} {:?}", id, addr, uuid, pk);
        // Serialize the identity decision and the write for this id. The
        // caller's check can race with another registration of the same id
        // (both may still see an empty uuid); re-reading it under this lock
        // makes the later one see the uuid the earlier one persisted and
        // reject it like any known identity, instead of overwriting it.
        let _registration = self.lock_registration(&id).await;
        let current_uuid = peer.read().await.uuid.clone();
        if !current_uuid.is_empty() && current_uuid != uuid {
            log::warn!(
                "Peer {} uuid mismatch on write: {:?} vs {:?}",
                id,
                uuid,
                current_uuid
            );
            return register_pk_response::Result::UUID_MISMATCH;
        }
        #[cfg(test)]
        registration_race_yield().await;
        let (info_str, guid) = {
            let mut w = peer.write().await;
            w.socket_addr = addr;
            w.uuid = uuid.clone();
            w.pk = pk.clone();
            w.last_reg_time = Instant::now();
            w.info.ip = ip;
            (
                serde_json::to_string(&w.info).unwrap_or_default(),
                w.guid.clone(),
            )
        };
        if info_str.len() > MAX_PEER_INFO_BYTES {
            log::warn!(
                "Peer {} registration info is too large ({} bytes)",
                id,
                info_str.len()
            );
            return register_pk_response::Result::INVALID_ID_FORMAT;
        }
        if guid.is_empty() {
            // Write the registration: insert it, or update the row that
            // already owns this id (a concurrent registration of the same id
            // may have won the insert). The capped write checks and writes in
            // one statement; an already-registered id is updated instead of
            // being rejected by the cap, because it does not increase the
            // count. Only a new id at the cap is rejected.
            match self
                .db
                .register_peer(&id, &uuid, &pk, &info_str, self.max_registered_peers)
                .await
            {
                Ok(Some(guid)) => peer.write().await.guid = guid,
                Ok(None) => {
                    REGISTERED_PEER_REJECTIONS.record_with(|total| {
                        format!(
                            "registered peer cap {} reached, rejecting new registration of {}, {} so far",
                            self.max_registered_peers, id, total
                        )
                    });
                    return register_pk_response::Result::TOO_FREQUENT;
                }
                Err(err) => {
                    log::error!("db.register_peer failed: {}", err);
                    return register_pk_response::Result::SERVER_ERROR;
                }
            }
        } else {
            if let Err(err) = self.db.update_pk(&guid, &id, &pk, &info_str).await {
                log::error!("db.update_pk failed: {}", err);
                return register_pk_response::Result::SERVER_ERROR;
            }
            log::info!("pk updated instead of insert");
        }
        register_pk_response::Result::OK
    }

    /// Read the persisted registration of `id`, if any, without touching the
    /// in-memory map. The caller decides whether to cache or serve it.
    ///
    /// "No row" and "the read failed" stay distinct: a failed read must never
    /// be turned into an unregistered placeholder.
    async fn load_peer(&self, id: &str) -> ResultType<Option<LockPeer>> {
        Ok(self.db.get_peer(id).await?.map(|v| {
            Arc::new(RwLock::new(Peer {
                guid: v.guid,
                uuid: v.uuid.into(),
                pk: v.pk.into(),
                // user: v.user,
                info: parse_peer_info(&v.info),
                // disabled: v.status == Some(0),
                ..Default::default()
            }))
        }))
    }

    #[inline]
    pub(crate) async fn get(&self, id: &str) -> Option<LockPeer> {
        if let Some(peer) = self.map.read().await.get(id).cloned() {
            return Some(peer);
        }
        let peer = match self.load_peer(id).await {
            Ok(Some(peer)) => peer,
            Ok(None) => return None,
            Err(err) => {
                // Best-effort read: cache nothing, so the next access retries
                // instead of remembering a false absence.
                log::error!("db.get_peer({}) failed: {}", id, err);
                return None;
            }
        };
        let mut map = self.map.write().await;
        if let Some(existing) = map.get(id) {
            return Some(existing.clone());
        }
        if !self.insert_locked(&mut map, id, peer.clone()) {
            log::debug!("peer map at capacity, {} not cached", id);
        }
        Some(peer)
    }

    /// Get or create the map entry for `id`. Returns `Err(AtCapacity)` when
    /// the map is at its cap and no entry can be evicted, and
    /// `Err(Database)` when the persisted registration cannot be read: a
    /// failed read does not prove the id is unregistered, so no placeholder
    /// is created for it. The caller holds a `RegistrationPin` for `id` while
    /// the entry is used for a registration.
    #[inline]
    pub(crate) async fn get_or(&self, id: &str) -> Result<LockPeer, GetOrError> {
        if let Some(peer) = self.map.read().await.get(id).cloned() {
            return Ok(peer);
        }
        // Resolve an existing registration before taking the map lock. A peer
        // that exists in the database must never be replaced by a default
        // placeholder: the placeholder has no guid, so its registration would
        // have to reconcile against the durable row instead of trusting its
        // own identity.
        let loaded = match self.load_peer(id).await {
            Ok(loaded) => loaded,
            Err(err) => {
                log::error!("db.get_peer({}) failed: {}", id, err);
                return Err(GetOrError::Database);
            }
        };
        let mut map = self.map.write().await;
        if let Some(peer) = map.get(id) {
            return Ok(peer.clone());
        }
        if let Some(peer) = loaded {
            // Cache the existing registration when there is room; otherwise
            // serve it uncached. It is valid either way, and no live entry is
            // evicted to make room for it.
            if !self.insert_locked(&mut map, id, peer.clone()) {
                log::debug!("peer map at capacity, serving {} uncached", id);
            }
            return Ok(peer);
        }
        let peer = LockPeer::default();
        if !self.insert_locked(&mut map, id, peer.clone()) {
            PEER_MAP_REJECTIONS.record_with(|total| {
                format!(
                    "peer map at its {}-entry cap with nothing evictable, rejecting {}, {} so far",
                    self.max_peers, id, total
                )
            });
            return Err(GetOrError::AtCapacity);
        }
        Ok(peer)
    }

    // The map also contains cached offline peers and unregistered placeholders.
    // Count only persisted registrations that are still fresh.
    pub(crate) async fn online_count(&self, timeout_ms: u128) -> usize {
        let peers: Vec<_> = self.map.read().await.values().cloned().collect();
        let mut count = 0;
        for peer in peers {
            if is_online(&*peer.read().await, timeout_ms) {
                count += 1;
            }
        }
        count
    }

    #[inline]
    pub(crate) async fn get_in_memory(&self, id: &str) -> Option<LockPeer> {
        self.map.read().await.get(id).cloned()
    }

    #[inline]
    pub(crate) async fn is_in_memory(&self, id: &str) -> bool {
        self.map.read().await.contains_key(id)
    }

    /// Number of entries currently held in the in-memory peer cache.
    pub(crate) async fn in_memory_count(&self) -> usize {
        self.map.read().await.len()
    }

    /// The configured cap on in-memory peer-cache entries.
    pub(crate) fn max_peers(&self) -> usize {
        self.max_peers
    }
}

/// Yield point for tests that need two registrations to interleave between
/// the identity check and the write. Compiled out of production builds.
#[cfg(test)]
async fn registration_race_yield() {
    hbb_common::tokio::task::yield_now().await;
}

fn parse_peer_info(info: &str) -> PeerInfo {
    if info.len() > MAX_PEER_INFO_BYTES {
        log::warn!("Ignoring oversized peer info ({} bytes)", info.len());
        return Default::default();
    }
    serde_json::from_str::<PeerInfo>(info).unwrap_or_default()
}

fn is_online(peer: &Peer, timeout_ms: u128) -> bool {
    !peer.guid.is_empty()
        && !peer.pk.is_empty()
        && peer.last_reg_time.elapsed().as_millis() < timeout_ms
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
) -> bool {
    if let Some(old) = map.get_mut(ip) {
        let counter = &mut old.0;
        if secs_since(now, counter.1) > IP_BLOCK_DUR {
            counter.0 = 0;
        } else if counter.0 > 30 {
            return false;
        }
        counter.0 += 1;
        counter.1 = now;

        let counter = &mut old.1;
        let is_new = counter.0.get(id).is_none();
        if secs_since(now, counter.1) > DAY_SECONDS {
            counter.0.clear();
        } else if counter.0.len() > 300 {
            return !is_new;
        }
        if is_new {
            counter.0.insert(id.to_owned());
        }
        counter.1 = now;
        true
    } else {
        map.insert(ip.to_owned(), ((0, now), (Default::default(), now)));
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

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::tokio;
    use std::time::Duration;

    fn temp_db_path(tag: &str) -> std::path::PathBuf {
        std::env::temp_dir().join(format!(
            "deskforge-peer-{}-{}.sqlite3",
            tag,
            uuid::Uuid::new_v4()
        ))
    }

    async fn test_peer_map(
        max_peers: usize,
        max_registered: usize,
    ) -> (PeerMap, std::path::PathBuf) {
        let path = temp_db_path("map");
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
    }

    fn ids(values: &[&str]) -> HashSet<String> {
        values.iter().map(|value| value.to_string()).collect()
    }

    #[tokio::test]
    async fn counts_include_registered_key_only_peers() {
        let (mut pm, path) = test_peer_map(DEFAULT_MAX_PEERS_IN_MEMORY, 0).await;
        let peer = pm.get_or("123456789").await.unwrap();
        assert_eq!(pm.db.count_peers().await.unwrap(), 0);
        assert_eq!(pm.online_count(30_000).await, 0);
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                peer.clone(),
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert_eq!(pm.online_count(30_000).await, 1);
        peer.write().await.last_reg_time = Instant::now() - Duration::from_secs(31);
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        assert_eq!(pm.online_count(30_000).await, 0);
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
        peer.last_reg_time = Instant::now() - Duration::from_secs(31);
        assert!(!is_online(&peer, 30_000));
    }

    #[tokio::test]
    async fn peer_map_evicts_a_stale_placeholder_to_make_room() {
        let (pm, path) = test_peer_map(2, 0).await;
        let _first = pm.get_or("111111").await.unwrap();
        let second = pm.get_or("222222").await.unwrap();
        make_online(&second).await;

        assert!(pm.get_or("333333").await.is_ok());
        assert!(!pm.is_in_memory("111111").await);
        assert!(pm.is_in_memory("222222").await);
        assert!(pm.is_in_memory("333333").await);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_rejects_when_every_entry_is_online() {
        let (pm, path) = test_peer_map(1, 0).await;
        let online = pm.get_or("111111").await.unwrap();
        make_online(&online).await;

        assert!(pm.get_or("222222").await.is_err());
        // The live entry is untouched and still usable.
        assert!(pm.is_in_memory("111111").await);
        assert_eq!(pm.online_count(REG_TIMEOUT_MS).await, 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_cap_serves_an_existing_registration_instead_of_rejecting() {
        let (mut pm, path) = test_peer_map(1, 0).await;
        // A live entry occupies the only slot, so nothing is evictable.
        let live = pm.get_or("111111").await.unwrap();
        make_online(&live).await;
        // The peer is already registered in the database.
        pm.db
            .insert_peer("222222", b"uuid", b"pk", "{}")
            .await
            .unwrap();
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
        assert_eq!(
            pm.update_pk(
                "222222".to_owned(),
                peer,
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn get_or_caches_a_database_peer_when_there_is_room() {
        let (pm, path) = test_peer_map(2, 0).await;
        pm.db
            .insert_peer("111111", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        let peer = pm.get_or("111111").await.unwrap();
        assert!(!peer.read().await.guid.is_empty());
        // The loaded peer itself is cached, not a fresh placeholder.
        assert!(pm.is_in_memory("111111").await);
        assert!(Arc::ptr_eq(
            &peer,
            &pm.get_in_memory("111111").await.unwrap()
        ));
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn sweep_does_not_remove_an_entry_that_is_concurrently_locked() {
        let (pm, path) = test_peer_map(1, 0).await;
        let first = pm.get_or("111111").await.unwrap();
        // An unregistered placeholder is evictable once its attempt is stale.
        first.write().await.reg_pk.1 = Instant::now() - Duration::from_secs(31);
        // A concurrent reader holds the entry while the sweep runs.
        let guard = first.read().await;
        assert!(pm.get_or("222222").await.is_err());
        assert!(pm.is_in_memory("111111").await);
        drop(guard);
        // Released, it is evictable again.
        assert!(pm.get_or("222222").await.is_ok());
        assert!(!pm.is_in_memory("111111").await);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_evicts_an_offline_cached_peer_and_reloads_it() {
        let (pm, path) = test_peer_map(1, 0).await;
        pm.db
            .insert_peer("111111", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        let cached = pm.get("111111").await.unwrap();
        assert!(pm.is_in_memory("111111").await);

        assert!(pm.get_or("222222").await.is_ok());
        assert!(!pm.is_in_memory("111111").await);
        // The peer is still persisted and is re-read on demand.
        assert!(cached.read().await.guid.len() > 0);
        assert!(pm.get("111111").await.is_some());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn pinned_registration_is_never_evicted() {
        let (pm, path) = test_peer_map(1, 0).await;
        let _peer = pm.get_or("111111").await.unwrap();
        let pin = pm.pin_registration("111111");
        assert!(pm.get_or("222222").await.is_err());
        drop(pin);
        // Unpinned and stale, it makes room for the next registration.
        assert!(pm.get_or("222222").await.is_ok());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registered_peer_cap_rejects_new_ids_but_updates_existing_ones() {
        let (mut pm, path) = test_peer_map(100, 1).await;
        let peer = pm.get_or("111111").await.unwrap();
        let addr = "127.0.0.1:12345".parse().unwrap();
        assert_eq!(
            pm.update_pk(
                "111111".to_owned(),
                peer.clone(),
                addr,
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::OK
        );
        let other = pm.get_or("222222").await.unwrap();
        assert_eq!(
            pm.update_pk(
                "222222".to_owned(),
                other,
                addr,
                Bytes::from_static(b"uuid2"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::TOO_FREQUENT
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        // Updating the existing registration still works at the cap.
        assert_eq!(
            pm.update_pk(
                "111111".to_owned(),
                peer,
                addr,
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn failed_registration_read_is_not_treated_as_unregistered() {
        let (pm, path) = test_peer_map(10, 0).await;
        // The id is durably registered, then the database becomes unreadable.
        pm.db
            .insert_peer("111111", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        pm.db.close_pool();
        assert!(matches!(
            pm.get_or("111111").await,
            Err(GetOrError::Database)
        ));
        // No placeholder may be created that shadows the durable row.
        assert!(!pm.is_in_memory("111111").await);
        // The failure is not cached as an answer: it is retried, and fails
        // the same way while the database is unavailable.
        assert!(matches!(
            pm.get_or("111111").await,
            Err(GetOrError::Database)
        ));
        assert!(!pm.is_in_memory("111111").await);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn duplicate_insert_reconciles_with_the_existing_row() {
        let (mut pm, path) = test_peer_map(10, 0).await;
        let peer = pm.get_or("111111").await.unwrap();
        // Another registration persists the id after the placeholder exists,
        // so the placeholder's insert would hit the id UNIQUE index.
        let guid = pm
            .db
            .insert_peer("111111", b"uuid", b"old-pk", "{}")
            .await
            .unwrap();
        assert_eq!(
            pm.update_pk(
                "111111".to_owned(),
                peer.clone(),
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"new-pk"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::OK
        );
        // One row, updated in place, and the in-memory entry adopts its guid.
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        let row = pm.db.get_peer("111111").await.unwrap().unwrap();
        assert_eq!(row.guid, guid);
        assert_eq!(row.pk, b"new-pk".to_vec());
        assert_eq!(peer.read().await.guid, guid);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registered_peer_cap_updates_an_existing_id_instead_of_rejecting_it() {
        let (mut pm, path) = test_peer_map(10, 1).await;
        let peer = pm.get_or("111111").await.unwrap();
        // The row appears after the placeholder was made and fills the cap.
        pm.db
            .insert_peer("111111", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        assert_eq!(
            pm.update_pk(
                "111111".to_owned(),
                peer,
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        // A genuinely new id is still refused at the cap.
        let other = pm.get_or("222222").await.unwrap();
        assert_eq!(
            pm.update_pk(
                "222222".to_owned(),
                other,
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid2"),
                Bytes::from_static(b"pk2"),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::TOO_FREQUENT
        );
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_registrations_of_one_id_leave_one_row_and_no_error() {
        let (pm, path) = test_peer_map(10, 0).await;
        let addr = "127.0.0.1:12345".parse().unwrap();
        // Both sides start from an empty placeholder, as two overlapping
        // registrations of a brand-new id can: neither has a guid yet.
        for round in 0..10 {
            let id = format!("concurrent{}", round);
            let mut first_map = pm.clone();
            let mut second_map = pm.clone();
            let first = LockPeer::default();
            let second = LockPeer::default();
            let (first_result, second_result) = tokio::join!(
                first_map.update_pk(
                    id.clone(),
                    first.clone(),
                    addr,
                    Bytes::from_static(b"uuid"),
                    Bytes::from_static(b"pk"),
                    "127.0.0.1".to_owned(),
                ),
                second_map.update_pk(
                    id.clone(),
                    second.clone(),
                    addr,
                    Bytes::from_static(b"uuid"),
                    Bytes::from_static(b"pk"),
                    "127.0.0.1".to_owned(),
                ),
            );
            assert_eq!(
                first_result,
                register_pk_response::Result::OK,
                "round {round}"
            );
            assert_eq!(
                second_result,
                register_pk_response::Result::OK,
                "round {round}"
            );
            assert_eq!(pm.db.count_peers().await.unwrap(), round + 1);
            let guid = pm.db.get_peer(&id).await.unwrap().unwrap().guid;
            assert_eq!(first.read().await.guid, guid);
            assert_eq!(second.read().await.guid, guid);
        }
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_first_registrations_with_different_uuids_keep_one_identity() {
        let (pm, path) = test_peer_map(10, 0).await;
        let peer = pm.get_or("111111").await.unwrap();
        let mut first_map = pm.clone();
        let mut second_map = pm.clone();
        let addr = "127.0.0.1:12345".parse().unwrap();
        // Both registrations share the empty-guid placeholder, as two
        // overlapping RegisterPk messages do, and carry different uuids.
        let (first, second) = tokio::join!(
            first_map.update_pk(
                "111111".to_owned(),
                peer.clone(),
                addr,
                Bytes::from_static(b"uuid-a"),
                Bytes::from_static(b"pk-a"),
                "127.0.0.1".to_owned(),
            ),
            second_map.update_pk(
                "111111".to_owned(),
                peer.clone(),
                addr,
                Bytes::from_static(b"uuid-b"),
                Bytes::from_static(b"pk-b"),
                "127.0.0.1".to_owned(),
            ),
        );
        let (winner_uuid, winner_pk) = match (&first, &second) {
            (register_pk_response::Result::OK, register_pk_response::Result::UUID_MISMATCH) => {
                (&b"uuid-a"[..], &b"pk-a"[..])
            }
            (register_pk_response::Result::UUID_MISMATCH, register_pk_response::Result::OK) => {
                (&b"uuid-b"[..], &b"pk-b"[..])
            }
            other => panic!("expected one OK and one UUID_MISMATCH, got {:?}", other),
        };
        // One durable identity, not overwritten by the rejected client.
        assert_eq!(pm.db.count_peers().await.unwrap(), 1);
        let row = pm.db.get_peer("111111").await.unwrap().unwrap();
        assert_eq!(row.uuid.as_slice(), winner_uuid);
        assert_eq!(row.pk.as_slice(), winner_pk);
        // In-memory identity agrees with the durable row.
        let memory = peer.read().await;
        assert_eq!(memory.guid, row.guid);
        assert_eq!(&memory.uuid[..], winner_uuid);
        assert_eq!(&memory.pk[..], winner_pk);
        drop(memory);
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registration_lock_state_is_bounded() {
        let (pm, path) = test_peer_map(10, 0).await;
        let holder = pm.clone();
        let waiter = pm.clone();
        let first = async move {
            let guard = holder.lock_registration("111111").await;
            // Let the other registration queue on the same id.
            tokio::task::yield_now().await;
            drop(guard);
        };
        let second = async move {
            let guard = waiter.lock_registration("111111").await;
            drop(guard);
        };
        tokio::join!(first, second);
        // The last registration to finish forgets the id.
        assert!(pm.registration_locks.lock().unwrap().is_empty());
        drop(pm);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn oversized_stored_peer_info_is_ignored_on_load() {
        let (pm, path) = test_peer_map(10, 0).await;
        pm.db
            .insert_peer(
                "111111",
                b"uuid",
                b"pk",
                &"x".repeat(MAX_PEER_INFO_BYTES + 1),
            )
            .await
            .unwrap();
        let peer = pm.get("111111").await.unwrap();
        assert!(peer.read().await.info.ip.is_empty());
        drop(pm);
        let _ = std::fs::remove_file(path);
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
                2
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
        while ip_blocker_allow(&mut map, "192.0.2.1", "123456", now, 100) {
            allowed += 1;
            assert!(allowed < 100, "the attempt limit must block");
        }
        assert_eq!(allowed, 32);
        // The 60 s window resets the attempt counter.
        assert!(ip_blocker_allow(
            &mut map,
            "192.0.2.1",
            "123456",
            now + Duration::from_secs(IP_BLOCK_DUR + 1),
            100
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
}
