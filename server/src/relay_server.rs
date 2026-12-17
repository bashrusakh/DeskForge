use async_speed_limit::Limiter;
use async_trait::async_trait;
use hbb_common::{
    allow_err, bail,
    bytes::{Bytes, BytesMut},
    futures_util::{sink::SinkExt, stream::StreamExt},
    log,
    protobuf::Message as _,
    rendezvous_proto::*,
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
};

type Usage = (usize, usize, usize, usize);

lazy_static::lazy_static! {
    static ref PEERS: Mutex<HashMap<String, PendingPeer>> = Default::default();
    static ref USAGE: RwLock<HashMap<String, Usage>> = Default::default();
    static ref BLACKLIST: RwLock<HashSet<String>> = Default::default();
    static ref BLOCKLIST: RwLock<HashSet<String>> = Default::default();
    static ref ADMISSION: Arc<Admission> = Arc::new(Admission::new(AdmissionLimits::default()));
    /// TCP peers whose forwarded client-IP headers are trusted. Loopback by
    /// default so an existing local reverse proxy keeps working.
    static ref TRUSTED_PROXIES: StdRwLock<Vec<IpNetwork>> =
        StdRwLock::new(crate::common::default_trusted_proxies());
}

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
// How long a half-pair waits for its peer before giving up.
const PENDING_HOLD: Duration = Duration::from_secs(30);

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

/// A half-pair stored while waiting for its peer. `token` identifies the
/// holder so an expired holder can only remove its own entry. The entry owns
/// the waiting socket's admission reservations, so they follow the socket when
/// the peer takes it for relaying instead of staying behind in the waiting
/// task.
struct PendingPeer {
    stream: Box<dyn StreamTrait>,
    token: usize,
    pending: AdmissionGuard,
    connection: ConnectionAdmission,
}

/// The connection and per-IP reservations of one accepted socket. They are
/// moved (never cloned) between the accepting task, a pending entry and the
/// pairing task that relays the socket, so each connection is counted exactly
/// once for exactly as long as its socket lives.
struct ConnectionAdmission {
    _connection: AdmissionGuard,
    _ip: AdmissionGuard,
}

/// Timings that tests shorten; production always uses the defaults.
#[derive(Clone, Copy, Debug)]
struct RelayTiming {
    first_message_ms: u64,
    pending_hold: Duration,
}

impl Default for RelayTiming {
    fn default() -> Self {
        Self {
            first_message_ms: FIRST_MESSAGE_TIMEOUT_MS,
            pending_hold: PENDING_HOLD,
        }
    }
}

static PENDING_TOKEN: AtomicUsize = AtomicUsize::new(1);

fn next_pending_token() -> usize {
    PENDING_TOKEN.fetch_add(1, Ordering::Relaxed)
}

/// Resolve a forwarded client IP only when the TCP peer is a configured
/// trusted proxy. Remote peers always keep their real socket address.
fn forwarded_client_ip(peer_ip: IpAddr, headers: &tungstenite::http::HeaderMap) -> Option<IpAddr> {
    let trusted = TRUSTED_PROXIES
        .read()
        .unwrap_or_else(|poisoned| poisoned.into_inner());
    crate::common::forwarded_client_ip(peer_ip, headers, trusted.as_slice())
}

/// Move a per-IP reservation to the client identity resolved by a trusted
/// proxy. The socket-IP reservation is released before the resolved one is
/// acquired, so a transfer never transiently counts the connection twice. A
/// failed acquire drops the old reservation and the caller must reject the
/// connection.
fn transfer_ip_reservation(
    admission: &Arc<Admission>,
    guard: AdmissionGuard,
    ip: IpAddr,
) -> Result<AdmissionGuard, &'static str> {
    if guard.ip() == Some(ip) {
        return Ok(guard);
    }
    // Release the socket-IP reservation before acquiring the resolved one.
    drop(guard);
    admission.try_ip(ip)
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

async fn check_cmd(cmd: &str, limiter: Limiter) -> String {
    use std::fmt::Write;

    let mut res = "".to_owned();
    let mut fds = cmd.trim().split(' ');
    match fds.next() {
        Some("h") => {
            res = format!(
                "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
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
                "metrics"
            )
        }
        Some("blacklist-add" | "ba") => {
            if let Some(ip) = fds.next() {
                set_insert(BLACKLIST_FILE, &BLACKLIST, ip).await;
            }
        }
        Some("blacklist-remove" | "br") => {
            if let Some(ip) = fds.next() {
                set_remove(BLACKLIST_FILE, &BLACKLIST, ip).await;
            }
        }
        Some("blacklist" | "b") => {
            if let Some(ip) = fds.next() {
                res = format!("{}\n", BLACKLIST.read().await.get(ip).is_some());
            } else {
                for ip in BLACKLIST.read().await.clone().into_iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
        }
        Some("blocklist-add" | "Ba") => {
            if let Some(ip) = fds.next() {
                set_insert(BLOCKLIST_FILE, &BLOCKLIST, ip).await;
            }
        }
        Some("blocklist-remove" | "Br") => {
            if let Some(ip) = fds.next() {
                set_remove(BLOCKLIST_FILE, &BLOCKLIST, ip).await;
            }
        }
        Some("blocklist" | "B") => {
            if let Some(ip) = fds.next() {
                res = format!("{}\n", BLOCKLIST.read().await.get(ip).is_some());
            } else {
                for ip in BLOCKLIST.read().await.clone().into_iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
        }
        Some("downgrade-threshold" | "dt") => {
            if let Some(v) = fds.next() {
                if let Ok(v) = v.parse::<f64>() {
                    if v > 0. {
                        DOWNGRADE_THRESHOLD_100.store((v * 100.) as _, Ordering::SeqCst);
                    }
                }
            } else {
                res = format!(
                    "{}\n",
                    DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.
                );
            }
        }
        Some("downgrade-start-check" | "t") => {
            if let Some(v) = fds.next() {
                if let Ok(v) = v.parse::<usize>() {
                    if v > 0 {
                        DOWNGRADE_START_CHECK.store(v * 1000, Ordering::SeqCst);
                    }
                }
            } else {
                res = format!("{}s\n", DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000);
            }
        }
        Some("limit-speed" | "ls") => {
            if let Some(v) = fds.next() {
                if let Ok(v) = v.parse::<f64>() {
                    if v > 0. {
                        LIMIT_SPEED.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                    }
                }
            } else {
                res = format!(
                    "{}Mb/s\n",
                    LIMIT_SPEED.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        }
        Some("total-bandwidth" | "tb") => {
            if let Some(v) = fds.next() {
                if let Ok(v) = v.parse::<f64>() {
                    if v > 0. {
                        TOTAL_BANDWIDTH.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                        limiter.set_speed_limit(TOTAL_BANDWIDTH.load(Ordering::SeqCst) as _);
                    }
                }
            } else {
                res = format!(
                    "{}Mb/s\n",
                    TOTAL_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        }
        Some("single-bandwidth" | "sb") => {
            if let Some(v) = fds.next() {
                if let Ok(v) = v.parse::<f64>() {
                    if v > 0. {
                        SINGLE_BANDWIDTH.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                    }
                }
            } else {
                res = format!(
                    "{}Mb/s\n",
                    SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        }
        Some("limits" | "l") => {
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
        Some("usage" | "u") => {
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
        Some("metrics") => {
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
        _ => {}
    }
    res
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
                if let Ok(data) = std::str::from_utf8(&buffer[..n]) {
                    let res = check_cmd(data, limiter).await;
                    if let Err(e) = stream.write_all(res.as_bytes()).await {
                        log::warn!("Failed to write relay command response: {}", e);
                    }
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
    let conn_guard = match admission.try_connection() {
        Ok(guard) => guard,
        Err(reason) => {
            log_admission_rejection(reason, addr);
            return;
        }
    };
    let key = key.to_owned();
    let limiter = limiter.clone();
    tokio::spawn(async move {
        allow_err!(make_pair(stream, addr, &key, limiter, ws, admission, conn_guard).await);
    });
}

async fn make_pair(
    stream: TcpStream,
    mut addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    ws: bool,
    admission: Arc<Admission>,
    connection_guard: AdmissionGuard,
) -> ResultType<()> {
    if ws {
        use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
        // Reserve against the socket source before the upgrade so one peer
        // cannot open unbounded handshakes from a single IP.
        let peer_ip = hbb_common::try_into_v4(addr).ip();
        let ip_guard = match admission.try_ip(peer_ip) {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr);
                return Ok(());
            }
        };
        // Only a configured reverse proxy may speak for the client. A remote
        // peer cannot spoof its source through forwarded headers.
        let callback = |req: &Request, response: Response| {
            if let Some(ip) = forwarded_client_ip(peer_ip, req.headers()) {
                addr.set_ip(ip);
            }
            Ok(response)
        };
        let ws_stream = timeout(
            WS_UPGRADE_TIMEOUT_MS,
            tokio_tungstenite::accept_hdr_async(stream, callback),
        )
        .await??;
        // Hand the socket reservation to the identity the proxy resolved. The
        // swap releases first, so it never transiently counts twice.
        let ip = hbb_common::try_into_v4(addr).ip();
        let ip_guard = match transfer_ip_reservation(&admission, ip_guard, ip) {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr);
                return Ok(());
            }
        };
        // The proxy socket is local; apply the blocklist to the resolved client too.
        if BLOCKLIST.read().await.contains(&ip.to_string()) {
            log::info!("{} blocked", ip);
            return Ok(());
        }
        make_pair_stream(
            ws_stream,
            addr,
            key,
            limiter,
            admission,
            RelayTiming::default(),
            ConnectionAdmission {
                _connection: connection_guard,
                _ip: ip_guard,
            },
        )
        .await;
    } else {
        let ip = hbb_common::try_into_v4(addr).ip();
        let ip_guard = match admission.try_ip(ip) {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr);
                return Ok(());
            }
        };
        make_pair_stream(
            FramedStream::from(stream, addr),
            addr,
            key,
            limiter,
            admission,
            RelayTiming::default(),
            ConnectionAdmission {
                _connection: connection_guard,
                _ip: ip_guard,
            },
        )
        .await;
    }
    Ok(())
}

async fn make_pair_stream(
    stream: impl StreamTrait,
    addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    admission: Arc<Admission>,
    timing: RelayTiming,
    connection: ConnectionAdmission,
) {
    let mut stream = stream;
    // Bound the untrusted first frame before reading it: the relay data cap is
    // far larger, and a peer that never pairs must not be able to buffer it.
    stream.set_max_packet_length(FIRST_MESSAGE_MAX_BYTES);
    let bytes = match timeout(timing.first_message_ms, stream.recv()).await {
        Ok(Some(Ok(bytes))) => bytes,
        // Log a codec error once per connection: an oversized frame must be
        // distinguishable from a normal close.
        Ok(Some(Err(err))) => {
            log::warn!("Relay first message from {} failed: {}", addr, err);
            return;
        }
        Ok(None) => return,
        Err(_) => {
            log::debug!("Relay first message from {} timed out", addr);
            return;
        }
    };
    let msg_in = match RendezvousMessage::parse_from_bytes(&bytes) {
        Ok(msg_in) => msg_in,
        Err(_) => return,
    };
    let rf = match msg_in.union {
        Some(rendezvous_message::Union::RequestRelay(rf)) => rf,
        _ => return,
    };
    if !key.is_empty() && rf.licence_key != key {
        return;
    }
    if rf.uuid.is_empty() {
        return;
    }
    let uuid = rf.uuid;
    // One lock decides whether this request pairs with an existing half-pair,
    // becomes a new half-pair, or is rejected. Existing entries are never
    // evicted to make room for a new one.
    let mut peers = PEERS.lock().await;
    match peers.entry(uuid.clone()) {
        Entry::Occupied(entry) => {
            let active_guard = match admission.try_active() {
                Ok(guard) => guard,
                Err(reason) => {
                    ADMISSION_REJECTIONS.record_with(|total| {
                        format!(
                            "admission rejected: {} for pair {} from {}, {} so far",
                            reason, uuid, addr, total
                        )
                    });
                    return;
                }
            };
            let PendingPeer {
                stream: mut peer,
                pending,
                connection: peer_connection,
                ..
            } = entry.remove();
            drop(peers);
            drop(pending);
            log::info!("Relayrequest {} from {} got paired", uuid, addr);
            let id = format!("{}:{}", addr.ip(), addr.port());
            USAGE.write().await.insert(id.clone(), Default::default());
            if !stream.is_ws() && !peer.is_ws() {
                peer.set_raw();
                stream.set_raw();
                log::info!("Both are raw");
            }
            // The first message is consumed: restore the relay data bound on
            // the framed TCP sides. A no-op for WebSocket, whose own default
            // is the same 64 MiB, and irrelevant in raw mode.
            stream.set_max_packet_length(RELAY_DATA_MAX_BYTES);
            peer.set_max_packet_length(RELAY_DATA_MAX_BYTES);
            if let Err(err) = relay(addr, &mut stream, &mut peer, limiter, id.clone()).await {
                log::info!("Relay of {} closed: {}", addr, err);
            } else {
                log::info!("Relay of {} closed", addr);
            }
            USAGE.write().await.remove(&id);
            // The pending socket's reservations were taken over above; this
            // task owns both sockets' reservations until the relay is done.
            drop((active_guard, peer_connection, connection));
        }
        Entry::Vacant(entry) => match admission.try_pending() {
            Ok(pending) => {
                let token = next_pending_token();
                log::info!("New relay request {} from {}", uuid, addr);
                // The entry owns the socket and its reservations; this task
                // owns neither while it waits for a peer.
                entry.insert(PendingPeer {
                    stream: Box::new(stream),
                    token,
                    pending,
                    connection,
                });
                drop(peers);
                hold_pending(uuid, token, timing.pending_hold).await;
            }
            Err(reason) => {
                log_admission_rejection(reason, addr);
            }
        },
    }
}

/// Wait for the peer of a half-pair, then remove it only if this holder is
/// still its owner. A newer entry for the same uuid must survive.
async fn hold_pending(uuid: String, token: usize, hold: Duration) {
    tokio::time::sleep(hold).await;
    let mut peers = PEERS.lock().await;
    if peers.get(&uuid).map(|peer| peer.token) == Some(token) {
        peers.remove(&uuid);
        log::info!("Relay request {} timed out waiting for its peer", uuid);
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
                match res {
                    Some(Ok(bytes)) => {
                        last_recv_time = std::time::Instant::now();
                        let nb = bytes.len() * 8;
                        RELAY_BYTES_TOTAL.fetch_add(bytes.len() as u64, Ordering::Relaxed);
                        if blacked || downgrade {
                            blacklist_limiter.consume(nb).await;
                        } else {
                            limiter.consume(nb).await;
                        }
                        total_limiter.consume(nb).await;
                        total += nb;
                        total_s += nb;
                        if !bytes.is_empty() {
                            stream.send_raw(bytes.into()).await?;
                        }
                    }
                    // Log a codec error once per connection instead of
                    // treating it like a normal close.
                    Some(Err(err)) => {
                        log::warn!("Relay {}: peer stream error: {}", addr, err);
                        break;
                    }
                    None => break,
                }
            },
            res = stream.recv() => {
                match res {
                    Some(Ok(bytes)) => {
                        last_recv_time = std::time::Instant::now();
                        let nb = bytes.len() * 8;
                        RELAY_BYTES_TOTAL.fetch_add(bytes.len() as u64, Ordering::Relaxed);
                        if blacked || downgrade {
                            blacklist_limiter.consume(nb).await;
                        } else {
                            limiter.consume(nb).await;
                        }
                        total_limiter.consume(nb).await;
                        total += nb;
                        total_s += nb;
                        if !bytes.is_empty() {
                            peer.send_raw(bytes.into()).await?;
                        }
                    }
                    Some(Err(err)) => {
                        log::warn!("Relay {}: stream error: {}", addr, err);
                        break;
                    }
                    None => break,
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
mod admission_tests {
    use super::*;
    use tokio::sync::mpsc::{unbounded_channel, UnboundedReceiver, UnboundedSender};

    // Tests share the global PEERS map; serialize the ones that touch it so a
    // "no leftover entry" assertion cannot observe another test's pair.
    static PEERS_TEST_LOCK: Mutex<()> = Mutex::const_new(());

    static TEST_SEQ: AtomicUsize = AtomicUsize::new(0);

    fn unique_uuid(tag: &str) -> String {
        format!(
            "test-{}-{}-{}",
            tag,
            std::process::id(),
            TEST_SEQ.fetch_add(1, Ordering::Relaxed)
        )
    }

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    fn test_addr(port: u16) -> SocketAddr {
        SocketAddr::from(([127, 0, 0, 1], port))
    }

    fn limits(per_ip: usize) -> AdmissionLimits {
        AdmissionLimits {
            max_connections: 100,
            max_pending_pairs: 100,
            max_active_pairs: 100,
            max_connections_per_ip: per_ip,
        }
    }

    fn timing(first_message_ms: u64, pending_hold_ms: u64) -> RelayTiming {
        RelayTiming {
            first_message_ms,
            pending_hold: Duration::from_millis(pending_hold_ms),
        }
    }

    fn reserve(admission: &Arc<Admission>, source: IpAddr) -> ConnectionAdmission {
        ConnectionAdmission {
            _connection: admission.try_connection().unwrap(),
            _ip: admission.try_ip(source).unwrap(),
        }
    }

    fn spawn_side(
        admission: Arc<Admission>,
        stream: FakeStream,
        port: u16,
        timing: RelayTiming,
        source: IpAddr,
    ) -> tokio::task::JoinHandle<()> {
        let connection = reserve(&admission, source);
        tokio::spawn(async move {
            make_pair_stream(
                stream,
                test_addr(port),
                "",
                <Limiter>::new(1_000_000.),
                admission,
                timing,
                connection,
            )
            .await;
        })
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

    fn request_relay_bytes(uuid: &str, licence_key: &str) -> BytesMut {
        let mut rf = RequestRelay::new();
        rf.uuid = uuid.to_owned();
        rf.licence_key = licence_key.to_owned();
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(rf);
        BytesMut::from(&msg.write_to_bytes().unwrap()[..])
    }

    /// A real framed TCP stream (server side) and its loopback client.
    async fn framed_pair() -> (FramedStream, TcpStream) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let connect = TcpStream::connect(addr);
        let accept = listener.accept();
        let (accepted, client) = tokio::join!(accept, connect);
        let (server, _) = accepted.unwrap();
        (FramedStream::from(server, addr), client.unwrap())
    }

    /// Encode one RustDesk frame exactly as a client sends it.
    fn frame(payload: &[u8]) -> BytesMut {
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};
        let mut buf = BytesMut::new();
        BytesCodec::new()
            .encode(Bytes::copy_from_slice(payload), &mut buf)
            .unwrap();
        buf
    }

    /// Test stream whose inbound data and lifetime are driven by the test:
    /// while the handle is alive and silent, `recv` blocks (a live relay).
    struct FakeStream {
        incoming: UnboundedReceiver<Option<Result<BytesMut, Error>>>,
        outgoing: UnboundedSender<Bytes>,
        ws: bool,
    }

    /// Keeps a `FakeStream` open and can feed it or close it on demand.
    struct FakeHandle {
        incoming: UnboundedSender<Option<Result<BytesMut, Error>>>,
        outgoing: UnboundedReceiver<Bytes>,
    }

    impl FakeStream {
        fn channel() -> (Self, FakeHandle) {
            let (tx, rx) = unbounded_channel();
            let (out_tx, out_rx) = unbounded_channel();
            (
                Self {
                    incoming: rx,
                    outgoing: out_tx,
                    ws: false,
                },
                FakeHandle {
                    incoming: tx,
                    outgoing: out_rx,
                },
            )
        }

        fn request_relay(uuid: &str) -> (Self, FakeHandle) {
            let (stream, handle) = Self::channel();
            handle.send(request_relay_bytes(uuid, ""));
            (stream, handle)
        }

        /// A WebSocket-transport half, so a framed peer is not switched to raw.
        fn request_relay_ws(uuid: &str) -> (Self, FakeHandle) {
            let (mut stream, handle) = Self::request_relay(uuid);
            stream.ws = true;
            (stream, handle)
        }

        /// A stream that is already closed.
        fn closed() -> Self {
            Self::channel().0
        }
    }

    impl FakeHandle {
        fn send(&self, bytes: BytesMut) {
            let _ = self.incoming.send(Some(Ok(bytes)));
        }

        fn close(&self) {
            let _ = self.incoming.send(None);
        }

        fn send_error(&self, err: Error) {
            let _ = self.incoming.send(Some(Err(err)));
        }

        async fn recv_outgoing(&mut self) -> Option<Bytes> {
            self.outgoing.recv().await
        }
    }

    #[async_trait]
    impl StreamTrait for FakeStream {
        async fn recv(&mut self) -> Option<Result<BytesMut, Error>> {
            self.incoming.recv().await.flatten()
        }

        async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()> {
            let _ = self.outgoing.send(bytes);
            Ok(())
        }

        fn is_ws(&self) -> bool {
            self.ws
        }

        fn set_raw(&mut self) {}

        fn set_max_packet_length(&mut self, _n: usize) {}
    }

    #[test]
    fn connection_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 2,
            ..Default::default()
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
            ..Default::default()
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
            ..Default::default()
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
        let admission = Arc::new(Admission::new(limits(2)));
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
        drop(a3);
        drop(b1);
        assert!(admission.snapshot().per_ip.is_empty());
    }

    #[test]
    fn release_is_idempotent() {
        let admission = Arc::new(Admission::new(Default::default()));
        let ip = ip("203.0.113.5");
        let mut guard = admission.try_ip(ip).unwrap();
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
        let admission = Arc::new(Admission::new(Default::default()));
        let ip = ip("192.0.2.1");
        let conn = admission.try_connection().unwrap();
        let ip_guard = admission.try_ip(ip).unwrap();
        let pending = admission.try_pending().unwrap();
        let active = admission.try_active().unwrap();
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (1, 1, 1)
        );
        assert_eq!(snapshot.per_ip, vec![(ip, 1)]);
        drop((conn, ip_guard, pending, active));
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (0, 0, 0)
        );
        assert!(snapshot.per_ip.is_empty());
    }

    #[test]
    fn ip_reservation_transfer_never_double_counts() {
        let admission = Arc::new(Admission::new(limits(1)));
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
    fn trusted_proxy_entries_parse_ips_and_cidrs() {
        let proxies = crate::common::parse_trusted_proxies(
            "RELAY_TRUSTED_PROXIES",
            "127.0.0.1, ::1 ,10.0.0.0/8, 192.168.1.5/32, not-an-ip, 2001:db8::/32",
        );
        assert_eq!(proxies.len(), 5);
        assert!(proxies
            .iter()
            .any(|network| network.contains(ip("127.0.0.1"))));
        assert!(proxies.iter().any(|network| network.contains(ip("::1"))));
        assert!(proxies
            .iter()
            .any(|network| network.contains(ip("10.1.2.3"))));
        assert!(proxies
            .iter()
            .any(|network| network.contains(ip("192.168.1.5"))));
        assert!(!proxies
            .iter()
            .any(|network| network.contains(ip("192.168.1.6"))));
        assert!(proxies
            .iter()
            .any(|network| network.contains(ip("2001:db8::1"))));
        assert!(!proxies
            .iter()
            .any(|network| network.contains(ip("203.0.113.1"))));

        // An explicitly empty value trusts no proxy at all.
        assert!(crate::common::parse_trusted_proxies("RELAY_TRUSTED_PROXIES", "").is_empty());
    }

    #[test]
    fn forwarded_header_honored_only_for_trusted_proxies() {
        use tungstenite::http::{HeaderMap, HeaderValue};
        let mut headers = HeaderMap::new();
        headers.insert("X-Real-IP", HeaderValue::from_static("203.0.113.9"));
        let custom = crate::common::parse_trusted_proxies("RELAY_TRUSTED_PROXIES", "10.0.0.0/8");
        assert_eq!(
            crate::common::forwarded_client_ip(ip("10.1.2.3"), &headers, &custom),
            Some(ip("203.0.113.9"))
        );
        assert_eq!(
            crate::common::forwarded_client_ip(ip("192.0.2.10"), &headers, &custom),
            None
        );

        let default = crate::common::default_trusted_proxies();
        assert_eq!(
            crate::common::forwarded_client_ip(ip("127.0.0.1"), &headers, &default),
            Some(ip("203.0.113.9"))
        );
        assert_eq!(
            crate::common::forwarded_client_ip(ip("::1"), &headers, &default),
            Some(ip("203.0.113.9"))
        );
        assert_eq!(
            crate::common::forwarded_client_ip(ip("192.0.2.10"), &headers, &default),
            None
        );

        let mut headers = HeaderMap::new();
        headers.insert("X-Forwarded-For", HeaderValue::from_static("198.51.100.7"));
        assert_eq!(
            crate::common::forwarded_client_ip(ip("127.0.0.1"), &headers, &default),
            Some(ip("198.51.100.7"))
        );
    }

    #[tokio::test]
    async fn stale_pending_holder_cannot_remove_newer_entry() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let uuid = unique_uuid("stale");
        let admission = Arc::new(Admission::new(limits(4)));
        let newer_token = 2;
        {
            let mut peers = PEERS.lock().await;
            peers.insert(
                uuid.clone(),
                PendingPeer {
                    stream: Box::new(FakeStream::closed()),
                    token: newer_token,
                    pending: admission.try_pending().unwrap(),
                    connection: reserve(&admission, ip("127.0.0.1")),
                },
            );
        }
        // The older holder (token 1) wakes after its hold and must leave the
        // newer entry (token 2) alone.
        hold_pending(uuid.clone(), 1, Duration::from_millis(1)).await;
        assert!(PEERS.lock().await.contains_key(&uuid));
        hold_pending(uuid.clone(), newer_token, Duration::from_millis(1)).await;
        assert!(!PEERS.lock().await.contains_key(&uuid));
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
    }

    #[tokio::test]
    async fn pending_timeout_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("pending-timeout");
        let source = ip("198.51.100.4");
        let (stream, handle) = FakeStream::request_relay(&uuid);
        let task = spawn_side(admission.clone(), stream, 42_001, timing(1_000, 30), source);
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1 && snapshot.connections == 1
        })
        .await;
        assert_eq!(admission.snapshot().per_ip, vec![(source, 1)]);

        task.await.unwrap();
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
        drop(handle);
    }

    #[tokio::test]
    async fn first_message_timeout_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let (stream, handle) = FakeStream::channel();
        let connection = reserve(&admission, ip("203.0.113.11"));
        make_pair_stream(
            stream,
            test_addr(42_011),
            "",
            <Limiter>::new(1_000_000.),
            admission.clone(),
            timing(30, 1_000),
            connection,
        )
        .await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
        drop(handle);
    }

    #[tokio::test]
    async fn malformed_first_message_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let (stream, handle) = FakeStream::channel();
        handle.send(BytesMut::from(&b"not-a-rendezvous-message"[..]));
        let connection = reserve(&admission, ip("203.0.113.12"));
        make_pair_stream(
            stream,
            test_addr(42_012),
            "",
            <Limiter>::new(1_000_000.),
            admission.clone(),
            timing(1_000, 1_000),
            connection,
        )
        .await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
        drop(handle);
    }

    #[tokio::test]
    async fn licence_key_mismatch_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("licence");
        let (stream, handle) = FakeStream::channel();
        handle.send(request_relay_bytes(&uuid, "wrong-key"));
        let connection = reserve(&admission, ip("203.0.113.13"));
        make_pair_stream(
            stream,
            test_addr(42_013),
            "expected-key",
            <Limiter>::new(1_000_000.),
            admission.clone(),
            timing(1_000, 1_000),
            connection,
        )
        .await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
        drop(handle);
    }

    #[tokio::test]
    async fn paired_relay_counts_both_sockets_until_close() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("paired");
        let source = ip("127.0.0.1");
        let hold = timing(1_000, 60_000);

        let (a_stream, a_handle) = FakeStream::request_relay(&uuid);
        let a_task = spawn_side(admission.clone(), a_stream, 42_021, hold, source);
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1 && snapshot.connections == 1
        })
        .await;

        let (b_stream, b_handle) = FakeStream::request_relay(&uuid);
        let b_task = spawn_side(admission.clone(), b_stream, 42_022, hold, source);
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        // Both sockets are relaying: two connection units, two per-IP units.
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (2, 0, 1)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 2)]);

        a_handle.close();
        b_handle.close();
        b_task.await.unwrap();
        // Closing the relay returns everything even though the pending
        // holder's hold has not expired yet.
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());

        a_task.abort();
        let _ = a_task.await;
    }

    #[tokio::test]
    async fn peer_disconnect_mid_relay_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("disconnect");
        let source = ip("127.0.0.1");
        let hold = timing(1_000, 60_000);

        let (a_stream, a_handle) = FakeStream::request_relay(&uuid);
        let a_task = spawn_side(admission.clone(), a_stream, 42_031, hold, source);
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1
        })
        .await;

        let (b_stream, _b_handle) = FakeStream::request_relay(&uuid);
        let b_task = spawn_side(admission.clone(), b_stream, 42_032, hold, source);
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        // The pending peer disconnects while the relay is running.
        a_handle.close();
        b_task.await.unwrap();
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());

        a_task.abort();
        let _ = a_task.await;
    }

    #[tokio::test]
    async fn oversized_first_message_is_refused_before_buffering() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let (stream, mut client) = framed_pair().await;
        // Only the header is sent: the codec must refuse it on the header,
        // before the payload is buffered or a pairing is attempted.
        let oversized = FIRST_MESSAGE_MAX_BYTES + 1;
        client
            .write_all(&(((oversized as u32) << 2) | 0x3).to_le_bytes())
            .await
            .unwrap();
        let connection = reserve(&admission, ip("203.0.113.40"));
        make_pair_stream(
            stream,
            test_addr(42_051),
            "",
            <Limiter>::new(1_000_000.),
            admission.clone(),
            timing(1_000, 60_000),
            connection,
        )
        .await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
    }

    #[tokio::test]
    async fn paired_relay_accepts_payload_above_the_first_message_cap() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("relay-data-cap");
        let source = ip("127.0.0.1");
        let hold = timing(1_000, 60_000);

        // The peer half waits in PEERS on a WebSocket test transport, so the
        // framed side is not switched to raw mode when they pair.
        let (peer_stream, mut peer_handle) = FakeStream::request_relay_ws(&uuid);
        let peer_task = spawn_side(admission.clone(), peer_stream, 42_061, hold, source);
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1
        })
        .await;

        // The other half is a real framed TCP stream, so the codec cap applies.
        let (stream, mut client) = framed_pair().await;
        client
            .write_all(&frame(&request_relay_bytes(&uuid, "")))
            .await
            .unwrap();
        let connection = reserve(&admission, source);
        let task_admission = admission.clone();
        let relay_task = tokio::spawn(async move {
            make_pair_stream(
                stream,
                test_addr(42_062),
                "",
                // High enough that the test measures the frame cap, not the
                // bandwidth limiter.
                <Limiter>::new(1_000_000_000.),
                task_admission,
                hold,
                connection,
            )
            .await;
        });
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        // Above the first-message cap but below the relay cap: it is relayed,
        // proving the cap was restored after pairing.
        let payload = vec![9u8; FIRST_MESSAGE_MAX_BYTES + 4096];
        client.write_all(&frame(&payload)).await.unwrap();
        let relayed = tokio::time::timeout(Duration::from_secs(10), peer_handle.recv_outgoing())
            .await
            .unwrap()
            .unwrap();
        assert_eq!(relayed.len(), payload.len());

        drop(client);
        relay_task.await.unwrap();
        peer_task.abort();
        let _ = peer_task.await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
    }

    #[tokio::test]
    async fn active_cap_rejection_preserves_pending_entry() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_active_pairs: 0,
            ..limits(4)
        }));
        let uuid = unique_uuid("active-cap");
        let source = ip("192.0.2.20");

        let (a_stream, a_handle) = FakeStream::request_relay(&uuid);
        let a_task = spawn_side(
            admission.clone(),
            a_stream,
            42_041,
            timing(1_000, 60_000),
            source,
        );
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1
        })
        .await;

        let (b_stream, b_handle) = FakeStream::request_relay(&uuid);
        let connection = reserve(&admission, source);
        make_pair_stream(
            b_stream,
            test_addr(42_042),
            "",
            <Limiter>::new(1_000_000.),
            admission.clone(),
            timing(1_000, 60_000),
            connection,
        )
        .await;

        // The rejected pair must leave the waiting half-pair untouched.
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (1, 1, 0)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 1)]);
        assert!(PEERS.lock().await.contains_key(&uuid));

        // Cleanup: removing the entry drops its reservations.
        PEERS.lock().await.remove(&uuid);
        a_task.abort();
        let _ = a_task.await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
        drop((a_handle, b_handle));
    }

    #[tokio::test]
    async fn first_message_codec_error_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let (stream, handle) = FakeStream::channel();
        handle.send_error(Error::new(
            std::io::ErrorKind::InvalidData,
            "frame too large",
        ));
        let connection = reserve(&admission, ip("203.0.113.14"));
        make_pair_stream(
            stream,
            test_addr(42_014),
            "",
            <Limiter>::new(1_000_000.),
            admission.clone(),
            timing(1_000, 1_000),
            connection,
        )
        .await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
        drop(handle);
    }

    #[tokio::test]
    async fn mid_relay_codec_error_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("codec-error");
        let source = ip("127.0.0.1");
        let hold = timing(1_000, 60_000);

        let (a_stream, a_handle) = FakeStream::request_relay(&uuid);
        let a_task = spawn_side(admission.clone(), a_stream, 42_071, hold, source);
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1
        })
        .await;

        let (b_stream, _b_handle) = FakeStream::request_relay(&uuid);
        let b_task = spawn_side(admission.clone(), b_stream, 42_072, hold, source);
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        // The pending peer hits a codec error (for example an oversized
        // frame): the relay must end and return every reservation.
        a_handle.send_error(Error::new(
            std::io::ErrorKind::InvalidData,
            "frame too large",
        ));
        b_task.await.unwrap();
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());

        a_task.abort();
        let _ = a_task.await;
    }

    #[tokio::test]
    async fn mid_relay_codec_error_on_pairing_side_releases_admission() {
        let _serial = PEERS_TEST_LOCK.lock().await;
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("codec-error-pairing");
        let source = ip("127.0.0.1");
        let hold = timing(1_000, 60_000);

        let (a_stream, _a_handle) = FakeStream::request_relay(&uuid);
        let a_task = spawn_side(admission.clone(), a_stream, 42_073, hold, source);
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1
        })
        .await;

        let (b_stream, b_handle) = FakeStream::request_relay(&uuid);
        let b_task = spawn_side(admission.clone(), b_stream, 42_074, hold, source);
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        // Same error path from the pairing side: it must also end the relay
        // and return every reservation.
        b_handle.send_error(Error::new(
            std::io::ErrorKind::InvalidData,
            "frame too large",
        ));
        b_task.await.unwrap();
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());

        a_task.abort();
        let _ = a_task.await;
    }

    #[test]
    fn admission_env_values_reject_zero_and_invalid() {
        use crate::common::env_positive_usize;
        std::env::set_var("RELAY_TEST_ADMISSION_LIMIT", "0");
        assert_eq!(env_positive_usize("RELAY_TEST_ADMISSION_LIMIT", 7), 7);
        std::env::set_var("RELAY_TEST_ADMISSION_LIMIT", "not-a-number");
        assert_eq!(env_positive_usize("RELAY_TEST_ADMISSION_LIMIT", 7), 7);
        std::env::set_var("RELAY_TEST_ADMISSION_LIMIT", "3");
        assert_eq!(env_positive_usize("RELAY_TEST_ADMISSION_LIMIT", 7), 3);
        std::env::remove_var("RELAY_TEST_ADMISSION_LIMIT");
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
        metrics_json(&check_cmd("metrics", <Limiter>::new(1_000_000.)).await)
    }

    fn reset_relay_counters() {
        RELAY_SESSIONS_TOTAL.store(0, Ordering::Relaxed);
        RELAY_BYTES_TOTAL.store(0, Ordering::Relaxed);
        DOWNGRADED_SESSIONS_TOTAL.store(0, Ordering::Relaxed);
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
        assert!(value["downgrade_threshold"].is_number());
    }

    #[tokio::test]
    async fn metrics_counters_track_admission_state() {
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
        let _serial = PEERS_TEST_LOCK.lock().await;
        crate::common::init_start_time();
        reset_relay_counters();
        let admission = Arc::new(Admission::new(limits(4)));
        let uuid = unique_uuid("metrics");
        let source = ip("127.0.0.1");
        let hold = timing(1_000, 60_000);

        let (a_stream, a_handle) = FakeStream::request_relay(&uuid);
        let a_task = spawn_side(admission.clone(), a_stream, 42_101, hold, source);
        wait_until(&admission, "pending half-pair", |snapshot| {
            snapshot.pending == 1
        })
        .await;

        let (b_stream, mut b_handle) = FakeStream::request_relay(&uuid);
        let b_task = spawn_side(admission.clone(), b_stream, 42_102, hold, source);
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        let payload = b"metrics-relay-payload";
        a_handle.send(BytesMut::from(&payload[..]));
        let relayed = tokio::time::timeout(Duration::from_secs(10), b_handle.recv_outgoing())
            .await
            .expect("relayed bytes must arrive")
            .expect("relay stream must stay open");
        assert_eq!(&relayed[..], &payload[..]);

        a_handle.close();
        b_handle.close();
        b_task.await.unwrap();
        let value = metrics().await;
        assert_eq!(value["relay_sessions_total"].as_u64(), Some(1));
        assert_eq!(
            value["relay_bytes_total"].as_u64(),
            Some(payload.len() as u64)
        );
        assert_eq!(value["downgraded_sessions_total"].as_u64(), Some(0));

        a_task.abort();
        let _ = a_task.await;
        assert_idle(&admission);
        assert!(PEERS.lock().await.is_empty());
    }

    #[tokio::test]
    async fn metrics_command_parses_through_the_admin_cli() {
        crate::common::init_start_time();
        let help = check_cmd("h", <Limiter>::new(1_000_000.)).await;
        assert!(help.contains("metrics"), "help must list metrics: {help}");
        // The Go API sends the command and its (empty) argument
        // space-separated; the first token selects the command.
        let raw = check_cmd("metrics ", <Limiter>::new(1_000_000.)).await;
        assert!(raw.trim_start().starts_with('{'));
        metrics_json(&raw);
    }
}
