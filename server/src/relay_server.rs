use crate::command_line::{parse_relay_command_bytes, RelayCommand};
use async_speed_limit::Limiter;
use async_trait::async_trait;
use hbb_common::{
    allow_err, bail,
    bytes::{Bytes, BytesMut},
    futures_util::{sink::SinkExt, stream::StreamExt},
    log,
    protobuf::Message as _,
    rendezvous_proto::*,
    sleep,
    tcp::{listen_any, FramedStream},
    timeout,
    tokio::{
        self,
        io::{AsyncReadExt, AsyncWriteExt},
        net::{TcpListener, TcpStream},
        sync::{Mutex, RwLock},
        time::{interval, Duration},
    },
    ResultType,
};
use ipnetwork::IpNetwork;
use libsodium_rs::crypto_sign as sign;
use std::{
    collections::{hash_map::Entry, HashMap, HashSet},
    io::prelude::*,
    io::Error,
    net::{IpAddr, SocketAddr},
    sync::{
        atomic::{AtomicU64, AtomicUsize, Ordering},
        Arc, Mutex as StdMutex, RwLock as StdRwLock,
    },
    time::Instant,
};

type Usage = (usize, usize, usize, usize);

/// How long an HBBS-issued relay grant stays usable, and the longest a first
/// relay leg is parked waiting for its peer. HBBS records the authorized
/// attempt for the same 30 seconds and HBBR parks a leg for at most the
/// grant's remaining lifetime, so pairing cannot outlive the authorization it
/// came from.
const GRANT_TTL: Duration = Duration::from_secs(30);

/// Upper bound of stored grants. Each entry is a uuid and a few small fields;
/// the cap keeps a flood of pushes from growing the map without limit.
/// Expired entries are purged on every access, and at the cap the entry
/// closest to expiry is evicted.
const MAX_GRANTS: usize = 4096;

/// One relay authorization pushed by HBBS: which target registration and
/// subject the session was admitted for, and when it stops being valid. The
/// target and subject are audit context: the stock relay wire carries no
/// verifiable identifier to check them against the legs.
struct RelayGrant {
    target_guid: [u8; 16],
    subject_id: u32,
    expires: Instant,
}

/// Outcome of one grant push. Grants are create-once: an existing live grant
/// is never overwritten, so a repeated push can neither extend its TTL nor
/// swap its target.
#[derive(Debug, PartialEq, Eq)]
enum GrantInsert {
    Created,
    /// Same uuid and target: no-op, the original expiry stands.
    Duplicate,
    /// Same uuid, different target: refused.
    Conflict {
        existing_subject: u32,
    },
}

/// Bounded, expiring relay grants keyed by the client-supplied relay uuid.
/// The uuid alone decides which two legs pair (as before); the grant decides
/// whether they may pair at all. No id, GUID or key is trusted from the legs
/// themselves.
#[derive(Default)]
struct RelayGrants {
    entries: HashMap<String, RelayGrant>,
}

impl RelayGrants {
    fn purge(&mut self, now: Instant) {
        self.entries.retain(|_, grant| grant.expires > now);
    }

    fn insert(
        &mut self,
        uuid: &str,
        target_guid: [u8; 16],
        subject_id: u32,
        now: Instant,
    ) -> GrantInsert {
        self.purge(now);
        if let Some(existing) = self.entries.get(uuid) {
            return if existing.target_guid == target_guid {
                GrantInsert::Duplicate
            } else {
                GrantInsert::Conflict {
                    existing_subject: existing.subject_id,
                }
            };
        }
        if self.entries.len() >= MAX_GRANTS {
            if let Some(key) = self
                .entries
                .iter()
                .min_by_key(|(_, grant)| grant.expires)
                .map(|(key, _)| key.clone())
            {
                self.entries.remove(&key);
            }
        }
        self.entries.insert(
            uuid.to_owned(),
            RelayGrant {
                target_guid,
                subject_id,
                expires: now + GRANT_TTL,
            },
        );
        GrantInsert::Created
    }

    /// Time left on the grant for `uuid`, or `None` when it is absent or
    /// expired. A first leg is parked for at most this long.
    fn remaining(&mut self, uuid: &str, now: Instant) -> Option<Duration> {
        self.purge(now);
        self.entries
            .get(uuid)
            .map(|grant| grant.expires.saturating_duration_since(now))
    }

    /// Take the live grant for `uuid`. The caller holds the grants lock, so
    /// two legs cannot both consume it.
    fn consume(&mut self, uuid: &str, now: Instant) -> Option<RelayGrant> {
        self.purge(now);
        self.entries.remove(uuid)
    }
}

/// A first relay leg parked waiting for its peer. The generation names this
/// exact park so its expiry sleeper removes only its own leg, never a newer
/// leg that took the same uuid after the grant was re-issued.
struct ParkedLeg {
    stream: Box<dyn StreamTrait>,
    generation: u64,
    /// The half-pair's capacity reservations. They follow the socket when the
    /// second leg takes it for relaying instead of staying behind in the
    /// waiting task.
    pending: AdmissionGuard,
    admission: ConnectionAdmission,
}

lazy_static::lazy_static! {
    static ref PEERS: Mutex<HashMap<String, ParkedLeg>> = Default::default();
    static ref USAGE: RwLock<HashMap<String, Usage>> = Default::default();
    static ref BLACKLIST: RwLock<HashSet<String>> = Default::default();
    static ref BLOCKLIST: RwLock<HashSet<String>> = Default::default();
    static ref GRANTS: Mutex<RelayGrants> = Default::default();
    static ref ADMISSION: Arc<Admission> = Arc::new(Admission::new(AdmissionLimits::default()));
    /// TCP peers whose forwarded client-IP headers are trusted. Loopback by
    /// default so an existing local reverse proxy keeps working.
    static ref TRUSTED_PROXIES: StdRwLock<Vec<IpNetwork>> =
        StdRwLock::new(crate::common::default_trusted_proxies());
}

/// Source of each parked leg's generation: every park takes a fresh value, so
/// a stale sleeper can tell its own leg from a newer one under the same uuid.
static PARK_GENERATION: AtomicU64 = AtomicU64::new(0);

static DOWNGRADE_THRESHOLD_100: AtomicUsize = AtomicUsize::new(66); // 0.66
static DOWNGRADE_START_CHECK: AtomicUsize = AtomicUsize::new(1_800_000); // in ms
static LIMIT_SPEED: AtomicUsize = AtomicUsize::new(24 * 1024 * 1024); // in bit/s
static TOTAL_BANDWIDTH: AtomicUsize = AtomicUsize::new(1024 * 1024 * 1024); // in bit/s
static SINGLE_BANDWIDTH: AtomicUsize = AtomicUsize::new(32 * 1024 * 1024); // in bit/s
const BLACKLIST_FILE: &str = "blacklist.txt";
const BLOCKLIST_FILE: &str = "blocklist.txt";

// Admission defaults. These are protective infrastructure bounds, not
// licensing quotas; they are independent of any commercial entitlement.
const DEFAULT_MAX_CONNECTIONS: usize = 2048;
const DEFAULT_MAX_PENDING_PAIRS: usize = 512;
const DEFAULT_MAX_ACTIVE_PAIRS: usize = 1024;
const DEFAULT_MAX_CONNECTIONS_PER_IP: usize = 128;

// The first rendezvous message must arrive within this window.
const FIRST_MESSAGE_TIMEOUT_MS: u64 = 30_000;
// The first message of a relay connection is a small RequestRelay control
// message; 1 MiB is far above anything legitimate and bounds what a peer can
// buffer before it is paired.
const FIRST_MESSAGE_MAX_BYTES: usize = 1024 * 1024;
// Relay payload after pairing, for the framed TCP side. 64 MiB matches
// tungstenite's default WebSocket message bound; raw mode is unaffected.
const RELAY_DATA_MAX_BYTES: usize = 64 * 1024 * 1024;
// The WebSocket upgrade must complete within this window.
const WS_UPGRADE_TIMEOUT_MS: u64 = 10_000;

static ADMISSION_REJECTIONS: crate::common::DropCounter =
    crate::common::DropCounter::new("admission rejection");

/// Cumulative aggregate counters exported by the `metrics` admin command.
/// Updated with one relaxed add per event or relayed chunk: no locks, no
/// database, no per-packet logging.
static RELAY_SESSIONS_TOTAL: AtomicU64 = AtomicU64::new(0);
static RELAY_BYTES_TOTAL: AtomicU64 = AtomicU64::new(0);
static DOWNGRADED_SESSIONS_TOTAL: AtomicU64 = AtomicU64::new(0);

/// Log an admission rejection at a bounded rate: only the first and every
/// `DROP_LOG_EVERY`th one, so a connection flood cannot flood the log.
fn log_admission_rejection(reason: &str, addr: SocketAddr) {
    ADMISSION_REJECTIONS.record_with(|total| {
        format!(
            "admission rejected: {} from {}, {} so far",
            reason, addr, total
        )
    });
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct AdmissionLimits {
    max_connections: usize,
    max_pending_pairs: usize,
    max_active_pairs: usize,
    max_connections_per_ip: usize,
}

impl Default for AdmissionLimits {
    fn default() -> Self {
        Self {
            max_connections: DEFAULT_MAX_CONNECTIONS,
            max_pending_pairs: DEFAULT_MAX_PENDING_PAIRS,
            max_active_pairs: DEFAULT_MAX_ACTIVE_PAIRS,
            max_connections_per_ip: DEFAULT_MAX_CONNECTIONS_PER_IP,
        }
    }
}

#[derive(Default)]
struct AdmissionState {
    limits: AdmissionLimits,
    connections: usize,
    pending: usize,
    active: usize,
    per_ip: HashMap<IpAddr, usize>,
}

/// Bounded relay admission state. Counters are guarded by a short-lived
/// standard mutex; guards release them from `Drop`, so every exit path
/// (pairing, timeout, socket error, task end) returns the capacity.
struct Admission {
    state: StdMutex<AdmissionState>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct AdmissionSnapshot {
    connections: usize,
    pending: usize,
    active: usize,
    per_ip: Vec<(IpAddr, usize)>,
    limits: AdmissionLimits,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Slot {
    Connection,
    Ip(IpAddr),
    Pending,
    Active,
}

/// Idempotent capacity reservation. `release` may be called explicitly and
/// is also called from `Drop`; the second release is a no-op.
struct AdmissionGuard {
    admission: Arc<Admission>,
    slot: Slot,
    released: bool,
}

impl AdmissionGuard {
    fn new(admission: Arc<Admission>, slot: Slot) -> Self {
        Self {
            admission,
            slot,
            released: false,
        }
    }

    fn release(&mut self) {
        if self.released {
            return;
        }
        self.released = true;
        let mut state = lock_admission(&self.admission.state);
        match self.slot {
            Slot::Connection => state.connections = state.connections.saturating_sub(1),
            Slot::Ip(ip) => {
                if let Entry::Occupied(mut entry) = state.per_ip.entry(ip) {
                    let count = entry.get_mut();
                    *count = count.saturating_sub(1);
                    if *count == 0 {
                        entry.remove();
                    }
                }
            }
            Slot::Pending => state.pending = state.pending.saturating_sub(1),
            Slot::Active => state.active = state.active.saturating_sub(1),
        }
    }

    fn ip(&self) -> Option<IpAddr> {
        match self.slot {
            Slot::Ip(ip) => Some(ip),
            _ => None,
        }
    }
}

impl Drop for AdmissionGuard {
    fn drop(&mut self) {
        self.release();
    }
}

fn lock_admission(state: &StdMutex<AdmissionState>) -> std::sync::MutexGuard<'_, AdmissionState> {
    state
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner())
}

impl Admission {
    fn new(limits: AdmissionLimits) -> Self {
        Self {
            state: StdMutex::new(AdmissionState {
                limits,
                ..Default::default()
            }),
        }
    }

    fn set_limits(&self, limits: AdmissionLimits) {
        lock_admission(&self.state).limits = limits;
    }

    fn try_connection(self: &Arc<Self>) -> Result<AdmissionGuard, &'static str> {
        let mut state = lock_admission(&self.state);
        if state.connections >= state.limits.max_connections {
            return Err("connection cap");
        }
        state.connections += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Connection))
    }

    fn try_ip(self: &Arc<Self>, ip: IpAddr) -> Result<AdmissionGuard, &'static str> {
        let mut state = lock_admission(&self.state);
        let limit = state.limits.max_connections_per_ip;
        if state.per_ip.get(&ip).copied().unwrap_or(0) >= limit {
            return Err("per-ip connection cap");
        }
        *state.per_ip.entry(ip).or_insert(0) += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Ip(ip)))
    }

    fn try_pending(self: &Arc<Self>) -> Result<AdmissionGuard, &'static str> {
        let mut state = lock_admission(&self.state);
        if state.pending >= state.limits.max_pending_pairs {
            return Err("pending cap");
        }
        state.pending += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Pending))
    }

    fn try_active(self: &Arc<Self>) -> Result<AdmissionGuard, &'static str> {
        let mut state = lock_admission(&self.state);
        if state.active >= state.limits.max_active_pairs {
            return Err("active cap");
        }
        state.active += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Active))
    }

    fn snapshot(&self) -> AdmissionSnapshot {
        let state = lock_admission(&self.state);
        let mut per_ip: Vec<(IpAddr, usize)> = state
            .per_ip
            .iter()
            .map(|(ip, count)| (*ip, *count))
            .collect();
        per_ip.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.cmp(&b.0)));
        AdmissionSnapshot {
            connections: state.connections,
            pending: state.pending,
            active: state.active,
            per_ip,
            limits: state.limits,
        }
    }
}

fn admission() -> Arc<Admission> {
    ADMISSION.clone()
}

/// The connection and per-IP reservations of one accepted socket. They are
/// moved (never cloned) between the accepting task, a pending entry and the
/// pairing task that relays the socket, so each connection is counted exactly
/// once for exactly as long as its socket lives.
struct ConnectionAdmission {
    _connection: AdmissionGuard,
    _ip: AdmissionGuard,
}

/// Reserve the connection and per-IP slots for one accepted socket before its
/// handshake or first message is read, so a peer that stalls either is still
/// bounded by the caps.
fn reserve_connection(
    admission: &Arc<Admission>,
    addr: SocketAddr,
) -> Result<ConnectionAdmission, &'static str> {
    let connection = admission.try_connection()?;
    let ip = admission.try_ip(hbb_common::try_into_v4(addr).ip())?;
    Ok(ConnectionAdmission {
        _connection: connection,
        _ip: ip,
    })
}

/// Move a per-IP reservation to the client identity resolved by a trusted
/// proxy. The socket-IP reservation is released before the resolved one is
/// acquired, so a transfer never transiently counts the connection twice. A
/// failed acquire drops the old reservation and the caller must reject.
fn transfer_ip_reservation(
    admission: &Arc<Admission>,
    guard: AdmissionGuard,
    ip: IpAddr,
) -> Result<AdmissionGuard, &'static str> {
    if guard.ip() == Some(ip) {
        return Ok(guard);
    }
    drop(guard);
    admission.try_ip(ip)
}

/// Resolve a forwarded client IP only when the TCP peer is a configured
/// trusted proxy. Remote peers always keep their real socket address.
fn forwarded_client_ip(peer_ip: IpAddr, headers: &tungstenite::http::HeaderMap) -> Option<IpAddr> {
    let trusted = TRUSTED_PROXIES
        .read()
        .unwrap_or_else(|poisoned| poisoned.into_inner());
    crate::common::forwarded_client_ip(peer_ip, headers, trusted.as_slice())
}

// Serializes blacklist/blocklist disk writes so a slow write cannot be overwritten
// by a newer concurrent snapshot. Cheap: only held across the brief spawn_blocking
// rename call, and admin commands are rare.
static DISK_WRITE_LOCK: Mutex<()> = Mutex::const_new(());

async fn write_set_to_file(file: &str, lock: &RwLock<HashSet<String>>) {
    // Lock BEFORE reading the snapshot so two concurrent writers serialize
    // completely: writer A reads {A,B,C}, writes, releases; writer B reads
    // {A,B,C,D}, writes. Without this, A could read {A,B,C}, B reads
    // {A,B,C,D}, B wins the disk lock and writes first, then A overwrites
    // with the older snapshot losing D.
    let _guard = DISK_WRITE_LOCK.lock().await;
    let ips: Vec<String> = lock.read().await.iter().cloned().collect();
    let file_owned = file.to_owned();
    match tokio::task::spawn_blocking(move || -> std::io::Result<()> {
        let tmp = format!("{}.tmp", file_owned);
        let mut f = std::fs::File::create(&tmp)?;
        for ip in &ips {
            writeln!(f, "{ip}")?;
        }
        f.sync_all()?;
        drop(f);
        std::fs::rename(&tmp, &file_owned)?;
        Ok(())
    })
    .await
    {
        Ok(Ok(())) => {}
        Ok(Err(e)) => log::error!("Failed to write {}: {}", file, e),
        Err(e) => log::error!("spawn_blocking failed for {}: {}", file, e),
    }
}

// Insert IP(s) ('|'-separated) into `set`, then persist atomically. Co-locating the
// mutation with the disk write means a new call site cannot forget to persist.
async fn set_insert(file: &str, set: &RwLock<HashSet<String>>, ips: &str) {
    {
        let mut w = set.write().await;
        for ip in ips.split('|') {
            w.insert(ip.to_owned());
        }
    } // drop write guard before write_set_to_file re-locks for reading
    write_set_to_file(file, set).await;
}

// Remove IP(s) ('|'-separated), or clear the whole set when `ips == "all"`, then
// persist atomically.
async fn set_remove(file: &str, set: &RwLock<HashSet<String>>, ips: &str) {
    {
        let mut w = set.write().await;
        if ips == "all" {
            w.clear();
        } else {
            for ip in ips.split('|') {
                w.remove(ip);
            }
        }
    } // drop write guard before write_set_to_file re-locks for reading
    write_set_to_file(file, set).await;
}

#[tokio::main(flavor = "multi_thread")]
pub async fn start(port: &str, key: &str) -> ResultType<()> {
    crate::common::init_start_time();
    let key = get_server_sk(key)?;
    if let Ok(mut file) = std::fs::File::open(BLACKLIST_FILE) {
        let mut contents = String::new();
        if file.read_to_string(&mut contents).is_ok() {
            for x in contents.split('\n') {
                if let Some(ip) = x.trim().split(' ').next() {
                    BLACKLIST.write().await.insert(ip.to_owned());
                }
            }
        }
    }
    log::info!(
        "#blacklist({}): {}",
        BLACKLIST_FILE,
        BLACKLIST.read().await.len()
    );
    if let Ok(mut file) = std::fs::File::open(BLOCKLIST_FILE) {
        let mut contents = String::new();
        if file.read_to_string(&mut contents).is_ok() {
            for x in contents.split('\n') {
                if let Some(ip) = x.trim().split(' ').next() {
                    BLOCKLIST.write().await.insert(ip.to_owned());
                }
            }
        }
    }
    log::info!(
        "#blocklist({}): {}",
        BLOCKLIST_FILE,
        BLOCKLIST.read().await.len()
    );
    let port: u16 = port.parse()?;
    log::info!("Listening on tcp :{}", port);
    let port2 = port + 2;
    log::info!("Listening on websocket :{}", port2);
    let main_task = async move {
        loop {
            log::info!("Start");
            io_loop(listen_any(port).await?, listen_any(port2).await?, &key).await;
        }
    };
    let listen_signal = crate::common::listen_signal();
    tokio::select!(
        res = main_task => res,
        res = listen_signal => res,
    )
}

fn check_params() {
    let tmp = std::env::var("DOWNGRADE_THRESHOLD")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        DOWNGRADE_THRESHOLD_100.store((tmp * 100.) as _, Ordering::SeqCst);
    }
    log::info!(
        "DOWNGRADE_THRESHOLD: {}",
        DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.
    );
    let tmp = std::env::var("DOWNGRADE_START_CHECK")
        .map(|x| x.parse::<usize>().unwrap_or(0))
        .unwrap_or(0);
    if tmp > 0 {
        DOWNGRADE_START_CHECK.store(tmp * 1000, Ordering::SeqCst);
    }
    log::info!(
        "DOWNGRADE_START_CHECK: {}s",
        DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000
    );
    let tmp = std::env::var("LIMIT_SPEED")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        LIMIT_SPEED.store((tmp * 1024. * 1024.) as usize, Ordering::SeqCst);
    }
    log::info!(
        "LIMIT_SPEED: {}Mb/s",
        LIMIT_SPEED.load(Ordering::SeqCst) as f64 / 1024. / 1024.
    );
    let tmp = std::env::var("TOTAL_BANDWIDTH")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        TOTAL_BANDWIDTH.store((tmp * 1024. * 1024.) as usize, Ordering::SeqCst);
    }

    log::info!(
        "TOTAL_BANDWIDTH: {}Mb/s",
        TOTAL_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
    );
    let tmp = std::env::var("SINGLE_BANDWIDTH")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        SINGLE_BANDWIDTH.store((tmp * 1024. * 1024.) as usize, Ordering::SeqCst);
    }
    log::info!(
        "SINGLE_BANDWIDTH: {}Mb/s",
        SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
    );
    let limits = AdmissionLimits {
        max_connections: crate::common::env_positive_usize(
            "RELAY_MAX_CONNECTIONS",
            DEFAULT_MAX_CONNECTIONS,
        ),
        max_pending_pairs: crate::common::env_positive_usize(
            "RELAY_MAX_PENDING_PAIRS",
            DEFAULT_MAX_PENDING_PAIRS,
        ),
        max_active_pairs: crate::common::env_positive_usize(
            "RELAY_MAX_ACTIVE_PAIRS",
            DEFAULT_MAX_ACTIVE_PAIRS,
        ),
        max_connections_per_ip: crate::common::env_positive_usize(
            "RELAY_MAX_CONNECTIONS_PER_IP",
            DEFAULT_MAX_CONNECTIONS_PER_IP,
        ),
    };
    log::info!(
        "relay admission limits: connections={}, pending={}, active={}, per-ip={}",
        limits.max_connections,
        limits.max_pending_pairs,
        limits.max_active_pairs,
        limits.max_connections_per_ip
    );
    admission().set_limits(limits);
    let trusted_proxies = match std::env::var("RELAY_TRUSTED_PROXIES") {
        Ok(raw) => crate::common::parse_trusted_proxies("RELAY_TRUSTED_PROXIES", &raw),
        Err(_) => crate::common::default_trusted_proxies(),
    };
    log::info!(
        "RELAY_TRUSTED_PROXIES: [{}]",
        trusted_proxies
            .iter()
            .map(|network| network.to_string())
            .collect::<Vec<_>>()
            .join(", ")
    );
    *TRUSTED_PROXIES
        .write()
        .unwrap_or_else(|poisoned| poisoned.into_inner()) = trusted_proxies;
}

async fn check_cmd(cmd: &[u8], limiter: Limiter) -> String {
    use std::fmt::Write;

    let command = match parse_relay_command_bytes(cmd) {
        Ok(command) => command,
        Err(_) => {
            // A malformed relay-grant is answered explicitly so HBBS can tell
            // a rejected push from an unknown command. Everything else keeps
            // the historical empty answer.
            return if is_relay_grant_command(cmd) {
                "ERROR".to_owned()
            } else {
                String::new()
            };
        }
    };
    let mut res = String::new();
    match command {
        RelayCommand::Help => {
            res = format!(
                "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
                "blacklist-add(ba) <ip>",
                "blacklist-remove(br) <ip>",
                "blacklist(b) <ip>",
                "blocklist-add(Ba) <ip>",
                "blocklist-remove(Br) <ip>",
                "blocklist(B) <ip>",
                "downgrade-threshold(dt) [value]",
                "downgrade-start-check(t) [value(second)]",
                "limit-speed(ls) [value(Mb/s)]",
                "total-bandwidth(tb) [value(Mb/s)]",
                "single-bandwidth(sb) [value(Mb/s)]",
                "limits(l)",
                "usage(u)",
                "metrics",
                "relay-grant <uuid> <guid> <subject-id>"
            )
        }
        RelayCommand::BlacklistAdd(arg) => {
            if let Some(ips) = arg {
                set_insert(BLACKLIST_FILE, &BLACKLIST, ips).await;
            }
        }
        RelayCommand::BlacklistRemove(arg) => {
            if let Some(ips) = arg {
                set_remove(BLACKLIST_FILE, &BLACKLIST, ips).await;
            }
        }
        RelayCommand::Blacklist(arg) => match arg {
            Some(ip) => res = format!("{}\n", BLACKLIST.read().await.get(ip).is_some()),
            None => {
                for ip in BLACKLIST.read().await.clone().into_iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
        },
        RelayCommand::BlocklistAdd(arg) => {
            if let Some(ips) = arg {
                set_insert(BLOCKLIST_FILE, &BLOCKLIST, ips).await;
            }
        }
        RelayCommand::BlocklistRemove(arg) => {
            if let Some(ips) = arg {
                set_remove(BLOCKLIST_FILE, &BLOCKLIST, ips).await;
            }
        }
        RelayCommand::Blocklist(arg) => match arg {
            Some(ip) => res = format!("{}\n", BLOCKLIST.read().await.get(ip).is_some()),
            None => {
                for ip in BLOCKLIST.read().await.clone().into_iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
        },
        RelayCommand::DowngradeThreshold(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    DOWNGRADE_THRESHOLD_100.store((v * 100.) as _, Ordering::SeqCst);
                }
            }
            None => {
                res = format!(
                    "{}\n",
                    DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.
                );
            }
        },
        RelayCommand::DowngradeStartCheck(arg) => match arg {
            Some(v) => {
                if v > 0 {
                    DOWNGRADE_START_CHECK.store(v as usize * 1000, Ordering::SeqCst);
                }
            }
            None => {
                res = format!("{}s\n", DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000);
            }
        },
        RelayCommand::LimitSpeed(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    LIMIT_SPEED.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                }
            }
            None => {
                res = format!(
                    "{}Mb/s\n",
                    LIMIT_SPEED.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        },
        RelayCommand::TotalBandwidth(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    TOTAL_BANDWIDTH.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                    limiter.set_speed_limit(TOTAL_BANDWIDTH.load(Ordering::SeqCst) as _);
                }
            }
            None => {
                res = format!(
                    "{}Mb/s\n",
                    TOTAL_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        },
        RelayCommand::SingleBandwidth(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    SINGLE_BANDWIDTH.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                }
            }
            None => {
                res = format!(
                    "{}Mb/s\n",
                    SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        },
        RelayCommand::Usage => {
            let mut tmp: Vec<(String, Usage)> = USAGE
                .read()
                .await
                .iter()
                .map(|x| (x.0.clone(), *x.1))
                .collect();
            tmp.sort_by(|a, b| ((b.1).1).partial_cmp(&(a.1).1).unwrap());
            for (ip, (elapsed, total, highest, speed)) in tmp {
                if elapsed == 0 {
                    continue;
                }
                let _ = writeln!(
                    res,
                    "{}: {}s {:.2}MB {}kb/s {}kb/s {}kb/s",
                    ip,
                    elapsed / 1000,
                    total as f64 / 1024. / 1024. / 8.,
                    highest,
                    total / elapsed,
                    speed
                );
            }
        }
        RelayCommand::Limits => {
            let snapshot = admission().snapshot();
            let _ = writeln!(
                res,
                "connections: {}/{}",
                snapshot.connections, snapshot.limits.max_connections
            );
            let _ = writeln!(
                res,
                "pending: {}/{}",
                snapshot.pending, snapshot.limits.max_pending_pairs
            );
            let _ = writeln!(
                res,
                "active: {}/{}",
                snapshot.active, snapshot.limits.max_active_pairs
            );
            let _ = writeln!(
                res,
                "per-ip limit: {}",
                snapshot.limits.max_connections_per_ip
            );
            for (ip, count) in snapshot.per_ip.iter().take(20) {
                let _ = writeln!(res, "  {}: {}", ip, count);
            }
            if snapshot.per_ip.len() > 20 {
                let _ = writeln!(res, "  ... {} more", snapshot.per_ip.len() - 20);
            }
        }
        RelayCommand::Metrics => {
            // Aggregate counters only: no session id, IP or pair label is
            // exported. Each value is read under a brief lock or a relaxed
            // atomic load; no lock is held across an await.
            let snapshot = admission().snapshot();
            let usage_entries = USAGE.read().await.len();
            let blacklist_entries = BLACKLIST.read().await.len();
            let blocklist_entries = BLOCKLIST.read().await.len();
            let mut metrics = serde_json::Map::new();
            metrics.insert("version".into(), crate::version::VERSION.into());
            if let Some(uptime) = crate::common::uptime_secs() {
                metrics.insert("uptime_secs".into(), uptime.into());
            }
            metrics.insert("connections".into(), (snapshot.connections as u64).into());
            metrics.insert(
                "connections_limit".into(),
                (snapshot.limits.max_connections as u64).into(),
            );
            metrics.insert("pending".into(), (snapshot.pending as u64).into());
            metrics.insert(
                "pending_limit".into(),
                (snapshot.limits.max_pending_pairs as u64).into(),
            );
            metrics.insert("active".into(), (snapshot.active as u64).into());
            metrics.insert(
                "active_limit".into(),
                (snapshot.limits.max_active_pairs as u64).into(),
            );
            metrics.insert(
                "per_ip_entries".into(),
                (snapshot.per_ip.len() as u64).into(),
            );
            metrics.insert(
                "per_ip_limit".into(),
                (snapshot.limits.max_connections_per_ip as u64).into(),
            );
            metrics.insert("usage_entries".into(), (usage_entries as u64).into());
            metrics.insert(
                "relay_sessions_total".into(),
                RELAY_SESSIONS_TOTAL.load(Ordering::Relaxed).into(),
            );
            metrics.insert(
                "relay_bytes_total".into(),
                RELAY_BYTES_TOTAL.load(Ordering::Relaxed).into(),
            );
            metrics.insert(
                "downgraded_sessions_total".into(),
                DOWNGRADED_SESSIONS_TOTAL.load(Ordering::Relaxed).into(),
            );
            metrics.insert(
                "admission_rejections".into(),
                (ADMISSION_REJECTIONS.total() as u64).into(),
            );
            metrics.insert(
                "blacklist_entries".into(),
                (blacklist_entries as u64).into(),
            );
            metrics.insert(
                "blocklist_entries".into(),
                (blocklist_entries as u64).into(),
            );
            metrics.insert(
                "total_bandwidth_limit".into(),
                (TOTAL_BANDWIDTH.load(Ordering::SeqCst) as u64).into(),
            );
            metrics.insert(
                "single_bandwidth_limit".into(),
                (SINGLE_BANDWIDTH.load(Ordering::SeqCst) as u64).into(),
            );
            metrics.insert(
                "limit_speed".into(),
                (LIMIT_SPEED.load(Ordering::SeqCst) as u64).into(),
            );
            metrics.insert(
                "downgrade_threshold".into(),
                (DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.).into(),
            );
            metrics.insert(
                "downgrade_start_check_secs".into(),
                ((DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000) as u64).into(),
            );
            // Exactly one line: the Go command channel is plain text.
            res = format!("{}\n", serde_json::Value::Object(metrics));
        }
        RelayCommand::RelayGrant {
            uuid,
            target_guid,
            subject_id,
        } => {
            // Local control message: the loopback command interface already
            // trusts local processes (it can reconfigure limits and
            // blacklists), so the grant is an unauthenticated local push, not
            // a remote API. Create-once keeps a repeated push from extending
            // the TTL or swapping the target.
            match GRANTS
                .lock()
                .await
                .insert(uuid, target_guid, subject_id, Instant::now())
            {
                GrantInsert::Created | GrantInsert::Duplicate => res = "OK".to_owned(),
                GrantInsert::Conflict { existing_subject } => {
                    log::warn!(
                        "relay grant for {} refused: already granted for another target (subject {}; requested {})",
                        uuid,
                        existing_subject,
                        subject_id
                    );
                    res = "ERROR".to_owned();
                }
            }
        }
    }
    res
}

/// Whether `cmd` is the relay-grant command even when its arguments are
/// malformed. Byte-level so invalid UTF-8 cannot hide the command name; used
/// only to answer `ERROR` instead of silence. The name ends at any ASCII
/// whitespace the typed parser can lex (it trims ASCII whitespace and rejects
/// other separators), so a tab-separated malformed line is still recognized.
fn is_relay_grant_command(cmd: &[u8]) -> bool {
    let start = cmd
        .iter()
        .position(|b| !b.is_ascii_whitespace())
        .unwrap_or(cmd.len());
    let rest = &cmd[start..];
    let end = rest
        .iter()
        .position(|b| b.is_ascii_whitespace())
        .unwrap_or(rest.len());
    &rest[..end] == b"relay-grant"
}

async fn io_loop(listener: TcpListener, listener2: TcpListener, key: &str) {
    check_params();
    let limiter = <Limiter>::new(TOTAL_BANDWIDTH.load(Ordering::SeqCst) as _);
    loop {
        tokio::select! {
            res = listener.accept() => {
                match res {
                    Ok((stream, addr))  => {
                        stream.set_nodelay(true).ok();
                        handle_connection(stream, addr, &limiter, key, false).await;
                    }
                    Err(err) => {
                       log::error!("listener.accept failed: {}", err);
                       break;
                    }
                }
            }
            res = listener2.accept() => {
                match res {
                    Ok((stream, addr))  => {
                        stream.set_nodelay(true).ok();
                        handle_connection(stream, addr, &limiter, key, true).await;
                    }
                    Err(err) => {
                       log::error!("listener2.accept failed: {}", err);
                       break;
                    }
                }
            }
        }
    }
}

async fn handle_connection(
    stream: TcpStream,
    addr: SocketAddr,
    limiter: &Limiter,
    key: &str,
    ws: bool,
) {
    let ip = hbb_common::try_into_v4(addr).ip();
    if !ws && ip.is_loopback() {
        let limiter = limiter.clone();
        tokio::spawn(async move {
            let mut stream = stream;
            let mut buffer = [0; 1024];
            if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                let res = check_cmd(&buffer[..n], limiter).await;
                if let Err(e) = stream.write_all(res.as_bytes()).await {
                    log::warn!("Failed to write relay command response: {}", e);
                }
            }
        });
        return;
    }
    let ip = ip.to_string();
    if BLOCKLIST.read().await.get(&ip).is_some() {
        log::info!("{} blocked", ip);
        return;
    }
    let admission = admission();
    let connection_admission = match reserve_connection(&admission, addr) {
        Ok(admission) => admission,
        Err(reason) => {
            log_admission_rejection(reason, addr);
            return;
        }
    };
    let key = key.to_owned();
    let limiter = limiter.clone();
    tokio::spawn(async move {
        allow_err!(
            make_pair(
                stream,
                addr,
                &key,
                limiter,
                ws,
                admission,
                connection_admission
            )
            .await
        );
    });
}

async fn make_pair(
    stream: TcpStream,
    mut addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    ws: bool,
    admission: Arc<Admission>,
    connection_admission: ConnectionAdmission,
) -> ResultType<()> {
    if ws {
        use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
        let peer_ip = hbb_common::try_into_v4(addr).ip();
        let callback = |req: &Request, response: Response| {
            // Only a configured reverse proxy may speak for the client.
            if let Some(ip) = forwarded_client_ip(peer_ip, req.headers()) {
                addr.set_ip(ip);
            }
            Ok(response)
        };
        let ws_stream = match timeout(
            WS_UPGRADE_TIMEOUT_MS,
            tokio_tungstenite::accept_hdr_async(stream, callback),
        )
        .await
        {
            Ok(stream) => stream?,
            Err(_) => {
                log::warn!(
                    "WebSocket upgrade from {} timed out after {}ms",
                    addr,
                    WS_UPGRADE_TIMEOUT_MS
                );
                return Ok(());
            }
        };
        // The proxy socket is local; apply the blocklist to the resolved client too.
        let ip = hbb_common::try_into_v4(addr).ip().to_string();
        if BLOCKLIST.read().await.contains(&ip) {
            log::info!("{} blocked", ip);
            return Ok(());
        }
        // Hand the socket reservation to the identity the proxy resolved,
        // releasing the socket reservation first so the connection is never
        // counted twice. A failed transfer rejects the connection.
        let ConnectionAdmission {
            _connection: connection,
            _ip: ip_guard,
        } = connection_admission;
        let ip_guard =
            match transfer_ip_reservation(&admission, ip_guard, hbb_common::try_into_v4(addr).ip())
            {
                Ok(guard) => guard,
                Err(reason) => {
                    log_admission_rejection(reason, addr);
                    return Ok(());
                }
            };
        make_pair_(
            ws_stream,
            addr,
            key,
            limiter,
            admission,
            ConnectionAdmission {
                _connection: connection,
                _ip: ip_guard,
            },
        )
        .await;
    } else {
        make_pair_(
            FramedStream::from(stream, addr),
            addr,
            key,
            limiter,
            admission,
            connection_admission,
        )
        .await;
    }
    Ok(())
}

async fn make_pair_(
    stream: impl StreamTrait,
    addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    admission: Arc<Admission>,
    connection_admission: ConnectionAdmission,
) {
    let mut stream = stream;
    stream.set_max_packet_length(FIRST_MESSAGE_MAX_BYTES);
    if let Ok(Some(Ok(bytes))) = timeout(FIRST_MESSAGE_TIMEOUT_MS, stream.recv()).await {
        if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(&bytes) {
            if let Some(rendezvous_message::Union::RequestRelay(rf)) = msg_in.union {
                if !key.is_empty() && rf.licence_key != key {
                    return;
                }
                if !rf.uuid.is_empty() {
                    // Both legs need a live HBBS grant for this uuid. The
                    // grants lock is taken before the peer map (the only
                    // order used here), and the second leg consumes the grant
                    // in the same critical section as the peer lookup, so two
                    // legs cannot pair on one grant.
                    let mut grants = GRANTS.lock().await;
                    let now = Instant::now();
                    // A second leg takes a parked socket and its reservations,
                    // so the active permit is checked first: a rejection must
                    // leave the parked leg (and its unconsumed grant) usable.
                    let mut peers = PEERS.lock().await;
                    let active = if peers.contains_key(&rf.uuid) {
                        match admission.try_active() {
                            Ok(guard) => Some(guard),
                            Err(reason) => {
                                log_admission_rejection(reason, addr);
                                return;
                            }
                        }
                    } else {
                        None
                    };
                    let (mut peer, parked_guards) = match peers.remove(&rf.uuid) {
                        Some(ParkedLeg {
                            stream,
                            pending,
                            admission,
                            ..
                        }) => (Some(stream), Some((pending, admission))),
                        None => (None, None),
                    };
                    drop(peers);
                    if let Some(peer) = peer.as_mut() {
                        let active = match active {
                            Some(guard) => guard,
                            None => return,
                        };
                        if grants.consume(&rf.uuid, now).is_none() {
                            // The grant expired between the legs: close both
                            // instead of relaying unauthorized.
                            log::info!(
                                "Relay request {} from {} denied: no live grant",
                                rf.uuid,
                                addr
                            );
                            return;
                        }
                        drop(grants);
                        log::info!("Relayrequest {} from {} got paired", rf.uuid, addr);
                        let id = format!("{}:{}", addr.ip(), addr.port());
                        USAGE.write().await.insert(id.clone(), Default::default());
                        if !stream.is_ws() && !peer.is_ws() {
                            peer.set_raw();
                            stream.set_raw();
                            log::info!("Both are raw");
                        }
                        // Hold the half-pair's reservations for the whole relay,
                        // exactly as long as its socket is in use.
                        // Waiting ends when the leg pairs; its socket
                        // reservations stay held for the whole relay.
                        let (parked_pending, parked_admission) = match parked_guards {
                            Some((pending, admission)) => (Some(pending), Some(admission)),
                            None => (None, None),
                        };
                        drop(parked_pending);
                        let _parked_admission = parked_admission;
                        let _active = active;
                        let _connection_admission = connection_admission;
                        stream.set_max_packet_length(RELAY_DATA_MAX_BYTES);
                        peer.set_max_packet_length(RELAY_DATA_MAX_BYTES);
                        if let Err(err) = relay(addr, &mut stream, peer, limiter, id.clone()).await
                        {
                            log::info!("Relay of {} closed: {}", addr, err);
                        } else {
                            log::info!("Relay of {} closed", addr);
                        }
                        USAGE.write().await.remove(&id);
                    } else if let Some(remaining) = grants.remaining(&rf.uuid, now) {
                        let pending = match admission.try_pending() {
                            Ok(guard) => guard,
                            Err(reason) => {
                                log_admission_rejection(reason, addr);
                                return;
                            }
                        };
                        let generation = PARK_GENERATION.fetch_add(1, Ordering::Relaxed);
                        PEERS.lock().await.insert(
                            rf.uuid.clone(),
                            ParkedLeg {
                                stream: Box::new(stream),
                                generation,
                                pending,
                                admission: connection_admission,
                            },
                        );
                        drop(grants);
                        log::info!("New relay request {} from {}", rf.uuid, addr);
                        // Park for at most the grant's remaining lifetime: a
                        // parked leg cannot outlive the authorization that
                        // admitted it and leave a controller parked with no
                        // peer.
                        sleep(remaining.as_secs_f32()).await;
                        // Remove only this park. A retry after the grant
                        // expired may have parked a newer leg under the same
                        // uuid while this sleeper was waiting; that leg still
                        // has its own live grant and must not be dropped here.
                        let mut peers = PEERS.lock().await;
                        if peers.get(&rf.uuid).map(|leg| leg.generation) == Some(generation) {
                            peers.remove(&rf.uuid);
                        }
                    } else {
                        drop(grants);
                        log::info!(
                            "Relay request {} from {} denied: no live grant",
                            rf.uuid,
                            addr
                        );
                    }
                }
            }
        }
    }
}

async fn relay(
    addr: SocketAddr,
    stream: &mut impl StreamTrait,
    peer: &mut Box<dyn StreamTrait>,
    total_limiter: Limiter,
    id: String,
) -> ResultType<()> {
    RELAY_SESSIONS_TOTAL.fetch_add(1, Ordering::Relaxed);
    let ip = addr.ip().to_string();
    let mut tm = std::time::Instant::now();
    let mut elapsed = 0;
    let mut total = 0;
    let mut total_s = 0;
    let mut highest_s = 0;
    let mut downgrade: bool = false;
    let mut blacked: bool = false;
    let sb = SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64;
    let limiter = <Limiter>::new(sb);
    let blacklist_limiter = <Limiter>::new(LIMIT_SPEED.load(Ordering::SeqCst) as _);
    let downgrade_threshold =
        (sb * DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100. / 1000.) as usize; // in bit/ms
    let mut timer = interval(Duration::from_secs(3));
    let mut last_recv_time = std::time::Instant::now();
    loop {
        tokio::select! {
            res = peer.recv() => {
                if let Some(Ok(bytes)) = res {
                    last_recv_time = std::time::Instant::now();
                    let nb = bytes.len() * 8;
                    if blacked || downgrade {
                        blacklist_limiter.consume(nb).await;
                    } else {
                        limiter.consume(nb).await;
                    }
                    total_limiter.consume(nb).await;
                    total += nb;
                    total_s += nb;
                    RELAY_BYTES_TOTAL.fetch_add(bytes.len() as u64, Ordering::Relaxed);
                    if !bytes.is_empty() {
                        stream.send_raw(bytes.into()).await?;
                    }
                } else {
                    break;
                }
            },
            res = stream.recv() => {
                if let Some(Ok(bytes)) = res {
                    last_recv_time = std::time::Instant::now();
                    let nb = bytes.len() * 8;
                    if blacked || downgrade {
                        blacklist_limiter.consume(nb).await;
                    } else {
                        limiter.consume(nb).await;
                    }
                    total_limiter.consume(nb).await;
                    total += nb;
                    total_s += nb;
                    RELAY_BYTES_TOTAL.fetch_add(bytes.len() as u64, Ordering::Relaxed);
                    if !bytes.is_empty() {
                        peer.send_raw(bytes.into()).await?;
                    }
                } else {
                    break;
                }
            },
            _ = timer.tick() => {
                if last_recv_time.elapsed().as_secs() > 30 {
                    bail!("Timeout");
                }
            }
        }

        let n = tm.elapsed().as_millis() as usize;
        if n >= 1_000 {
            if BLOCKLIST.read().await.get(&ip).is_some() {
                log::info!("{} blocked", ip);
                break;
            }
            blacked = BLACKLIST.read().await.get(&ip).is_some();
            tm = std::time::Instant::now();
            let speed = total_s / n;
            if speed > highest_s {
                highest_s = speed;
            }
            elapsed += n;
            USAGE.write().await.insert(
                id.clone(),
                (elapsed as _, total as _, highest_s as _, speed as _),
            );
            total_s = 0;
            if elapsed > DOWNGRADE_START_CHECK.load(Ordering::SeqCst)
                && !downgrade
                && total > elapsed * downgrade_threshold
            {
                downgrade = true;
                DOWNGRADED_SESSIONS_TOTAL.fetch_add(1, Ordering::Relaxed);
                log::info!(
                    "Downgrade {}, exceed downgrade threshold {}bit/ms in {}ms",
                    id,
                    downgrade_threshold,
                    elapsed
                );
            }
        }
    }
    Ok(())
}

fn get_server_sk(key: &str) -> ResultType<String> {
    let mut key = key.to_owned();
    if let Ok(sk) = base64::decode(&key) {
        if sk.len() == sign::SECRETKEYBYTES {
            log::info!("The key is a crypto private key");
            key = base64::encode(&sk[(sign::SECRETKEYBYTES / 2)..]);
        }
    }

    if key == "-" || key == "_" {
        let (pk, _) = crate::common::gen_sk(300)?;
        key = pk;
    }

    if !key.is_empty() {
        log::info!("Key: {}", key);
    }

    Ok(key)
}

#[async_trait]
trait StreamTrait: Send + Sync + 'static {
    async fn recv(&mut self) -> Option<Result<BytesMut, Error>>;
    async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()>;
    fn is_ws(&self) -> bool;
    fn set_raw(&mut self);
    /// Bound the largest inbound frame. A no-op where the transport already
    /// has its own bound.
    fn set_max_packet_length(&mut self, n: usize);
}

#[async_trait]
impl StreamTrait for FramedStream {
    async fn recv(&mut self) -> Option<Result<BytesMut, Error>> {
        self.next().await
    }

    async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()> {
        self.send_bytes(bytes).await
    }

    fn is_ws(&self) -> bool {
        false
    }

    fn set_raw(&mut self) {
        self.set_raw();
    }

    fn set_max_packet_length(&mut self, n: usize) {
        FramedStream::set_max_packet_length(self, n);
    }
}

#[async_trait]
impl StreamTrait for tokio_tungstenite::WebSocketStream<TcpStream> {
    async fn recv(&mut self) -> Option<Result<BytesMut, Error>> {
        if let Some(msg) = self.next().await {
            match msg {
                Ok(msg) => {
                    match msg {
                        tungstenite::Message::Binary(bytes) => {
                            Some(Ok(bytes[..].into())) // to-do: poor performance
                        }
                        _ => Some(Ok(BytesMut::new())),
                    }
                }
                Err(err) => Some(Err(Error::new(std::io::ErrorKind::Other, err.to_string()))),
            }
        } else {
            None
        }
    }

    async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()> {
        Ok(self
            .send(tungstenite::Message::Binary(bytes.to_vec()))
            .await?) // to-do: poor performance
    }

    fn is_ws(&self) -> bool {
        true
    }

    fn set_raw(&mut self) {}

    fn set_max_packet_length(&mut self, _n: usize) {
        // The WebSocket transport keeps its own message/frame bounds.
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::tokio::sync::mpsc;
    use std::{sync::atomic::AtomicBool, sync::Arc};

    const GUID: [u8; 16] = [0xab; 16];

    /// In-memory relay leg: messages sent on `request` arrive at `recv`,
    /// everything the relay writes is collected on `relayed`, and `closed` is
    /// set when the leg is dropped.
    struct TestStream {
        incoming: mpsc::UnboundedReceiver<BytesMut>,
        outgoing: mpsc::UnboundedSender<Bytes>,
        closed: Arc<AtomicBool>,
    }

    impl Drop for TestStream {
        fn drop(&mut self) {
            self.closed.store(true, Ordering::SeqCst);
        }
    }

    #[async_trait]
    impl StreamTrait for TestStream {
        async fn recv(&mut self) -> Option<Result<BytesMut, Error>> {
            self.incoming.recv().await.map(Ok)
        }

        async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()> {
            let _ = self.outgoing.send(bytes);
            Ok(())
        }

        fn is_ws(&self) -> bool {
            false
        }

        fn set_raw(&mut self) {}

        fn set_max_packet_length(&mut self, _n: usize) {}
    }

    struct Leg {
        stream: TestStream,
        request: mpsc::UnboundedSender<BytesMut>,
        relayed: mpsc::UnboundedReceiver<Bytes>,
        closed: Arc<AtomicBool>,
    }

    fn new_leg() -> Leg {
        let (request, incoming) = mpsc::unbounded_channel();
        let (outgoing, relayed) = mpsc::unbounded_channel();
        let closed = Arc::new(AtomicBool::new(false));
        Leg {
            stream: TestStream {
                incoming,
                outgoing,
                closed: closed.clone(),
            },
            request,
            relayed,
            closed,
        }
    }

    fn request_relay(uuid: &str, licence_key: &str) -> BytesMut {
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            uuid: uuid.to_owned(),
            licence_key: licence_key.to_owned(),
            ..Default::default()
        });
        BytesMut::from(&msg.write_to_bytes().unwrap()[..])
    }

    fn addr(port: u16) -> SocketAddr {
        format!("127.0.0.1:{port}").parse().unwrap()
    }

    fn limiter() -> Limiter {
        <Limiter>::new(1_000_000_000 as _)
    }

    /// Admission limits wide enough that ordinary relay tests never hit a cap.
    fn test_limits(per_ip: usize) -> AdmissionLimits {
        AdmissionLimits {
            max_connections: 100,
            max_pending_pairs: 100,
            max_active_pairs: 100,
            max_connections_per_ip: per_ip,
        }
    }

    /// Reserve one connection and its per-IP slot, as the accept path does.
    fn reserve(admission: &Arc<Admission>, source: IpAddr) -> ConnectionAdmission {
        ConnectionAdmission {
            _connection: admission.try_connection().unwrap(),
            _ip: admission.try_ip(source).unwrap(),
        }
    }

    /// Run one relay leg against its own admission instance. Tests that inspect
    /// admission share one explicitly with `make_pair_` instead.
    fn pair(
        stream: impl StreamTrait,
        addr: SocketAddr,
        key: &str,
        limiter: Limiter,
    ) -> impl std::future::Future<Output = ()> {
        let admission = Arc::new(Admission::new(test_limits(100)));
        let connection = reserve(&admission, addr.ip());
        let key = key.to_owned();
        async move { make_pair_(stream, addr, &key, limiter, admission, connection).await }
    }

    fn assert_idle(admission: &Admission) {
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (0, 0, 0),
            "admission counters must return to zero"
        );
        assert!(
            snapshot.per_ip.is_empty(),
            "per-ip counters must return to zero: {:?}",
            snapshot.per_ip
        );
    }

    /// Restores the process-global admission limits when dropped, so a
    /// mid-test panic cannot leave lowered caps for the other tests.
    struct RestoreLimits {
        admission: Arc<Admission>,
        limits: AdmissionLimits,
    }

    impl Drop for RestoreLimits {
        fn drop(&mut self) {
            self.admission.set_limits(self.limits);
        }
    }

    async fn wait_until(
        admission: &Admission,
        what: &str,
        predicate: impl Fn(&AdmissionSnapshot) -> bool,
    ) -> AdmissionSnapshot {
        for _ in 0..5000 {
            let snapshot = admission.snapshot();
            if predicate(&snapshot) {
                return snapshot;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("timed out waiting for {what}: {:?}", admission.snapshot());
    }

    async fn wait_parked(uuid: &str) {
        for _ in 0..1000 {
            if PEERS.lock().await.contains_key(uuid) {
                return;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("leg was not parked");
    }

    async fn wait_paired(uuid: &str) {
        for _ in 0..1000 {
            if !PEERS.lock().await.contains_key(uuid) {
                return;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("legs did not pair");
    }

    /// Generation of the leg currently parked under `uuid`.
    async fn parked_generation(uuid: &str) -> u64 {
        for _ in 0..1000 {
            if let Some(leg) = PEERS.lock().await.get(uuid) {
                return leg.generation;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("leg was not parked");
    }

    /// Push one grant through the same command path HBBR serves.
    async fn grant(uuid: &str, target: [u8; 16], subject: u32) -> String {
        let line = format!(
            "relay-grant {uuid} {} {subject}",
            libsodium_rs::utils::bin2hex(&target)
        );
        check_cmd(line.as_bytes(), limiter()).await
    }

    /// Pair two granted legs and return both legs' request senders plus the
    /// second leg's relayed output. The first leg parks; only the second leg
    /// owns the relayed pair, so the parked sleeper is left to the runtime.
    async fn paired(
        uuid: &str,
    ) -> (
        mpsc::UnboundedSender<BytesMut>,
        mpsc::UnboundedSender<BytesMut>,
        mpsc::UnboundedReceiver<Bytes>,
    ) {
        assert_eq!(grant(uuid, GUID, 7).await, "OK");
        let first = new_leg();
        let second = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        second.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(first.stream, addr(1), "", limiter()));
        wait_parked(uuid).await;
        tokio::spawn(pair(second.stream, addr(2), "", limiter()));
        wait_paired(uuid).await;
        (first.request, second.request, second.relayed)
    }

    #[tokio::test]
    async fn a_granted_pair_relays_and_consumes_the_grant() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-pair-uuid";
        let (first_request, _second_request, mut second_relayed) = paired(uuid).await;

        first_request.send(BytesMut::from(&b"payload"[..])).unwrap();
        let got = timeout(1000, second_relayed.recv()).await.unwrap().unwrap();
        assert_eq!(&got[..], b"payload");
        assert!(GRANTS
            .lock()
            .await
            .remaining(uuid, Instant::now())
            .is_none());

        // Consumed: a new pair with the same uuid is closed on its first leg.
        let third = new_leg();
        third.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, pair(third.stream, addr(3), "", limiter()))
            .await
            .unwrap();
        assert!(third.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[tokio::test]
    async fn an_ungranted_first_leg_is_closed_and_never_parked() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-no-grant";
        let leg = new_leg();
        leg.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, pair(leg.stream, addr(4), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[tokio::test]
    async fn a_wrong_or_expired_grant_is_closed() {
        let _serial = RELAY_SERIAL.lock().await;
        let wrong = "test-wrong-uuid";
        assert_eq!(grant(wrong, GUID, 1).await, "OK");
        let leg = new_leg();
        leg.request
            .send(request_relay("test-other-uuid", ""))
            .unwrap();
        timeout(1000, pair(leg.stream, addr(5), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(wrong));

        // Force the clock past the grant's expiry (the TTL itself is 30 s).
        let expired = "test-expired-uuid";
        assert_eq!(grant(expired, GUID, 1).await, "OK");
        GRANTS
            .lock()
            .await
            .entries
            .get_mut(expired)
            .unwrap()
            .expires = Instant::now() - Duration::from_secs(1);
        let leg = new_leg();
        leg.request.send(request_relay(expired, "")).unwrap();
        timeout(1000, pair(leg.stream, addr(6), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(expired));
    }

    #[tokio::test]
    async fn a_grant_expiring_between_the_legs_closes_both() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-expire-between";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(first.stream, addr(7), "", limiter()));
        wait_parked(uuid).await;

        // Expire the parked grant, then arrive as the second leg.
        GRANTS.lock().await.entries.get_mut(uuid).unwrap().expires =
            Instant::now() - Duration::from_secs(1);
        let second = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, pair(second.stream, addr(8), "", limiter()))
            .await
            .unwrap();
        assert!(second.closed.load(Ordering::SeqCst));
        assert!(first.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    /// A stale park sleeper must not remove a newer leg for the same uuid: a
    /// retry after the first grant expired parks its own leg, and the old
    /// sleeper waking later leaves that leg parked and pairable.
    #[tokio::test]
    async fn a_stale_park_sleeper_does_not_remove_a_newer_leg() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-stale-park";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        // Shorten the grant so the real sleeper wakes during the test (the
        // TTL itself is 30 s). No test hook: the sleeper is the one the relay
        // actually runs.
        GRANTS.lock().await.entries.get_mut(uuid).unwrap().expires =
            Instant::now() + Duration::from_secs(2);

        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(pair(first.stream, addr(30), "", limiter()));
        let first_generation = parked_generation(uuid).await;

        // The first leg pairs with its peer and leaves the map, but its
        // sleeper keeps waiting for the original grant lifetime.
        let peer = new_leg();
        peer.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(peer.stream, addr(31), "", limiter()));
        wait_paired(uuid).await;

        // A retry takes the same uuid: new grant, new parked leg, new sleeper.
        assert_eq!(grant(uuid, GUID, 2).await, "OK");
        let mut retry = new_leg();
        retry.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(retry.stream, addr(32), "", limiter()));
        let retry_generation = parked_generation(uuid).await;
        assert_ne!(retry_generation, first_generation);

        // The stale sleeper is still waiting, so it is exactly the one that
        // meets the retry's leg when it wakes.
        assert!(!first_task.is_finished());
        timeout(10_000, first_task).await.unwrap().unwrap();

        // The retry's leg survived and still pairs and relays.
        assert!(!retry.closed.load(Ordering::SeqCst));
        assert!(PEERS.lock().await.contains_key(uuid));
        let mut second = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(second.stream, addr(33), "", limiter()));
        wait_paired(uuid).await;
        retry.request.send(BytesMut::from(&b"payload"[..])).unwrap();
        let got = timeout(1000, second.relayed.recv()).await.unwrap().unwrap();
        assert_eq!(&got[..], b"payload");
    }

    #[tokio::test]
    async fn a_direct_entry_is_closed() {
        let _serial = RELAY_SERIAL.lock().await;
        let leg = new_leg();
        leg.request.send(request_relay("", "")).unwrap();
        timeout(1000, pair(leg.stream, addr(9), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(""));
    }

    #[tokio::test]
    async fn the_licence_key_check_still_precedes_the_grant() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-licence-uuid";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let leg = new_leg();
        leg.request.send(request_relay(uuid, "wrong")).unwrap();
        timeout(1000, pair(leg.stream, addr(10), "right", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    /// Two second legs arriving together cannot both take the same parked
    /// first leg: the grants lock serializes them and only the winner can
    /// consume the grant.
    #[tokio::test]
    async fn two_concurrent_second_legs_cannot_both_pair() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-concurrent-pair";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(first.stream, addr(20), "", limiter()));
        wait_parked(uuid).await;

        // Hold the grants lock so both second legs are queued on it, then
        // release it: one consumes the grant, the other finds neither a peer
        // nor a grant.
        let guard = GRANTS.lock().await;
        let mut second = new_leg();
        let mut third = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        third.request.send(request_relay(uuid, "")).unwrap();
        let second_task = tokio::spawn(pair(second.stream, addr(21), "", limiter()));
        let third_task = tokio::spawn(pair(third.stream, addr(22), "", limiter()));
        drop(guard);

        for _ in 0..1000 {
            if second.closed.load(Ordering::SeqCst) || third.closed.load(Ordering::SeqCst) {
                break;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        let closed = [
            second.closed.load(Ordering::SeqCst),
            third.closed.load(Ordering::SeqCst),
        ];
        assert_eq!(closed.iter().filter(|closed| **closed).count(), 1);

        // Exactly the surviving leg receives the relayed payload.
        first.request.send(BytesMut::from(&b"payload"[..])).unwrap();
        let mut received = 0;
        if matches!(timeout(500, second.relayed.recv()).await, Ok(Some(_))) {
            received += 1;
        }
        if matches!(timeout(500, third.relayed.recv()).await, Ok(Some(_))) {
            received += 1;
        }
        assert_eq!(received, 1);

        drop(first.request);
        timeout(1000, second_task).await.unwrap().unwrap();
        timeout(1000, third_task).await.unwrap().unwrap();
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[test]
    fn grants_are_create_once_expire_and_stay_capped() {
        let now = Instant::now();
        let mut grants = RelayGrants::default();
        assert_eq!(
            grants.insert("expiring", GUID, 1, now),
            GrantInsert::Created
        );
        assert_eq!(grants.remaining("expiring", now), Some(GRANT_TTL));
        // A repeated push is a no-op: same expiry, no TTL extension.
        assert_eq!(
            grants.insert("expiring", GUID, 1, now + Duration::from_secs(10)),
            GrantInsert::Duplicate
        );
        assert_eq!(
            grants.remaining("expiring", now + Duration::from_secs(10)),
            Some(Duration::from_secs(20))
        );
        // A different target for the same uuid is refused and leaves the
        // original grant untouched.
        assert_eq!(
            grants.insert("expiring", [0xcd; 16], 2, now),
            GrantInsert::Conflict {
                existing_subject: 1
            }
        );
        assert_eq!(grants.entries.get("expiring").unwrap().target_guid, GUID);
        // Expired at the boundary.
        assert_eq!(grants.remaining("expiring", now + GRANT_TTL), None);
        assert!(grants.entries.is_empty());

        for i in 0..MAX_GRANTS {
            grants.insert(
                &format!("u{i}"),
                GUID,
                i as u32,
                now + Duration::from_millis(i as u64),
            );
        }
        assert_eq!(grants.entries.len(), MAX_GRANTS);
        grants.insert("new", GUID, 2, now + Duration::from_secs(10));
        assert_eq!(grants.entries.len(), MAX_GRANTS);
        assert!(!grants.entries.contains_key("u0"));
        assert!(grants.entries.contains_key("new"));
    }

    #[tokio::test]
    async fn the_grant_command_stores_a_grant_and_answers_ok_or_error() {
        let uuid = "test-command-uuid";
        let line = format!("relay-grant {uuid} 0123456789abcdef0123456789abcdef 42");
        assert_eq!(check_cmd(line.as_bytes(), limiter()).await, "OK");
        let stored = GRANTS
            .lock()
            .await
            .entries
            .get(uuid)
            .map(|grant| (grant.target_guid, grant.subject_id));
        assert_eq!(
            stored,
            Some((
                [
                    0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89,
                    0xab, 0xcd, 0xef,
                ],
                42
            ))
        );

        for line in [
            "relay-grant",
            "relay-grant uuid not-a-guid 1",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 2",
            "relay-grant uuid 0123456789abcdef0123456789abcdef -1",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 4294967296",
            // Any ASCII whitespace still names the command, so a malformed
            // grant is answered instead of silently ignored.
            "relay-grant\tuuid 0123456789abcdef0123456789abcdef 1",
            "\trelay-grant",
        ] {
            assert_eq!(
                check_cmd(line.as_bytes(), limiter()).await,
                "ERROR",
                "{line:?} accepted"
            );
        }

        // Injection: a second command after a control byte is rejected as a
        // whole, and no grant or blacklist entry is created.
        let injected = "relay-grant evil 0123456789abcdef0123456789abcdef 1\nblacklist-add all";
        assert_eq!(check_cmd(injected.as_bytes(), limiter()).await, "ERROR");
        assert!(!GRANTS.lock().await.entries.contains_key("evil"));
        assert!(!BLACKLIST.read().await.contains("all"));

        // A uuid with a space cannot be one token: the line is rejected.
        assert_eq!(
            check_cmd(
                b"relay-grant a b 0123456789abcdef0123456789abcdef 1",
                limiter()
            )
            .await,
            "ERROR"
        );
    }

    #[tokio::test]
    async fn a_repeated_push_does_not_extend_the_grant_and_a_cross_target_push_is_refused() {
        let uuid = "test-push-once-uuid";
        assert_eq!(grant(uuid, GUID, 7).await, "OK");
        let expires = GRANTS.lock().await.entries.get(uuid).unwrap().expires;

        // Same uuid and target: answered OK as a no-op, expiry unchanged.
        tokio::time::sleep(Duration::from_millis(5)).await;
        assert_eq!(grant(uuid, GUID, 7).await, "OK");
        assert_eq!(
            GRANTS.lock().await.entries.get(uuid).unwrap().expires,
            expires
        );

        // Same uuid, different target: refused, original grant untouched.
        assert_eq!(grant(uuid, [0xcd; 16], 8).await, "ERROR");
        let grants = GRANTS.lock().await;
        assert_eq!(grants.entries.get(uuid).unwrap().target_guid, GUID);
        assert_eq!(grants.entries.get(uuid).unwrap().expires, expires);
    }

    // ---- Admission and metrics coverage ----

    /// Serializes tests that inspect process-wide relay counters or park legs.
    static RELAY_SERIAL: Mutex<()> = Mutex::const_new(());

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    async fn tcp_pair() -> (TcpStream, TcpStream, SocketAddr) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let connect = TcpStream::connect(addr);
        let accept = listener.accept();
        let (accepted, client) = tokio::join!(accept, connect);
        (accepted.unwrap().0, client.unwrap(), addr)
    }

    #[test]
    fn connection_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 2,
            ..test_limits(100)
        }));
        let first = admission.try_connection().unwrap();
        let second = admission.try_connection().unwrap();
        assert_eq!(admission.try_connection().err(), Some("connection cap"));
        drop(first);
        let third = admission.try_connection().unwrap();
        assert_eq!(admission.snapshot().connections, 2);
        drop((second, third));
        assert_eq!(admission.snapshot().connections, 0);
    }

    #[test]
    fn pending_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_pending_pairs: 2,
            ..test_limits(100)
        }));
        let first = admission.try_pending().unwrap();
        let second = admission.try_pending().unwrap();
        assert_eq!(admission.try_pending().err(), Some("pending cap"));
        drop(first);
        let third = admission.try_pending().unwrap();
        assert_eq!(admission.snapshot().pending, 2);
        drop((second, third));
        assert_eq!(admission.snapshot().pending, 0);
    }

    #[test]
    fn active_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_active_pairs: 2,
            ..test_limits(100)
        }));
        let first = admission.try_active().unwrap();
        let second = admission.try_active().unwrap();
        assert_eq!(admission.try_active().err(), Some("active cap"));
        drop(first);
        let third = admission.try_active().unwrap();
        assert_eq!(admission.snapshot().active, 2);
        drop((second, third));
        assert_eq!(admission.snapshot().active, 0);
    }

    #[test]
    fn per_ip_cap_enforced_and_released_on_disconnect() {
        let admission = Arc::new(Admission::new(test_limits(2)));
        let ip_a = ip("198.51.100.1");
        let ip_b = ip("198.51.100.2");
        let a1 = admission.try_ip(ip_a).unwrap();
        let a2 = admission.try_ip(ip_a).unwrap();
        assert_eq!(admission.try_ip(ip_a).err(), Some("per-ip connection cap"));
        let b1 = admission.try_ip(ip_b).unwrap();
        assert_eq!(admission.snapshot().per_ip, vec![(ip_a, 2), (ip_b, 1)]);
        drop(a1);
        drop(a2);
        // The other source is unaffected by A's disconnect.
        assert_eq!(admission.snapshot().per_ip, vec![(ip_b, 1)]);
        let a3 = admission.try_ip(ip_a).unwrap();
        drop((a3, b1));
        assert!(admission.snapshot().per_ip.is_empty());
    }

    #[test]
    fn release_is_idempotent() {
        let admission = Arc::new(Admission::new(test_limits(100)));
        let source = ip("203.0.113.5");
        let mut guard = admission.try_ip(source).unwrap();
        guard.release();
        guard.release();
        drop(guard);
        assert!(admission.snapshot().per_ip.is_empty());

        let mut pending = admission.try_pending().unwrap();
        pending.release();
        pending.release();
        drop(pending);
        assert_eq!(admission.snapshot().pending, 0);
    }

    #[test]
    fn counters_return_to_zero() {
        let admission = Arc::new(Admission::new(test_limits(100)));
        let source = ip("192.0.2.1");
        let conn = admission.try_connection().unwrap();
        let ip_guard = admission.try_ip(source).unwrap();
        let pending = admission.try_pending().unwrap();
        let active = admission.try_active().unwrap();
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (1, 1, 1)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 1)]);
        drop((conn, ip_guard, pending, active));
        assert_idle(&admission);
    }

    #[test]
    fn ip_reservation_transfer_never_double_counts() {
        let admission = Arc::new(Admission::new(test_limits(1)));
        let socket_ip = ip("127.0.0.1");
        let client_ip = ip("203.0.113.30");
        let guard = admission.try_ip(socket_ip).unwrap();
        let guard = transfer_ip_reservation(&admission, guard, client_ip).unwrap();
        // The socket-IP reservation is gone, not merely added to.
        assert_eq!(admission.snapshot().per_ip, vec![(client_ip, 1)]);

        // A failed transfer has already released the socket reservation, so
        // the caller rejects the connection instead of leaving it mischarged.
        let other_ip = ip("198.51.100.30");
        let blocker = admission.try_ip(other_ip).unwrap();
        assert_eq!(
            transfer_ip_reservation(&admission, guard, other_ip).err(),
            Some("per-ip connection cap")
        );
        assert_eq!(admission.snapshot().per_ip, vec![(other_ip, 1)]);
        drop(blocker);
        assert!(admission.snapshot().per_ip.is_empty());
    }

    #[test]
    fn forwarded_header_honored_only_for_trusted_proxies() {
        let mut headers = tungstenite::http::HeaderMap::new();
        headers.insert(
            "X-Real-IP",
            tungstenite::http::HeaderValue::from_static("203.0.113.9"),
        );
        // The default trusted set is loopback, where the reverse proxy runs.
        assert_eq!(
            forwarded_client_ip(ip("127.0.0.1"), &headers),
            Some(ip("203.0.113.9"))
        );
        assert_eq!(
            forwarded_client_ip(ip("192.0.2.10"), &headers),
            None,
            "a remote peer must not be able to spoof its source"
        );
    }

    /// A stalled WebSocket upgrade still holds its connection and per-IP
    /// reservations, so the caps bound how many can be open at once.
    #[tokio::test]
    async fn ws_upgrade_is_bounded_by_admission_before_the_handshake() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 1,
            max_pending_pairs: 1,
            max_active_pairs: 1,
            max_connections_per_ip: 1,
        }));
        let (server, client, addr) = tcp_pair().await;
        let connection = reserve(&admission, addr.ip());
        let task = tokio::spawn(make_pair(
            server,
            addr,
            "",
            limiter(),
            true,
            admission.clone(),
            connection,
        ));
        // The client sends nothing: the upgrade is stalled, not complete.
        assert_eq!(admission.snapshot().connections, 1);
        assert_eq!(admission.snapshot().per_ip, vec![(addr.ip(), 1)]);
        assert_eq!(admission.try_connection().err(), Some("connection cap"));
        assert_eq!(
            admission.try_ip(addr.ip()).err(),
            Some("per-ip connection cap")
        );

        // Closing the peer ends the upgrade and returns the reservations.
        drop(client);
        let _ = task.await.unwrap();
        assert_idle(&admission);
    }

    /// The accept path itself reserves before spawning the handshake task: a
    /// stalled upgrade holds the only slot, and the next accepted socket is
    /// refused instead of starting another handshake.
    #[tokio::test]
    async fn stalled_ws_handshake_is_bounded_on_the_accept_path() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = admission();
        let _restore = RestoreLimits {
            admission: admission.clone(),
            limits: admission.snapshot().limits,
        };
        admission.set_limits(AdmissionLimits {
            max_connections: 1,
            max_pending_pairs: 1,
            max_active_pairs: 1,
            max_connections_per_ip: 1,
        });
        let (server, client, addr) = tcp_pair().await;
        handle_connection(server, addr, &limiter(), "", true).await;
        wait_until(&admission, "the accept-path reservation", |snapshot| {
            snapshot.connections == 1 && snapshot.per_ip == vec![(addr.ip(), 1)]
        })
        .await;

        let (server2, mut client2, addr2) = tcp_pair().await;
        handle_connection(server2, addr2, &limiter(), "", true).await;
        // Refused before any upgrade: the peer sees its socket closed.
        let mut buf = [0u8; 1];
        assert_eq!(
            timeout(1000, client2.read(&mut buf))
                .await
                .unwrap()
                .unwrap(),
            0
        );

        // Closing the stalled peer ends the upgrade and returns the slot.
        drop(client);
        wait_until(&admission, "release after the upgrade ends", |snapshot| {
            snapshot.connections == 0 && snapshot.per_ip.is_empty()
        })
        .await;
    }

    /// A trusted proxy's forwarded client IP takes over the per-IP reservation
    /// of the socket it arrived on: released first, acquired second.
    #[tokio::test]
    async fn trusted_forwarded_ip_moves_the_ws_reservation() {
        use tokio_tungstenite::tungstenite::client::IntoClientRequest;

        let admission = Arc::new(Admission::new(test_limits(10)));
        let (server, client, addr) = tcp_pair().await;
        let socket_ip = addr.ip();
        let client_ip = ip("203.0.113.30");
        let connection = reserve(&admission, socket_ip);
        let task = tokio::spawn(make_pair(
            server,
            addr,
            "",
            limiter(),
            true,
            admission.clone(),
            connection,
        ));

        let mut request = format!("ws://{addr}").into_client_request().unwrap();
        request.headers_mut().insert(
            "X-Real-IP",
            tungstenite::http::HeaderValue::from_static("203.0.113.30"),
        );
        let (mut ws, _) = tokio_tungstenite::client_async(request, client)
            .await
            .unwrap();

        wait_until(&admission, "the forwarded identity", |snapshot| {
            snapshot.per_ip == vec![(client_ip, 1)]
        })
        .await;
        // Never both: the socket-IP slot was released before the client one.
        assert!(!admission
            .snapshot()
            .per_ip
            .iter()
            .any(|(entry, _)| *entry == socket_ip));

        // A first message with no uuid ends the leg; every guard returns.
        ws.send(tungstenite::Message::Binary(request_relay("", "").to_vec()))
            .await
            .unwrap();
        task.await.unwrap().unwrap();
        assert_idle(&admission);
    }

    #[tokio::test(start_paused = true)]
    async fn first_message_timeout_releases_admission() {
        let admission = Arc::new(Admission::new(test_limits(10)));
        let leg = new_leg();
        let connection = reserve(&admission, addr(42_011).ip());
        // No message arrives; paused time reaches the first-message bound.
        make_pair_(
            leg.stream,
            addr(42_011),
            "",
            limiter(),
            admission.clone(),
            connection,
        )
        .await;
        assert_idle(&admission);
    }

    #[tokio::test]
    async fn malformed_first_message_releases_admission() {
        let admission = Arc::new(Admission::new(test_limits(10)));
        let leg = new_leg();
        leg.request
            .send(BytesMut::from(&b"not-a-rendezvous-message"[..]))
            .unwrap();
        let connection = reserve(&admission, addr(42_012).ip());
        make_pair_(
            leg.stream,
            addr(42_012),
            "",
            limiter(),
            admission.clone(),
            connection,
        )
        .await;
        assert_idle(&admission);
    }

    #[tokio::test]
    async fn licence_key_mismatch_releases_admission() {
        let admission = Arc::new(Admission::new(test_limits(10)));
        let leg = new_leg();
        leg.request
            .send(request_relay("test-admission-licence", "wrong-key"))
            .unwrap();
        let connection = reserve(&admission, addr(42_013).ip());
        make_pair_(
            leg.stream,
            addr(42_013),
            "expected-key",
            limiter(),
            admission.clone(),
            connection,
        )
        .await;
        assert_idle(&admission);
    }

    /// Both sockets of a relay hold one connection and one per-IP unit each,
    /// plus one active pair, until the relay closes.
    #[tokio::test]
    async fn paired_relay_holds_both_sockets_admission_until_close() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(test_limits(10)));
        let uuid = "test-admission-paired";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let source = ip("127.0.0.1");

        let first = new_leg();
        let second = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        second.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(make_pair_(
            first.stream,
            addr(42_021),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "parked leg", |snapshot| {
            snapshot.pending == 1 && snapshot.connections == 1
        })
        .await;
        let second_task = tokio::spawn(make_pair_(
            second.stream,
            addr(42_022),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (2, 0, 1)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 2)]);

        drop(first.request);
        drop(second.request);
        second_task.await.unwrap();
        assert_idle(&admission);

        first_task.abort();
        let _ = first_task.await;
    }

    /// A rejected second leg must leave the parked first leg (and its grant)
    /// usable: the active cap is checked before the park is taken.
    #[tokio::test]
    async fn active_cap_rejection_preserves_the_parked_leg() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_active_pairs: 0,
            ..test_limits(10)
        }));
        let uuid = "test-admission-active-cap";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let source = ip("127.0.0.1");

        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(make_pair_(
            first.stream,
            addr(42_031),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "parked leg", |snapshot| snapshot.pending == 1).await;

        let second = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        make_pair_(
            second.stream,
            addr(42_032),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        )
        .await;

        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (1, 1, 0)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 1)]);
        assert!(
            PEERS.lock().await.contains_key(uuid),
            "the rejected pair must leave the parked leg in place"
        );
        // The grant was not consumed either: the leg is still pairable.
        assert!(GRANTS
            .lock()
            .await
            .remaining(uuid, Instant::now())
            .is_some());

        PEERS.lock().await.remove(uuid);
        first_task.abort();
        let _ = first_task.await;
        assert_idle(&admission);
    }

    const METRICS_FIELDS: &[&str] = &[
        "version",
        "uptime_secs",
        "connections",
        "connections_limit",
        "pending",
        "pending_limit",
        "active",
        "active_limit",
        "per_ip_entries",
        "per_ip_limit",
        "usage_entries",
        "relay_sessions_total",
        "relay_bytes_total",
        "downgraded_sessions_total",
        "admission_rejections",
        "blacklist_entries",
        "blocklist_entries",
        "total_bandwidth_limit",
        "single_bandwidth_limit",
        "limit_speed",
        "downgrade_threshold",
        "downgrade_start_check_secs",
    ];

    fn metrics_json(raw: &str) -> serde_json::Value {
        assert_eq!(
            raw.trim_end().lines().count(),
            1,
            "metrics must be exactly one line: {raw:?}"
        );
        serde_json::from_str(raw.trim()).expect("metrics must be valid JSON")
    }

    async fn metrics() -> serde_json::Value {
        metrics_json(&check_cmd(b"metrics", limiter()).await)
    }

    #[tokio::test]
    async fn metrics_is_one_json_line_with_the_documented_aggregate_fields() {
        crate::common::init_start_time();
        let value = metrics().await;
        let object = value.as_object().expect("metrics must be a JSON object");
        for field in METRICS_FIELDS {
            assert!(
                object.contains_key(*field),
                "missing metrics field {field}: {value}"
            );
        }
        // Exactly the documented fields: no per-session, per-peer or per-IP
        // label can ever be added unnoticed.
        let mut keys: Vec<&str> = object.keys().map(String::as_str).collect();
        keys.sort_unstable();
        let mut expected = METRICS_FIELDS.to_vec();
        expected.sort_unstable();
        assert_eq!(keys, expected, "unexpected metrics schema: {value}");
        assert!(
            object
                .values()
                .all(|v| v.is_string() || v.is_number() || v.is_boolean()),
            "metrics values must be scalars: {value}"
        );
        assert_eq!(value["version"], crate::version::VERSION);
        assert!(value["connections"].is_u64());
        assert!(value["relay_bytes_total"].is_u64());
    }

    #[tokio::test]
    async fn metrics_counters_track_admission_state() {
        let _serial = RELAY_SERIAL.lock().await;
        crate::common::init_start_time();
        let admission = admission();
        let before = metrics().await["connections"].as_u64().unwrap();
        let connection = admission.try_connection().unwrap();
        let per_ip = admission.try_ip(ip("203.0.113.77")).unwrap();
        let pending = admission.try_pending().unwrap();
        let active = admission.try_active().unwrap();
        let value = metrics().await;
        assert_eq!(value["connections"].as_u64().unwrap(), before + 1);
        assert_eq!(value["pending"].as_u64(), Some(1));
        assert_eq!(value["active"].as_u64(), Some(1));
        assert_eq!(value["per_ip_entries"].as_u64(), Some(1));
        drop((connection, per_ip, pending, active));
        let value = metrics().await;
        assert_eq!(value["connections"].as_u64().unwrap(), before);
        assert_eq!(value["pending"].as_u64(), Some(0));
        assert_eq!(value["active"].as_u64(), Some(0));
        assert_eq!(value["per_ip_entries"].as_u64(), Some(0));
    }

    #[tokio::test]
    async fn metrics_relay_counters_track_a_paired_session() {
        // Serialized with the other relay tests so the counter reset below
        // cannot race a concurrent session.
        let _serial = RELAY_SERIAL.lock().await;
        crate::common::init_start_time();
        RELAY_SESSIONS_TOTAL.store(0, Ordering::Relaxed);
        RELAY_BYTES_TOTAL.store(0, Ordering::Relaxed);
        DOWNGRADED_SESSIONS_TOTAL.store(0, Ordering::Relaxed);
        let admission = Arc::new(Admission::new(test_limits(10)));
        let uuid = "test-admission-metrics";
        let payload = b"metrics-relay-payload";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let source = ip("127.0.0.1");

        let first = new_leg();
        let mut second = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        second.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(make_pair_(
            first.stream,
            addr(42_101),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "parked leg", |snapshot| snapshot.pending == 1).await;
        let second_task = tokio::spawn(make_pair_(
            second.stream,
            addr(42_102),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        first.request.send(BytesMut::from(&payload[..])).unwrap();
        let relayed = timeout(1000, second.relayed.recv())
            .await
            .expect("relayed bytes must arrive")
            .expect("relay stream must stay open");
        assert_eq!(&relayed[..], &payload[..]);

        let value = metrics().await;
        assert_eq!(value["relay_sessions_total"].as_u64(), Some(1));
        assert_eq!(
            value["relay_bytes_total"].as_u64(),
            Some(payload.len() as u64)
        );
        assert_eq!(value["downgraded_sessions_total"].as_u64(), Some(0));

        drop(first.request);
        drop(second.request);
        second_task.await.unwrap();
        assert_idle(&admission);
        first_task.abort();
        let _ = first_task.await;
    }

    #[tokio::test]
    async fn metrics_command_parses_through_the_admin_cli() {
        crate::common::init_start_time();
        let help = check_cmd(b"h", limiter()).await;
        assert!(help.contains("metrics"), "help must list metrics: {help}");
        // The Go API sends the command and its (empty) argument
        // space-separated; the first token selects the command.
        let raw = check_cmd(b"metrics ", limiter()).await;
        assert!(raw.trim_start().starts_with('{'));
        metrics_json(&raw);
    }
}
