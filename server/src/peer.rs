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
use std::{collections::HashMap, collections::HashSet, net::SocketAddr, sync::Arc, time::Instant};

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

#[derive(Clone)]
pub(crate) struct PeerMap {
    map: Arc<RwLock<HashMap<String, LockPeer>>>,
    // Serializes registrations per id; see `lock_registration`.
    registration_locks: Arc<Mutex<RegistrationLocks>>,
    pub(crate) db: database::Database,
}

impl PeerMap {
    #[cfg(test)]
    pub(crate) fn with_db(db: database::Database) -> Self {
        Self {
            map: Default::default(),
            registration_locks: Default::default(),
            db,
        }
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
        let pm = Self {
            map: Default::default(),
            registration_locks: Default::default(),
            db: database::Database::new(&db).await?,
        };
        Ok(pm)
    }

    /// Persist one accepted registration and publish the confirmed state.
    ///
    /// The caller holds the id's registration guard, so no other registration
    /// of this id can interleave between the identity decision and this write.
    /// The peer lock is only taken for the short in-memory sections, never
    /// across the database await: a delayed write must not block other work on
    /// the peer (or the network loop).
    #[inline]
    pub(crate) async fn update_pk(
        &self,
        id: String,
        peer: &LockPeer,
        addr: SocketAddr,
        uuid: Bytes,
        pk: Bytes,
        ip: String,
        prev_socket_addr: SocketAddr,
    ) -> register_pk_response::Result {
        log::info!("update_pk {} {:?} {:?} {:?}", id, addr, uuid, pk);
        // Prepare the row data without publishing the new state: the in-memory
        // peer is only updated once the database write succeeded, so a failed
        // write cannot leave the cache ahead of the persisted registration.
        let (guid, info_str) = {
            let peer = peer.read().await;
            let mut info = peer.info.clone();
            info.ip = ip.clone();
            (
                peer.guid.clone(),
                serde_json::to_string(&info).unwrap_or_default(),
            )
        };
        let new_guid = if guid.is_empty() {
            match self.db.insert_peer(&id, &uuid, &pk, &info_str).await {
                Err(err) => {
                    log::error!("db.insert_peer failed: {}", err);
                    return register_pk_response::Result::SERVER_ERROR;
                }
                Ok(guid) => Some(guid),
            }
        } else {
            if let Err(err) = self.db.update_pk(&guid, &id, &pk, &info_str).await {
                log::error!("db.update_pk failed: {}", err);
                return register_pk_response::Result::SERVER_ERROR;
            }
            log::info!("pk updated instead of insert");
            None
        };
        let mut peer = peer.write().await;
        // A RegisterPeer may have refreshed the address while the write was in
        // flight. Keep that newer address only when it belongs to the accepted
        // registration IP (a newer port of the same device); an address of any
        // other IP must not survive the publication, or socket_addr, info.ip
        // and the persisted row would disagree, and later registrations from
        // that IP would see no change and could never repair it.
        if peer.socket_addr == prev_socket_addr || peer.socket_addr.ip() != addr.ip() {
            peer.socket_addr = addr;
        }
        peer.uuid = uuid;
        peer.pk = pk;
        peer.last_reg_time = Instant::now();
        peer.info.ip = ip;
        if let Some(guid) = new_guid {
            peer.guid = guid;
        }
        register_pk_response::Result::OK
    }

    #[inline]
    pub(crate) async fn get(&self, id: &str) -> ResultType<Option<LockPeer>> {
        if let Some(p) = self.map.read().await.get(id).cloned() {
            return Ok(Some(p));
        }
        if let Some(v) = self.db.get_peer(id).await? {
            let peer = Peer {
                guid: v.guid,
                uuid: v.uuid.into(),
                pk: v.pk.into(),
                info: serde_json::from_str::<PeerInfo>(&v.info).unwrap_or_default(),
                ..Default::default()
            };
            let peer = Arc::new(RwLock::new(peer));
            // Reconcile under the write lock: another task may have registered
            // this peer while the database was being read, and the loaded copy
            // must not clobber that newer in-memory state.
            let mut w = self.map.write().await;
            if let Some(existing) = w.get(id) {
                return Ok(Some(existing.clone()));
            }
            w.insert(id.to_owned(), peer.clone());
            return Ok(Some(peer));
        }
        Ok(None)
    }

    #[inline]
    pub(crate) async fn get_or(&self, id: &str) -> ResultType<LockPeer> {
        if let Some(p) = self.get(id).await? {
            return Ok(p);
        }
        let mut w = self.map.write().await;
        if let Some(p) = w.get(id) {
            return Ok(p.clone());
        }
        let tmp = LockPeer::default();
        w.insert(id.to_owned(), tmp.clone());
        Ok(tmp)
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

    /// Whether the in-memory registration for `id` satisfies the same
    /// freshness predicate used for admission. Cached offline peers and
    /// unregistered placeholders are not online.
    pub(crate) async fn is_peer_online(&self, id: &str, timeout_ms: u128) -> bool {
        let peer = self.map.read().await.get(id).cloned();
        match peer {
            Some(peer) => is_online(&*peer.read().await, timeout_ms),
            None => false,
        }
    }

    #[inline]
    pub(crate) async fn get_in_memory(&self, id: &str) -> Option<LockPeer> {
        self.map.read().await.get(id).cloned()
    }

    #[inline]
    pub(crate) async fn is_in_memory(&self, id: &str) -> bool {
        self.map.read().await.contains_key(id)
    }
}

fn is_online(peer: &Peer, timeout_ms: u128) -> bool {
    !peer.guid.is_empty()
        && !peer.pk.is_empty()
        && peer.last_reg_time.elapsed().as_millis() < timeout_ms
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::{futures::poll, tokio};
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
            db,
        };
        let peer = pm.get_or("123456789").await.unwrap();
        assert_eq!(pm.db.count_peers().await.unwrap(), 0);
        assert_eq!(pm.online_count(30_000).await, 0);
        let prev_socket_addr = peer.read().await.socket_addr;
        assert!(!pm.is_peer_online("123456789", 30_000).await);
        let result = pm
            .update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:12345".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk"),
                "127.0.0.1".to_owned(),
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
        peer.last_reg_time = Instant::now() - Duration::from_secs(31);
        assert!(!is_online(&peer, 30_000));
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
            db,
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
        let guid = db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let pm = PeerMap {
            map: Default::default(),
            registration_locks: Default::default(),
            db,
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
                Bytes::from_static(b"uuid2"),
                Bytes::from_static(b"pk2"),
                "127.0.0.2".to_owned(),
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
}
