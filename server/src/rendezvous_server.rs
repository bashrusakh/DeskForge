use crate::common::*;
use crate::peer::*;
use hbb_common::bytes::BufMut;
use hbb_common::{
    allow_err, bail,
    bytes::{Bytes, BytesMut},
    bytes_codec::BytesCodec,
    config,
    futures::future::join_all,
    futures_util::{
        sink::SinkExt,
        stream::{SplitSink, StreamExt},
    },
    log,
    protobuf::{Message as _, MessageField},
    rendezvous_proto::{
        register_pk_response::Result::{
            INVALID_ID_FORMAT, SERVER_ERROR, TOO_FREQUENT, UUID_MISMATCH,
        },
        *,
    },
    tcp,
    tcp::Encrypt,
    tcp::{listen_any, FramedStream},
    timeout,
    tokio::{
        self,
        io::{AsyncReadExt, AsyncWriteExt},
        net::{TcpListener, TcpStream},
        sync::{mpsc, Mutex, OwnedSemaphorePermit, Semaphore},
        time::{interval, Duration},
    },
    tokio_util::codec::Framed,
    try_into_v4,
    udp::FramedSocket,
    AddrMangle, ResultType,
};
use ipnetwork::{IpNetwork, Ipv4Network};
use libsodium_rs::{
    crypto_box::{self as box_, PublicKey, SecretKey},
    crypto_sign as sign,
    utils::bin2hex,
};

use crate::jwt;
use std::io::Error;
use std::{
    collections::HashMap,
    net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr},
    sync::atomic::{AtomicBool, AtomicUsize, Ordering},
    sync::{Arc, Mutex as StdMutex, RwLock as StdRwLock},
    time::Instant,
};

#[derive(Clone, Debug)]
enum Data {
    Msg(Box<RendezvousMessage>, SocketAddr),
    RelayServers0(String),
    RelayServers(RelayServers),
}

const REG_TIMEOUT: i32 = REG_TIMEOUT_MS as i32;
type TcpStreamSink = SplitSink<Framed<TcpStream, BytesCodec>, Bytes>;
type WsSink = SplitSink<tokio_tungstenite::WebSocketStream<TcpStream>, tungstenite::Message>;
struct SafeWsSink {
    sink: WsSink,
    encrypt: Option<Encrypt>,
}

struct SafeTcpStreamSink {
    sink: TcpStreamSink,
    encrypt: Option<Encrypt>,
}
enum Sink {
    // TcpStream(TcpStreamSink),
    // Ws(WsSink),
    Wss(SafeWsSink),
    Tss(SafeTcpStreamSink),
}

impl Sink {
    async fn send(&mut self, msg: &RendezvousMessage) {
        if let Ok(mut bytes) = msg.write_to_bytes() {
            match self {
                // Sink::TcpStream(mut s) => allow_err!(s.send(Bytes::from(bytes)).await),
                // Sink::Ws(mut s) => allow_err!(s.send(tungstenite::Message::Binary(bytes)).await),
                Sink::Wss(s) => {
                    if let Some(key) = s.encrypt.as_mut() {
                        bytes = key.enc(&bytes);
                    }
                    match timeout(
                        SEND_TIMEOUT_MS,
                        s.sink.send(tungstenite::Message::Binary(bytes)),
                    )
                    .await
                    {
                        Ok(Ok(())) => {}
                        Ok(Err(err)) => log::warn!("Failed to send to websocket peer: {}", err),
                        Err(_) => log::warn!(
                            "Timed out after {}ms sending to websocket peer",
                            SEND_TIMEOUT_MS
                        ),
                    }
                }
                Sink::Tss(s) => {
                    if let Some(key) = s.encrypt.as_mut() {
                        bytes = key.enc(&bytes);
                    }
                    match timeout(SEND_TIMEOUT_MS, s.sink.send(Bytes::from(bytes))).await {
                        Ok(Ok(())) => {}
                        Ok(Err(err)) => log::warn!("Failed to send to tcp peer: {}", err),
                        Err(_) => {
                            log::warn!("Timed out after {}ms sending to tcp peer", SEND_TIMEOUT_MS)
                        }
                    }
                }
            }
        }
    }
}
type Sender = mpsc::Sender<Data>;
type Receiver = mpsc::Receiver<Data>;
static ROTATION_RELAY_SERVER: AtomicUsize = AtomicUsize::new(0);
type RelayServers = Vec<String>;
const CHECK_RELAY_TIMEOUT: u64 = 3_000;
static ALWAYS_USE_RELAY: AtomicBool = AtomicBool::new(false);
static MUST_LOGIN: AtomicBool = AtomicBool::new(false);

// Admission defaults. These are protective infrastructure bounds, not
// licensing quotas; they are independent of any commercial entitlement.
const DEFAULT_MAX_CONNECTIONS: usize = 2048;
// hbbs connections are long-lived per device and whole NAT organizations
// share one source address, so the per-IP bound stays generous.
const DEFAULT_MAX_CONNECTIONS_PER_IP: usize = 512;
// Rendezvous control messages are small (a few KB at most, e.g. a punch
// request carrying a login token); bulk session data never passes through
// hbbs, so 1 MiB is far above anything a client legitimately sends.
const DEFAULT_MAX_MESSAGE_BYTES: usize = 1024 * 1024;

// The consumer loop and every connection task feed this queue. Each entry is
// one small protobuf control message plus its destination address, so the
// bound caps the queue at roughly a few MiB no matter how many peers connect.
const DATA_CHANNEL_CAPACITY: usize = 1024;
// Concurrent database-backed punch-hole lookups. Without a cap, every
// datagram for an id not in memory spawns a task.
const MAX_CONCURRENT_PUNCH_TASKS: usize = 256;
// hbbs only sends small control messages. A peer that stops reading must not
// pin a connection task forever: 30 s matches the existing read timeout and is
// far beyond what a healthy client needs for a control message.
const SEND_TIMEOUT_MS: u64 = 30_000;
// The WebSocket upgrade must complete within this window, matching the relay's
// bound. Without it a stalled HTTP request could hold an admission slot (and
// its task) indefinitely.
const WS_UPGRADE_TIMEOUT_MS: u64 = 10_000;

lazy_static::lazy_static! {
    static ref ADMISSION: Arc<Admission> = Arc::new(Admission::new(AdmissionLimits::default()));
    /// TCP peers whose forwarded client-IP headers are trusted. Loopback by
    /// default so an existing local reverse proxy keeps working.
    static ref HBBS_TRUSTED_PROXIES: StdRwLock<Vec<IpNetwork>> =
        StdRwLock::new(default_trusted_proxies());
    static ref PUNCH_GATE: PunchGate = PunchGate::new(MAX_CONCURRENT_PUNCH_TASKS);
}

static MAX_MESSAGE_BYTES: AtomicUsize = AtomicUsize::new(DEFAULT_MAX_MESSAGE_BYTES);
static DATA_DROPS: DropCounter = DropCounter::new("rendezvous control message (queue full)");
static PUNCH_DROPS: DropCounter = DropCounter::new("punch-hole lookup (task cap)");
static ADMISSION_REJECTIONS: DropCounter = DropCounter::new("admission rejection");
static INVALID_REGISTRATIONS: DropCounter = DropCounter::new("invalid registration");

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct AdmissionLimits {
    max_connections: usize,
    max_connections_per_ip: usize,
}

impl Default for AdmissionLimits {
    fn default() -> Self {
        Self {
            max_connections: DEFAULT_MAX_CONNECTIONS,
            max_connections_per_ip: DEFAULT_MAX_CONNECTIONS_PER_IP,
        }
    }
}

#[derive(Default)]
struct AdmissionState {
    limits: AdmissionLimits,
    connections: usize,
    per_ip: HashMap<IpAddr, usize>,
}

/// Bounded rendezvous admission state. Counters are guarded by a short-lived
/// standard mutex; guards release them from `Drop`, so every exit path
/// (registration, timeout, socket error, task abort) returns the capacity.
struct Admission {
    state: StdMutex<AdmissionState>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct AdmissionSnapshot {
    connections: usize,
    per_ip: Vec<(IpAddr, usize)>,
    limits: AdmissionLimits,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Slot {
    Connection,
    Ip(IpAddr),
}

/// Idempotent capacity reservation. `release` may be called explicitly and is
/// also called from `Drop`; the second release is a no-op.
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
                if let std::collections::hash_map::Entry::Occupied(mut entry) =
                    state.per_ip.entry(ip)
                {
                    let count = entry.get_mut();
                    *count = count.saturating_sub(1);
                    if *count == 0 {
                        entry.remove();
                    }
                }
            }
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
        if state.per_ip.get(&ip).copied().unwrap_or(0) >= state.limits.max_connections_per_ip {
            return Err("per-ip connection cap");
        }
        *state.per_ip.entry(ip).or_insert(0) += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Ip(ip)))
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
            per_ip,
            limits: state.limits,
        }
    }
}

fn admission() -> Arc<Admission> {
    ADMISSION.clone()
}

/// Log an admission rejection at a bounded rate: only the first and every
/// `DROP_LOG_EVERY`th one, so a connection flood cannot flood the log.
fn log_admission_rejection(reason: &str, addr: SocketAddr, kind: &str) {
    ADMISSION_REJECTIONS.record_with(|total| {
        format!(
            "admission rejected: {} from {} ({}), {} so far",
            reason, addr, kind, total
        )
    });
}

/// The connection and per-IP reservations of one accepted socket. They are
/// moved (never cloned) into the connection task, so each connection is
/// counted exactly once for exactly as long as its task lives.
struct ConnectionAdmission {
    _connection: AdmissionGuard,
    _ip: AdmissionGuard,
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

/// Caps how many punch-hole lookup tasks run at once. Permits are acquired
/// without awaiting, because this is used from the consumer loop that owns
/// the UDP socket.
struct PunchGate {
    permits: Arc<Semaphore>,
}

impl PunchGate {
    fn new(max: usize) -> Self {
        Self {
            permits: Arc::new(Semaphore::new(max)),
        }
    }

    fn try_enter(&self) -> Option<OwnedSemaphorePermit> {
        self.permits.clone().try_acquire_owned().ok()
    }

    /// Free permits, exported by the `metrics` admin command.
    fn available(&self) -> usize {
        self.permits.available_permits()
    }
}

fn max_message_bytes() -> usize {
    MAX_MESSAGE_BYTES.load(Ordering::Relaxed)
}

/// Resolve a forwarded client IP only when the TCP peer is a configured
/// trusted proxy. Remote peers always keep their real socket address.
fn forwarded_client_ip(peer_ip: IpAddr, headers: &tungstenite::http::HeaderMap) -> Option<IpAddr> {
    let trusted = HBBS_TRUSTED_PROXIES
        .read()
        .unwrap_or_else(|poisoned| poisoned.into_inner());
    crate::common::forwarded_client_ip(peer_ip, headers, trusted.as_slice())
}

/// Accept a WebSocket upgrade within `timeout_ms`, bounding a peer message and
/// frame to `max_message_bytes`. Returns `None` when the peer did not complete
/// the HTTP upgrade in time: the stream is dropped, the connection closes, and
/// the caller's admission reservations release through their RAII guards.
async fn accept_ws_upgrade<C>(
    stream: TcpStream,
    callback: C,
    timeout_ms: u64,
    addr: SocketAddr,
    max_message_bytes: usize,
) -> ResultType<Option<tokio_tungstenite::WebSocketStream<TcpStream>>>
where
    C: tungstenite::handshake::server::Callback + Unpin,
{
    // Both bounds, not just the message one: `max_frame_size` refuses an
    // oversized frame on its header, before any of it is buffered, while
    // `max_message_size` bounds reassembly across a fragmented message.
    let config = tungstenite::protocol::WebSocketConfig {
        max_message_size: Some(max_message_bytes),
        max_frame_size: Some(max_message_bytes),
        ..Default::default()
    };
    match timeout(
        timeout_ms,
        tokio_tungstenite::accept_hdr_async_with_config(stream, callback, Some(config)),
    )
    .await
    {
        Ok(Ok(ws_stream)) => Ok(Some(ws_stream)),
        Ok(Err(err)) => Err(err.into()),
        Err(_) => {
            log::warn!(
                "WebSocket upgrade from {} timed out after {}ms",
                addr,
                timeout_ms
            );
            Ok(None)
        }
    }
}

/// Drop the `ws_map` entry belonging to one WebSocket connection. Entries are
/// keyed by the connection's address, and only a WebSocket connection owns one:
/// a TCP connection ending at the same address must not remove a live entry.
async fn remove_ws_entry<T>(
    map: &Mutex<HashMap<SocketAddr, T>>,
    addr: SocketAddr,
    ws: bool,
) -> bool {
    if !ws {
        return false;
    }
    map.lock().await.remove(&try_into_v4(addr)).is_some()
}

fn hbbs_env_usize(name: &str, default: usize) -> usize {
    crate::common::positive_usize_or_default(name, env_with_dash_alias(name), default)
}

/// Read the hbbs protection settings once at startup. Defaults are
/// protective starting values, not commercial quotas.
fn configure_limits() {
    let limits = AdmissionLimits {
        max_connections: hbbs_env_usize("HBBS_MAX_CONNECTIONS", DEFAULT_MAX_CONNECTIONS),
        max_connections_per_ip: hbbs_env_usize(
            "HBBS_MAX_CONNECTIONS_PER_IP",
            DEFAULT_MAX_CONNECTIONS_PER_IP,
        ),
    };
    log::info!(
        "hbbs admission limits: connections={}, per-ip={}",
        limits.max_connections,
        limits.max_connections_per_ip
    );
    admission().set_limits(limits);
    let trusted_proxies = match env_with_dash_alias("HBBS_TRUSTED_PROXIES") {
        Some(raw) => parse_trusted_proxies("HBBS_TRUSTED_PROXIES", &raw),
        None => default_trusted_proxies(),
    };
    log::info!(
        "HBBS_TRUSTED_PROXIES: [{}]",
        trusted_proxies
            .iter()
            .map(|network| network.to_string())
            .collect::<Vec<_>>()
            .join(", ")
    );
    *HBBS_TRUSTED_PROXIES
        .write()
        .unwrap_or_else(|poisoned| poisoned.into_inner()) = trusted_proxies;
    let max_message_bytes = hbbs_env_usize("HBBS_MAX_MESSAGE_BYTES", DEFAULT_MAX_MESSAGE_BYTES);
    log::info!("HBBS_MAX_MESSAGE_BYTES: {}", max_message_bytes);
    MAX_MESSAGE_BYTES.store(max_message_bytes, Ordering::Relaxed);
    let max_tracked_ips = hbbs_env_usize("HBBS_MAX_TRACKED_IPS", DEFAULT_MAX_TRACKED_IPS);
    log::info!("HBBS_MAX_TRACKED_IPS: {}", max_tracked_ips);
    set_max_tracked_ips(max_tracked_ips);
}

#[derive(Clone)]
struct Inner {
    serial: i32,
    version: String,
    software_url: String,
    mask: Option<Ipv4Network>,
    local_ip: String,
    sk: Option<sign::SecretKey>,
    secure_tcp_pk_b: PublicKey,
    secure_tcp_sk_b: SecretKey,
}

#[derive(Clone)]
pub struct RendezvousServer {
    tcp_punch: Arc<Mutex<HashMap<SocketAddr, Sink>>>,
    pm: PeerMap,
    tx: Sender,
    relay_servers: Arc<RelayServers>,
    relay_servers0: Arc<RelayServers>,
    rendezvous_servers: Arc<Vec<String>>,
    inner: Arc<Inner>,
    ws_map: Arc<Mutex<HashMap<SocketAddr, Sink>>>,
}

enum LoopFailure {
    UdpSocket,
    Listener3,
    Listener2,
    Listener,
}

impl RendezvousServer {
    #[tokio::main(flavor = "multi_thread")]
    pub async fn start(port: i32, serial: i32, key: &str, rmem: usize) -> ResultType<()> {
        init_start_time();
        let (key, sk) = Self::get_server_sk(key)?;
        let nat_port = port - 1;
        let ws_port = port + 2;
        let pm = PeerMap::new().await?;
        log::info!("serial={}", serial);
        let rendezvous_servers = get_servers(&get_arg("rendezvous-servers"), "rendezvous-servers");
        log::info!("Listening on tcp/udp :{}", port);
        log::info!("Listening on tcp :{}, extra port for NAT test", nat_port);
        log::info!("Listening on websocket :{}", ws_port);
        let mut socket = create_udp_listener(port, rmem).await?;
        let (tx, mut rx) = mpsc::channel::<Data>(DATA_CHANNEL_CAPACITY);
        let software_url = get_arg("software-url");
        let version = hbb_common::get_version_from_url(&software_url);
        if !version.is_empty() {
            log::info!("software_url: {}, version: {}", software_url, version);
        }
        let mask = get_arg("mask").parse().ok();
        let local_ip = if mask.is_none() {
            "".to_owned()
        } else {
            get_arg_or(
                "local-ip",
                local_ip_address::local_ip()
                    .map(|x| x.to_string())
                    .unwrap_or_default(),
            )
        };
        // For privacy use per connection key pair
        let (secure_tcp_pk_b, secure_tcp_sk_b) = box_::KeyPair::generate().into_tuple();
        let mut rs = Self {
            tcp_punch: Arc::new(Mutex::new(HashMap::new())),
            pm,
            tx: tx.clone(),
            relay_servers: Default::default(),
            relay_servers0: Default::default(),
            rendezvous_servers: Arc::new(rendezvous_servers),
            inner: Arc::new(Inner {
                serial,
                version,
                software_url,
                sk,
                mask,
                local_ip,
                secure_tcp_pk_b,
                secure_tcp_sk_b,
            }),
            ws_map: Arc::new(Mutex::new(HashMap::new())),
        };
        log::info!("mask: {:?}", rs.inner.mask);
        log::info!("local-ip: {:?}", rs.inner.local_ip);
        std::env::set_var("PORT_FOR_API", port.to_string());
        rs.parse_relay_servers(&get_arg("relay-servers"));
        let mut listener = create_tcp_listener(port).await?;
        let mut listener2 = create_tcp_listener(nat_port).await?;
        let mut listener3 = create_tcp_listener(ws_port).await?;
        let test_addr = std::env::var("TEST_HBBS").unwrap_or_default();
        if std::env::var("ALWAYS_USE_RELAY")
            .unwrap_or_default()
            .to_uppercase()
            == "Y"
        {
            ALWAYS_USE_RELAY.store(true, Ordering::SeqCst);
        }
        log::info!(
            "ALWAYS_USE_RELAY={}",
            if ALWAYS_USE_RELAY.load(Ordering::SeqCst) {
                "Y"
            } else {
                "N"
            }
        );

        let must_login = get_arg("must-login");
        log::debug!("must_login={}", must_login);
        if must_login.to_uppercase() == "Y"
            || (must_login == ""
                && std::env::var("MUST_LOGIN")
                    .unwrap_or_default()
                    .to_uppercase()
                    == "Y")
        {
            MUST_LOGIN.store(true, Ordering::SeqCst);
        }

        log::info!(
            "MUST_LOGIN={}",
            if MUST_LOGIN.load(Ordering::SeqCst) {
                "Y"
            } else {
                "N"
            }
        );
        configure_limits();
        // Reclaim expired IP tracking state even when traffic stops.
        tokio::spawn(async move {
            let mut timer = interval(Duration::from_secs(IP_TRACKING_SWEEP_SECS));
            loop {
                timer.tick().await;
                sweep_ip_tracking().await;
            }
        });
        if test_addr.to_lowercase() != "no" {
            let test_addr = if test_addr.is_empty() {
                listener.local_addr()?
            } else {
                test_addr.parse()?
            };
            tokio::spawn(async move {
                if let Err(err) = test_hbbs(test_addr).await {
                    if test_addr.is_ipv6() && test_addr.ip().is_unspecified() {
                        let mut test_addr = test_addr;
                        test_addr.set_ip(IpAddr::V4(Ipv4Addr::UNSPECIFIED));
                        if let Err(err) = test_hbbs(test_addr).await {
                            log::error!("Failed to run hbbs test with {test_addr}: {err}");
                            std::process::exit(1);
                        }
                    } else {
                        log::error!("Failed to run hbbs test with {test_addr}: {err}");
                        std::process::exit(1);
                    }
                }
            });
        };
        let main_task = async move {
            loop {
                log::info!("Start");
                match rs
                    .io_loop(
                        &mut rx,
                        &mut listener,
                        &mut listener2,
                        &mut listener3,
                        &mut socket,
                        &key,
                    )
                    .await
                {
                    LoopFailure::UdpSocket => {
                        drop(socket);
                        socket = create_udp_listener(port, rmem).await?;
                    }
                    LoopFailure::Listener => {
                        drop(listener);
                        listener = create_tcp_listener(port).await?;
                    }
                    LoopFailure::Listener2 => {
                        drop(listener2);
                        listener2 = create_tcp_listener(nat_port).await?;
                    }
                    LoopFailure::Listener3 => {
                        drop(listener3);
                        listener3 = create_tcp_listener(ws_port).await?;
                    }
                }
            }
        };
        let listen_signal = listen_signal();
        tokio::select!(
            res = main_task => res,
            res = listen_signal => res,
        )
    }

    async fn io_loop(
        &mut self,
        rx: &mut Receiver,
        listener: &mut TcpListener,
        listener2: &mut TcpListener,
        listener3: &mut TcpListener,
        socket: &mut FramedSocket,
        key: &str,
    ) -> LoopFailure {
        let mut timer_check_relay = interval(Duration::from_millis(CHECK_RELAY_TIMEOUT));
        loop {
            tokio::select! {
                _ = timer_check_relay.tick() => {
                    if self.relay_servers0.len() > 1 {
                        let rs = self.relay_servers0.clone();
                        let tx = self.tx.clone();
                        tokio::spawn(async move {
                            check_relay_servers(rs, tx).await;
                        });
                    }
                }
                Some(data) = rx.recv() => {
                    match data {
                        Data::Msg(msg, addr) => { allow_err!(socket.send(msg.as_ref(), addr).await); }
                        Data::RelayServers0(rs) => { self.parse_relay_servers(&rs); }
                        Data::RelayServers(rs) => { self.relay_servers = Arc::new(rs); }
                    }
                }
                res = socket.next() => {
                    match res {
                        Some(Ok((bytes, addr))) => {
                            if let Err(err) = self.handle_udp(&bytes, addr.into(), socket, key).await {
                                log::error!("udp failure: {}", err);
                                return LoopFailure::UdpSocket;
                            }
                        }
                        Some(Err(err)) => {
                            log::error!("udp failure: {}", err);
                            return LoopFailure::UdpSocket;
                        }
                        None => {
                            // unreachable!() ?
                        }
                    }
                }
                res = listener2.accept() => {
                    match res {
                        Ok((stream, addr))  => {
                            stream.set_nodelay(true).ok();
                            self.handle_listener2(stream, addr).await;
                        }
                        Err(err) => {
                           log::error!("listener2.accept failed: {}", err);
                           return LoopFailure::Listener2;
                        }
                    }
                }
                res = listener3.accept() => {
                    match res {
                        Ok((stream, addr))  => {
                            stream.set_nodelay(true).ok();
                            self.handle_listener(stream, addr, key, true).await;
                        }
                        Err(err) => {
                           log::error!("listener3.accept failed: {}", err);
                           return LoopFailure::Listener3;
                        }
                    }
                }
                res = listener.accept() => {
                    match res {
                        Ok((stream, addr)) => {
                            stream.set_nodelay(true).ok();
                            self.handle_listener(stream, addr, key, false).await;
                        }
                       Err(err) => {
                           log::error!("listener.accept failed: {}", err);
                           return LoopFailure::Listener;
                       }
                    }
                }
            }
        }
    }

    #[inline]
    async fn handle_udp(
        &mut self,
        bytes: &BytesMut,
        addr: SocketAddr,
        socket: &mut FramedSocket,
        key: &str,
    ) -> ResultType<()> {
        if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(bytes) {
            match msg_in.union {
                Some(rendezvous_message::Union::RegisterPeer(rp)) => {
                    // B registered
                    if !rp.id.is_empty() {
                        log::trace!("New peer registered: {:?} {:?}", &rp.id, &addr);
                        let request_pk = self.update_addr(rp.id, addr).await;
                        let mut msg_out = RendezvousMessage::new();
                        msg_out.set_register_peer_response(RegisterPeerResponse {
                            request_pk,
                            ..Default::default()
                        });
                        socket.send(&msg_out, addr).await?;
                        if self.inner.serial > rp.serial {
                            let mut msg_out = RendezvousMessage::new();
                            msg_out.set_configure_update(ConfigUpdate {
                                serial: self.inner.serial,
                                rendezvous_servers: (*self.rendezvous_servers).clone(),
                                ..Default::default()
                            });
                            socket.send(&msg_out, addr).await?;
                        }
                    }
                }
                Some(rendezvous_message::Union::RegisterPk(rk)) => {
                    let response = self.handle_register_pk(rk, addr, false).await;
                    match response {
                        Err(err) => {
                            let mut msg_out = RendezvousMessage::new();
                            msg_out.set_register_pk_response(RegisterPkResponse {
                                result: err.into(),
                                ..Default::default()
                            });
                            socket.send(&msg_out, addr).await?;
                        }
                        Ok(res) => {
                            let mut msg_out = RendezvousMessage::new();
                            msg_out.set_register_pk_response(RegisterPkResponse {
                                result: res.into(),
                                ..Default::default()
                            });
                            socket.send(&msg_out, addr).await?;
                        }
                    }
                }
                Some(rendezvous_message::Union::PunchHoleRequest(ph)) => {
                    if self.pm.is_in_memory(&ph.id).await {
                        self.handle_udp_punch_hole_request(addr, ph, key).await?;
                    } else if let Some(permit) = PUNCH_GATE.try_enter() {
                        // not in memory, fetch from db with spawn in case blocking me
                        let mut me = self.clone();
                        let key = key.to_owned();
                        tokio::spawn(async move {
                            let _permit = permit;
                            allow_err!(me.handle_udp_punch_hole_request(addr, ph, &key).await);
                        });
                    } else {
                        PUNCH_DROPS.record();
                    }
                }
                Some(rendezvous_message::Union::PunchHoleSent(phs)) => {
                    self.handle_hole_sent(phs, addr, Some(socket)).await?;
                }
                Some(rendezvous_message::Union::LocalAddr(la)) => {
                    self.handle_local_addr(la, addr, Some(socket)).await?;
                }
                Some(rendezvous_message::Union::ConfigureUpdate(mut cu)) => {
                    if try_into_v4(addr).ip().is_loopback() && cu.serial > self.inner.serial {
                        let mut inner: Inner = (*self.inner).clone();
                        inner.serial = cu.serial;
                        self.inner = Arc::new(inner);
                        self.rendezvous_servers = Arc::new(
                            cu.rendezvous_servers
                                .drain(..)
                                .filter(|x| {
                                    !x.is_empty()
                                        && test_if_valid_server(x, "rendezvous-server").is_ok()
                                })
                                .collect(),
                        );
                        log::info!(
                            "configure updated: serial={} rendezvous-servers={:?}",
                            self.inner.serial,
                            self.rendezvous_servers
                        );
                    }
                }
                Some(rendezvous_message::Union::SoftwareUpdate(su)) => {
                    if !self.inner.version.is_empty() && su.url != self.inner.version {
                        let mut msg_out = RendezvousMessage::new();
                        msg_out.set_software_update(SoftwareUpdate {
                            url: self.inner.software_url.clone(),
                            ..Default::default()
                        });
                        socket.send(&msg_out, addr).await?;
                    }
                }
                _ => {}
            }
        }
        Ok(())
    }

    #[inline]
    async fn handle_tcp(
        &mut self,
        bytes: &[u8],
        sink: &mut Option<Sink>,
        addr: SocketAddr,
        key: &str,
        ws: bool,
    ) -> bool {
        if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(bytes) {
            // log::debug!("Received TCP message from {}: {:?}", addr, msg_in);
            match msg_in.union {
                Some(rendezvous_message::Union::RegisterPeer(rp)) => {
                    // B registered
                    if !rp.id.is_empty() {
                        log::trace!("New peer registered: {:?} {:?}", &rp.id, &addr);
                        let request_pk = self.update_addr(rp.id, addr).await;
                        let mut msg_out = RendezvousMessage::new();
                        msg_out.set_register_peer_response(RegisterPeerResponse {
                            request_pk,
                            ..Default::default()
                        });
                        Self::send_to_sink(sink, msg_out).await;
                        if self.inner.serial > rp.serial {
                            let mut msg_out = RendezvousMessage::new();
                            msg_out.set_configure_update(ConfigUpdate {
                                serial: self.inner.serial,
                                rendezvous_servers: (*self.rendezvous_servers).clone(),
                                ..Default::default()
                            });
                            Self::send_to_sink(sink, msg_out).await;
                        }
                    }
                }
                Some(rendezvous_message::Union::PunchHoleRequest(ph)) => {
                    // there maybe several attempt, so sink can be none
                    if let Some(sink) = sink.take() {
                        self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
                    }
                    allow_err!(self.handle_tcp_punch_hole_request(addr, ph, key, ws).await);
                    return true;
                }
                Some(rendezvous_message::Union::RequestRelay(mut rf)) => {
                    // there maybe several attempt, so sink can be none
                    if let Some(sink) = sink.take() {
                        self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
                    }
                    if let Some(peer) = self.pm.get_in_memory(&rf.id).await {
                        let mut msg_out = RendezvousMessage::new();
                        rf.socket_addr = AddrMangle::encode(addr).into();
                        msg_out.set_request_relay(rf);
                        let peer_addr = peer.read().await.socket_addr;
                        self.send_data(Data::Msg(msg_out.into(), peer_addr)).await;
                    }
                    return true;
                }
                Some(rendezvous_message::Union::RelayResponse(mut rr)) => {
                    let addr_b = AddrMangle::decode(&rr.socket_addr);
                    rr.socket_addr = Default::default();
                    let id = rr.id();
                    if !id.is_empty() {
                        match self.get_pk(&rr.version, id.to_owned()).await {
                            Ok(pk) => rr.set_pk(pk),
                            Err(err) => {
                                log::error!("Failed to sign peer key: {err}");
                                return false;
                            }
                        }
                    }
                    let mut msg_out = RendezvousMessage::new();
                    if !rr.relay_server.is_empty() {
                        if self.is_lan(addr_b) {
                            // https://github.com/rustdesk/rustdesk-server/issues/24
                            rr.relay_server = self.inner.local_ip.clone();
                        } else if rr.relay_server == self.inner.local_ip {
                            rr.relay_server = self.get_relay_server(addr.ip(), addr_b.ip());
                        }
                    }
                    msg_out.set_relay_response(rr);
                    allow_err!(self.send_to_tcp_sync(msg_out, addr_b).await);
                }
                Some(rendezvous_message::Union::PunchHoleSent(phs)) => {
                    allow_err!(self.handle_hole_sent(phs, addr, None).await);
                }
                Some(rendezvous_message::Union::LocalAddr(la)) => {
                    allow_err!(self.handle_local_addr(la, addr, None).await);
                }
                Some(rendezvous_message::Union::TestNatRequest(tar)) => {
                    let mut msg_out = RendezvousMessage::new();
                    let mut res = TestNatResponse {
                        port: addr.port() as _,
                        ..Default::default()
                    };
                    if self.inner.serial > tar.serial {
                        let mut cu = ConfigUpdate::new();
                        cu.serial = self.inner.serial;
                        cu.rendezvous_servers = (*self.rendezvous_servers).clone();
                        res.cu = MessageField::from_option(Some(cu));
                    }
                    msg_out.set_test_nat_response(res);
                    Self::send_to_sink(sink, msg_out).await;
                }
                Some(rendezvous_message::Union::RegisterPk(rk)) => {
                    let response = self.handle_register_pk(rk, addr, ws).await;
                    match response {
                        Err(err) => {
                            let mut msg_out = RendezvousMessage::new();
                            msg_out.set_register_pk_response(RegisterPkResponse {
                                result: err.into(),
                                ..Default::default()
                            });
                            Self::send_to_sink(sink, msg_out).await;
                            return false;
                        }
                        Ok(res) => {
                            let mut msg_out = RendezvousMessage::new();
                            msg_out.set_register_pk_response(RegisterPkResponse {
                                result: res.into(),
                                ..Default::default()
                            });
                            Self::send_to_sink(sink, msg_out).await;
                            if ws {
                                // for ws, we can only get addr when register_pk
                                if let Some(sink) = sink.take() {
                                    self.ws_map.lock().await.insert(try_into_v4(addr), sink);
                                }
                            }
                            return true;
                        }
                    }
                }
                Some(rendezvous_message::Union::KeyExchange(ex)) => {
                    log::trace!("KeyExchange {:?} <- bytes: {:?}", addr, bin2hex(&bytes));
                    if ex.keys.len() != 2 {
                        log::error!("Handshake failed: invalid phase 2 key exchange message");
                        return false;
                    }
                    log::trace!("KeyExchange their_pk: {:?}", bin2hex(&ex.keys[0]));
                    log::trace!("KeyExchange box: {:?}", bin2hex(&ex.keys[1]));
                    let key = match Encrypt::decode(
                        &ex.keys[1],
                        &ex.keys[0],
                        &self.inner.secure_tcp_sk_b,
                    ) {
                        Ok(key) => key,
                        Err(err) => {
                            log::error!("Handshake failed: {err}");
                            return false;
                        }
                    };
                    if let Some(sink) = sink.as_mut() {
                        match sink {
                            Sink::Wss(s) => s.encrypt = Some(Encrypt::new(key)),
                            Sink::Tss(s) => s.encrypt = Some(Encrypt::new(key)),
                        }
                    }
                    log::debug!("KeyExchange symmetric key set");
                    return true;
                }
                Some(rendezvous_message::Union::OnlineRequest(or)) => {
                    let mut states = self.peers_online_state(or.peers).await;
                    let mut msg_out = RendezvousMessage::new();
                    msg_out.set_online_response(OnlineResponse {
                        states: states.into(),
                        ..Default::default()
                    });
                    Self::send_to_sink(sink, msg_out).await;
                }
                _ => {}
            }
        }
        false
    }

    async fn peers_online_state(&mut self, peers: Vec<String>) -> BytesMut {
        let mut states = BytesMut::zeroed((peers.len() + 7) / 8);
        for (i, peer_id) in peers.iter().enumerate() {
            if let Some(peer) = self.pm.get_in_memory(peer_id).await {
                let elapsed = peer.read().await.last_reg_time.elapsed().as_millis() as i32;
                // bytes index from left to right
                let states_idx = i / 8;
                let bit_idx = 7 - i % 8;
                if elapsed < REG_TIMEOUT {
                    states[states_idx] |= 0x01 << bit_idx;
                }
            }
        }
        states
    }

    async fn handle_register_pk(
        &mut self,
        rk: RegisterPk,
        addr: SocketAddr,
        ws: bool,
    ) -> Result<register_pk_response::Result, register_pk_response::Result> {
        validate_register_pk(&rk)?;
        let id = rk.id;
        let ip = addr.ip().to_string();
        if !self.check_ip_blocker(&ip, &id).await {
            return Err(TOO_FREQUENT);
            //return Err(send_rk_res(socket, addr, TOO_FREQUENT).await);
        }
        // Keep the entry alive while this registration is in flight: eviction
        // must never drop a peer that is about to be registered.
        let _pin = self.pm.pin_registration(&id);
        let peer = match self.pm.get_or(&id).await {
            Ok(peer) => peer,
            Err(GetOrError::AtCapacity) => return Err(TOO_FREQUENT),
            // The id's registration state could not be read: never answer as
            // if the id were unregistered.
            Err(GetOrError::Database) => return Err(SERVER_ERROR),
        };
        let (changed, ip_changed) = {
            let peer = peer.read().await;
            if peer.uuid.is_empty() {
                (true, false)
            } else {
                if peer.uuid == rk.uuid {
                    if peer.info.ip != ip && peer.pk != rk.pk {
                        log::warn!(
                            "Peer {} ip/pk mismatch: {}/{:?} vs {}/{:?}",
                            id,
                            ip,
                            rk.pk,
                            peer.info.ip,
                            peer.pk,
                        );
                        drop(peer);
                        return Err(UUID_MISMATCH);
                        //return Err(send_rk_res(socket, addr, UUID_MISMATCH).await);
                    }
                } else {
                    log::warn!(
                        "Peer {} uuid mismatch: {:?} vs {:?}",
                        id,
                        rk.uuid,
                        peer.uuid
                    );
                    drop(peer);
                    return Err(UUID_MISMATCH);
                    //return Err(send_rk_res(socket, addr, UUID_MISMATCH).await);
                }
                let ip_changed = peer.info.ip != ip;
                (
                    peer.uuid != rk.uuid
                        || peer.pk != rk.pk
                        || ip_changed
                        // An entry without a persisted guid never completed
                        // registration: retry the database write.
                        || peer.guid.is_empty(),
                    ip_changed,
                )
            }
        };
        let mut req_pk = peer.read().await.reg_pk;
        if req_pk.1.elapsed().as_secs() > 6 {
            req_pk.0 = 0;
        } else if req_pk.0 > 2 {
            return Err(TOO_FREQUENT);
            //return Err(send_rk_res(socket, addr, TOO_FREQUENT).await);
        }
        req_pk.0 += 1;
        req_pk.1 = Instant::now();
        peer.write().await.reg_pk = req_pk;
        if ip_changed {
            record_ip_change(&id, &ip).await;
        }
        if changed || ws {
            // Update peer info, fix online time not updating during TCP process
            let result = self.pm.update_pk(id, peer, addr, rk.uuid, rk.pk, ip).await;
            if result != register_pk_response::Result::OK {
                // Capacity or database rejection: the client must see it
                // instead of a success that later appears unreachable.
                return Err(result);
            }
        }
        Ok(register_pk_response::Result::OK)
        // let mut msg_out = RendezvousMessage::new();
        // msg_out.set_register_pk_response(RegisterPkResponse {
        //     result: register_pk_response::Result::OK.into(),
        //     ..Default::default()
        // });
        // Ok(msg_out)
    }

    #[inline]
    async fn update_addr(&mut self, id: String, socket_addr: SocketAddr) -> bool {
        let (request_pk, ip_change) = if let Some(old) = self.pm.get_in_memory(&id).await {
            let mut old = old.write().await;
            let ip = socket_addr.ip();
            let ip_change = if old.socket_addr.port() != 0 {
                ip != old.socket_addr.ip()
            } else {
                ip.to_string() != old.info.ip
            } && !ip.is_loopback();
            let request_pk = old.pk.is_empty() || ip_change;
            if !request_pk {
                old.socket_addr = socket_addr;
                old.last_reg_time = Instant::now();
            }
            let ip_change = if ip_change && old.reg_pk.0 <= 2 {
                Some(if old.socket_addr.port() == 0 {
                    old.info.ip.clone()
                } else {
                    old.socket_addr.to_string()
                })
            } else {
                None
            };
            (request_pk, ip_change)
        } else {
            (true, None)
        };
        if let Some(old) = ip_change {
            log::info!("IP change of {} from {} to {}", id, old, socket_addr);
        }
        request_pk
        // let mut msg_out = RendezvousMessage::new();
        // msg_out.set_register_peer_response(RegisterPeerResponse {
        //     request_pk,
        //     ..Default::default()
        // });
        // socket.send(&msg_out, socket_addr).await
    }

    #[inline]
    async fn handle_hole_sent<'a>(
        &mut self,
        phs: PunchHoleSent,
        addr: SocketAddr,
        socket: Option<&'a mut FramedSocket>,
    ) -> ResultType<()> {
        // punch hole sent from B, tell A that B is ready to be connected
        let addr_a = AddrMangle::decode(&phs.socket_addr);
        log::debug!(
            "{} punch hole response to {:?} from {:?}",
            if socket.is_none() { "TCP" } else { "UDP" },
            &addr_a,
            &addr
        );
        let mut msg_out = RendezvousMessage::new();
        let mut p = PunchHoleResponse {
            socket_addr: AddrMangle::encode(addr).into(),
            pk: self.get_pk(&phs.version, phs.id).await?,
            relay_server: phs.relay_server.clone(),
            ..Default::default()
        };
        if let Ok(t) = phs.nat_type.enum_value() {
            p.set_nat_type(t);
        }
        msg_out.set_punch_hole_response(p);
        if let Some(socket) = socket {
            socket.send(&msg_out, addr_a).await?;
        } else {
            self.send_to_tcp(msg_out, addr_a).await;
        }
        Ok(())
    }

    #[inline]
    async fn handle_local_addr<'a>(
        &mut self,
        la: LocalAddr,
        addr: SocketAddr,
        socket: Option<&'a mut FramedSocket>,
    ) -> ResultType<()> {
        // relay local addrs of B to A
        let addr_a = AddrMangle::decode(&la.socket_addr);
        log::debug!(
            "{} local addrs response to {:?} from {:?}",
            if socket.is_none() { "TCP" } else { "UDP" },
            &addr_a,
            &addr
        );
        let mut msg_out = RendezvousMessage::new();
        let mut p = PunchHoleResponse {
            socket_addr: la.local_addr.clone(),
            pk: self.get_pk(&la.version, la.id).await?,
            relay_server: la.relay_server,
            ..Default::default()
        };
        p.set_is_local(true);
        msg_out.set_punch_hole_response(p);
        if let Some(socket) = socket {
            socket.send(&msg_out, addr_a).await?;
        } else {
            self.send_to_tcp(msg_out, addr_a).await;
        }
        Ok(())
    }

    #[inline]
    async fn handle_punch_hole_request(
        &mut self,
        addr: SocketAddr,
        ph: PunchHoleRequest,
        key: &str,
        ws: bool,
    ) -> ResultType<(RendezvousMessage, Option<SocketAddr>)> {
        let mut ph = ph;
        if !key.is_empty() && ph.licence_key != key {
            let mut msg_out = RendezvousMessage::new();
            msg_out.set_punch_hole_response(PunchHoleResponse {
                failure: punch_hole_response::Failure::LICENSE_MISMATCH.into(),
                ..Default::default()
            });
            return Ok((msg_out, None));
        }
        // if secret is not empty check token by jwt
        if MUST_LOGIN.load(Ordering::SeqCst) {
            if ph.token.is_empty() {
                let mut msg_out = RendezvousMessage::new();
                msg_out.set_punch_hole_response(PunchHoleResponse {
                    other_failure: String::from("Connection failed, please login!"),
                    ..Default::default()
                });
                return Ok((msg_out, None));
            } else if !jwt::SECRET.is_empty() {
                let token = ph.token;
                let token = jwt::verify_token(token.as_str());
                if token.is_err() {
                    let mut msg_out = RendezvousMessage::new();
                    msg_out.set_punch_hole_response(PunchHoleResponse {
                        // Prompt to re-login
                        other_failure: String::from("Token error, please log out and log back in!"),
                        ..Default::default()
                    });
                    return Ok((msg_out, None));
                }
            }
        }
        let id = ph.id;
        // punch hole request from A, relay to B,
        // check if in same intranet first,
        // fetch local addrs if in same intranet.
        // because punch hole won't work if in the same intranet,
        // all routers will drop such self-connections.
        if let Some(peer) = self.pm.get(&id).await {
            let (elapsed, peer_addr) = {
                let r = peer.read().await;
                (r.last_reg_time.elapsed().as_millis() as i32, r.socket_addr)
            };
            if elapsed >= REG_TIMEOUT {
                let mut msg_out = RendezvousMessage::new();
                msg_out.set_punch_hole_response(PunchHoleResponse {
                    failure: punch_hole_response::Failure::OFFLINE.into(),
                    ..Default::default()
                });
                return Ok((msg_out, None));
            }
            let mut msg_out = RendezvousMessage::new();
            let peer_is_lan = self.is_lan(peer_addr);
            let is_lan = self.is_lan(addr);
            let mut relay_server = self.get_relay_server(addr.ip(), peer_addr.ip());
            if ALWAYS_USE_RELAY.load(Ordering::SeqCst) || (peer_is_lan ^ is_lan) {
                if peer_is_lan {
                    // https://github.com/rustdesk/rustdesk-server/issues/24
                    relay_server = self.inner.local_ip.clone()
                }
                ph.nat_type = NatType::SYMMETRIC.into(); // will force relay
            }
            let same_intranet: bool = !ws
                && (peer_is_lan && is_lan || {
                    match (peer_addr, addr) {
                        (SocketAddr::V4(a), SocketAddr::V4(b)) => a.ip() == b.ip(),
                        (SocketAddr::V6(a), SocketAddr::V6(b)) => a.ip() == b.ip(),
                        _ => false,
                    }
                });
            let socket_addr = AddrMangle::encode(addr).into();
            if same_intranet {
                log::debug!(
                    "Fetch local addr {:?} {:?} request from {:?}",
                    id,
                    peer_addr,
                    addr
                );
                msg_out.set_fetch_local_addr(FetchLocalAddr {
                    socket_addr,
                    relay_server,
                    ..Default::default()
                });
            } else {
                log::debug!(
                    "Punch hole {:?} {:?} request from {:?}",
                    id,
                    peer_addr,
                    addr
                );
                msg_out.set_punch_hole(PunchHole {
                    socket_addr,
                    nat_type: ph.nat_type,
                    relay_server,
                    ..Default::default()
                });
            }
            //
            Ok((msg_out, Some(peer_addr)))
        } else {
            let mut msg_out = RendezvousMessage::new();
            msg_out.set_punch_hole_response(PunchHoleResponse {
                failure: punch_hole_response::Failure::ID_NOT_EXIST.into(),
                ..Default::default()
            });
            Ok((msg_out, None))
        }
    }

    #[inline]
    async fn handle_online_request(
        &mut self,
        stream: &mut FramedStream,
        peers: Vec<String>,
    ) -> ResultType<()> {
        let mut states = self.peers_online_state(peers).await;

        let mut msg_out = RendezvousMessage::new();
        msg_out.set_online_response(OnlineResponse {
            states: states.into(),
            ..Default::default()
        });
        stream.send(&msg_out).await?;

        Ok(())
    }

    /// Deliver a control message to the consumer loop, applying backpressure
    /// to connection tasks instead of letting the queue grow.
    async fn send_data(&self, data: Data) {
        if self.tx.send(data).await.is_err() {
            log::debug!("rendezvous control queue closed");
        }
    }

    /// Non-blocking variant for the consumer loop itself: awaiting on its own
    /// queue would deadlock when the queue is full.
    fn try_send_data(&self, data: Data) {
        match self.tx.try_send(data) {
            Ok(()) => {}
            Err(mpsc::error::TrySendError::Full(_)) => DATA_DROPS.record(),
            Err(mpsc::error::TrySendError::Closed(_)) => {}
        }
    }

    #[inline]
    async fn send_to_tcp(&mut self, msg: RendezvousMessage, addr: SocketAddr) {
        let mut tcp = self.tcp_punch.lock().await.remove(&try_into_v4(addr));
        tokio::spawn(async move {
            Self::send_to_sink(&mut tcp, msg).await;
        });
    }

    #[inline]
    async fn send_to_sink(sink: &mut Option<Sink>, msg: RendezvousMessage) {
        if let Some(sink) = sink.as_mut() {
            sink.send(&msg).await;
        }
    }

    #[inline]
    async fn send_to_tcp_sync(
        &mut self,
        msg: RendezvousMessage,
        addr: SocketAddr,
    ) -> ResultType<()> {
        let mut sink = self.tcp_punch.lock().await.remove(&try_into_v4(addr));
        Self::send_to_sink(&mut sink, msg).await;
        Ok(())
    }

    #[inline]
    async fn handle_tcp_punch_hole_request(
        &mut self,
        addr: SocketAddr,
        ph: PunchHoleRequest,
        key: &str,
        ws: bool,
    ) -> ResultType<()> {
        let (msg, to_addr) = self.handle_punch_hole_request(addr, ph, key, ws).await?;
        if let Some(addr) = to_addr {
            let mut sink = self.ws_map.lock().await.remove(&try_into_v4(addr));
            if let Some(s) = sink.as_mut() {
                s.send(&msg).await;
            } else {
                self.send_data(Data::Msg(msg.into(), addr)).await;
            }
        } else {
            self.send_to_tcp_sync(msg, addr).await?;
        }
        Ok(())
    }

    #[inline]
    async fn handle_udp_punch_hole_request(
        &mut self,
        addr: SocketAddr,
        ph: PunchHoleRequest,
        key: &str,
    ) -> ResultType<()> {
        let (msg, to_addr) = self.handle_punch_hole_request(addr, ph, key, false).await?;
        // Runs inside the consumer loop for datagrams, so it must never await
        // on the queue it feeds; a full queue drops the response and the client
        // retries.
        self.try_send_data(Data::Msg(
            msg.into(),
            match to_addr {
                Some(addr) => addr,
                None => addr,
            },
        ));
        Ok(())
    }

    async fn check_ip_blocker(&self, ip: &str, id: &str) -> bool {
        let mut lock = IP_BLOCKER.lock().await;
        ip_blocker_allow(&mut lock, ip, id, Instant::now(), max_tracked_ips())
    }

    fn parse_relay_servers(&mut self, relay_servers: &str) {
        let rs = get_servers(relay_servers, "relay-servers");
        self.relay_servers0 = Arc::new(rs);
        self.relay_servers = self.relay_servers0.clone();
    }

    fn get_relay_server(&self, _pa: IpAddr, _pb: IpAddr) -> String {
        if self.relay_servers.is_empty() {
            return "".to_owned();
        } else if self.relay_servers.len() == 1 {
            return self.relay_servers[0].clone();
        }
        let i = ROTATION_RELAY_SERVER.fetch_add(1, Ordering::SeqCst) % self.relay_servers.len();
        self.relay_servers[i].clone()
    }

    async fn check_cmd(&self, cmd: &str) -> String {
        use std::fmt::Write as _;

        let mut res = "".to_owned();
        let mut fds = cmd.trim().split(' ');
        match fds.next() {
            Some("h") => {
                res = format!(
                    "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
                    "relay-servers(rs) <separated by ,>",
                    "reload-geo(rg)",
                    "ip-blocker(ib) [<ip>|<number>] [-]",
                    "ip-changes(ic) [<id>|<number>] [-]",
                    "always-use-relay(aur) [Y|N]",
                    "test-geo(tg) <ip1> <ip2>",
                    "must-login(ml) [Y|N]",
                    "peer-counts",
                    "metrics",
                    "limits(l)",
                )
            }
            Some("relay-servers" | "rs") => {
                if let Some(rs) = fds.next() {
                    self.send_data(Data::RelayServers0(rs.to_owned())).await;
                } else {
                    for ip in self.relay_servers.iter() {
                        let _ = writeln!(res, "{ip}");
                    }
                }
            }
            Some("ip-blocker" | "ib") => {
                let mut lock = IP_BLOCKER.lock().await;
                lock.retain(|&_, (a, b)| {
                    a.1.elapsed().as_secs() <= IP_BLOCK_DUR
                        || b.1.elapsed().as_secs() <= DAY_SECONDS
                });
                res = format!("{}\n", lock.len());
                let ip = fds.next();
                let mut start = ip.map(|x| x.parse::<i32>().unwrap_or(-1)).unwrap_or(-1);
                if start < 0 {
                    if let Some(ip) = ip {
                        if let Some((a, b)) = lock.get(ip) {
                            let _ = writeln!(
                                res,
                                "{}/{}s {}/{}s",
                                a.0,
                                a.1.elapsed().as_secs(),
                                b.0.len(),
                                b.1.elapsed().as_secs()
                            );
                        }
                        if fds.next() == Some("-") {
                            lock.remove(ip);
                        }
                    } else {
                        start = 0;
                    }
                }
                if start >= 0 {
                    let mut it = lock.iter();
                    for i in 0..(start + 10) {
                        let x = it.next();
                        if x.is_none() {
                            break;
                        }
                        if i < start {
                            continue;
                        }
                        if let Some((ip, (a, b))) = x {
                            let _ = writeln!(
                                res,
                                "{}: {}/{}s {}/{}s",
                                ip,
                                a.0,
                                a.1.elapsed().as_secs(),
                                b.0.len(),
                                b.1.elapsed().as_secs()
                            );
                        }
                    }
                }
            }
            Some("ip-changes" | "ic") => {
                let mut lock = IP_CHANGES.lock().await;
                lock.retain(|&_, v| v.0.elapsed().as_secs() < IP_CHANGE_DUR_X2 && v.1.len() > 1);
                res = format!("{}\n", lock.len());
                let id = fds.next();
                let mut start = id.map(|x| x.parse::<i32>().unwrap_or(-1)).unwrap_or(-1);
                if !(0..=10_000_000).contains(&start) {
                    if let Some(id) = id {
                        if let Some((tm, ips)) = lock.get(id) {
                            let _ = writeln!(res, "{}s {:?}", tm.elapsed().as_secs(), ips);
                        }
                        if fds.next() == Some("-") {
                            lock.remove(id);
                        }
                    } else {
                        start = 0;
                    }
                }
                if start >= 0 {
                    let mut it = lock.iter();
                    for i in 0..(start + 10) {
                        let x = it.next();
                        if x.is_none() {
                            break;
                        }
                        if i < start {
                            continue;
                        }
                        if let Some((id, (tm, ips))) = x {
                            let _ = writeln!(res, "{}: {}s {:?}", id, tm.elapsed().as_secs(), ips,);
                        }
                    }
                }
            }
            Some("always-use-relay" | "aur") => {
                if let Some(rs) = fds.next() {
                    if rs.to_uppercase() == "Y" {
                        ALWAYS_USE_RELAY.store(true, Ordering::SeqCst);
                    } else {
                        ALWAYS_USE_RELAY.store(false, Ordering::SeqCst);
                    }
                } else {
                    let _ = writeln!(
                        res,
                        "ALWAYS_USE_RELAY: {:?}",
                        ALWAYS_USE_RELAY.load(Ordering::SeqCst)
                    );
                }
            }
            Some("test-geo" | "tg") => {
                if let Some(rs) = fds.next() {
                    if let Ok(a) = rs.parse::<IpAddr>() {
                        if let Some(rs) = fds.next() {
                            if let Ok(b) = rs.parse::<IpAddr>() {
                                res = format!("{:?}", self.get_relay_server(a, b));
                            }
                        } else {
                            res = format!("{:?}", self.get_relay_server(a, a));
                        }
                    }
                }
            }
            Some("peer-counts") => {
                let online = self.pm.online_count(REG_TIMEOUT as u128).await;
                match self.pm.db.count_peers().await {
                    Ok(registered) => {
                        let _ = writeln!(res, "{} {}", registered, online);
                    }
                    Err(err) => log::error!("peer-counts: {}", err),
                }
            }
            Some("metrics") => {
                // Aggregate counters only: no peer id, IP or UUID is exported.
                // Each value is read under a brief lock or a relaxed atomic
                // load; no lock is held across an await.
                let snapshot = admission().snapshot();
                let peers_in_memory = self.pm.in_memory_count().await;
                let online_peers = self.pm.online_count(REG_TIMEOUT as u128).await;
                let ip_blocker_entries = IP_BLOCKER.lock().await.len();
                let ip_changes_entries = IP_CHANGES.lock().await.len();
                let registered_peers = match self.pm.db.count_peers().await {
                    Ok(count) => Some(count),
                    Err(err) => {
                        // Unknown is omitted, never reported as zero.
                        log::debug!("metrics: registered peers unavailable: {}", err);
                        None
                    }
                };
                let mut metrics = serde_json::Map::new();
                metrics.insert("version".into(), crate::version::VERSION.into());
                if let Some(uptime) = uptime_secs() {
                    metrics.insert("uptime_secs".into(), uptime.into());
                }
                metrics.insert("connections".into(), (snapshot.connections as u64).into());
                metrics.insert(
                    "connections_limit".into(),
                    (snapshot.limits.max_connections as u64).into(),
                );
                metrics.insert(
                    "per_ip_entries".into(),
                    (snapshot.per_ip.len() as u64).into(),
                );
                metrics.insert(
                    "per_ip_limit".into(),
                    (snapshot.limits.max_connections_per_ip as u64).into(),
                );
                metrics.insert("peers_in_memory".into(), (peers_in_memory as u64).into());
                metrics.insert(
                    "peers_in_memory_limit".into(),
                    (self.pm.max_peers() as u64).into(),
                );
                if let Some(registered_peers) = registered_peers {
                    metrics.insert("registered_peers".into(), registered_peers.into());
                }
                metrics.insert("online_peers".into(), (online_peers as u64).into());
                metrics.insert(
                    "ip_blocker_entries".into(),
                    (ip_blocker_entries as u64).into(),
                );
                metrics.insert(
                    "ip_changes_entries".into(),
                    (ip_changes_entries as u64).into(),
                );
                metrics.insert("ip_tracked_limit".into(), (max_tracked_ips() as u64).into());
                metrics.insert(
                    "data_queue_capacity".into(),
                    (self.tx.max_capacity() as u64).into(),
                );
                metrics.insert(
                    "data_queue_drops".into(),
                    (DATA_DROPS.total() as u64).into(),
                );
                metrics.insert(
                    "punch_tasks_limit".into(),
                    (MAX_CONCURRENT_PUNCH_TASKS as u64).into(),
                );
                metrics.insert(
                    "punch_tasks_available".into(),
                    (PUNCH_GATE.available() as u64).into(),
                );
                metrics.insert("punch_drops".into(), (PUNCH_DROPS.total() as u64).into());
                metrics.insert(
                    "admission_rejections".into(),
                    (ADMISSION_REJECTIONS.total() as u64).into(),
                );
                metrics.insert(
                    "peer_map_rejections".into(),
                    (PEER_MAP_REJECTIONS.total() as u64).into(),
                );
                metrics.insert(
                    "registered_peer_rejections".into(),
                    (REGISTERED_PEER_REJECTIONS.total() as u64).into(),
                );
                metrics.insert(
                    "must_login".into(),
                    MUST_LOGIN.load(Ordering::SeqCst).into(),
                );
                metrics.insert(
                    "always_use_relay".into(),
                    ALWAYS_USE_RELAY.load(Ordering::SeqCst).into(),
                );
                // Exactly one line: the Go command channel is plain text.
                res = format!("{}\n", serde_json::Value::Object(metrics));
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
            Some("must-login" | "ml") => {
                if let Some(rs) = fds.next() {
                    if rs.to_uppercase() == "Y" {
                        MUST_LOGIN.store(true, Ordering::SeqCst);
                    } else {
                        MUST_LOGIN.store(false, Ordering::SeqCst);
                    }
                } else {
                    let _ = writeln!(res, "MUST_LOGIN: {:?}", MUST_LOGIN.load(Ordering::SeqCst));
                }
            }
            _ => {}
        }
        res
    }

    async fn handle_listener2(&self, stream: TcpStream, addr: SocketAddr) {
        let mut rs = self.clone();
        let ip = try_into_v4(addr).ip();
        if ip.is_loopback() {
            // The loopback admin CLI on the NAT port is exempt from admission.
            tokio::spawn(async move {
                let mut stream = stream;
                let mut buffer = [0; 1024];
                if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                    if let Ok(data) = std::str::from_utf8(&buffer[..n]) {
                        let res = rs.check_cmd(data).await;
                        if let Err(e) = stream.write_all(res.as_bytes()).await {
                            log::warn!("Failed to write ID server command response: {}", e);
                        }
                    }
                }
            });
            return;
        }
        let admission = admission();
        let connection = match admission.try_connection() {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr, "nat");
                return;
            }
        };
        let ip_guard = match admission.try_ip(ip) {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr, "nat");
                return;
            }
        };
        let mut stream = FramedStream::from(stream, addr);
        stream.set_max_packet_length(max_message_bytes());
        stream.set_send_timeout(SEND_TIMEOUT_MS);
        tokio::spawn(async move {
            let _admission = ConnectionAdmission {
                _connection: connection,
                _ip: ip_guard,
            };
            let mut stream = stream;
            if let Some(Ok(bytes)) = stream.next_timeout(30_000).await {
                if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(&bytes) {
                    match msg_in.union {
                        Some(rendezvous_message::Union::TestNatRequest(_)) => {
                            let mut msg_out = RendezvousMessage::new();
                            msg_out.set_test_nat_response(TestNatResponse {
                                port: addr.port() as _,
                                ..Default::default()
                            });
                            stream.send(&msg_out).await.ok();
                        }
                        Some(rendezvous_message::Union::OnlineRequest(or)) => {
                            allow_err!(rs.handle_online_request(&mut stream, or.peers).await);
                        }
                        _ => {}
                    }
                }
            }
        });
    }

    async fn handle_listener(&self, stream: TcpStream, addr: SocketAddr, key: &str, ws: bool) {
        log::debug!("Tcp connection from {:?}, ws: {}", addr, ws);
        let admission = admission();
        let kind = if ws { "ws" } else { "tcp" };
        let connection = match admission.try_connection() {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr, kind);
                return;
            }
        };
        let ip = match admission.try_ip(try_into_v4(addr).ip()) {
            Ok(guard) => guard,
            Err(reason) => {
                log_admission_rejection(reason, addr, kind);
                return;
            }
        };
        let mut rs = self.clone();
        let key = key.to_owned();
        tokio::spawn(async move {
            allow_err!(
                rs.handle_listener_inner(
                    stream,
                    addr,
                    &key,
                    ws,
                    admission,
                    ConnectionAdmission {
                        _connection: connection,
                        _ip: ip,
                    },
                )
                .await
            );
        });
    }

    #[inline]
    async fn handle_listener_inner(
        &mut self,
        stream: TcpStream,
        mut addr: SocketAddr,
        key: &str,
        ws: bool,
        admission: Arc<Admission>,
        admission_guards: ConnectionAdmission,
    ) -> ResultType<()> {
        let mut sink;
        if ws {
            use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
            let peer_ip = try_into_v4(addr).ip();
            // The callback mutably borrows `addr`, so log through a copy.
            let upgrade_addr = addr;
            let callback = |req: &Request, response: Response| {
                // Only a configured reverse proxy may speak for the client.
                if let Some(ip) = forwarded_client_ip(peer_ip, req.headers()) {
                    addr.set_ip(ip);
                }
                Ok(response)
            };
            let ws_stream = match accept_ws_upgrade(
                stream,
                callback,
                WS_UPGRADE_TIMEOUT_MS,
                upgrade_addr,
                max_message_bytes(),
            )
            .await?
            {
                Some(ws_stream) => ws_stream,
                None => return Ok(()),
            };
            // Hand the per-IP reservation to the identity the proxy resolved,
            // releasing the socket reservation first so the connection is
            // never counted twice.
            let ConnectionAdmission {
                _connection: connection,
                _ip: ip,
            } = admission_guards;
            let ip = match transfer_ip_reservation(&admission, ip, try_into_v4(addr).ip()) {
                Ok(guard) => guard,
                Err(reason) => {
                    log_admission_rejection(reason, addr, "ws");
                    return Ok(());
                }
            };
            let _admission = ConnectionAdmission {
                _connection: connection,
                _ip: ip,
            };
            let (a, mut b) = ws_stream.split();
            sink = Some(Sink::Wss(SafeWsSink {
                sink: a,
                encrypt: None,
            }));
            loop {
                match timeout(30_000, b.next()).await {
                    Ok(Some(Ok(msg))) => {
                        if let tungstenite::Message::Binary(bytes) = msg {
                            if !self.handle_tcp(&bytes, &mut sink, addr, key, ws).await {
                                break;
                            }
                        }
                    }
                    // Log a protocol/codec error once per connection: an
                    // over-cap message must not look like a normal close.
                    Ok(Some(Err(err))) => {
                        log::warn!("WebSocket error from {}: {}", addr, err);
                        break;
                    }
                    Ok(None) => break,
                    Err(_) => break,
                }
            }
        } else {
            let _admission = admission_guards;
            let mut framed = Framed::new(stream, BytesCodec::new());
            framed
                .codec_mut()
                .set_max_packet_length(max_message_bytes());
            let (a, mut b) = framed.split();
            sink = Some(Sink::Tss(SafeTcpStreamSink {
                sink: a,
                encrypt: None,
            }));
            // Avoid key exchange if answering on nat helper port
            if !key.is_empty() {
                self.key_exchange_phase1(addr, &mut sink).await?;
            }
            loop {
                match timeout(30_000, b.next()).await {
                    Ok(Some(Ok(mut bytes))) => {
                        // log::debug!("receive tcp data from {:?} {:?}", addr, bytes);
                        if let Some(Sink::Tss(s)) = sink.as_mut() {
                            if let Some(key) = s.encrypt.as_mut() {
                                if let Err(err) = key.dec(&mut bytes) {
                                    log::error!("dec tcp data from {:?} err: {:?}", addr, err);
                                    break;
                                }
                            }
                        }
                        if !self.handle_tcp(&bytes, &mut sink, addr, key, ws).await {
                            break;
                        }
                    }
                    // Log a codec error once per connection: an over-cap frame
                    // must not look like a normal close.
                    Ok(Some(Err(err))) => {
                        log::warn!("TCP error from {}: {}", addr, err);
                        break;
                    }
                    Ok(None) => break,
                    Err(_) => break,
                }
            }
        }
        if sink.is_none() {
            self.tcp_punch.lock().await.remove(&try_into_v4(addr));
        }
        // A ws sink parked in ws_map belongs to this connection: drop it when
        // the connection ends instead of leaking the entry and its socket. Only
        // a WebSocket connection owns such an entry.
        if remove_ws_entry(&self.ws_map, addr, ws).await {
            log::debug!("removed ws_map entry for {:?}", addr);
        }
        log::debug!("Tcp connection from {:?} closed", addr);
        Ok(())
    }

    #[inline]
    async fn get_pk(&mut self, version: &str, id: String) -> ResultType<Bytes> {
        let Some(sk) = self.inner.sk.as_ref().filter(|_| !version.is_empty()) else {
            return Ok(Bytes::new());
        };
        let Some(peer) = self.pm.get(&id).await else {
            return Ok(Bytes::new());
        };
        let pk = peer.read().await.pk.clone();
        let message = hbb_common::rendezvous_proto::IdPk {
            id,
            pk,
            ..Default::default()
        }
        .write_to_bytes()?;
        Ok(Bytes::from(sign::sign(&message, sk)?))
    }

    #[inline]
    fn get_server_sk(key: &str) -> ResultType<(String, Option<sign::SecretKey>)> {
        let mut out_sk = None;
        let mut key = key.to_owned();
        if let Ok(sk) = base64::decode(&key) {
            if sk.len() == sign::SECRETKEYBYTES {
                log::info!("The key is a crypto private key");
                key = base64::encode(&sk[(sign::SECRETKEYBYTES / 2)..]);
                let mut tmp = [0u8; sign::SECRETKEYBYTES];
                tmp[..].copy_from_slice(&sk);
                out_sk = Some(sign::SecretKey::from_bytes_exact(tmp));
            }
        }

        if key.is_empty() || key == "-" || key == "_" {
            let (pk, sk) = crate::common::gen_sk(0)?;
            out_sk = sk;
            if !key.is_empty() {
                key = pk;
            }
        }

        if !key.is_empty() {
            log::info!("Key: {}", key);
        }
        Ok((key, out_sk))
    }

    #[inline]
    fn is_lan(&self, addr: SocketAddr) -> bool {
        if let Some(network) = &self.inner.mask {
            match addr {
                SocketAddr::V4(v4_socket_addr) => {
                    return network.contains(*v4_socket_addr.ip());
                }

                SocketAddr::V6(v6_socket_addr) => {
                    if let Some(v4_addr) = v6_socket_addr.ip().to_ipv4() {
                        return network.contains(v4_addr);
                    }
                }
            }
        }
        false
    }

    async fn key_exchange_phase1(
        &mut self,
        addr: SocketAddr,
        sink: &mut Option<Sink>,
    ) -> ResultType<()> {
        let mut msg_out = RendezvousMessage::new();
        log::debug!("KeyExchange phase 1: send our pk for this tcp connection in a message signed with our server key");
        let sk = &self.inner.sk;
        match sk {
            Some(sk) => {
                let sm = sign::sign(self.inner.secure_tcp_pk_b.as_bytes(), sk)?;

                let bytes_sm = Bytes::from(sm);
                msg_out.set_key_exchange(KeyExchange {
                    keys: vec![bytes_sm],
                    ..Default::default()
                });
                log::trace!(
                    "KeyExchange {:?} -> bytes: {:?}",
                    addr,
                    bin2hex(&msg_out.write_to_bytes()?)
                );
                Self::send_to_sink(sink, msg_out).await;
            }
            None => {}
        }
        Ok(())
    }
}

async fn check_relay_servers(rs0: Arc<RelayServers>, tx: Sender) {
    let mut futs = Vec::new();
    let rs = Arc::new(Mutex::new(Vec::new()));
    for x in rs0.iter() {
        let mut host = x.to_owned();
        if !host.contains(':') {
            host = format!("{}:{}", host, config::RELAY_PORT);
        }
        let rs = rs.clone();
        let x = x.clone();
        futs.push(tokio::spawn(async move {
            if FramedStream::new(&host, None, CHECK_RELAY_TIMEOUT)
                .await
                .is_ok()
            {
                rs.lock().await.push(x);
            }
        }));
    }
    join_all(futs).await;
    log::debug!("check_relay_servers");
    let rs = std::mem::take(&mut *rs.lock().await);
    if !rs.is_empty() {
        tx.send(Data::RelayServers(rs)).await.ok();
    }
}

// temp solution to solve udp socket failure
async fn test_hbbs(addr: SocketAddr) -> ResultType<()> {
    let mut addr = addr;
    if addr.ip().is_unspecified() {
        addr.set_ip(if addr.is_ipv4() {
            IpAddr::V4(Ipv4Addr::LOCALHOST)
        } else {
            IpAddr::V6(Ipv6Addr::LOCALHOST)
        });
    }

    let mut socket = FramedSocket::new(config::Config::get_any_listen_addr(addr.is_ipv4())).await?;
    let mut msg_out = RendezvousMessage::new();
    msg_out.set_register_peer(RegisterPeer {
        id: "(:test_hbbs:)".to_owned(),
        ..Default::default()
    });
    let mut last_time_recv = Instant::now();

    let mut timer = interval(Duration::from_secs(1));
    loop {
        tokio::select! {
          _ = timer.tick() => {
              if last_time_recv.elapsed().as_secs() > 12 {
                  bail!("Timeout of test_hbbs");
              }
              socket.send(&msg_out, addr).await?;
          }
          Some(Ok((bytes, _))) = socket.next() => {
              if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(&bytes) {
                 log::trace!("Recv {:?} of test_hbbs", msg_in);
                 last_time_recv = Instant::now();
              }
          }
        }
    }
}

/// Validate the shape of a registration before it touches the in-memory map
/// or the database. Real ids are numeric (auto id), hostname-derived or custom
/// printable ASCII; uuid is a machine UID and pk a public key.
fn validate_register_pk(rk: &RegisterPk) -> Result<(), register_pk_response::Result> {
    let invalid = |reason: &str| {
        INVALID_REGISTRATIONS.record_with(|total| {
            format!(
                "invalid registration of {:?}: {}, {} so far",
                rk.id, reason, total
            )
        });
        Err(INVALID_ID_FORMAT)
    };
    let valid_id = |id: &str| {
        (MIN_ID_BYTES..=MAX_ID_BYTES).contains(&id.len())
            && id.bytes().all(|byte| byte.is_ascii_graphic())
    };
    if !valid_id(&rk.id) {
        return invalid(&format!(
            "id must be {}..={} printable ASCII bytes without whitespace",
            MIN_ID_BYTES, MAX_ID_BYTES
        ));
    }
    if !rk.old_id.is_empty() && !valid_id(&rk.old_id) {
        return invalid("old_id has the same shape limits as id");
    }
    if rk.uuid.is_empty() || rk.uuid.len() > MAX_UUID_BYTES {
        return invalid(&format!("uuid must be 1..={} bytes", MAX_UUID_BYTES));
    }
    if rk.pk.is_empty() || rk.pk.len() > MAX_PK_BYTES {
        return invalid(&format!("pk must be 1..={} bytes", MAX_PK_BYTES));
    }
    Ok(())
}

#[inline]
async fn send_rk_res(
    socket: &mut FramedSocket,
    addr: SocketAddr,
    res: register_pk_response::Result,
) -> ResultType<()> {
    let mut msg_out = RendezvousMessage::new();
    msg_out.set_register_pk_response(RegisterPkResponse {
        result: res.into(),
        ..Default::default()
    });
    socket.send(&msg_out, addr).await
}

async fn create_udp_listener(port: i32, rmem: usize) -> ResultType<FramedSocket> {
    let addr = SocketAddr::new(IpAddr::V6(Ipv6Addr::UNSPECIFIED), port as _);
    if let Ok(s) = FramedSocket::new_reuse(&addr, true, rmem).await {
        log::debug!("listen on udp {:?}", s.local_addr());
        return Ok(s);
    }
    let addr = SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), port as _);
    let s = FramedSocket::new_reuse(&addr, true, rmem).await?;
    log::debug!("listen on udp {:?}", s.local_addr());
    Ok(s)
}

#[inline]
async fn create_tcp_listener(port: i32) -> ResultType<TcpListener> {
    let s = listen_any(port as _).await?;
    log::debug!("listen on tcp {:?}", s.local_addr());
    Ok(s)
}

#[cfg(test)]
mod admission_tests {
    use super::*;

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    fn limits(connections: usize, per_ip: usize) -> AdmissionLimits {
        AdmissionLimits {
            max_connections: connections,
            max_connections_per_ip: per_ip,
        }
    }

    #[test]
    fn connection_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(limits(2, 100)));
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
    fn per_ip_cap_enforced_and_released() {
        let admission = Arc::new(Admission::new(limits(100, 2)));
        let a = ip("198.51.100.1");
        let b = ip("198.51.100.2");
        let a1 = admission.try_ip(a).unwrap();
        let a2 = admission.try_ip(a).unwrap();
        assert_eq!(admission.try_ip(a).err(), Some("per-ip connection cap"));
        let b1 = admission.try_ip(b).unwrap();
        assert_eq!(admission.snapshot().per_ip, vec![(a, 2), (b, 1)]);
        drop(a1);
        drop(a2);
        // The other source is unaffected by A's disconnect.
        assert_eq!(admission.snapshot().per_ip, vec![(b, 1)]);
        let a3 = admission.try_ip(a).unwrap();
        drop((a3, b1));
        assert!(admission.snapshot().per_ip.is_empty());
    }

    #[test]
    fn ip_reservation_transfer_never_double_counts() {
        let admission = Arc::new(Admission::new(limits(100, 1)));
        let socket_ip = ip("127.0.0.1");
        let client_ip = ip("203.0.113.30");
        let guard = admission.try_ip(socket_ip).unwrap();
        let guard = transfer_ip_reservation(&admission, guard, client_ip).unwrap();
        // The socket-IP reservation is gone, not merely added to.
        assert_eq!(admission.snapshot().per_ip, vec![(client_ip, 1)]);

        // A failed transfer has already released the old reservation, so the
        // caller rejects the connection instead of leaving it mischarged.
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

    #[tokio::test]
    async fn reservations_release_when_a_connection_task_ends() {
        let admission = Arc::new(Admission::new(limits(1, 1)));
        let task_admission = admission.clone();
        let task = tokio::spawn(async move {
            let _connection = task_admission.try_connection().unwrap();
            let _ip = task_admission.try_ip(ip("198.51.100.4")).unwrap();
            std::future::pending::<()>().await;
        });
        for _ in 0..1000 {
            if admission.snapshot().connections == 1 {
                break;
            }
            tokio::task::yield_now().await;
        }
        assert_eq!(admission.snapshot().connections, 1);
        assert_eq!(admission.snapshot().per_ip.len(), 1);
        task.abort();
        assert!(task.await.is_err());
        let snapshot = admission.snapshot();
        assert_eq!(snapshot.connections, 0);
        assert!(snapshot.per_ip.is_empty());
        // Capacity is usable again.
        assert!(admission.try_connection().is_ok());
    }

    #[test]
    fn punch_gate_caps_concurrent_tasks() {
        let gate = PunchGate::new(2);
        let first = gate.try_enter().unwrap();
        let second = gate.try_enter().unwrap();
        assert!(gate.try_enter().is_none());
        drop(first);
        let third = gate.try_enter().unwrap();
        assert_eq!(gate.available(), 0);
        drop((second, third));
        assert_eq!(gate.available(), 2);
    }

    #[tokio::test]
    async fn punch_permit_is_released_when_the_task_ends() {
        let gate = Arc::new(PunchGate::new(1));
        let task_gate = gate.clone();
        let task = tokio::spawn(async move {
            let _permit = task_gate.try_enter().unwrap();
            std::future::pending::<()>().await;
        });
        for _ in 0..1000 {
            if gate.available() == 0 {
                break;
            }
            tokio::task::yield_now().await;
        }
        assert_eq!(gate.available(), 0);
        task.abort();
        task.await.ok();
        assert_eq!(gate.available(), 1);
    }

    #[test]
    fn drop_counter_counts_and_rate_limits_its_log() {
        let counter = DropCounter::new("test item");
        assert_eq!(counter.total(), 0);
        counter.record();
        assert_eq!(counter.total(), 1);
        for _ in 1..DROP_LOG_EVERY {
            counter.record();
        }
        assert_eq!(counter.total(), DROP_LOG_EVERY);
        assert!(should_log_drop(1));
        assert!(!should_log_drop(2));
        assert!(should_log_drop(DROP_LOG_EVERY));
        assert!(!should_log_drop(DROP_LOG_EVERY + 1));
        assert!(should_log_drop(DROP_LOG_EVERY * 2));
    }

    #[tokio::test]
    async fn bounded_data_channel_drops_instead_of_growing() {
        let (tx, mut rx) = mpsc::channel::<Data>(1);
        let msg = || Data::RelayServers0("relay".to_owned());
        tx.try_send(msg()).unwrap();
        assert!(matches!(
            tx.try_send(msg()),
            Err(mpsc::error::TrySendError::Full(_))
        ));
        // Draining one slot admits exactly one more; the queue never exceeds its bound.
        assert!(rx.recv().await.is_some());
        tx.try_send(msg()).unwrap();
    }

    type TestReadHalf =
        hbb_common::futures_util::stream::SplitStream<Framed<TcpStream, BytesCodec>>;

    async fn framed_sink() -> (Sink, TestReadHalf) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let (accepted, _client) = tokio::join!(listener.accept(), TcpStream::connect(addr));
        let (stream, _) = accepted.unwrap();
        let (sink, read_half) = Framed::new(stream, BytesCodec::new()).split();
        (
            Sink::Tss(SafeTcpStreamSink {
                sink,
                encrypt: None,
            }),
            read_half,
        )
    }

    #[tokio::test]
    async fn ws_map_entry_is_removed_only_by_a_ws_connection() {
        let (sink, _read) = framed_sink().await;
        let (other_sink, _other_read) = framed_sink().await;
        let map: Mutex<HashMap<SocketAddr, Sink>> = Mutex::new(HashMap::new());
        let addr: SocketAddr = "198.51.100.9:4000".parse().unwrap();
        let other: SocketAddr = "198.51.100.10:4000".parse().unwrap();
        {
            let mut map = map.lock().await;
            map.insert(addr, sink);
            map.insert(other, other_sink);
        }
        // A TCP connection ending at the same address must not remove the WS
        // connection's parked sink.
        assert!(!remove_ws_entry(&map, addr, false).await);
        assert!(map.lock().await.contains_key(&addr));
        assert!(remove_ws_entry(&map, addr, true).await);
        // Removing twice is a no-op, and the other connection's entry survives.
        assert!(!remove_ws_entry(&map, addr, true).await);
        let map = map.lock().await;
        assert_eq!(map.len(), 1);
        assert!(map.contains_key(&other));
    }
}

#[cfg(test)]
mod ws_upgrade_tests {
    use super::*;
    use tokio::io::AsyncWriteExt;
    use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};

    async fn tcp_pair() -> (TcpStream, TcpStream, SocketAddr) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let connect = TcpStream::connect(addr);
        let accept = listener.accept();
        let (accepted, client) = tokio::join!(accept, connect);
        (accepted.unwrap().0, client.unwrap(), addr)
    }

    #[tokio::test]
    async fn upgrade_times_out_when_the_peer_stalls() {
        let (server, _client, addr) = tcp_pair().await;
        // The client sends nothing: no HTTP upgrade request ever arrives.
        let started = Instant::now();
        let upgraded = accept_ws_upgrade(
            server,
            |_req: &Request, response: Response| Ok(response),
            50,
            addr,
            1024,
        )
        .await
        .unwrap();
        assert!(upgraded.is_none());
        assert!(started.elapsed() < Duration::from_secs(5));
    }

    #[tokio::test]
    async fn upgrade_succeeds_within_the_bound() {
        let (server, mut client, addr) = tcp_pair().await;
        client
            .write_all(
                b"GET / HTTP/1.1\r\n\
                  Host: localhost\r\n\
                  Upgrade: websocket\r\n\
                  Connection: Upgrade\r\n\
                  Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\
                  Sec-WebSocket-Version: 13\r\n\r\n",
            )
            .await
            .unwrap();
        let upgraded = accept_ws_upgrade(
            server,
            |_req: &Request, response: Response| Ok(response),
            1_000,
            addr,
            1024,
        )
        .await
        .unwrap();
        assert!(upgraded.is_some());
    }

    #[tokio::test]
    async fn oversized_ws_message_is_refused_under_the_configured_cap() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let cap = 64;
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            accept_ws_upgrade(
                stream,
                |_req: &Request, response: Response| Ok(response),
                1_000,
                addr,
                cap,
            )
            .await
            .unwrap()
            .unwrap()
        });
        let (mut client, _) = tokio_tungstenite::connect_async(format!("ws://{}", addr))
            .await
            .unwrap();
        let mut server = server.await.unwrap();
        // A message at the cap arrives.
        client
            .send(tungstenite::Message::Binary(vec![7u8; cap]))
            .await
            .unwrap();
        match server.next().await.unwrap().unwrap() {
            tungstenite::Message::Binary(bytes) => assert_eq!(bytes.len(), cap),
            other => panic!("unexpected message: {:?}", other),
        }
        // One byte over is refused instead of being buffered.
        let _ = client
            .send(tungstenite::Message::Binary(vec![7u8; cap + 1]))
            .await;
        let err = server.next().await.unwrap().unwrap_err();
        assert!(
            matches!(err, tungstenite::Error::Capacity(_)),
            "unexpected error: {err}"
        );
    }
}

#[cfg(test)]
mod registration_tests {
    use super::*;
    use crate::database;
    use std::sync::atomic::AtomicUsize;

    static TEST_ADDR: AtomicUsize = AtomicUsize::new(1);

    /// A distinct source address per call: the IP blocker is process-global
    /// and shared with the other tests.
    fn unique_addr() -> SocketAddr {
        let n = TEST_ADDR.fetch_add(1, Ordering::Relaxed);
        SocketAddr::from(([198, 51, 100, (n % 250 + 1) as u8], 21116))
    }

    async fn test_server(
        max_peers: usize,
        max_registered: usize,
    ) -> (RendezvousServer, std::path::PathBuf) {
        let path = std::env::temp_dir().join(format!(
            "deskforge-registration-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = database::Database::new(path.to_str().unwrap())
            .await
            .unwrap();
        let (tx, _rx) = mpsc::channel(4);
        let (secure_tcp_pk_b, secure_tcp_sk_b) = box_::KeyPair::generate().into_tuple();
        let server = RendezvousServer {
            tcp_punch: Default::default(),
            pm: PeerMap::for_test(db, max_peers, max_registered),
            tx,
            relay_servers: Default::default(),
            relay_servers0: Default::default(),
            rendezvous_servers: Default::default(),
            inner: Arc::new(Inner {
                serial: 0,
                version: String::new(),
                software_url: String::new(),
                mask: None,
                local_ip: String::new(),
                sk: None,
                secure_tcp_pk_b,
                secure_tcp_sk_b,
            }),
            ws_map: Default::default(),
        };
        (server, path)
    }

    fn rk(id: &str, uuid: &[u8], pk: &[u8]) -> RegisterPk {
        RegisterPk {
            id: id.to_owned(),
            uuid: Bytes::copy_from_slice(uuid),
            pk: Bytes::copy_from_slice(pk),
            ..Default::default()
        }
    }

    #[tokio::test]
    async fn invalid_registration_is_rejected_without_a_db_write() {
        let (mut server, path) = test_server(10, 0).await;
        let cases = vec![
            rk("12345", b"uuid", b"pk"),                       // too short
            rk(&"1".repeat(MAX_ID_BYTES + 1), b"uuid", b"pk"), // too long
            rk("12345\n", b"uuid", b"pk"),                     // control character
            rk("12345 id", b"uuid", b"pk"),                    // whitespace
            rk("123456", b"", b"pk"),                          // empty uuid
            rk("123456", &vec![1; MAX_UUID_BYTES + 1], b"pk"), // oversized uuid
            rk("123456", b"uuid", b""),                        // empty pk
            rk("123456", b"uuid", &vec![1; MAX_PK_BYTES + 1]), // oversized pk
        ];
        for case in cases {
            assert_eq!(
                server.handle_register_pk(case, unique_addr(), false).await,
                Err(register_pk_response::Result::INVALID_ID_FORMAT)
            );
        }
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 0);
        assert!(!server.pm.is_in_memory("123456").await);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn valid_registration_is_stored() {
        let (mut server, path) = test_server(10, 0).await;
        assert_eq!(
            server
                .handle_register_pk(rk("123456789", b"uuid", b"pk"), unique_addr(), false)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_cap_rejects_registration_when_nothing_is_evictable() {
        let (mut server, path) = test_server(1, 0).await;
        let online = server.pm.get_or("111111").await.unwrap();
        {
            let mut peer = online.write().await;
            peer.guid = vec![1];
            peer.pk = Bytes::from_static(b"pk");
            peer.last_reg_time = Instant::now();
        }
        assert_eq!(
            server
                .handle_register_pk(rk("222222", b"uuid", b"pk"), unique_addr(), false)
                .await,
            Err(register_pk_response::Result::TOO_FREQUENT)
        );
        assert!(server.pm.is_in_memory("111111").await);
        assert!(!server.pm.is_in_memory("222222").await);
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 0);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_cap_updates_an_existing_registration_instead_of_rejecting_it() {
        let (mut server, path) = test_server(1, 0).await;
        let online = server.pm.get_or("111111").await.unwrap();
        {
            let mut peer = online.write().await;
            peer.guid = vec![1];
            peer.pk = Bytes::from_static(b"pk");
            peer.last_reg_time = Instant::now();
        }
        // The registering peer already exists in the database.
        server
            .pm
            .db
            .insert_peer("222222", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        assert_eq!(
            server
                .handle_register_pk(rk("222222", b"uuid", b"pk"), unique_addr(), false)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        // Updated in place: no duplicate row and no placeholder shadowing it.
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        assert!(!server.pm.is_in_memory("222222").await);
        assert!(server.pm.is_in_memory("111111").await);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn hostname_length_id_is_accepted() {
        let (mut server, path) = test_server(10, 0).await;
        // hbb_common can derive the id from the hostname; 255 bytes is the
        // DNS hostname limit on macOS and Windows, so a smaller bound would
        // refuse real clients.
        let id = "a".repeat(255);
        assert_eq!(
            server
                .handle_register_pk(rk(&id, b"uuid", b"pk"), unique_addr(), false)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn peer_map_cap_evicts_a_placeholder_for_a_new_registration() {
        let (mut server, path) = test_server(1, 0).await;
        let _placeholder = server.pm.get_or("111111").await.unwrap();
        assert_eq!(
            server
                .handle_register_pk(rk("222222", b"uuid", b"pk"), unique_addr(), false)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        assert!(!server.pm.is_in_memory("111111").await);
        assert!(server.pm.is_in_memory("222222").await);
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registered_peer_cap_rejects_new_ids_but_not_existing_ones() {
        let (mut server, path) = test_server(10, 1).await;
        assert_eq!(
            server
                .handle_register_pk(rk("111111", b"uuid", b"pk"), unique_addr(), false)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        assert_eq!(
            server
                .handle_register_pk(rk("222222", b"uuid2", b"pk2"), unique_addr(), false)
                .await,
            Err(register_pk_response::Result::TOO_FREQUENT)
        );
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        // An existing registration is updated, never rejected or deleted.
        assert_eq!(
            server
                .handle_register_pk(rk("111111", b"uuid", b"pk"), unique_addr(), true)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_first_registrations_with_different_uuids_keep_one_identity() {
        let (server, path) = test_server(10, 0).await;
        let mut first = server.clone();
        let mut second = server.clone();
        let (first_result, second_result) = tokio::join!(
            first.handle_register_pk(rk("111111", b"uuid-a", b"pk-a"), unique_addr(), false),
            second.handle_register_pk(rk("111111", b"uuid-b", b"pk-b"), unique_addr(), false),
        );
        // Exactly one client owns the id; the other gets the same mismatch
        // rejection as a known identity instead of silently replacing it.
        let (winner_uuid, winner_pk) = match (&first_result, &second_result) {
            (
                Ok(register_pk_response::Result::OK),
                Err(register_pk_response::Result::UUID_MISMATCH),
            ) => (&b"uuid-a"[..], &b"pk-a"[..]),
            (
                Err(register_pk_response::Result::UUID_MISMATCH),
                Ok(register_pk_response::Result::OK),
            ) => (&b"uuid-b"[..], &b"pk-b"[..]),
            other => panic!("expected one OK and one UUID_MISMATCH, got {:?}", other),
        };
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        let row = server.pm.db.get_peer("111111").await.unwrap().unwrap();
        assert_eq!(row.uuid.as_slice(), winner_uuid);
        assert_eq!(row.pk.as_slice(), winner_pk);
        // The in-memory identity agrees with the durable row.
        let peer = server.pm.get_in_memory("111111").await.unwrap();
        let peer = peer.read().await;
        assert_eq!(peer.guid, row.guid);
        assert_eq!(&peer.uuid[..], winner_uuid);
        assert_eq!(&peer.pk[..], winner_pk);
        drop(peer);
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    const METRICS_FIELDS: &[&str] = &[
        "version",
        "uptime_secs",
        "connections",
        "connections_limit",
        "per_ip_entries",
        "per_ip_limit",
        "peers_in_memory",
        "peers_in_memory_limit",
        "registered_peers",
        "online_peers",
        "ip_blocker_entries",
        "ip_changes_entries",
        "ip_tracked_limit",
        "data_queue_capacity",
        "data_queue_drops",
        "punch_tasks_limit",
        "punch_tasks_available",
        "punch_drops",
        "admission_rejections",
        "peer_map_rejections",
        "registered_peer_rejections",
        "must_login",
        "always_use_relay",
    ];

    async fn metrics(server: &RendezvousServer) -> serde_json::Value {
        let raw = server.check_cmd("metrics").await;
        assert_eq!(
            raw.trim_end().lines().count(),
            1,
            "metrics must be exactly one line: {raw:?}"
        );
        serde_json::from_str(raw.trim()).expect("metrics must be valid JSON")
    }

    #[tokio::test]
    async fn metrics_is_one_json_line_with_the_documented_aggregate_fields() {
        init_start_time();
        let (server, path) = test_server(10, 0).await;
        let value = metrics(&server).await;
        let object = value.as_object().expect("metrics must be a JSON object");
        for field in METRICS_FIELDS {
            assert!(
                object.contains_key(*field),
                "missing metrics field {field}: {value}"
            );
        }
        // Exactly the documented fields: no per-peer, per-IP or per-UUID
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
        assert_eq!(
            value["data_queue_capacity"],
            server.tx.max_capacity() as u64
        );
        assert_eq!(
            value["punch_tasks_limit"],
            MAX_CONCURRENT_PUNCH_TASKS as u64
        );
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn metrics_counters_track_admission_state() {
        init_start_time();
        let (server, path) = test_server(10, 0).await;
        let admission = admission();
        let before = metrics(&server).await["connections"].as_u64().unwrap();
        let connection = admission.try_connection().unwrap();
        let ip_guard = admission.try_ip("203.0.113.77".parse().unwrap()).unwrap();
        let value = metrics(&server).await;
        assert_eq!(value["connections"].as_u64().unwrap(), before + 1);
        assert_eq!(value["per_ip_entries"].as_u64(), Some(1));
        drop((connection, ip_guard));
        let value = metrics(&server).await;
        assert_eq!(value["connections"].as_u64().unwrap(), before);
        assert_eq!(value["per_ip_entries"].as_u64(), Some(0));
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn metrics_omits_unavailable_fields_instead_of_zeroing_them() {
        init_start_time();
        let (server, path) = test_server(10, 0).await;
        assert!(metrics(&server).await.get("registered_peers").is_some());
        // An unreadable database means the persisted peer count is unknown:
        // the field is omitted, never reported as zero.
        server.pm.db.close_pool();
        let value = metrics(&server).await;
        assert!(
            value.get("registered_peers").is_none(),
            "registered_peers must be omitted when the database cannot be read: {value}"
        );
        // The rest of the document is still served.
        assert!(value.get("online_peers").is_some());
        assert!(value.get("peers_in_memory").is_some());
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn metrics_command_parses_through_the_admin_cli() {
        init_start_time();
        let (server, path) = test_server(10, 0).await;
        assert!(
            server.check_cmd("h").await.contains("metrics"),
            "help must list metrics"
        );
        // The Go API sends the command and its (empty) argument
        // space-separated; the first token selects the command.
        let raw = server.check_cmd("metrics ").await;
        assert!(raw.trim_start().starts_with('{'));
        metrics(&server).await;
        drop(server);
        let _ = std::fs::remove_file(path);
    }
}
