use crate::command_line::{parse_relay_command_bytes, RelayCommand};
use crate::common::{
    accept_or_pending, forwarded_client_addr, get_arg, get_arg_or, listen_ws,
    parse_trusted_proxies, parse_ws_only, with_write_stall_timeout, write_console_reply,
    WsListener, WsStream,
};
use async_speed_limit::Limiter;
use async_trait::async_trait;
use base64::{engine::general_purpose::STANDARD, Engine as _};
use hbb_common::{
    allow_err, bail,
    bytes::Bytes,
    futures_util::{future, sink::SinkExt, stream::StreamExt, Sink, Stream},
    log,
    protobuf::Message as _,
    rendezvous_proto::*,
    tcp::{listen_any, FramedStream},
    timeout,
    tokio::{
        self,
        io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt},
        net::TcpListener,
        sync::{oneshot, Mutex, Notify, OwnedSemaphorePermit, RwLock, Semaphore},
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
    pin::Pin,
    sync::{
        atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering},
        Arc, Mutex as StdMutex,
    },
    time::Instant,
};
use tokio_tungstenite::tungstenite;

use crate::metrics;

type Usage = (usize, usize, usize, usize);

/// A first relay leg parked waiting for its peer: the stream, both session
/// permits, the token that wakes its task, and the half-pair's capacity
/// reservations. The reservations follow the socket when the second leg takes
/// it for relaying instead of staying behind in the waiting task.
struct WaitingPeer {
    stream: Box<dyn StreamTrait>,
    /// Both session slots of the pair, reserved at the first registration.
    permit: OwnedSemaphorePermit,
    paired: oneshot::Sender<()>,
    pending: AdmissionGuard,
    /// The per-IP reservation of this socket, held until it is relayed.
    admission: AdmissionGuard,
}

// Match the upstream pre-pair TCP request limit. Active sessions retain the
// original framing and payload limits, including mixed TCP/WS sessions.
const MAX_RELAY_REQUEST_LEN: usize = 128 << 10;
// Paired framed legs keep a session bound instead of lifting the decoder to
// usize::MAX. 64 MiB matches the WebSocket message cap (tungstenite default).
const MAX_RELAY_SESSION_LEN: usize = 64 << 20;
const RELAY_WRITE_STALL_TIMEOUT: Duration = Duration::from_secs(30);
const DEFAULT_MAX_RELAY_CONNECTIONS: usize = 4096;
// Match the native listener backlog. Handshakes must have independent capacity
// to finish pairs whose session slots have already been reserved.
const MAX_RELAY_HANDSHAKES: usize = 128;

/// A handshake slot that maintains the exported gauge atomically.
///
/// The slot is dropped once the relay request is registered, long before a
/// session ends, so the gauge cannot be updated only when the task finishes.
/// Increments and decrements avoid a read-then-store race between concurrent
/// tasks; the gauge is initialized to the full permit count at startup.
struct HandshakePermit {
    permit: Option<OwnedSemaphorePermit>,
}

impl HandshakePermit {
    fn new(permit: OwnedSemaphorePermit) -> Self {
        metrics::METRICS.hbbr.handshake_slots_available.dec();
        Self {
            permit: Some(permit),
        }
    }
}

impl Drop for HandshakePermit {
    fn drop(&mut self) {
        drop(self.permit.take());
        metrics::METRICS.hbbr.handshake_slots_available.inc();
    }
}

fn parse_max_relay_connections(value: &str) -> ResultType<usize> {
    match value.parse::<usize>() {
        Ok(n) if (2..=Semaphore::MAX_PERMITS).contains(&n) => Ok(n),
        _ => bail!(
            "MAX_RELAY_CONNECTIONS must be an integer in 2..={}",
            Semaphore::MAX_PERMITS
        ),
    }
}

// Admission defaults. These are protective infrastructure bounds, not
// licensing quotas; they are independent of any commercial entitlement.
const DEFAULT_MAX_PENDING_PAIRS: usize = 512;
const DEFAULT_MAX_ACTIVE_PAIRS: usize = 1024;
const DEFAULT_MAX_CONNECTIONS_PER_IP: usize = 128;

/// Parse one relay admission cap. Unset or empty keeps the default; an
/// explicit value must be a positive integer and an invalid one aborts startup
/// instead of silently becoming the default.
fn parse_relay_admission_limit(name: &str, default: usize) -> ResultType<usize> {
    relay_admission_limit(name, crate::common::env_with_dash_alias(name), default)
}

fn relay_admission_limit(name: &str, raw: Option<String>, default: usize) -> ResultType<usize> {
    match raw {
        None => Ok(default),
        Some(raw) if raw.trim().is_empty() => Ok(default),
        Some(raw) => match raw.trim().parse::<usize>() {
            Ok(value) if value > 0 => Ok(value),
            _ => bail!("{name} must be a positive integer, got {raw:?}"),
        },
    }
}

static ADMISSION_REJECTIONS: crate::common::DropCounter =
    crate::common::DropCounter::new("admission rejection");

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
    max_pending_pairs: usize,
    max_active_pairs: usize,
    max_connections_per_ip: usize,
}

impl Default for AdmissionLimits {
    fn default() -> Self {
        Self {
            max_pending_pairs: DEFAULT_MAX_PENDING_PAIRS,
            max_active_pairs: DEFAULT_MAX_ACTIVE_PAIRS,
            max_connections_per_ip: DEFAULT_MAX_CONNECTIONS_PER_IP,
        }
    }
}

#[derive(Default)]
struct AdmissionState {
    limits: AdmissionLimits,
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
    pending: usize,
    active: usize,
    per_ip: Vec<(IpAddr, usize)>,
    limits: AdmissionLimits,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Slot {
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

lazy_static::lazy_static! {
    // Waiting relay streams keyed by uuid: the stream plus the token of the
    // registration that inserted it.
    static ref PEERS: Mutex<HashMap<String, (usize, WaitingPeer)>> = Default::default();
    static ref USAGE: RwLock<HashMap<String, Usage>> = Default::default();
    static ref BLACKLIST: RwLock<HashSet<String>> = Default::default();
    static ref BLOCKLIST: RwLock<HashSet<String>> = Default::default();
    static ref GRANTS: Mutex<RelayGrants> = Default::default();
    static ref ADMISSION: Arc<Admission> = Arc::new(Admission::new(AdmissionLimits::default()));
}

// Distinguishes waiter registrations for one uuid, so a waiter that times out
// cannot remove a newer registration.
static PEER_SEQ: AtomicUsize = AtomicUsize::new(0);

static DOWNGRADE_THRESHOLD_100: AtomicUsize = AtomicUsize::new(66); // 0.66
static DOWNGRADE_START_CHECK: AtomicUsize = AtomicUsize::new(1_800_000); // in ms
static LIMIT_SPEED: AtomicUsize = AtomicUsize::new(24 * 1024 * 1024); // in bit/s
static TOTAL_BANDWIDTH: AtomicUsize = AtomicUsize::new(1024 * 1024 * 1024); // in bit/s
static SINGLE_BANDWIDTH: AtomicUsize = AtomicUsize::new(32 * 1024 * 1024); // in bit/s
const BLACKLIST_FILE: &str = "blacklist.txt";
const BLOCKLIST_FILE: &str = "blocklist.txt";

// Use the same address conversion for peers and configured list entries.
// This mirrors the existing listener-side try_into_v4 behavior.
fn relay_ip_key(addr: SocketAddr) -> String {
    hbb_common::try_into_v4(addr).ip().to_string()
}

fn normalize_relay_ip(value: &str) -> String {
    value
        .parse::<IpAddr>()
        .map(|ip| relay_ip_key(SocketAddr::new(ip, 0)))
        .unwrap_or_else(|_| value.to_owned())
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

async fn insert_ips(set: &RwLock<HashSet<String>>, ips: &str) {
    let mut w = set.write().await;
    for ip in ips.split('|').filter(|ip| !ip.is_empty()) {
        w.insert(normalize_relay_ip(ip));
    }
}

async fn remove_ips(set: &RwLock<HashSet<String>>, ips: &str) {
    let mut w = set.write().await;
    if ips == "all" {
        w.clear();
    } else {
        for ip in ips.split('|').filter(|ip| !ip.is_empty()) {
            w.remove(&normalize_relay_ip(ip));
        }
    }
}

// Insert IP(s) ('|'-separated) into `set`, then persist atomically. Co-locating the
// mutation with the disk write means a new call site cannot forget to persist.
async fn set_insert(file: &str, set: &RwLock<HashSet<String>>, ips: &str, persist: bool) {
    insert_ips(set, ips).await;
    if persist {
        write_set_to_file(file, set).await;
    }
}

// Remove IP(s) ('|'-separated), or clear the whole set when `ips == "all"`, then
// persist atomically.
async fn set_remove(file: &str, set: &RwLock<HashSet<String>>, ips: &str, persist: bool) {
    remove_ips(set, ips).await;
    if persist {
        write_set_to_file(file, set).await;
    }
}

fn load_list_file(file: &str) -> HashSet<String> {
    let mut set = HashSet::new();
    if let Ok(mut handle) = std::fs::File::open(file) {
        let mut contents = String::new();
        if handle.read_to_string(&mut contents).is_ok() {
            for x in contents.split('\n') {
                let ip = x.trim().split(' ').next().unwrap_or_default();
                if !ip.is_empty() {
                    set.insert(normalize_relay_ip(ip));
                }
            }
        }
    }
    set
}

async fn apply_list_command(
    blacklist: &RwLock<HashSet<String>>,
    blocklist: &RwLock<HashSet<String>>,
    cmd: &str,
    arg: &str,
) {
    match cmd {
        "blacklist-add" | "ba" => insert_ips(blacklist, arg).await,
        "blacklist-remove" | "br" => remove_ips(blacklist, arg).await,
        "blocklist-add" | "Ba" => insert_ips(blocklist, arg).await,
        "blocklist-remove" | "Br" => remove_ips(blocklist, arg).await,
        _ => {}
    }
}

// In managed mode the validated snapshot is the complete relay-list policy:
// ignored legacy files must not resurrect entries, and the legacy files are
// rewritten to match the snapshot state. Without a snapshot keep reading the
// legacy files for standalone binary compatibility.
async fn initialize_relay_lists(
    policy: Option<&[(&str, &str)]>,
    blacklist_file: &str,
    blocklist_file: &str,
    blacklist: &RwLock<HashSet<String>>,
    blocklist: &RwLock<HashSet<String>>,
) {
    match policy {
        Some(policy) => {
            blacklist.write().await.clear();
            blocklist.write().await.clear();
            for (cmd, arg) in policy {
                apply_list_command(blacklist, blocklist, cmd, arg).await;
            }
            write_set_to_file(blacklist_file, blacklist).await;
            write_set_to_file(blocklist_file, blocklist).await;
        }
        None => {
            *blacklist.write().await = load_list_file(blacklist_file);
            *blocklist.write().await = load_list_file(blocklist_file);
        }
    }
}

#[tokio::main(flavor = "multi_thread")]
pub async fn start(port: &str, key: &str) -> ResultType<()> {
    // Load and validate the managed snapshot before parsing the port, opening
    // listeners, or mutating policy state.
    let startup_commands = crate::startup::load_commands()?;
    let startup_policy = match &startup_commands {
        Some(commands) => Some(crate::startup::validate_relay_commands(commands)?),
        None => None,
    };
    let max_connections = match std::env::var("MAX_RELAY_CONNECTIONS") {
        Ok(value) => parse_max_relay_connections(&value)?,
        Err(std::env::VarError::NotPresent) => DEFAULT_MAX_RELAY_CONNECTIONS,
        Err(err) => return Err(err.into()),
    };
    let sessions = Arc::new(Semaphore::new(max_connections));
    let handshakes = Arc::new(Semaphore::new(max_connections.min(MAX_RELAY_HANDSHAKES)));
    metrics::METRICS
        .hbbr
        .handshake_slots_available
        .set(handshakes.available_permits() as u64);
    log::info!("MAX_RELAY_CONNECTIONS={max_connections}");
    let admission_limits = AdmissionLimits {
        max_pending_pairs: parse_relay_admission_limit(
            "RELAY_MAX_PENDING_PAIRS",
            DEFAULT_MAX_PENDING_PAIRS,
        )?,
        max_active_pairs: parse_relay_admission_limit(
            "RELAY_MAX_ACTIVE_PAIRS",
            DEFAULT_MAX_ACTIVE_PAIRS,
        )?,
        max_connections_per_ip: parse_relay_admission_limit(
            "RELAY_MAX_CONNECTIONS_PER_IP",
            DEFAULT_MAX_CONNECTIONS_PER_IP,
        )?,
    };
    log::info!(
        "RELAY_MAX_PENDING_PAIRS={}, RELAY_MAX_ACTIVE_PAIRS={}, RELAY_MAX_CONNECTIONS_PER_IP={}",
        admission_limits.max_pending_pairs,
        admission_limits.max_active_pairs,
        admission_limits.max_connections_per_ip
    );
    admission().set_limits(admission_limits);
    let metrics_config = metrics::MetricsConfig::parse(
        "HBBR_METRICS_PORT",
        &get_arg_or("hbbr-metrics-port", String::new()),
        &get_arg_or("metrics-addr", String::new()),
    )?;
    // Fail before opening listeners on an invalid proxy list. Entries are IP
    // addresses or CIDR networks; empty trusts no peer.
    let trusted_proxies = Arc::new(parse_trusted_proxies(&get_arg("trusted-proxies"))?);
    log::info!("TRUSTED_PROXIES: {:?}", trusted_proxies);
    let key = get_server_sk(key)?;
    check_params();
    let limiter = <Limiter>::new(TOTAL_BANDWIDTH.load(Ordering::SeqCst) as _);
    initialize_relay_lists(
        startup_policy.as_deref(),
        BLACKLIST_FILE,
        BLOCKLIST_FILE,
        &BLACKLIST,
        &BLOCKLIST,
    )
    .await;
    log::info!(
        "#blacklist({}): {}",
        BLACKLIST_FILE,
        BLACKLIST.read().await.len()
    );
    log::info!(
        "#blocklist({}): {}",
        BLOCKLIST_FILE,
        BLOCKLIST.read().await.len()
    );
    if let Some(policy) = &startup_policy {
        for (cmd, arg) in policy {
            match *cmd {
                "downgrade-threshold"
                | "dt"
                | "downgrade-start-check"
                | "t"
                | "limit-speed"
                | "ls"
                | "total-bandwidth"
                | "tb"
                | "single-bandwidth"
                | "sb" => {
                    check_cmd(format!("{cmd} {arg}").as_bytes(), limiter.clone(), false).await;
                }
                _ => {}
            }
        }
    }
    let port: u16 = port.parse()?;
    let ws_socket = get_arg("ws-socket");
    let ws_only = parse_ws_only(&get_arg("ws-only"))?;
    if ws_only {
        log::info!("WS_ONLY=Y");
    }
    if !ws_only {
        log::info!("Listening on tcp :{}", port);
    }
    let port2 = port + 2;
    if ws_socket.is_empty() {
        log::info!("Listening on websocket :{}", port2);
    } else {
        log::info!("Listening on websocket unix:{}", ws_socket);
    }
    if let Some(config) = metrics_config {
        metrics::start(metrics::Service::Hbbr, config).await?;
    }
    let main_task = async move {
        loop {
            log::info!("Start");
            // Open the WS endpoint first so an invalid ws-socket fails before
            // the relay port opens.
            let listener2 = listen_ws(&ws_socket, port2).await?;
            let listener = if ws_only {
                None
            } else {
                Some(listen_any(port).await?)
            };
            io_loop(
                listener,
                listener2,
                &key,
                limiter.clone(),
                &handshakes,
                &sessions,
                &trusted_proxies,
            )
            .await;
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
    )
}

async fn check_cmd(cmd: &[u8], limiter: Limiter, persist_lists: bool) -> String {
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
                "usage(u)",
                "relay-grant <uuid> <guid> <subject-id>",
                "metrics",
                "limits(l)"
            )
        }
        RelayCommand::Metrics => {
            // Aggregate counters only: no session id, IP or pair label is
            // exported. Each value is read under a brief lock or a relaxed
            // atomic load; no lock is held across an await.
            let usage_entries = USAGE.read().await.len();
            let blacklist_entries = BLACKLIST.read().await.len();
            let blocklist_entries = BLOCKLIST.read().await.len();
            let grant_entries = GRANTS.lock().await.entries.len();
            let mut metrics = serde_json::Map::new();
            metrics.insert("version".into(), crate::version::VERSION.into());
            // The HTTP exporter owns the session/handshake/uptime gauges;
            // this command reports only what it does not expose.
            metrics.insert("usage_entries".into(), (usage_entries as u64).into());
            metrics.insert(
                "blacklist_entries".into(),
                (blacklist_entries as u64).into(),
            );
            metrics.insert(
                "blocklist_entries".into(),
                (blocklist_entries as u64).into(),
            );
            metrics.insert("grant_entries".into(), (grant_entries as u64).into());
            metrics.insert("grant_limit".into(), (MAX_GRANTS as u64).into());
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
                (DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as u64).into(),
            );
            metrics.insert(
                "downgrade_start_check_ms".into(),
                (DOWNGRADE_START_CHECK.load(Ordering::SeqCst) as u64).into(),
            );
            // Exactly one line: the Go command channel is plain text.
            res = format!("{}\n", serde_json::Value::Object(metrics));
        }
        RelayCommand::Limits => {
            let _ = writeln!(
                res,
                "total bandwidth: {}Mb/s",
                TOTAL_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
            );
            let _ = writeln!(
                res,
                "single bandwidth: {}Mb/s",
                SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
            );
            let _ = writeln!(
                res,
                "limit speed: {}Mb/s",
                LIMIT_SPEED.load(Ordering::SeqCst) as f64 / 1024. / 1024.
            );
            let _ = writeln!(
                res,
                "downgrade threshold: {}Mb/s",
                DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.
            );
            let _ = writeln!(
                res,
                "downgrade start check: {}s",
                DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000
            );
            let _ = writeln!(res, "blacklist: {} entries", BLACKLIST.read().await.len());
            let _ = writeln!(res, "blocklist: {} entries", BLOCKLIST.read().await.len());
            let _ = writeln!(res, "usage: {} entries", USAGE.read().await.len());
            let _ = writeln!(
                res,
                "grants: {}/{}",
                GRANTS.lock().await.entries.len(),
                MAX_GRANTS
            );
            let snapshot = admission().snapshot();
            let _ = writeln!(
                res,
                "pending pairs: {}/{}",
                snapshot.pending, snapshot.limits.max_pending_pairs
            );
            let _ = writeln!(
                res,
                "active pairs: {}/{}",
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
        RelayCommand::BlacklistAdd(arg) => {
            if let Some(ips) = arg {
                set_insert(BLACKLIST_FILE, &BLACKLIST, ips, persist_lists).await;
            }
        }
        RelayCommand::BlacklistRemove(arg) => {
            if let Some(ips) = arg {
                set_remove(BLACKLIST_FILE, &BLACKLIST, ips, persist_lists).await;
            }
        }
        RelayCommand::Blacklist(arg) => match arg {
            Some(ip) => {
                let ip = normalize_relay_ip(ip);
                res = format!("{}\n", BLACKLIST.read().await.contains(&ip));
            }
            None => {
                for ip in BLACKLIST.read().await.clone().into_iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
        },
        RelayCommand::BlocklistAdd(arg) => {
            if let Some(ips) = arg {
                set_insert(BLOCKLIST_FILE, &BLOCKLIST, ips, persist_lists).await;
            }
        }
        RelayCommand::BlocklistRemove(arg) => {
            if let Some(ips) = arg {
                set_remove(BLOCKLIST_FILE, &BLOCKLIST, ips, persist_lists).await;
            }
        }
        RelayCommand::Blocklist(arg) => match arg {
            Some(ip) => {
                let ip = normalize_relay_ip(ip);
                res = format!("{}\n", BLOCKLIST.read().await.contains(&ip));
            }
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

async fn io_loop(
    listener: Option<TcpListener>,
    listener2: WsListener,
    key: &str,
    limiter: Limiter,
    handshakes: &Arc<Semaphore>,
    sessions: &Arc<Semaphore>,
    trusted_proxies: &Arc<Vec<IpNetwork>>,
) {
    loop {
        tokio::select! {
            res = accept_or_pending(listener.as_ref()) => {
                match res {
                    Ok((stream, addr))  => {
                        stream.set_nodelay(true).ok();
                        metrics::METRICS.hbbr.connections_total.inc();
                        handle_connection(WsStream::Tcp(stream), addr, &limiter, key, false, handshakes, sessions, trusted_proxies, &admission()).await;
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
                        metrics::METRICS.hbbr.connections_total.inc();
                        handle_connection(stream, addr, &limiter, key, true, handshakes, sessions, trusted_proxies, &admission()).await;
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
    stream: WsStream,
    addr: SocketAddr,
    limiter: &Limiter,
    key: &str,
    ws: bool,
    handshakes: &Arc<Semaphore>,
    sessions: &Arc<Semaphore>,
    trusted_proxies: &Arc<Vec<IpNetwork>>,
    admission: &Arc<Admission>,
) {
    let peer_addr = hbb_common::try_into_v4(addr);
    if !ws && peer_addr.ip().is_loopback() {
        let limiter = limiter.clone();
        tokio::spawn(async move {
            let mut stream = stream;
            let mut buffer = [0; 1024];
            if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                let res = check_cmd(&buffer[..n], limiter, true).await;
                if let Err(e) = write_console_reply(stream, res.as_bytes()).await {
                    log::warn!("Failed to write relay command response: {}", e);
                }
            }
        });
        return;
    }
    let ip = peer_addr.ip().to_string();
    if BLOCKLIST.read().await.contains(&ip) {
        log::info!("{} blocked", ip);
        metrics::METRICS.hbbr.rejections_total.inc();
        return;
    }
    // Reject overload before spawning or allocating WebSocket buffers. Keep
    // loopback management available independently of the relay traffic budget.
    let Ok(handshake) = handshakes.clone().try_acquire_owned() else {
        metrics::METRICS.hbbr.rejections_total.inc();
        return;
    };
    let handshake = HandshakePermit::new(handshake);
    // Reserve the per-IP slot before the handshake is read, so a peer that
    // stalls it is still bounded. It is held for the connection's lifetime.
    let ip = match admission.try_ip(hbb_common::try_into_v4(addr).ip()) {
        Ok(guard) => guard,
        Err(reason) => {
            log_admission_rejection(reason, addr);
            metrics::METRICS.hbbr.rejections_total.inc();
            return;
        }
    };
    let key = key.to_owned();
    let limiter = limiter.clone();
    let sessions = sessions.clone();
    let trusted_proxies = trusted_proxies.clone();
    let admission = admission.clone();
    tokio::spawn(async move {
        allow_err!(
            make_pair(
                stream,
                addr,
                &key,
                limiter,
                ws,
                handshake,
                sessions,
                trusted_proxies,
                admission,
                ip
            )
            .await
        );
    });
}

/// Outcome of atomically registering a relay stream under a uuid.
enum PeerRegistration<V, S> {
    /// A waiting peer was taken from the map; pair it with the newcomer.
    Paired(V, S),
    /// No peer was waiting; the newcomer is stored under this token.
    Waiting(usize),
    /// A new pair cannot reserve both session slots.
    Rejected,
}

/// Atomically takes the waiting peer for `uuid` or stores `stream` as the new waiter.
///
/// Two connections with the same uuid are the normal relay pairing, so a second
/// connection must take the first rather than overwrite it. The token identifies this
/// registration for the later timeout removal; `into_peer` converts the newcomer only
/// when it actually has to wait.
fn register_peer<V, S>(
    peers: &mut HashMap<String, (usize, V)>,
    uuid: &str,
    stream: S,
    token: usize,
    into_peer: impl FnOnce(S) -> Option<V>,
) -> PeerRegistration<V, S> {
    match peers.entry(uuid.to_owned()) {
        Entry::Occupied(entry) => PeerRegistration::Paired(entry.remove().1, stream),
        Entry::Vacant(entry) => match into_peer(stream) {
            Some(peer) => {
                entry.insert((token, peer));
                PeerRegistration::Waiting(token)
            }
            None => PeerRegistration::Rejected,
        },
    }
}

/// Removes the waiter only if `uuid` is still the registration identified by `token`.
/// A paired or newer registration must not be removed by an older waiter's timeout.
fn unregister_peer<V>(peers: &mut HashMap<String, (usize, V)>, uuid: &str, token: usize) {
    if peers.get(uuid).map(|(t, _)| *t) == Some(token) {
        peers.remove(uuid);
    }
}

async fn make_pair(
    stream: WsStream,
    mut addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    ws: bool,
    handshake: HandshakePermit,
    sessions: Arc<Semaphore>,
    trusted_proxies: Arc<Vec<IpNetwork>>,
    admission: Arc<Admission>,
    ip: AdmissionGuard,
) -> ResultType<()> {
    let stream = with_write_stall_timeout(stream, RELAY_WRITE_STALL_TIMEOUT);
    if ws {
        use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
        let callback = |req: &Request, response: Response| {
            addr = forwarded_client_addr(addr, req.headers(), &trusted_proxies);
            Ok(response)
        };
        let ws_stream = crate::common::accept_websocket(
            stream,
            callback,
            tungstenite::protocol::WebSocketConfig::default()
                .max_message_size(Some(64 << 20))
                .max_frame_size(Some(16 << 20))
                .read_buffer_size(64 * 1024)
                .write_buffer_size(64 * 1024),
            crate::common::WS_HANDSHAKE_TIMEOUT_MS,
        )
        .await?;
        // The proxy socket is local; apply the blocklist to the resolved client too.
        let ip_key = relay_ip_key(addr);
        if BLOCKLIST.read().await.contains(&ip_key) {
            log::info!("{} blocked", ip_key);
            metrics::METRICS.hbbr.rejections_total.inc();
            return Ok(());
        }
        // Hand the socket reservation to the identity the proxy resolved,
        // releasing the socket reservation first so the connection is never
        // counted twice. A failed transfer rejects the connection.
        let ip = match transfer_ip_reservation(&admission, ip, hbb_common::try_into_v4(addr).ip()) {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr);
                metrics::METRICS.hbbr.rejections_total.inc();
                return Ok(());
            }
        };
        make_pair_(ws_stream, addr, key, limiter, handshake, sessions, ip).await;
    } else {
        make_pair_(
            FramedStream::from(stream, addr),
            addr,
            key,
            limiter,
            handshake,
            sessions,
            ip,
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
    handshake: HandshakePermit,
    sessions: Arc<Semaphore>,
    ip: AdmissionGuard,
) {
    let admission = ip.admission.clone();
    let mut connection_admission = Some(ip);
    let mut stream = stream;
    stream.set_max_packet_length(MAX_RELAY_REQUEST_LEN);
    if let Ok(Some(Ok(bytes))) = timeout(30_000, stream.recv()).await {
        // The published WebSocket adapter cannot lower its decoder limit by
        // phase. This is only a pre-parse guard for WS, not an allocation cap.
        if bytes.len() > MAX_RELAY_REQUEST_LEN {
            return;
        }
        if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(&bytes) {
            if let Some(rendezvous_message::Union::RequestRelay(rf)) = msg_in.union {
                if !key.is_empty() && rf.licence_key != key {
                    metrics::METRICS.hbbr.rejections_total.inc();
                    return;
                }
                if !rf.uuid.is_empty() {
                    // One locked map transition decides between pairing and waiting.
                    // Previously the check (remove) and the insert were separate lock
                    // acquisitions: two near-simultaneous connections with the same
                    // uuid both missed and the second insert overwrote the first,
                    // leaving it unpaired until its timeout.
                    //
                    // Both legs need a live HBBS grant for this uuid. The grants
                    // lock is taken before the peer map (the only order used here),
                    // and the second leg consumes the grant in the same critical
                    // section as the peer lookup, so two legs cannot pair on one
                    // grant.
                    let mut grants = GRANTS.lock().await;
                    let now = Instant::now();
                    let token = PEER_SEQ.fetch_add(1, Ordering::Relaxed);
                    let (paired_tx, paired_rx) = oneshot::channel();
                    let (registration, remaining, active) = {
                        let mut peers = PEERS.lock().await;
                        let remaining = grants.remaining(&rf.uuid, now);
                        let pairing = peers.contains_key(&rf.uuid);
                        // A second leg takes a parked socket and its
                        // reservations, so the active permit is checked first:
                        // a rejection must leave the parked leg (and its
                        // unconsumed grant) usable.
                        let active = if pairing {
                            match admission.try_active() {
                                Ok(guard) => Some(guard),
                                Err(reason) => {
                                    log_admission_rejection(reason, addr);
                                    metrics::METRICS.hbbr.rejections_total.inc();
                                    return;
                                }
                            }
                        } else {
                            None
                        };
                        if pairing && grants.consume(&rf.uuid, now).is_none() {
                            // The grant expired between the legs: close both
                            // instead of relaying unauthorized. Dropping the
                            // parked value closes its wait.
                            peers.remove(&rf.uuid);
                            drop(peers);
                            drop(grants);
                            log::debug!(
                                "Relay request {} from {} denied: no live grant",
                                rf.uuid,
                                addr
                            );
                            return;
                        }
                        let registration =
                            register_peer(&mut peers, &rf.uuid, stream, token, |stream| {
                                // The half-pair's reservations: pending while it
                                // waits, then the per-IP slot for its socket.
                                let pending = match admission.try_pending() {
                                    Ok(guard) => guard,
                                    Err(reason) => {
                                        log_admission_rejection(reason, addr);
                                        return None;
                                    }
                                };
                                // Reserve both session slots at the first registration.
                                // The partner consumes no additional session capacity.
                                let permit = sessions.clone().try_acquire_many_owned(2).ok()?;
                                Some(WaitingPeer {
                                    stream: Box::new(stream) as Box<dyn StreamTrait>,
                                    permit,
                                    paired: paired_tx,
                                    pending,
                                    admission: connection_admission.take()?,
                                })
                            });
                        // Store under the same lock that produced the length so
                        // concurrent tasks cannot overwrite it out of order.
                        metrics::METRICS.hbbr.waiting_peers.set(peers.len() as u64);
                        (registration, remaining, active)
                    };
                    drop(grants);
                    drop(handshake);
                    match registration {
                        PeerRegistration::Paired(waiting, mut stream) => {
                            let WaitingPeer {
                                stream: mut peer,
                                permit: _permit,
                                paired,
                                pending,
                                admission: parked_admission,
                            } = waiting;
                            let Some(_active) = active else {
                                return;
                            };
                            metrics::METRICS.hbbr.relay_sessions_total.inc();
                            let _ = paired.send(());
                            // The half-pair is now an active pair: its pending
                            // slot is released, while its socket reservations
                            // stay held for the whole relay.
                            drop(pending);
                            let _parked_admission = parked_admission;
                            let _connection_admission = connection_admission.take();
                            peer.set_max_packet_length(MAX_RELAY_SESSION_LEN);
                            stream.set_max_packet_length(MAX_RELAY_SESSION_LEN);
                            log::debug!("Relayrequest {} from {} got paired", rf.uuid, addr);
                            let id = format!("{}:{}", addr.ip(), addr.port());
                            USAGE.write().await.insert(id.clone(), Default::default());
                            let raw = !stream.is_ws() && !peer.is_ws();
                            if raw {
                                log::info!("Both are raw");
                            }
                            if let Err(err) =
                                relay(addr, stream, peer, raw, limiter, id.clone()).await
                            {
                                log::info!("Relay of {} closed: {}", addr, err);
                            } else {
                                log::info!("Relay of {} closed", addr);
                            }
                            USAGE.write().await.remove(&id);
                        }
                        PeerRegistration::Waiting(token) => match remaining {
                            Some(remaining) => {
                                log::debug!("New relay request {} from {}", rf.uuid, addr);
                                // The first task ends as soon as the second
                                // takes ownership. A parked leg never outlives
                                // the authorization that admitted it, so it
                                // cannot leave a controller parked with no peer.
                                if timeout(remaining.as_millis() as u64, paired_rx)
                                    .await
                                    .is_err()
                                {
                                    // Remove only this park: a retry may have
                                    // parked a newer leg under the same uuid.
                                    let mut peers = PEERS.lock().await;
                                    unregister_peer(&mut peers, &rf.uuid, token);
                                    metrics::METRICS.hbbr.waiting_peers.set(peers.len() as u64);
                                }
                            }
                            None => {
                                // No live grant: do not park.
                                let mut peers = PEERS.lock().await;
                                unregister_peer(&mut peers, &rf.uuid, token);
                                metrics::METRICS.hbbr.waiting_peers.set(peers.len() as u64);
                                log::debug!(
                                    "Relay request {} from {} denied: no live grant",
                                    rf.uuid,
                                    addr
                                );
                            }
                        },
                        PeerRegistration::Rejected => {
                            metrics::METRICS.hbbr.rejections_total.inc();
                        }
                    }
                }
            }
        }
    }
}

type RelayRead = Pin<Box<dyn Stream<Item = Result<Bytes, Error>> + Send>>;
type RelayWrite = Pin<Box<dyn Sink<Bytes, Error = hbb_common::anyhow::Error> + Send>>;

// Both directions are polled within the same session task. There is one shared
// bandwidth policy and accounting, with at most one received chunk per direction.
struct RelayActivity {
    started: std::time::Instant,
    last_recv_ms: AtomicU64,
    in_flight: AtomicUsize,
    total_bits: AtomicUsize,
    restricted: AtomicBool,
}

impl RelayActivity {
    fn elapsed_ms(&self) -> u64 {
        self.started.elapsed().as_millis() as u64
    }
}

// Tracks the limiter debits of one forwarded chunk. Limiter::consume debits
// synchronously and its future carries no reservation identity, so dropping
// the forward future would otherwise lose the debit with nothing to refund.
struct LimiterReservation<'a> {
    debits: [Option<(&'a Limiter, usize)>; 2],
    reserved: usize,
}

impl<'a> LimiterReservation<'a> {
    fn new() -> Self {
        Self {
            debits: [None; 2],
            reserved: 0,
        }
    }

    // Record before consuming: the debit happens at call time even if the
    // returned future is dropped before its first poll.
    async fn consume(&mut self, limiter: &'a Limiter, bits: usize) {
        debug_assert!(self.reserved < self.debits.len());
        self.debits[self.reserved] = Some((limiter, bits));
        self.reserved += 1;
        limiter.consume(bits).await;
    }

    // Bytes may now be on the wire; never refund past this point.
    fn commit(&mut self) {
        self.reserved = 0;
    }
}

impl Drop for LimiterReservation<'_> {
    fn drop(&mut self) {
        // unconsume() does not reschedule sleeps already issued: a refund only
        // helps consumers arriving afterwards, never one already waiting.
        for (limiter, bits) in self.debits[..self.reserved].iter().flatten() {
            limiter.unconsume(*bits);
        }
    }
}

async fn forward(
    mut source: RelayRead,
    mut destination: RelayWrite,
    activity: &RelayActivity,
    stop: &Notify,
    limiter: &Limiter,
    blacklist_limiter: &Limiter,
    total_limiter: &Limiter,
) -> ResultType<()> {
    loop {
        let bytes = tokio::select! {
            biased;
            _ = stop.notified() => return Ok(()),
            item = source.next() => match item {
                Some(Ok(bytes)) => bytes,
                Some(Err(err)) => return Err(err.into()),
                None => return Ok(()),
            },
        };
        activity
            .last_recv_ms
            .store(activity.elapsed_ms(), Ordering::Relaxed);
        activity.in_flight.fetch_add(1, Ordering::Relaxed);
        let nb = bytes.len() * 8;
        let mut reservation = LimiterReservation::new();
        // Both branches debit through the same reservation and refund path.
        if activity.restricted.load(Ordering::Relaxed) {
            reservation.consume(blacklist_limiter, nb).await;
        } else {
            reservation.consume(limiter, nb).await;
        }
        reservation.consume(total_limiter, nb).await;
        activity.total_bits.fetch_add(nb, Ordering::Relaxed);
        reservation.commit();
        if !bytes.is_empty() {
            destination.send(bytes).await?;
        }
        activity.in_flight.fetch_sub(1, Ordering::Relaxed);
    }
}

async fn relay(
    addr: SocketAddr,
    stream: impl StreamTrait,
    peer: Box<dyn StreamTrait>,
    raw: bool,
    total_limiter: Limiter,
    id: String,
) -> ResultType<()> {
    let _active = metrics::METRICS.hbbr.active_sessions.guard();
    let ip = relay_ip_key(addr);
    let mut tm = std::time::Instant::now();
    let mut elapsed = 0;
    let mut last_total = 0;
    let mut highest_s = 0;
    let mut downgrade = false;
    let sb = SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64;
    let limiter = Limiter::new(sb);
    let blacklist_limiter = Limiter::new(LIMIT_SPEED.load(Ordering::SeqCst) as _);
    let downgrade_threshold =
        (sb * DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100. / 1000.) as usize;
    let activity = RelayActivity {
        started: tm,
        last_recv_ms: AtomicU64::new(0),
        in_flight: AtomicUsize::new(0),
        total_bits: AtomicUsize::new(0),
        restricted: AtomicBool::new(false),
    };
    let (stream_read, stream_write) = Box::new(stream).into_halves(raw);
    let (peer_read, peer_write) = peer.into_halves(raw);
    let stop = Notify::new();
    let a_to_b = forward(
        stream_read,
        peer_write,
        &activity,
        &stop,
        &limiter,
        &blacklist_limiter,
        &total_limiter,
    );
    let b_to_a = forward(
        peer_read,
        stream_write,
        &activity,
        &stop,
        &limiter,
        &blacklist_limiter,
        &total_limiter,
    );
    tokio::pin!(a_to_b, b_to_a);
    let mut a_done = false;
    let mut b_done = false;
    let mut idle_timer = interval(Duration::from_secs(3));
    let mut stats_timer = interval(Duration::from_secs(1));
    loop {
        tokio::select! {
            result = &mut a_to_b, if !a_done => {
                result?;
                a_done = true;
                stop.notify_one();
            }
            result = &mut b_to_a, if !b_done => {
                result?;
                b_done = true;
                stop.notify_one();
            }
            _ = stats_timer.tick() => {}
            _ = idle_timer.tick() => {
                // Preserve the original three-second cadence and whole-second
                // threshold. In-flight limiter waits and writes are not idle.
                if activity.in_flight.load(Ordering::Relaxed) == 0
                    && activity.elapsed_ms().saturating_sub(
                        activity.last_recv_ms.load(Ordering::Relaxed)
                    ) / 1000 > 30
                {
                    bail!("Timeout");
                }
            }
        }

        // A normal EOF stops new reads, not an already accepted payload.
        // Fatal errors and blocklist enforcement still abort both directions.
        if a_done && b_done {
            return Ok(());
        }
        let n = tm.elapsed().as_millis() as usize;
        if n >= 1_000 {
            if BLOCKLIST.read().await.contains(&ip) {
                log::info!("{} blocked", ip);
                break;
            }
            let blacked = BLACKLIST.read().await.contains(&ip);
            tm = std::time::Instant::now();
            let total = activity.total_bits.load(Ordering::Relaxed);
            let speed = total.wrapping_sub(last_total) / n;
            if speed > highest_s {
                highest_s = speed;
            }
            elapsed += n;
            USAGE.write().await.insert(
                id.clone(),
                (elapsed as _, total as _, highest_s as _, speed as _),
            );
            last_total = total;
            if elapsed > DOWNGRADE_START_CHECK.load(Ordering::SeqCst)
                && !downgrade
                && total > elapsed * downgrade_threshold
            {
                downgrade = true;
                log::info!(
                    "Downgrade {}, exceed downgrade threshold {}bit/ms in {}ms",
                    id,
                    downgrade_threshold,
                    elapsed
                );
            }
            activity
                .restricted
                .store(blacked || downgrade, Ordering::Relaxed);
        }
    }
    Ok(())
}

fn get_server_sk(key: &str) -> ResultType<String> {
    let mut key = key.to_owned();
    let mut resolved = false;
    if let Ok(sk) = crate::common::decode_key_b64(&key) {
        if sk.len() == sign::SECRETKEYBYTES {
            log::info!("The key is a crypto private key");
            key = STANDARD.encode(&sk[(sign::SECRETKEYBYTES / 2)..]);
            resolved = true;
        } else if sk.len() == sign::PUBLICKEYBYTES {
            resolved = true;
        }
    }

    if key == "-" || key == "_" {
        let (pk, _) = crate::common::gen_sk(300)?;
        key = pk;
        resolved = true;
    }

    if !key.is_empty() {
        if resolved {
            log::info!("Key: {}", key);
        } else {
            // Never log unverified input: it may be a private key.
            log::info!("The key is neither a valid public nor private key");
        }
    }

    Ok(key)
}

#[async_trait]
trait StreamTrait: Send + Sync + 'static {
    async fn recv(&mut self) -> Option<Result<Bytes, Error>>;
    fn into_halves(self: Box<Self>, raw: bool) -> (RelayRead, RelayWrite);
    fn is_ws(&self) -> bool;
    fn set_max_packet_length(&mut self, n: usize);
}

#[async_trait]
impl StreamTrait for FramedStream {
    async fn recv(&mut self) -> Option<Result<Bytes, Error>> {
        self.next()
            .await
            .map(|result| result.map(|bytes| bytes.freeze()))
    }

    fn into_halves(mut self: Box<Self>, raw: bool) -> (RelayRead, RelayWrite) {
        use hbb_common::{
            bytes::Buf,
            bytes_codec::BytesCodec,
            tokio_util::codec::{Framed, FramedParts},
        };

        debug_assert!(!self.is_secured() && self.3 == 0);
        if raw {
            self.set_raw();
        }
        // Preserve pending output and avoid separate header writes on scalar-only transports.
        if self.write_buffer().is_empty() && (raw || self.0.get_ref().is_write_vectored()) {
            let parts = self.0.into_parts();
            let (reader, writer) = tokio::io::split(parts.io);
            let mut read_parts = FramedParts::new::<Bytes>(reader, parts.codec);
            read_parts.read_buf = parts.read_buf;
            read_parts.write_buf = parts.write_buf;
            let reader =
                Framed::from_parts(read_parts).map(|result| result.map(|bytes| bytes.freeze()));
            let writer = hbb_common::futures_util::sink::unfold(
                writer,
                move |mut writer, bytes: Bytes| async move {
                    if raw {
                        // A single contiguous payload has no gather-write benefit.
                        // Preserve the original single-write error semantics, including Interrupted.
                        let mut remaining = bytes.as_ref();
                        while !remaining.is_empty() {
                            let written = writer.write(remaining).await?;
                            if written == 0 {
                                return Err(Error::new(
                                    std::io::ErrorKind::WriteZero,
                                    "failed to write relay payload",
                                )
                                .into());
                            }
                            remaining = &remaining[written..];
                        }
                    } else {
                        let (header, len) = BytesCodec::encode_header(bytes.len())?;
                        let mut frame = Buf::chain(&header[..len], bytes);
                        while frame.has_remaining() {
                            if writer.write_buf(&mut frame).await? == 0 {
                                return Err(Error::new(
                                    std::io::ErrorKind::WriteZero,
                                    "failed to write frame to transport",
                                )
                                .into());
                            }
                        }
                    }
                    writer.flush().await?;
                    Ok::<_, hbb_common::anyhow::Error>(writer)
                },
            );
            return (Box::pin(reader), Box::pin(writer));
        }

        let (sink, stream) = self.0.split();
        (
            Box::pin(stream.map(|result| result.map(|bytes| bytes.freeze()))),
            Box::pin(sink.sink_map_err(hbb_common::anyhow::Error::from)),
        )
    }

    fn is_ws(&self) -> bool {
        false
    }

    fn set_max_packet_length(&mut self, n: usize) {
        self.codec_mut().set_max_packet_length(n);
    }
}

#[async_trait]
impl<S: AsyncRead + AsyncWrite + Unpin + Send + Sync + 'static> StreamTrait
    for tokio_tungstenite::WebSocketStream<S>
{
    async fn recv(&mut self) -> Option<Result<Bytes, Error>> {
        if let Some(msg) = self.next().await {
            match msg {
                Ok(msg) => match msg {
                    tungstenite::Message::Binary(bytes) => Some(Ok(bytes)),
                    _ => Some(Ok(Bytes::new())),
                },
                Err(err) => Some(Err(Error::new(std::io::ErrorKind::Other, err.to_string()))),
            }
        } else {
            None
        }
    }

    fn into_halves(self: Box<Self>, _raw: bool) -> (RelayRead, RelayWrite) {
        let (sink, stream) = (*self).split();
        let stream = stream.map(|result| match result {
            Ok(tungstenite::Message::Binary(bytes)) => Ok(bytes),
            Ok(_) => Ok(Bytes::new()),
            Err(err) => Err(Error::new(std::io::ErrorKind::Other, err.to_string())),
        });
        let sink = sink
            .with(|bytes: Bytes| {
                future::ready(Ok::<_, tungstenite::Error>(tungstenite::Message::Binary(
                    bytes,
                )))
            })
            .sink_map_err(hbb_common::anyhow::Error::from);
        (Box::pin(stream), Box::pin(sink))
    }

    fn is_ws(&self) -> bool {
        true
    }

    fn set_max_packet_length(&mut self, _: usize) {
        // Stable Tungstenite keeps its original session-sized config.
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::{bytes::BytesMut, tokio::net::TcpStream};
    use std::fs;

    fn temp_dir(name: &str) -> std::path::PathBuf {
        let dir = std::env::temp_dir().join(format!(
            "deskforge-relay-{}-{}-{}",
            std::process::id(),
            name,
            uuid::Uuid::new_v4()
        ));
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    fn handshake(handshakes: &Arc<Semaphore>) -> HandshakePermit {
        HandshakePermit::new(handshakes.clone().try_acquire_owned().unwrap())
    }

    /// A per-IP reservation for tests that call `make_pair` directly.
    fn admission_ip() -> AdmissionGuard {
        Arc::new(Admission::new(AdmissionLimits::default()))
            .try_ip("127.0.0.1".parse().unwrap())
            .unwrap()
    }

    struct EnvGuard {
        name: &'static str,
        previous: Option<std::ffi::OsString>,
    }

    impl EnvGuard {
        fn set(name: &'static str, value: &std::path::Path) -> Self {
            let previous = std::env::var_os(name);
            std::env::set_var(name, value);
            Self { name, previous }
        }
    }

    impl Drop for EnvGuard {
        fn drop(&mut self) {
            match &self.previous {
                Some(value) => std::env::set_var(self.name, value),
                None => std::env::remove_var(self.name),
            }
        }
    }

    #[tokio::test]
    async fn managed_snapshot_replaces_legacy_lists_and_syncs_files() {
        let dir = temp_dir("managed");
        let blacklist_file = dir.join("blacklist.txt");
        let blocklist_file = dir.join("blocklist.txt");
        let blacklist_file = blacklist_file.to_str().unwrap();
        let blocklist_file = blocklist_file.to_str().unwrap();
        let blacklist = RwLock::new(HashSet::new());
        let blocklist = RwLock::new(HashSet::new());

        // Legacy files contain stale entries, but an empty managed snapshot
        // must clear memory and rewrite the files without those entries.
        fs::write(blacklist_file, "192.0.2.1\n").unwrap();
        fs::write(blocklist_file, "192.0.2.2\n").unwrap();
        let commands: Vec<String> = Vec::new();
        let policy = crate::startup::validate_relay_commands(&commands).unwrap();
        initialize_relay_lists(
            Some(&policy),
            blacklist_file,
            blocklist_file,
            &blacklist,
            &blocklist,
        )
        .await;
        assert!(blacklist.read().await.is_empty());
        assert!(blocklist.read().await.is_empty());
        assert_eq!(fs::read_to_string(blacklist_file).unwrap(), "");
        assert_eq!(fs::read_to_string(blocklist_file).unwrap(), "");

        // Even if legacy files reappear, a nonempty managed snapshot is the
        // sole source of list state and rewrites the files to match.
        fs::write(blacklist_file, "192.0.2.1\n").unwrap();
        fs::write(blocklist_file, "192.0.2.2\n").unwrap();
        blacklist.write().await.insert("192.0.2.1".to_owned());
        blocklist.write().await.insert("192.0.2.2".to_owned());
        let commands = vec!["blocklist-add ::ffff:192.0.2.3".to_owned()];
        let policy = crate::startup::validate_relay_commands(&commands).unwrap();
        initialize_relay_lists(
            Some(&policy),
            blacklist_file,
            blocklist_file,
            &blacklist,
            &blocklist,
        )
        .await;
        let blacklist_set = blacklist.read().await;
        let blocklist_set = blocklist.read().await;
        assert!(blacklist_set.is_empty());
        assert_eq!(
            blocklist_set.iter().cloned().collect::<Vec<_>>(),
            vec!["192.0.2.3".to_owned()]
        );
        assert_eq!(fs::read_to_string(blacklist_file).unwrap(), "");
        assert_eq!(fs::read_to_string(blocklist_file).unwrap(), "192.0.2.3\n");

        fs::remove_dir_all(dir).unwrap();
    }

    #[tokio::test]
    async fn standalone_mode_loads_legacy_lists() {
        let dir = temp_dir("standalone");
        let blacklist_file = dir.join("blacklist.txt");
        let blocklist_file = dir.join("blocklist.txt");
        fs::write(&blacklist_file, "192.0.2.1\n::ffff:192.0.2.1\n192.0.2.9\n").unwrap();
        fs::write(&blocklist_file, "192.0.2.2\n").unwrap();
        let blacklist_file = blacklist_file.to_str().unwrap();
        let blocklist_file = blocklist_file.to_str().unwrap();
        let blacklist = RwLock::new(HashSet::new());
        let blocklist = RwLock::new(HashSet::new());

        initialize_relay_lists(None, blacklist_file, blocklist_file, &blacklist, &blocklist).await;
        let blacklist_set = blacklist.read().await;
        let blocklist_set = blocklist.read().await;
        assert!(blacklist_set.contains("192.0.2.1"));
        assert!(blacklist_set.contains("192.0.2.9"));
        assert_eq!(
            blacklist_set.len(),
            2,
            "mapped and IPv4 entries must deduplicate"
        );
        assert!(blocklist_set.contains("192.0.2.2"));
        assert_eq!(blocklist_set.len(), 1);
        assert!(!blacklist_set.contains(""));
        assert!(!blocklist_set.contains(""));
        // Legacy files are normalized in memory and rewritten on mutation.
        assert_eq!(
            fs::read_to_string(blacklist_file).unwrap(),
            "192.0.2.1\n::ffff:192.0.2.1\n192.0.2.9\n"
        );
        assert_eq!(fs::read_to_string(blocklist_file).unwrap(), "192.0.2.2\n");

        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn start_rejects_snapshot_before_port_parse() {
        let dir = temp_dir("startup-error");
        let state_path = dir.join("state.json");
        let port_error = "not-a-port".parse::<u16>().unwrap_err().to_string();

        {
            let _guard = EnvGuard::set("DESKFORGE_NATIVE_STATE_FILE", &state_path);
            let err = start("not-a-port", "").unwrap_err();
            assert_ne!(err.to_string(), port_error);
        }

        fs::write(&state_path, "{not json").unwrap();
        {
            let _guard = EnvGuard::set("DESKFORGE_NATIVE_STATE_FILE", &state_path);
            let err = start("not-a-port", "").unwrap_err();
            assert_ne!(err.to_string(), port_error);
        }

        fs::write(&state_path, r#"["tb NaN"]"#).unwrap();
        {
            let _guard = EnvGuard::set("DESKFORGE_NATIVE_STATE_FILE", &state_path);
            let err = start("not-a-port", "").unwrap_err();
            assert_ne!(err.to_string(), port_error);
            assert!(err.to_string().contains("invalid native limit"));
        }

        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn relay_connection_limit_validation() {
        assert_eq!(parse_max_relay_connections("4096").unwrap(), 4096);
        for value in ["", "0", "1", "-1", "abc", "999999999999999999999999"] {
            assert!(parse_max_relay_connections(value).is_err());
        }
    }

    #[test]
    fn relay_permits_reserve_complete_pairs_without_blocking_partners() {
        let sessions = Arc::new(Semaphore::new(4));
        let mut peers = HashMap::new();
        let reserve = |_: ()| sessions.clone().try_acquire_many_owned(2).ok();

        for (uuid, token) in [("first", 1), ("second", 2)] {
            assert!(matches!(
                register_peer(&mut peers, uuid, (), token, reserve),
                PeerRegistration::Waiting(_)
            ));
        }
        assert_eq!(sessions.available_permits(), 0);
        assert!(matches!(
            register_peer(&mut peers, "unrelated", (), 3, reserve),
            PeerRegistration::Rejected
        ));
        assert_eq!(peers.len(), 2);

        // A matching partner must still be admitted when all session slots
        // are reserved. It arrives through the independent handshake budget.
        let first = match register_peer(&mut peers, "first", (), 4, reserve) {
            PeerRegistration::Paired(permit, ()) => permit,
            _ => panic!("matching partner must pair at capacity"),
        };
        unregister_peer(&mut peers, "first", 1);
        assert_eq!(sessions.available_permits(), 0);
        drop(first);
        assert_eq!(sessions.available_permits(), 2);
        unregister_peer(&mut peers, "second", 2);
        assert_eq!(sessions.available_permits(), 4);
    }

    #[tokio::test]
    async fn stalled_write_times_out_without_timing_out_healthy_progress() {
        // A deterministic, bounded in-memory transport: 32 bytes per read.
        // Each read occurs well inside the stall timeout, but the complete
        // transfer takes longer than the old absolute deadline.
        let deadline = Duration::from_millis(300);
        let (writer, mut reader) = tokio::io::duplex(32);
        let mut writer = with_write_stall_timeout(writer, deadline);
        let payload = vec![7u8; 320];
        let start = tokio::time::Instant::now();
        let (sent, received) = timeout(3000, async {
            tokio::join!(writer.write_all(&payload), async {
                let mut received = Vec::new();
                for _ in 0..10 {
                    tokio::time::sleep(Duration::from_millis(50)).await;
                    let mut chunk = [0; 32];
                    reader.read_exact(&mut chunk).await.unwrap();
                    received.extend_from_slice(&chunk);
                }
                received
            })
        })
        .await
        .unwrap();
        sent.unwrap();
        assert_eq!(received, payload);
        assert!(start.elapsed() > deadline);

        let (writer, _reader) = tokio::io::duplex(32);
        let mut writer = with_write_stall_timeout(writer, Duration::from_millis(20));
        let err = timeout(1000, writer.write_all(&[0; 64]))
            .await
            .unwrap()
            .unwrap_err();
        assert_eq!(err.kind(), std::io::ErrorKind::TimedOut);
    }

    #[tokio::test]
    async fn console_reply_write_times_out_for_stalled_client() {
        // A reply far larger than the socket buffers, with a client that never
        // reads: the handler must give up at the console deadline and close.
        let prefix = format!("console-stall-{}", uuid::Uuid::new_v4());
        {
            let mut usage = USAGE.write().await;
            for i in 0..60_000 {
                usage.insert(
                    format!("{prefix}-{i:06}-{}", "x".repeat(200)),
                    (1000, i, 1, 1),
                );
            }
        }
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let expected = check_cmd(b"usage", limiter.clone(), false).await.len();
        assert!(expected > 8 << 20);

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let socket = tokio::net::TcpSocket::new_v4().unwrap();
        socket.set_recv_buffer_size(4096).unwrap();
        let mut client = socket.connect(addr).await.unwrap();
        let (stream, peer_addr) = listener.accept().await.unwrap();
        let handshakes = Arc::new(Semaphore::new(1));
        let sessions = Arc::new(Semaphore::new(1));
        handle_connection(
            WsStream::Tcp(stream),
            peer_addr,
            &limiter,
            "",
            false,
            &handshakes,
            &sessions,
            &Default::default(),
            &Arc::new(Admission::new(AdmissionLimits::default())),
        )
        .await;
        client.write_all(b"usage").await.unwrap();
        // Do not read: let the write deadline expire.
        tokio::time::sleep(crate::common::CONSOLE_WRITE_STALL_TIMEOUT + Duration::from_secs(1))
            .await;

        let mut received = 0;
        let mut buf = [0u8; 64 << 10];
        let closed = timeout(5000, async {
            loop {
                match client.read(&mut buf).await {
                    Ok(0) | Err(_) => break,
                    Ok(n) => received += n,
                }
            }
        })
        .await;
        assert!(
            closed.is_ok(),
            "console connection did not close after the deadline"
        );
        assert!(
            received < expected,
            "console reply completed despite the stalled client: {received} >= {expected}"
        );
        USAGE.write().await.retain(|id, _| !id.starts_with(&prefix));
    }

    #[tokio::test]
    async fn relay_tcp_session_bound_replaces_registration_limit() {
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let mut client = TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let (server, addr) = listener.accept().await.unwrap();
        let mut stream = FramedStream::from(server, addr);
        stream.set_max_packet_length(MAX_RELAY_REQUEST_LEN);
        let mut frame = BytesMut::new();
        BytesCodec::new()
            .encode(Bytes::from(vec![0; MAX_RELAY_REQUEST_LEN]), &mut frame)
            .unwrap();
        // Drain concurrently with writing: the socket buffer can be smaller
        // than the message on some CI hosts.
        let (sent, received) = tokio::join!(client.write_all(&frame), stream.recv());
        sent.unwrap();
        assert_eq!(received.unwrap().unwrap().len(), MAX_RELAY_REQUEST_LEN);

        // The session bound is above the registration limit, but it is a real
        // cap: a frame larger than the request limit still passes...
        stream.set_max_packet_length(MAX_RELAY_SESSION_LEN);
        frame.clear();
        BytesCodec::new()
            .encode(Bytes::from(vec![0; MAX_RELAY_REQUEST_LEN + 1]), &mut frame)
            .unwrap();
        let (sent, received) = tokio::join!(client.write_all(&frame), stream.recv());
        sent.unwrap();
        assert_eq!(received.unwrap().unwrap().len(), MAX_RELAY_REQUEST_LEN + 1);

        // ...while a header above it is refused before the payload is read.
        let (header, len) = BytesCodec::encode_header(MAX_RELAY_SESSION_LEN + 1).unwrap();
        client.write_all(&header[..len]).await.unwrap();
        assert!(timeout(1000, stream.recv())
            .await
            .unwrap()
            .unwrap()
            .is_err());
    }

    #[tokio::test]
    async fn relay_pair_rejects_oversized_framed_header() {
        use hbb_common::bytes_codec::BytesCodec;

        let slots = Arc::new(Semaphore::new(2));
        let handshakes = Arc::new(Semaphore::new(2));
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let uuid = uuid::Uuid::new_v4().to_string();
        // Both legs need a live HBBS grant for this uuid; issue it through the
        // real relay command path, as HBBS would before forwarding.
        grant(&uuid, [0u8; 16], 0).await;
        let mut request = RendezvousMessage::new();
        request.set_request_relay(RequestRelay {
            uuid: uuid.clone(),
            ..Default::default()
        });

        // First leg waits for its partner.
        let mut tcp = FramedStream::from(TcpStream::connect(addr).await.unwrap(), addr);
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let first = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter.clone(),
            false,
            handshake(&handshakes),
            slots.clone(),
            Default::default(),
            Arc::new(Admission::new(AdmissionLimits::default())),
            admission_ip(),
        ));
        tcp.send(&request).await.unwrap();
        timeout(5000, async {
            while !PEERS.lock().await.contains_key(&uuid) {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();

        // Second leg is a WebSocket, so the pair stays framed: raw forwarding
        // applies only when both legs are plain TCP.
        let ws = TcpStream::connect(addr).await.unwrap();
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let second = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter,
            true,
            handshake(&handshakes),
            slots.clone(),
            Default::default(),
            Arc::new(Admission::new(AdmissionLimits::default())),
            admission_ip(),
        ));
        let (mut ws, _) = tokio_tungstenite::client_async("ws://localhost/", ws)
            .await
            .unwrap();
        ws.send(tungstenite::Message::Binary(
            request.write_to_bytes().unwrap().into(),
        ))
        .await
        .unwrap();
        timeout(5000, async {
            while PEERS.lock().await.contains_key(&uuid) {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();

        // Declare a frame above the session bound without sending its payload.
        let (header, len) = BytesCodec::encode_header(MAX_RELAY_SESSION_LEN + 1).unwrap();
        tcp.get_mut().write_all(&header[..len]).await.unwrap();

        // The framed leg refuses the header and tears the pair down instead of
        // waiting for the payload; nothing reaches the WebSocket peer.
        let closed = timeout(5000, async {
            loop {
                match ws.next().await {
                    Some(Ok(tungstenite::Message::Binary(_))) => {
                        panic!("oversized frame was forwarded")
                    }
                    Some(Ok(_)) => {}
                    Some(Err(_)) | None => break,
                }
            }
        })
        .await;
        assert!(
            closed.is_ok(),
            "relay pair stayed open after an oversized frame header"
        );
        timeout(5000, first).await.unwrap().unwrap().unwrap();
        timeout(5000, second).await.unwrap().unwrap().unwrap();
        assert_eq!(slots.available_permits(), 2);
    }

    #[tokio::test]
    async fn relay_pairs_preserve_mixed_session_payloads_and_release_slots() {
        let slots = Arc::new(Semaphore::new(2));
        let handshakes = Arc::new(Semaphore::new(2));
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let tcp = TcpStream::connect(addr).await.unwrap();
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let first = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter.clone(),
            false,
            handshake(&handshakes),
            slots.clone(),
            Default::default(),
            Arc::new(Admission::new(AdmissionLimits::default())),
            admission_ip(),
        ));
        let mut tcp = FramedStream::from(tcp, addr);
        let mut request = RendezvousMessage::new();
        let uuid = uuid::Uuid::new_v4().to_string();
        request.set_request_relay(RequestRelay {
            uuid: uuid.clone(),
            ..Default::default()
        });
        // Every relay pair needs a live HBBS grant.
        assert_eq!(grant(&uuid, [0xab; 16], 1).await, "OK");
        tcp.send(&request).await.unwrap();
        timeout(5000, async {
            while !PEERS.lock().await.contains_key(&uuid) {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        assert_eq!(slots.available_permits(), 0);

        // A new unrelated UUID must be rejected, but the matching second
        // connection below must still enter with the full session budget.
        let mut unrelated = FramedStream::from(TcpStream::connect(addr).await.unwrap(), addr);
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let rejected = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter.clone(),
            false,
            handshake(&handshakes),
            slots.clone(),
            Default::default(),
            Arc::new(Admission::new(AdmissionLimits::default())),
            admission_ip(),
        ));
        let mut unrelated_request = RendezvousMessage::new();
        unrelated_request.set_request_relay(RequestRelay {
            uuid: uuid::Uuid::new_v4().to_string(),
            ..Default::default()
        });
        unrelated.send(&unrelated_request).await.unwrap();
        timeout(5000, rejected).await.unwrap().unwrap().unwrap();
        assert!(!matches!(
            timeout(5000, unrelated.next()).await.unwrap(),
            Some(Ok(_))
        ));
        assert_eq!(slots.available_permits(), 0);

        let ws = TcpStream::connect(addr).await.unwrap();
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let second = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter,
            true,
            handshake(&handshakes),
            slots.clone(),
            Default::default(),
            Arc::new(Admission::new(AdmissionLimits::default())),
            admission_ip(),
        ));
        let (mut ws, _) = tokio_tungstenite::client_async("ws://localhost/", ws)
            .await
            .unwrap();
        ws.send(tungstenite::Message::Binary(
            request.write_to_bytes().unwrap().into(),
        ))
        .await
        .unwrap();

        // Active mixed sessions must still accept framed data larger than
        // the initial relay request, in both directions.
        let payload = vec![7u8; MAX_RELAY_REQUEST_LEN + 1];
        tcp.send_bytes(Bytes::copy_from_slice(&payload))
            .await
            .unwrap();
        let message = timeout(5000, ws.next()).await.unwrap().unwrap().unwrap();
        assert_eq!(message.into_data().as_ref(), payload.as_slice());
        assert_eq!(slots.available_permits(), 0);
        ws.send(tungstenite::Message::Binary(payload.clone().into()))
            .await
            .unwrap();
        let bytes = tcp.next_timeout(5000).await.unwrap().unwrap();
        assert_eq!(bytes.as_ref(), payload.as_slice());

        drop(tcp);
        drop(ws);
        timeout(5000, async {
            while slots.available_permits() != 2 {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        assert!(!PEERS.lock().await.contains_key(&uuid));
        // Pairing wakes the first task instead of leaving it asleep for 30 s.
        timeout(5000, first).await.unwrap().unwrap().unwrap();
        timeout(5000, second).await.unwrap().unwrap().unwrap();
        assert_eq!(handshakes.available_permits(), 2);
    }

    #[tokio::test]
    async fn relay_native_raw_tcp_preserves_pipelined_bytes_and_pair_lifetime() {
        let sessions = Arc::new(Semaphore::new(2));
        let handshakes = Arc::new(Semaphore::new(2));
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let mut request = RendezvousMessage::new();
        let uuid = uuid::Uuid::new_v4().to_string();
        request.set_request_relay(RequestRelay {
            uuid: uuid.clone(),
            ..Default::default()
        });
        // Every relay pair needs a live HBBS grant.
        assert_eq!(grant(&uuid, [0xab; 16], 1).await, "OK");
        let mut first = FramedStream::from(TcpStream::connect(addr).await.unwrap(), addr);
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let first_task = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter.clone(),
            false,
            handshake(&handshakes),
            sessions.clone(),
            Default::default(),
            Arc::new(Admission::new(AdmissionLimits::default())),
            admission_ip(),
        ));
        first.send(&request).await.unwrap();
        first.set_raw();
        first
            .send_bytes(Bytes::from_static(b"pipelined"))
            .await
            .unwrap();

        let mut second = FramedStream::from(TcpStream::connect(addr).await.unwrap(), addr);
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let second_task = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter,
            false,
            handshake(&handshakes),
            sessions.clone(),
            Default::default(),
            Arc::new(Admission::new(AdmissionLimits::default())),
            admission_ip(),
        ));
        second.send(&request).await.unwrap();
        second.set_raw();
        let mut received = Vec::new();
        while received.len() < 9 {
            received.extend_from_slice(&second.next_timeout(5000).await.unwrap().unwrap());
        }
        assert_eq!(received, b"pipelined");
        second
            .send_bytes(Bytes::from_static(b"response"))
            .await
            .unwrap();
        received.clear();
        while received.len() < 8 {
            received.extend_from_slice(&first.next_timeout(5000).await.unwrap().unwrap());
        }
        assert_eq!(received, b"response");
        assert_eq!(sessions.available_permits(), 0);
        drop(first);
        drop(second);
        timeout(5000, first_task).await.unwrap().unwrap().unwrap();
        timeout(5000, second_task).await.unwrap().unwrap().unwrap();
        assert_eq!(sessions.available_permits(), 2);
        assert_eq!(handshakes.available_permits(), 2);
    }

    #[tokio::test]
    async fn relay_stalled_socket_exits_without_retrying_partial_frame() {
        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (client, source) = tokio::io::duplex(1024);
        let (destination, mut receiver) = tokio::io::duplex(32);
        let stream = FramedStream::from(source, addr);
        let peer: Box<dyn StreamTrait> = Box::new(FramedStream::from(
            with_write_stall_timeout(destination, Duration::from_millis(100)),
            addr,
        ));
        let mut client = FramedStream::from(client, addr);
        let task = tokio::spawn(async move {
            relay(
                addr,
                stream,
                peer,
                false,
                Limiter::new(1024. * 1024. * 1024.),
                uuid::Uuid::new_v4().to_string(),
            )
            .await
        });
        client.send_bytes(Bytes::from(vec![7; 128])).await.unwrap();
        // Confirm that the write has started, then stop draining its bounded
        // destination. The actual relay loop must close on a write stall.
        let mut prefix = [0; 1];
        timeout(1000, receiver.read_exact(&mut prefix))
            .await
            .unwrap()
            .unwrap();
        let err = timeout(2000, task).await.unwrap().unwrap().unwrap_err();
        assert_eq!(
            err.downcast_ref::<Error>().unwrap().kind(),
            std::io::ErrorKind::TimedOut
        );
    }

    #[tokio::test]
    async fn relay_reverse_direction_progresses_before_forward_drain() {
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (client, source) = tokio::io::duplex(1024);
        let (destination, mut receiver) = tokio::io::duplex(32);
        let stream = FramedStream::from(source, addr);
        let peer: Box<dyn StreamTrait> = Box::new(FramedStream::from(
            with_write_stall_timeout(destination, Duration::from_secs(2)),
            addr,
        ));
        let mut client = FramedStream::from(client, addr);
        let task = tokio::spawn(async move {
            relay(
                addr,
                stream,
                peer,
                false,
                Limiter::new(1024. * 1024. * 1024.),
                uuid::Uuid::new_v4().to_string(),
            )
            .await
        });
        let payload = Bytes::from(vec![7; 128]);
        let mut expected = BytesMut::new();
        BytesCodec::new()
            .encode(payload.clone(), &mut expected)
            .unwrap();
        client.send_bytes(payload).await.unwrap();
        let mut forward = vec![0; expected.len()];
        timeout(1000, receiver.read_exact(&mut forward[..1]))
            .await
            .unwrap()
            .unwrap();

        // Send reverse input while the forward frame is blocked. Require the
        // reverse payload before releasing any more forward buffer space.
        let reverse = Bytes::from_static(b"input");
        let mut reverse_frame = BytesMut::new();
        BytesCodec::new()
            .encode(reverse.clone(), &mut reverse_frame)
            .unwrap();
        let start = tokio::time::Instant::now();
        receiver.write_all(&reverse_frame).await.unwrap();
        let received = client.next_timeout(1000).await.unwrap().unwrap();
        assert_eq!(received.as_ref(), reverse.as_ref());
        writeln!(
            std::io::stderr(),
            "relay reverse latency before forward drain: {:?}",
            start.elapsed()
        )
        .unwrap();
        timeout(5000, receiver.read_exact(&mut forward[1..]))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(forward.as_slice(), expected.as_ref());
        drop(client);
        drop(receiver);
        timeout(5000, task).await.unwrap().unwrap().unwrap();
    }

    #[tokio::test]
    async fn relay_finishes_accepted_write_after_reverse_eof() {
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        for (raw, stall) in [(false, false), (false, true), (true, false), (true, true)] {
            let (client, source) = tokio::io::duplex(1024);
            let (destination, mut receiver) = tokio::io::duplex(32);
            let mut client = FramedStream::from(client, addr);
            let mut codec = BytesCodec::new();
            if raw {
                client.set_raw();
                codec.set_raw();
            }
            let mut task = tokio::spawn(relay(
                addr,
                FramedStream::from(source, addr),
                Box::new(FramedStream::from(
                    with_write_stall_timeout(destination, Duration::from_secs(2)),
                    addr,
                )),
                raw,
                Limiter::new(1024. * 1024. * 1024.),
                uuid::Uuid::new_v4().to_string(),
            ));
            let payload = Bytes::from(vec![7; 128]);
            let mut expected = BytesMut::new();
            codec.encode(payload.clone(), &mut expected).unwrap();
            client.send_bytes(payload).await.unwrap();
            let mut received = vec![0; 1];
            timeout(1000, receiver.read_exact(&mut received))
                .await
                .unwrap()
                .unwrap();
            // The first write is blocked; subsequent bytes have not been accepted.
            client
                .send_bytes(Bytes::from_static(b"not yet accepted"))
                .await
                .unwrap();
            receiver.shutdown().await.unwrap();
            assert!(timeout(100, &mut task).await.is_err());
            if stall {
                let err = timeout(3000, task).await.unwrap().unwrap().unwrap_err();
                assert_eq!(
                    err.downcast_ref::<Error>().unwrap().kind(),
                    std::io::ErrorKind::TimedOut
                );
            } else {
                timeout(3000, receiver.read_to_end(&mut received))
                    .await
                    .unwrap()
                    .unwrap();
                assert_eq!(received.as_slice(), expected.as_ref());
                timeout(1000, task).await.unwrap().unwrap().unwrap();
            }
        }
    }

    #[tokio::test]
    async fn relay_finishes_shared_reservation_after_reverse_eof() {
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        for raw in [false, true] {
            let (client, source) = tokio::io::duplex(1024);
            let (destination, mut receiver) = tokio::io::duplex(1024);
            let mut client = FramedStream::from(client, addr);
            let mut codec = BytesCodec::new();
            if raw {
                client.set_raw();
                codec.set_raw();
            }
            let limiter = Limiter::new(2048.);
            let mut task = tokio::spawn(relay(
                addr,
                FramedStream::from(source, addr),
                Box::new(FramedStream::from(destination, addr)),
                raw,
                limiter.clone(),
                uuid::Uuid::new_v4().to_string(),
            ));
            let payload = Bytes::from(vec![7; 512]);
            let mut expected = BytesMut::new();
            codec.encode(payload.clone(), &mut expected).unwrap();
            client.send_bytes(payload.clone()).await.unwrap();
            timeout(1000, async {
                while limiter.total_bytes_consumed() != payload.len() * 8 {
                    tokio::task::yield_now().await;
                }
            })
            .await
            .unwrap();
            receiver.shutdown().await.unwrap();
            assert!(timeout(100, &mut task).await.is_err());
            let mut received = Vec::new();
            timeout(5000, receiver.read_to_end(&mut received))
                .await
                .unwrap()
                .unwrap();
            assert_eq!(received.as_slice(), expected.as_ref());
            timeout(1000, task).await.unwrap().unwrap().unwrap();
            assert_eq!(limiter.total_bytes_consumed(), payload.len() * 8);
        }
    }

    #[tokio::test]
    async fn relay_both_directions_charge_one_shared_limiter() {
        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (a, left) = tokio::io::duplex(1024);
        let (b, right) = tokio::io::duplex(1024);
        let mut a = FramedStream::from(a, addr);
        let mut b = FramedStream::from(b, addr);
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let task = tokio::spawn(relay(
            addr,
            FramedStream::from(left, addr),
            Box::new(FramedStream::from(right, addr)),
            false,
            limiter.clone(),
            uuid::Uuid::new_v4().to_string(),
        ));
        let x = Bytes::from_static(b"left");
        let y = Bytes::from_static(b"right");
        let (sent_a, sent_b) = tokio::join!(a.send_bytes(x.clone()), b.send_bytes(y.clone()));
        sent_a.unwrap();
        sent_b.unwrap();
        assert_eq!(
            a.next_timeout(1000).await.unwrap().unwrap().as_ref(),
            y.as_ref()
        );
        assert_eq!(
            b.next_timeout(1000).await.unwrap().unwrap().as_ref(),
            x.as_ref()
        );
        assert_eq!(limiter.total_bytes_consumed(), (x.len() + y.len()) * 8);
        drop(a);
        drop(b);
        timeout(5000, task).await.unwrap().unwrap().unwrap();
    }

    #[tokio::test]
    async fn relay_cancel_during_limiter_wait_refunds_debit() {
        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (client, source) = tokio::io::duplex(1024);
        let (destination, _receiver) = tokio::io::duplex(1024);
        let mut client = FramedStream::from(client, addr);
        // 2048 bit/s: the chunk is debited synchronously, then sleeps for seconds.
        let limiter = Limiter::new(2048.);
        let task = tokio::spawn(relay(
            addr,
            FramedStream::from(source, addr),
            Box::new(FramedStream::from(destination, addr)),
            false,
            limiter.clone(),
            uuid::Uuid::new_v4().to_string(),
        ));
        let payload = Bytes::from(vec![7; 512]);
        client.send_bytes(payload.clone()).await.unwrap();
        let bits = payload.len() * 8;
        timeout(1000, async {
            while limiter.total_bytes_consumed() != bits {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        task.abort();
        assert!(task.await.unwrap_err().is_cancelled());
        timeout(1000, async {
            while limiter.total_bytes_consumed() != 0 {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        // unconsume saturates, so this only proves at least one refund; the
        // exactly-once case is discriminated in limiter_refund_is_exactly_once.
        for _ in 0..10 {
            tokio::task::yield_now().await;
        }
        assert_eq!(limiter.total_bytes_consumed(), 0);
    }

    #[tokio::test]
    async fn relay_cancel_after_send_commit_does_not_refund() {
        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (client, source) = tokio::io::duplex(1024);
        let (destination, mut receiver) = tokio::io::duplex(32);
        let mut client = FramedStream::from(client, addr);
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let task = tokio::spawn(relay(
            addr,
            FramedStream::from(source, addr),
            Box::new(FramedStream::from(destination, addr)),
            false,
            limiter.clone(),
            uuid::Uuid::new_v4().to_string(),
        ));
        let payload = Bytes::from(vec![9; 128]);
        client.send_bytes(payload.clone()).await.unwrap();
        let mut prefix = [0; 1];
        timeout(1000, receiver.read_exact(&mut prefix))
            .await
            .unwrap()
            .unwrap();
        // The chunk was committed before the blocked send: bytes may already be
        // on the wire, so the debit must never be refunded after cancellation.
        let bits = payload.len() * 8;
        assert_eq!(limiter.total_bytes_consumed(), bits);
        task.abort();
        assert!(task.await.unwrap_err().is_cancelled());
        for _ in 0..10 {
            tokio::task::yield_now().await;
        }
        assert_eq!(limiter.total_bytes_consumed(), bits);
    }

    #[tokio::test]
    async fn limiter_refund_shortens_only_new_waits() {
        // 4000 units/s with the default 100 ms refill: the first 1600-bit
        // debit waits about 0.4 s.
        let limiter = Limiter::new(4000.);
        let bits = 1600;
        let start = tokio::time::Instant::now();
        let waiting = tokio::spawn({
            let limiter = limiter.clone();
            async move {
                limiter.consume(bits).await;
                start.elapsed()
            }
        });
        while limiter.total_bytes_consumed() != bits {
            tokio::task::yield_now().await;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;

        let with_reservation;
        {
            // A cancelled forward refunds its debit through the guard.
            let mut reservation = LimiterReservation::new();
            let wait = reservation.consume(&limiter, bits);
            tokio::pin!(wait);
            assert!(timeout(20, &mut wait).await.is_err());
            // A consumer arriving while the debit is still reserved waits for it.
            with_reservation = limiter.consume_duration(bits);
            limiter.unconsume(bits);
        }
        // One arriving after the refund does not.
        let after_refund = limiter.consume_duration(bits);
        limiter.unconsume(bits);
        assert!(after_refund + Duration::from_millis(150) <= with_reservation);
        // The refund never shortens an already scheduled sleep: the waiting
        // task's delay was fixed at ~400 ms, and only a recalculated sleep
        // could bring it near zero. Timers never complete early, so 350 ms
        // keeps a margin while still discriminating.
        let waited = timeout(1000, waiting).await.unwrap().unwrap();
        assert!(waited >= Duration::from_millis(350));
        assert_eq!(limiter.total_bytes_consumed(), bits);
    }

    #[tokio::test]
    async fn limiter_refund_is_exactly_once() {
        // 4000 units/s: capacity is 400 units, so one 400-unit refund fits in
        // the bucket while a second one would remain visible as surplus.
        let limiter = Limiter::new(4000.);
        // Drain the bucket so exactly one refund restores zero credit.
        limiter.consume_duration(400);

        {
            let mut reservation = LimiterReservation::new();
            let wait = reservation.consume(&limiter, 400);
            tokio::pin!(wait);
            assert!(timeout(1, &mut wait).await.is_err());
        }
        // After exactly one refund a 399-unit debit still has to wait...
        let waited = limiter.consume_duration(399);
        limiter.unconsume(399);
        assert!(waited > Duration::ZERO);
        assert_eq!(limiter.total_bytes_consumed(), 400);

        // ...while a second refund (which the guard must never make) leaves
        // surplus credit and makes the same debit free.
        limiter.unconsume(400);
        assert_eq!(limiter.consume_duration(399), Duration::ZERO);
        limiter.unconsume(399);
    }

    #[tokio::test]
    async fn limiter_reservation_refunds_every_debit() {
        // The restricted and normal branches share one guard, so a dropped
        // reservation must refund both of its entries.
        let fast = Limiter::new(1024. * 1024. * 1024.);
        let slow = Limiter::new(2048.);
        let bits = 512;
        {
            let mut reservation = LimiterReservation::new();
            let wait = async {
                reservation.consume(&fast, bits).await;
                reservation.consume(&slow, bits).await;
            };
            tokio::pin!(wait);
            // The fast debit completes, the slow one stays reserved.
            assert!(timeout(1, &mut wait).await.is_err());
        }
        assert_eq!(fast.total_bytes_consumed(), 0);
        assert_eq!(slow.total_bytes_consumed(), 0);
    }

    #[tokio::test]
    async fn mixed_tcp_sink_gathers_original_payload_across_partial_writes() {
        use std::{
            io::{ErrorKind, IoSlice},
            task::{Context, Poll},
        };
        use tokio::io::ReadBuf;

        struct Probe {
            payload: Bytes,
            written: usize,
            failure: Option<(usize, ErrorKind)>,
            flushed: Arc<AtomicBool>,
        }

        impl AsyncRead for Probe {
            fn poll_read(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &mut ReadBuf<'_>,
            ) -> Poll<std::io::Result<()>> {
                Poll::Pending
            }
        }

        impl AsyncWrite for Probe {
            fn poll_write(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &[u8],
            ) -> Poll<std::io::Result<usize>> {
                panic!("unexpected scalar write")
            }

            fn is_write_vectored(&self) -> bool {
                true
            }

            fn poll_write_vectored(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                bufs: &[IoSlice<'_>],
            ) -> Poll<std::io::Result<usize>> {
                let this = self.get_mut();
                let header = [1u8, 1];
                let payload_offset = this.written.saturating_sub(header.len());
                if this.written < header.len() {
                    assert_eq!(bufs.len(), 2);
                    assert_eq!(&*bufs[0], &header[this.written..]);
                } else {
                    assert_eq!(bufs.len(), 1);
                }
                let actual = &*bufs[bufs.len() - 1];
                let expected = &this.payload[payload_offset..];
                assert_eq!(actual.as_ptr(), expected.as_ptr());
                assert_eq!(actual, expected);
                if let Some((offset, kind)) = this.failure {
                    if this.written >= offset {
                        return match kind {
                            ErrorKind::TimedOut => Poll::Pending,
                            ErrorKind::WriteZero => Poll::Ready(Ok(0)),
                            _ => Poll::Ready(Err(Error::from(kind))),
                        };
                    }
                }
                let n = if this.written == 0 {
                    1
                } else {
                    (header.len() + this.payload.len() - this.written).min(5)
                };
                this.written += n;
                Poll::Ready(Ok(n))
            }

            fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<std::io::Result<()>> {
                assert_eq!(self.written, self.payload.len() + 2);
                if let Some((offset, kind)) = self.failure {
                    assert_eq!(offset, self.written);
                    return Poll::Ready(Err(Error::from(kind)));
                }
                self.flushed.store(true, Ordering::Relaxed);
                Poll::Ready(Ok(()))
            }

            fn poll_shutdown(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
            ) -> Poll<std::io::Result<()>> {
                Poll::Ready(Ok(()))
            }
        }

        let addr = "192.0.2.1:12345".parse().unwrap();
        for failure in [
            None,
            Some((1, ErrorKind::WriteZero)),
            Some((6, ErrorKind::BrokenPipe)),
            Some((6, ErrorKind::Interrupted)),
            Some((6, ErrorKind::TimedOut)),
            Some((66, ErrorKind::BrokenPipe)),
        ] {
            let payload = Bytes::from(vec![7; 64]);
            let flushed = Arc::new(AtomicBool::new(false));
            let transport = with_write_stall_timeout(
                Probe {
                    payload: payload.clone(),
                    written: 0,
                    failure,
                    flushed: flushed.clone(),
                },
                Duration::from_millis(50),
            );
            let (_, mut sink) = Box::new(FramedStream::from(transport, addr)).into_halves(false);
            let result = timeout(2000, sink.send(payload)).await.unwrap();
            if let Some((_, kind)) = failure {
                assert_eq!(
                    result.unwrap_err().downcast_ref::<Error>().unwrap().kind(),
                    kind
                );
                assert!(!flushed.load(Ordering::Relaxed));
            } else {
                result.unwrap();
                assert!(flushed.load(Ordering::Relaxed));
            }
        }
    }

    #[tokio::test]
    async fn mixed_tcp_split_preserves_read_ahead_and_pending_output() {
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        for pending in [false, true] {
            let mut client = TcpStream::connect(addr).await.unwrap();
            let (socket, peer_addr) = listener.accept().await.unwrap();
            let mut framed = FramedStream::from(
                with_write_stall_timeout(socket, RELAY_WRITE_STALL_TIMEOUT),
                peer_addr,
            );
            let payload = Bytes::from_static(b"read-ahead");
            BytesCodec::new()
                .encode(payload.clone(), framed.read_buffer_mut())
                .unwrap();
            let first = Bytes::from_static(b"pending");
            let second = Bytes::from(vec![9; 16384]);
            let mut expected = BytesMut::new();
            if pending {
                BytesCodec::new()
                    .encode(first.clone(), &mut expected)
                    .unwrap();
                framed.write_buffer_mut().extend_from_slice(&expected);
            }
            BytesCodec::new()
                .encode(second.clone(), &mut expected)
                .unwrap();
            // Construct a readable Framed state with deterministic buffered input.
            framed.0 = hbb_common::tokio_util::codec::Framed::from_parts(framed.0.into_parts());
            let (mut reader, mut writer) = Box::new(framed).into_halves(false);
            assert_eq!(
                timeout(1000, reader.next())
                    .await
                    .unwrap()
                    .unwrap()
                    .unwrap(),
                payload
            );
            let mut received = vec![0; expected.len()];
            let (sent, read) = tokio::join!(
                writer.send(second),
                timeout(1000, client.read_exact(&mut received))
            );
            sent.unwrap();
            read.unwrap().unwrap();
            assert_eq!(received.as_slice(), expected.as_ref());
        }
    }

    #[tokio::test]
    async fn relay_raw_sink_writes_original_bytes_and_propagates_errors() {
        use std::{
            io,
            task::{Context, Poll},
        };
        use tokio::io::ReadBuf;

        struct Probe {
            expected: Bytes,
            offset: usize,
            error: Option<std::io::ErrorKind>,
            flushed: Arc<AtomicBool>,
        }

        impl AsyncRead for Probe {
            fn poll_read(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &mut ReadBuf<'_>,
            ) -> Poll<std::io::Result<()>> {
                Poll::Pending
            }
        }

        impl AsyncWrite for Probe {
            fn poll_write(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                buf: &[u8],
            ) -> Poll<std::io::Result<usize>> {
                let this = self.get_mut();
                let remaining = &this.expected[this.offset..];
                assert_eq!(buf, remaining);
                assert_eq!(buf.as_ptr(), remaining.as_ptr());
                if this.offset != 0 {
                    if let Some(kind) = this.error.take() {
                        return Poll::Ready(if kind == std::io::ErrorKind::WriteZero {
                            Ok(0)
                        } else {
                            Err(Error::from(kind))
                        });
                    }
                }
                let n = buf.len().min(3);
                this.offset += n;
                Poll::Ready(Ok(n))
            }

            fn poll_write_vectored(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &[std::io::IoSlice<'_>],
            ) -> Poll<io::Result<usize>> {
                panic!("raw payload must retain scalar writes");
            }

            fn is_write_vectored(&self) -> bool {
                true
            }

            fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
                assert_eq!(self.offset, self.expected.len());
                self.flushed.store(true, Ordering::Relaxed);
                Poll::Ready(Ok(()))
            }

            fn poll_shutdown(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
                Poll::Ready(Ok(()))
            }
        }

        let addr = "192.0.2.1:12345".parse().unwrap();
        let payload = BytesMut::from(&b"opaque relay payload"[..]).freeze();
        for error in [
            None,
            Some(std::io::ErrorKind::WriteZero),
            Some(std::io::ErrorKind::BrokenPipe),
            Some(std::io::ErrorKind::Interrupted),
        ] {
            let flushed = Arc::new(AtomicBool::new(false));
            let stream = FramedStream::from(
                Probe {
                    expected: payload.clone(),
                    offset: 0,
                    error,
                    flushed: flushed.clone(),
                },
                addr,
            );
            let (_read, mut write) = Box::new(stream).into_halves(true);
            let result = write.send(payload.clone()).await;
            if let Some(kind) = error {
                let err = result.unwrap_err();
                assert_eq!(err.downcast_ref::<Error>().unwrap().kind(), kind);
                assert!(!flushed.load(Ordering::Relaxed));
            } else {
                result.unwrap();
                assert!(flushed.load(Ordering::Relaxed));
            }
        }
    }

    #[tokio::test]
    async fn relay_raw_transition_keeps_read_ahead_and_pending_output() {
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let addr = "192.0.2.1:12345".parse().unwrap();
        let (socket, mut remote) = tokio::io::duplex(128);
        let mut tcp = FramedStream::from(socket, addr);
        let mut wire = BytesMut::new();
        BytesCodec::new()
            .encode(Bytes::from_static(b"request"), &mut wire)
            .unwrap();
        wire.extend_from_slice(b"ahead");
        remote.write_all(&wire).await.unwrap();
        assert_eq!(tcp.recv().await.unwrap().unwrap().as_ref(), b"request");
        assert_eq!(tcp.read_buffer().as_ref(), b"ahead");
        let (mut read, _write) = Box::new(tcp).into_halves(true);
        assert_eq!(
            timeout(1000, read.next())
                .await
                .unwrap()
                .unwrap()
                .unwrap()
                .as_ref(),
            b"ahead"
        );
        remote.write_all(b"next").await.unwrap();
        assert_eq!(
            timeout(1000, read.next())
                .await
                .unwrap()
                .unwrap()
                .unwrap()
                .as_ref(),
            b"next"
        );
        remote.shutdown().await.unwrap();
        assert!(timeout(1000, read.next()).await.unwrap().is_none());

        let (socket, mut remote) = tokio::io::duplex(128);
        let mut tcp = FramedStream::from(socket, addr);
        tcp.write_buffer_mut().extend_from_slice(b"pending ");
        let (_read, mut write) = Box::new(tcp).into_halves(true);
        write.send(Bytes::from_static(b"next")).await.unwrap();
        let mut received = [0; 12];
        remote.read_exact(&mut received).await.unwrap();
        assert_eq!(&received, b"pending next");
    }

    #[tokio::test]
    async fn relay_raw_stall_preserves_reverse_progress_and_accounting() {
        let addr = "192.0.2.1:12345".parse().unwrap();
        let (mut client, source) = tokio::io::duplex(1024);
        let (destination, mut receiver) = tokio::io::duplex(32);
        let stream = FramedStream::from(source, addr);
        let peer = FramedStream::from(
            with_write_stall_timeout(destination, Duration::from_secs(2)),
            addr,
        );
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let task = tokio::spawn(relay(
            addr,
            stream,
            Box::new(peer),
            true,
            limiter.clone(),
            uuid::Uuid::new_v4().to_string(),
        ));
        let payload = [7; 128];
        client.write_all(&payload).await.unwrap();
        let mut prefix = [0; 1];
        timeout(1000, receiver.read_exact(&mut prefix))
            .await
            .unwrap()
            .unwrap();

        receiver.write_all(b"input").await.unwrap();
        let mut reverse = [0; 5];
        timeout(1000, client.read_exact(&mut reverse))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&reverse, b"input");
        assert_eq!(
            limiter.total_bytes_consumed(),
            (payload.len() + reverse.len()) * 8
        );

        let err = timeout(5000, task).await.unwrap().unwrap().unwrap_err();
        assert_eq!(
            err.downcast_ref::<Error>().unwrap().kind(),
            std::io::ErrorKind::TimedOut
        );
        let mut received = prefix.to_vec();
        timeout(1000, receiver.read_to_end(&mut received))
            .await
            .unwrap()
            .unwrap();
        assert!(received.len() < payload.len());
        assert_eq!(received.as_slice(), &payload[..received.len()]);
    }

    #[tokio::test]
    async fn relay_raw_sink_drop_does_not_retry_partial_write() {
        let addr = "192.0.2.1:12345".parse().unwrap();
        let (destination, mut receiver) = tokio::io::duplex(32);
        let stream = FramedStream::from(destination, addr);
        let (reader, mut writer) = Box::new(stream).into_halves(true);
        let payload = Bytes::from(vec![9; 128]);
        let mut prefix = [0; 1];
        {
            let send = writer.send(payload.clone());
            tokio::pin!(send);
            tokio::select! {
                result = &mut send => panic!("write must remain pending: {result:?}"),
                result = timeout(1000, receiver.read_exact(&mut prefix)) => {
                    result.unwrap().unwrap();
                }
            }
        }
        // Aborting a transport drops its in-flight write, regardless of the
        // session-level decision about when normal EOF should end a pair.
        drop(writer);
        drop(reader);
        let mut received = prefix.to_vec();
        timeout(1000, receiver.read_to_end(&mut received))
            .await
            .unwrap()
            .unwrap();
        assert!(received.len() < payload.len());
        assert_eq!(received.as_slice(), &payload[..received.len()]);
    }

    #[tokio::test]
    async fn relay_native_raw_preserves_encrypted_client_frames() {
        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (left_client, left_server) = tokio::io::duplex(8192);
        let (right_client, right_server) = tokio::io::duplex(8192);
        let left = FramedStream::from(left_server, addr);
        let right = FramedStream::from(right_server, addr);
        let task = tokio::spawn(relay(
            addr,
            left,
            Box::new(right),
            true,
            Limiter::new(1024. * 1024. * 1024.),
            uuid::Uuid::new_v4().to_string(),
        ));
        // Native clients retain peer framing and end-to-end encryption while
        // HBBR forwards the opaque raw byte stream.
        let mut a = FramedStream::from(left_client, addr);
        let mut b = FramedStream::from(right_client, addr);
        let key = libsodium_rs::crypto_secretbox::Key::generate();
        a.set_key(key.clone());
        b.set_key(key);
        for index in 0..8u8 {
            let x = vec![index; 1024];
            let y = vec![index + 10; 2048];
            let (sent_a, sent_b) = tokio::join!(a.send_raw(x.clone()), b.send_raw(y.clone()));
            sent_a.unwrap();
            sent_b.unwrap();
            assert_eq!(
                a.next_timeout(1000).await.unwrap().unwrap().as_ref(),
                y.as_slice()
            );
            assert_eq!(
                b.next_timeout(1000).await.unwrap().unwrap().as_ref(),
                x.as_slice()
            );
        }
        drop(a);
        drop(b);
        timeout(5000, task).await.unwrap().unwrap().unwrap();
    }

    #[tokio::test]
    async fn relay_websocket_halves_preserve_fragments_and_control_frames() {
        use tungstenite::protocol::{
            frame::{
                coding::{Data, OpCode},
                Frame,
            },
            Role,
        };

        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (left_client, left_server) = tokio::io::duplex(8192);
        let (right_client, right_server) = tokio::io::duplex(8192);
        let left =
            tokio_tungstenite::WebSocketStream::from_raw_socket(left_server, Role::Server, None)
                .await;
        let right =
            tokio_tungstenite::WebSocketStream::from_raw_socket(right_server, Role::Server, None)
                .await;
        let mut a =
            tokio_tungstenite::WebSocketStream::from_raw_socket(left_client, Role::Client, None)
                .await;
        let mut b =
            tokio_tungstenite::WebSocketStream::from_raw_socket(right_client, Role::Client, None)
                .await;
        let task = tokio::spawn(relay(
            addr,
            left,
            Box::new(right),
            false,
            Limiter::new(1024. * 1024. * 1024.),
            uuid::Uuid::new_v4().to_string(),
        ));
        let x = Bytes::from_static(b"first");
        let y = Bytes::from_static(b"second");
        a.send(tungstenite::Message::Frame(Frame::message(
            x.clone(),
            OpCode::Data(Data::Binary),
            false,
        )))
        .await
        .unwrap();
        let ping = Bytes::from_static(b"ping");
        a.send(tungstenite::Message::Ping(ping.clone()))
            .await
            .unwrap();
        b.send(tungstenite::Message::Binary(y.clone()))
            .await
            .unwrap();
        // Reverse data and local automatic Pong are not forwarded as
        // application messages; both may arrive before the first fragment ends.
        let mut got_pong = false;
        let mut got_binary = false;
        for _ in 0..2 {
            match timeout(1000, a.next()).await.unwrap().unwrap().unwrap() {
                tungstenite::Message::Pong(bytes) => {
                    assert_eq!(bytes, ping);
                    got_pong = true;
                }
                tungstenite::Message::Binary(bytes) => {
                    assert_eq!(bytes, y);
                    got_binary = true;
                }
                other => panic!("unexpected message {other:?}"),
            }
        }
        assert!(got_pong && got_binary);
        a.send(tungstenite::Message::Frame(Frame::message(
            y.clone(),
            OpCode::Data(Data::Continue),
            true,
        )))
        .await
        .unwrap();
        let received = timeout(1000, b.next()).await.unwrap().unwrap().unwrap();
        assert_eq!(received.into_data().as_ref(), b"firstsecond");

        a.send(tungstenite::Message::Close(None)).await.unwrap();
        // The reply itself must arrive, not merely a terminated relay task.
        assert!(matches!(
            timeout(1000, a.next()).await.unwrap(),
            Some(Ok(tungstenite::Message::Close(None)))
        ));
        timeout(5000, task).await.unwrap().unwrap().unwrap();
    }

    /// Pair two WebSocket relay clients through `make_pair` and return the
    /// `USAGE` id recorded for the second (pairing) connection.
    ///
    /// The synthetic peer address carries a distinct port per connection so
    /// the recorded id shows which IP the relay actually used.
    async fn paired_usage_id(
        peer: SocketAddr,
        header: Option<&str>,
        trusted_proxies: Vec<IpNetwork>,
    ) -> String {
        use tokio_tungstenite::tungstenite::client::IntoClientRequest;

        let trusted_proxies = Arc::new(trusted_proxies);
        let sessions = Arc::new(Semaphore::new(4));
        let handshakes = Arc::new(Semaphore::new(4));
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let uuid = uuid::Uuid::new_v4().to_string();
        // Both legs need a live HBBS grant for this uuid; issue it through the
        // real relay command path, as HBBS would before forwarding.
        grant(&uuid, [0u8; 16], 0).await;
        let mut tasks = Vec::new();
        let mut clients = Vec::new();
        for (index, header) in [None, header].into_iter().enumerate() {
            let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
            let client = TcpStream::connect(listener.local_addr().unwrap())
                .await
                .unwrap();
            let (server, _) = listener.accept().await.unwrap();
            let permit = handshake(&handshakes);
            let peer = SocketAddr::new(peer.ip(), peer.port() + index as u16);
            let trusted = trusted_proxies.clone();
            let sessions = sessions.clone();
            let limiter = limiter.clone();
            let uuid = uuid.clone();
            tasks.push(tokio::spawn(async move {
                make_pair(
                    WsStream::Tcp(server),
                    peer,
                    "",
                    limiter,
                    true,
                    permit,
                    sessions,
                    trusted,
                    Arc::new(Admission::new(AdmissionLimits::default())),
                    admission_ip(),
                )
                .await
                .unwrap();
            }));
            let mut request = "ws://localhost/".into_client_request().unwrap();
            if let Some(header) = header {
                request
                    .headers_mut()
                    .insert("X-Real-IP", header.parse().unwrap());
            }
            let (mut ws, _) = tokio_tungstenite::client_async(request, client)
                .await
                .unwrap();
            let mut msg = RendezvousMessage::new();
            msg.set_request_relay(RequestRelay {
                uuid: uuid.clone(),
                ..Default::default()
            });
            ws.send(tungstenite::Message::Binary(
                msg.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();
            clients.push(ws);
            if index == 0 {
                // The second leg only pairs with the first if the first is
                // already waiting; otherwise it would wait itself and the
                // pairing address would be reversed.
                timeout(5000, async {
                    while !PEERS.lock().await.contains_key(&uuid) {
                        tokio::task::yield_now().await;
                    }
                })
                .await
                .unwrap();
            }
        }
        // The pairing connection records its resolved address in USAGE.
        let port = peer.port() + 1;
        let id = timeout(5000, async {
            loop {
                if let Some(id) = USAGE
                    .read()
                    .await
                    .keys()
                    .find(|id| id.ends_with(&format!(":{port}")))
                    .cloned()
                {
                    break id;
                }
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
        })
        .await
        .expect("relay pair did not start");
        drop(clients);
        for task in tasks {
            timeout(5000, task).await.unwrap().unwrap();
        }
        id
    }

    #[tokio::test]
    async fn ws_forwarded_header_is_ignored_from_untrusted_peer() {
        let peer: SocketAddr = "192.0.2.10:41001".parse().unwrap();
        assert_eq!(
            paired_usage_id(peer, Some("203.0.113.9"), Vec::new()).await,
            "192.0.2.10:41002"
        );
    }

    #[tokio::test]
    async fn ws_forwarded_header_is_honored_from_trusted_proxy() {
        let peer: SocketAddr = "192.0.2.10:42001".parse().unwrap();
        let trusted = parse_trusted_proxies("192.0.2.0/24").unwrap();
        assert_eq!(
            paired_usage_id(peer, Some("203.0.113.9"), trusted).await,
            "203.0.113.9:42002"
        );
    }

    #[test]
    fn peer_registration_pairs_duplicates_and_is_owner_scoped() {
        let mut peers: HashMap<String, (usize, String)> = HashMap::new();

        // First connection waits under its own token.
        assert!(matches!(
            register_peer(&mut peers, "uuid", 10, 1, |n: u32| Some(format!(
                "peer-{n}"
            ))),
            PeerRegistration::Waiting(1)
        ));
        assert_eq!(peers.get("uuid"), Some(&(1, "peer-10".to_owned())));

        // A near-simultaneous second connection takes the waiter instead of
        // overwriting it, and gets both streams back for pairing.
        match register_peer(&mut peers, "uuid", 20, 2, |n: u32| {
            Some(format!("peer-{n}"))
        }) {
            PeerRegistration::Paired(peer, stream) => {
                assert_eq!((peer.as_str(), stream), ("peer-10", 20));
            }
            _ => panic!("second registration must pair with the first"),
        }
        assert!(peers.is_empty());

        // An older waiter's timeout must not remove a newer registration.
        assert!(matches!(
            register_peer(&mut peers, "uuid", 30, 3, |n: u32| Some(format!(
                "peer-{n}"
            ))),
            PeerRegistration::Waiting(3)
        ));
        unregister_peer(&mut peers, "uuid", 1);
        assert_eq!(peers.get("uuid"), Some(&(3, "peer-30".to_owned())));

        // Its own timeout removes it.
        unregister_peer(&mut peers, "uuid", 3);
        assert!(peers.is_empty());
    }

    #[tokio::test]
    async fn relay_list_mutations_normalize_equivalent_ip_keys() {
        let set = RwLock::new(HashSet::new());
        insert_ips(&set, "::ffff:192.0.2.1||2001:0DB8:0:0:0:0:0:1|").await;
        {
            let entries = set.read().await;
            assert_eq!(entries.len(), 2);
            assert!(entries.contains("192.0.2.1"));
            assert!(entries.contains("2001:db8::1"));
        }

        remove_ips(&set, "192.0.2.1||2001:db8::1|").await;
        assert!(set.read().await.is_empty());
    }

    #[test]
    fn relay_ip_keys_normalize_mapped_and_canonical_ipv6_addresses() {
        for (input, expected) in [
            ("192.0.2.1:21117", "192.0.2.1"),
            ("[::ffff:192.0.2.1]:21117", "192.0.2.1"),
            ("[::ffff:127.0.0.1]:21117", "127.0.0.1"),
            ("[::192.0.2.1]:21117", "192.0.2.1"),
            ("[::127.0.0.1]:21117", "127.0.0.1"),
            ("[::]:21117", "0.0.0.0"),
            ("[2001:0DB8:0:0:0:0:0:1]:21117", "2001:db8::1"),
            ("[::1]:21117", "::1"),
        ] {
            let addr: SocketAddr = input.parse().unwrap();
            assert_eq!(relay_ip_key(addr), expected, "{input}");
            assert_eq!(
                normalize_relay_ip(&addr.ip().to_string()),
                expected,
                "{input}"
            );
        }
        assert_eq!(normalize_relay_ip("::"), "0.0.0.0");
        assert_eq!(normalize_relay_ip("not-an-ip"), "not-an-ip");
    }
    fn limiter() -> Limiter {
        <Limiter>::new(1_000_000_000 as _)
    }

    /// Issue a relay grant through the real command path, as HBBS would.
    async fn grant(uuid: &str, target: [u8; 16], subject: u32) -> String {
        let line = format!(
            "relay-grant {uuid} {} {subject}",
            libsodium_rs::utils::bin2hex(&target)
        );
        check_cmd(line.as_bytes(), limiter(), false).await
    }

    /// The metrics command is one JSON line of aggregates and limits is
    /// readable text over the same configured state.
    #[tokio::test]
    async fn metrics_and_limits_commands_report_aggregates() {
        assert!(
            check_cmd(b"h", limiter(), false).await.contains("metrics"),
            "help must list metrics"
        );
        let raw = check_cmd(b"metrics", limiter(), false).await;
        assert_eq!(raw.trim_end().lines().count(), 1, "one JSON line: {raw}");
        let value: serde_json::Value = serde_json::from_str(raw.trim()).unwrap();
        for key in [
            "usage_entries",
            "blacklist_entries",
            "blocklist_entries",
            "grant_entries",
            "grant_limit",
            "total_bandwidth_limit",
            "single_bandwidth_limit",
            "limit_speed",
            "downgrade_threshold",
            "downgrade_start_check_ms",
        ] {
            assert!(value.get(key).is_some(), "missing {key}: {value}");
        }

        let limits = check_cmd(b"limits", limiter(), false).await;
        for expected in [
            "total bandwidth: ",
            "single bandwidth: ",
            "limit speed: ",
            "downgrade threshold: ",
            "downgrade start check: ",
            "blacklist: ",
            "blocklist: ",
            "usage: ",
            "grants: ",
            "pending pairs: ",
            "active pairs: ",
            "per-ip limit: ",
        ] {
            assert!(limits.contains(expected), "missing {expected:?}: {limits}");
        }
    }

    // ---- Bounded admission dimensions ----

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    /// Admission limits wide enough that ordinary tests never hit a cap.
    fn test_limits(per_ip: usize) -> AdmissionLimits {
        AdmissionLimits {
            max_pending_pairs: 100,
            max_active_pairs: 100,
            max_connections_per_ip: per_ip,
        }
    }

    #[test]
    fn relay_admission_limit_never_turns_an_explicit_value_into_the_default() {
        assert_eq!(relay_admission_limit("X", None, 7).unwrap(), 7);
        assert_eq!(relay_admission_limit("X", Some("".into()), 7).unwrap(), 7);
        assert_eq!(
            relay_admission_limit("X", Some(" 3 ".into()), 7).unwrap(),
            3
        );
        for raw in ["0", "-1", "abc", "1.5"] {
            assert!(
                relay_admission_limit("X", Some(raw.into()), 7).is_err(),
                "{raw} must abort startup"
            );
        }
    }

    fn assert_idle(admission: &Admission) {
        let snapshot = admission.snapshot();
        assert_eq!((snapshot.pending, snapshot.active), (0, 0));
        assert!(snapshot.per_ip.is_empty());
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

        let mut active = admission.try_active().unwrap();
        active.release();
        active.release();
        drop(active);
        assert_eq!(admission.snapshot().active, 0);
    }

    #[test]
    fn counters_return_to_zero() {
        let admission = Arc::new(Admission::new(test_limits(100)));
        let source = ip("192.0.2.1");
        let ip_guard = admission.try_ip(source).unwrap();
        let pending = admission.try_pending().unwrap();
        let active = admission.try_active().unwrap();
        let snapshot = admission.snapshot();
        assert_eq!((snapshot.pending, snapshot.active), (1, 1));
        assert_eq!(snapshot.per_ip, vec![(source, 1)]);
        drop((ip_guard, pending, active));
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

    /// An active-cap rejection happens before the parked leg is taken, so the
    /// parked leg and its unconsumed grant stay usable for a later partner.
    #[tokio::test]
    async fn active_cap_rejection_leaves_the_parked_leg_and_grant_usable() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let uuid = uuid::Uuid::new_v4().to_string();
        grant(&uuid, [0u8; 16], 0).await;
        let mut request = RendezvousMessage::new();
        request.set_request_relay(RequestRelay {
            uuid: uuid.clone(),
            ..Default::default()
        });
        let handshakes = Arc::new(Semaphore::new(4));
        let sessions = Arc::new(Semaphore::new(4));
        // No active pair may be reserved.
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_pending_pairs: 10,
            max_active_pairs: 0,
            max_connections_per_ip: 100,
        }));

        // First leg parks.
        let mut first_tcp = FramedStream::from(TcpStream::connect(addr).await.unwrap(), addr);
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let first = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter.clone(),
            false,
            handshake(&handshakes),
            sessions.clone(),
            Default::default(),
            admission.clone(),
            admission.try_ip(peer_addr.ip()).unwrap(),
        ));
        first_tcp.send(&request).await.unwrap();
        timeout(5000, async {
            while !PEERS.lock().await.contains_key(&uuid) {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        assert_eq!(admission.snapshot().pending, 1);

        // Second leg is refused by the active cap...
        let mut second_tcp = FramedStream::from(TcpStream::connect(addr).await.unwrap(), addr);
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let second = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter.clone(),
            false,
            handshake(&handshakes),
            sessions.clone(),
            Default::default(),
            admission.clone(),
            admission.try_ip(peer_addr.ip()).unwrap(),
        ));
        second_tcp.send(&request).await.unwrap();
        timeout(5000, second).await.unwrap().unwrap().unwrap();
        // ...without consuming the parked leg or its grant.
        assert!(PEERS.lock().await.contains_key(&uuid));
        assert!(GRANTS.lock().await.entries.contains_key(&uuid));
        assert_eq!(admission.snapshot().pending, 1);

        // A third leg with room pairs with the parked leg using that grant.
        let admission2 = Arc::new(Admission::new(AdmissionLimits::default()));
        let mut third_tcp = FramedStream::from(TcpStream::connect(addr).await.unwrap(), addr);
        let (socket, peer_addr) = listener.accept().await.unwrap();
        let third = tokio::spawn(make_pair(
            WsStream::Tcp(socket),
            peer_addr,
            "",
            limiter,
            false,
            handshake(&handshakes),
            sessions,
            Default::default(),
            admission2.clone(),
            admission2.try_ip(peer_addr.ip()).unwrap(),
        ));
        third_tcp.send(&request).await.unwrap();
        timeout(5000, async {
            while PEERS.lock().await.contains_key(&uuid) {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        timeout(5000, first).await.unwrap().unwrap().unwrap();
        // The parked half-pair's pending slot was released at pairing.
        assert_eq!(admission.snapshot().pending, 0);
        // The grant was consumed exactly once.
        assert!(!GRANTS.lock().await.entries.contains_key(&uuid));
        drop((first_tcp, second_tcp, third_tcp));
        timeout(5000, third).await.unwrap().unwrap().unwrap();
    }

    /// A stalled WebSocket upgrade still holds its per-IP reservation, so the
    /// cap bounds how many can be open at once; the next accepted socket is
    /// refused before another handshake starts.
    #[tokio::test]
    async fn stalled_ws_handshake_is_bounded_on_the_accept_path() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_pending_pairs: 1,
            max_active_pairs: 1,
            max_connections_per_ip: 1,
        }));
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let client = TcpStream::connect(addr).await.unwrap();
        let (stream, peer_addr) = listener.accept().await.unwrap();
        let handshakes = Arc::new(Semaphore::new(2));
        let sessions = Arc::new(Semaphore::new(2));
        let limiter = limiter();
        handle_connection(
            WsStream::Tcp(stream),
            peer_addr,
            &limiter,
            "",
            true,
            &handshakes,
            &sessions,
            &Default::default(),
            &admission,
        )
        .await;
        // The client sends nothing: the upgrade is stalled, not complete.
        for _ in 0..1000 {
            if admission.snapshot().per_ip == vec![(peer_addr.ip(), 1)] {
                break;
            }
            tokio::task::yield_now().await;
        }
        assert_eq!(admission.snapshot().per_ip, vec![(peer_addr.ip(), 1)]);
        assert_eq!(
            admission.try_ip(peer_addr.ip()).err(),
            Some("per-ip connection cap")
        );

        // The next socket from the same source is refused before its upgrade:
        // the peer sees the socket closed.
        let mut client2 = TcpStream::connect(addr).await.unwrap();
        let (stream2, peer_addr2) = listener.accept().await.unwrap();
        handle_connection(
            WsStream::Tcp(stream2),
            peer_addr2,
            &limiter,
            "",
            true,
            &handshakes,
            &sessions,
            &Default::default(),
            &admission,
        )
        .await;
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
        for _ in 0..1000 {
            if admission.snapshot().per_ip.is_empty() {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        assert!(admission.snapshot().per_ip.is_empty());
    }
}
