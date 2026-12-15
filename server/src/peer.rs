use crate::common::*;
use crate::database;
use hbb_common::{
    bytes::Bytes,
    log,
    rendezvous_proto::*,
    tokio::sync::{Mutex, RwLock},
    ResultType,
};
use serde_derive::{Deserialize, Serialize};
use std::{
    collections::HashMap,
    collections::HashSet,
    net::SocketAddr,
    sync::Arc,
    time::{Duration, Instant},
};

type IpBlockMap = HashMap<String, ((u32, Instant), (HashSet<String>, Instant))>;
type UserStatusMap = HashMap<Vec<u8>, Arc<(Option<Vec<u8>>, bool)>>;
type IpChangesMap = HashMap<String, (Instant, HashMap<String, i32>)>;
lazy_static::lazy_static! {
    pub(crate) static ref IP_BLOCKER: Mutex<IpBlockMap> = Default::default();
    pub(crate) static ref USER_STATUS: RwLock<UserStatusMap> = Default::default();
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
    /// Raw `peer.status` marker: NULL or zero is enabled, anything else is
    /// disabled.
    pub(crate) status: Option<i64>,
    /// When `status` was last read from the persisted row. Bounds how long a
    /// cached marker may be reused by the admission paths.
    pub(crate) status_checked: Instant,
    pub(crate) info: PeerInfo,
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
            status: None,
            status_checked: get_expired_time(),
            info: Default::default(),
            reg_pk: (0, get_expired_time()),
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

impl Peer {
    pub(crate) fn is_disabled(&self) -> bool {
        is_status_disabled(self.status)
    }
}

pub(crate) type LockPeer = Arc<RwLock<Peer>>;

#[derive(Clone)]
pub(crate) struct PeerMap {
    map: Arc<RwLock<HashMap<String, LockPeer>>>,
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
        let pm = Self {
            map: Default::default(),
            db: database::Database::new(&db).await?,
        };
        Ok(pm)
    }

    /// Build a map around an already opened database. Test-only.
    #[cfg(test)]
    pub(crate) fn with_database(db: database::Database) -> Self {
        Self {
            map: Default::default(),
            db,
        }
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
    }

    /// Refresh one cached peer's `status` within its bound.
    pub(crate) async fn refresh_status(&self, id: &str, peer: &LockPeer) {
        let mut p = peer.write().await;
        self.refresh_status_locked(id, &mut p).await;
    }

    /// Insert a new registration for `id` and publish it in memory. The
    /// caller holds the peer write lock and has cleared any inherited
    /// identity, so a deleted registration is not resurrected with its old
    /// GUID or assignments.
    async fn insert_registration(
        &self,
        id: &str,
        w: &mut Peer,
        addr: SocketAddr,
        uuid: Bytes,
        pk: Bytes,
        info: PeerInfo,
        info_str: String,
    ) -> register_pk_response::Result {
        use register_pk_response::Result::{ID_EXISTS, OK, SERVER_ERROR, UUID_MISMATCH};

        match self.db.insert_peer(id, &uuid, &pk, &info_str).await {
            Ok(database::InsertPeerOutcome::Inserted(guid)) => {
                w.guid = guid;
                w.uuid = uuid;
                w.pk = pk;
                w.status = None;
                w.status_checked = Instant::now();
                w.info = info;
                w.socket_addr = addr;
                w.last_reg_time = Instant::now();
                OK
            }
            Ok(database::InsertPeerOutcome::IdExists) => {
                // Another request won the insert: adopt its persisted row
                // only when it carries the same identity.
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
                let persisted_info =
                    serde_json::from_str::<PeerInfo>(&persisted.info).unwrap_or_default();
                if persisted_info.ip != info.ip && persisted.pk.as_slice() != pk.as_ref() {
                    return UUID_MISMATCH;
                }
                match self.db.update_pk(&persisted.guid, id, &pk, &info_str).await {
                    Ok(database::UpdatePkOutcome::Updated(status)) => {
                        w.guid = persisted.guid;
                        w.uuid = uuid;
                        w.pk = pk;
                        w.status = status;
                        w.status_checked = Instant::now();
                        w.info = info;
                        w.socket_addr = addr;
                        w.last_reg_time = Instant::now();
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
            Err(err) => {
                log::error!("db.insert_peer failed: {}", err);
                SERVER_ERROR
            }
        }
    }

    /// Persist a RegisterPk registration before publishing it in memory.
    ///
    /// The peer lock is held across the database write, so concurrent requests
    /// for one id commit in order and only a confirmed persisted row is
    /// published. A unique-id conflict re-reads that row and re-applies the
    /// stock identity checks instead of creating a second identity.
    #[inline]
    pub(crate) async fn update_pk(
        &self,
        id: String,
        peer: LockPeer,
        addr: SocketAddr,
        uuid: Bytes,
        pk: Bytes,
        ip: String,
    ) -> register_pk_response::Result {
        use register_pk_response::Result::{ID_EXISTS, OK, SERVER_ERROR, UUID_MISMATCH};

        log::info!("update_pk {} {:?} {:?} {:?}", id, addr, uuid, pk);
        let mut w = peer.write().await;
        let mut info = w.info.clone();
        info.ip = ip.clone();
        let info_str = serde_json::to_string(&info).unwrap_or_default();
        if w.guid.is_empty() {
            return self
                .insert_registration(&id, &mut w, addr, uuid, pk, info, info_str)
                .await;
        }
        // Re-apply the stock identity checks under the lock: a concurrent
        // request may have registered this id since the caller checked.
        if !w.uuid.is_empty() && (w.uuid != uuid || (w.info.ip != ip && w.pk != pk)) {
            return UUID_MISMATCH;
        }
        let guid = w.guid.clone();
        match self.db.update_pk(&guid, &id, &pk, &info_str).await {
            Ok(database::UpdatePkOutcome::Updated(status)) => {
                w.uuid = uuid;
                w.pk = pk;
                w.status = status;
                w.status_checked = Instant::now();
                w.info = info;
                w.socket_addr = addr;
                w.last_reg_time = Instant::now();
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
                        // inherited assignments.
                        log::warn!("update_pk {}: registration deleted, re-inserting", id);
                        w.guid.clear();
                        w.uuid.clear();
                        w.pk.clear();
                        w.status = None;
                        w.status_checked = get_expired_time();
                        self.insert_registration(&id, &mut w, addr, uuid, pk, info, info_str)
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

    /// Rename the persisted registration `old_id` to `new_id`, keeping its
    /// GUID and the in-memory peer.
    ///
    /// The old peer's write lock serializes renames (and stale registrations)
    /// for one GUID; the persisted row is re-read inside it so a request that
    /// lost the race cannot move a registration twice or create a second
    /// identity. The map is updated only after the database committed.
    pub(crate) async fn rename(
        &self,
        old_id: &str,
        new_id: &str,
        uuid: &Bytes,
    ) -> register_pk_response::Result {
        use register_pk_response::Result::{ID_EXISTS, OK, SERVER_ERROR};

        // Resolve the old registration (cached or persisted); a missing one is
        // a server error, never a client identity rotation.
        let Some(old_peer) = self.get(old_id).await else {
            log::warn!("rename {} -> {}: unknown old id", old_id, new_id);
            return SERVER_ERROR;
        };
        let mut w = old_peer.write().await;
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
        drop(w);
        let mut map = self.map.write().await;
        map.remove(old_id);
        // Replaces any placeholder cached for the new id with the same Arc
        // that owns the persisted GUID.
        map.insert(new_id.to_owned(), old_peer);
        OK
    }

    #[inline]
    pub(crate) async fn get(&self, id: &str) -> Option<LockPeer> {
        let p = self.map.read().await.get(id).cloned();
        if p.is_some() {
            return p;
        } else if let Ok(Some(v)) = self.db.get_peer(id).await {
            let peer = Peer {
                guid: v.guid,
                uuid: v.uuid.into(),
                pk: v.pk.into(),
                status: v.status,
                status_checked: Instant::now(),
                info: serde_json::from_str::<PeerInfo>(&v.info).unwrap_or_default(),
                ..Default::default()
            };
            let peer = Arc::new(RwLock::new(peer));
            self.map.write().await.insert(id.to_owned(), peer.clone());
            return Some(peer);
        }
        None
    }

    #[inline]
    pub(crate) async fn get_or(&self, id: &str) -> LockPeer {
        if let Some(p) = self.get(id).await {
            return p;
        }
        let mut w = self.map.write().await;
        if let Some(p) = w.get(id) {
            return p.clone();
        }
        let tmp = LockPeer::default();
        w.insert(id.to_owned(), tmp.clone());
        tmp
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

/// The single admission/reachability predicate: a persisted, fresh, enabled
/// registration with key material.
pub(crate) fn is_online(peer: &Peer, timeout_ms: u128) -> bool {
    !peer.is_disabled()
        && !peer.guid.is_empty()
        && !peer.pk.is_empty()
        && peer.last_reg_time.elapsed().as_millis() < timeout_ms
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::tokio;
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
            db,
        };
        let peer = pm.get_or("123456789").await;
        assert_eq!(pm.db.count_peers().await.unwrap(), 0);
        assert_eq!(pm.online_count(30_000).await, 0);
        assert!(!pm.is_peer_online("123456789", 30_000).await);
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
        let peer = pm.get_or(id).await;
        pm.update_pk(
            id.to_owned(),
            peer,
            addr.parse().unwrap(),
            uuid.clone(),
            pk.clone(),
            ip.to_owned(),
        )
        .await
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
            pm.rename("123456789", "987654321", &uuid).await,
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
        assert!(pm.get("123456789").await.is_none());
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
            pm.rename("111111111", "222222222", &uuid).await,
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
            pm.rename("123456789", "987654321", &Bytes::from_static(b"wrong"))
                .await,
            register_pk_response::Result::SERVER_ERROR
        );
        assert_eq!(
            pm.rename("unknown-id", "987654321", &uuid).await,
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
            pm.rename("123456789", "987654321", &uuid).await,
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
        let matching = pm.get_or("111111111").await;
        let mismatching = pm.get_or("222222222").await;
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
                matching.clone(),
                "127.0.0.1:1000".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.1".to_owned(),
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
                mismatching.clone(),
                "127.0.0.1:1000".parse().unwrap(),
                Bytes::from_static(b"other"),
                pk,
                "127.0.0.1".to_owned(),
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
        pm.db.close_for_test();
        let peer = pm.get_or("123456789").await;
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                peer.clone(),
                "127.0.0.1:1000".parse().unwrap(),
                Bytes::from_static(b"uuid"),
                Bytes::from_static(b"pk"),
                "127.0.0.1".to_owned(),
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

        let disabled = pm.get("111111111").await.unwrap();
        {
            let mut p = disabled.write().await;
            p.last_reg_time = Instant::now();
            assert!(p.is_disabled());
            assert!(!is_online(&p, 30_000));
        }
        let enabled = pm.get("222222222").await.unwrap();
        {
            let mut p = enabled.write().await;
            p.last_reg_time = Instant::now();
            assert!(!p.is_disabled());
            assert!(is_online(&p, 30_000));
        }
        drop(pm);
        let _ = std::fs::remove_file(path);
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
                pm.rename("123456789", new_id, &uuid).await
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
        let in_flight = pm.get_or("123456789").await;
        register(&pm, "123456789", &uuid, &pk, "127.0.0.1:1000", "127.0.0.1").await;
        let guid = pm.db.get_peer("123456789").await.unwrap().unwrap().guid;
        assert_eq!(
            pm.rename("123456789", "987654321", &uuid).await,
            register_pk_response::Result::OK
        );
        assert_eq!(
            pm.update_pk(
                "123456789".to_owned(),
                in_flight,
                "127.0.0.1:1000".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.1".to_owned(),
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
                peer.clone(),
                "127.0.0.1:1001".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.2".to_owned(),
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
                peer.clone(),
                "127.0.0.1:1001".parse().unwrap(),
                uuid.clone(),
                pk.clone(),
                "127.0.0.1".to_owned(),
            )
            .await,
            register_pk_response::Result::OK
        );
        assert!(!peer.read().await.is_disabled());
        assert!(is_online(&*peer.read().await, 30_000));
        drop(pm);
        let _ = std::fs::remove_file(path);
    }
}
