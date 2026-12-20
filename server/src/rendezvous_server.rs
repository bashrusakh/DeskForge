use crate::api_policy::{
    AdmissionRoute, RegistrationPolicy, RelayClass, RelayCommercial, TcpRegistrationPolicy,
};
use crate::command_line::{
    parse_id_command_bytes, IdCommand, IpBlockerCommand, IpChangesCommand, PeerGetCommand,
};
use crate::common::*;
use crate::database::{PeerLifecycleOutcome, PeerRecord};
use crate::peer::*;
use base64::{engine::general_purpose::STANDARD, Engine as _};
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
    tcp::Encrypt,
    tcp::{listen_any, FramedStream},
    timeout,
    tokio::{
        self,
        io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt},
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
use crate::key_exchange;
use crate::metrics::{self, MetricsConfig, Service};
use crate::stun;
use std::{
    collections::HashMap,
    net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr},
    sync::atomic::{AtomicBool, AtomicUsize, Ordering},
    sync::{Arc, Mutex as StdMutex, Weak},
    time::Instant,
};
use tokio_tungstenite::tungstenite;

#[derive(Clone, Debug)]
enum Data {
    Msg(Box<RendezvousMessage>, SocketAddr),
    RelayServers0(String),
    RelayServers(Arc<RelayServers>, RelayServers),
}

/// Freshness window of an in-memory registration. The API derives device
/// presence from the same window: keep `PeerPresenceWindowSeconds` in
/// `api/model/peer.go` equal to it.
const REG_TIMEOUT: i32 = 30_000;
// Match the upstream HBBS default and ceiling. The limit covers wire payload,
// including encryption overhead, not the TCP or WebSocket frame header.
const DEFAULT_MAX_MESSAGE_KB: usize = 64;
const MAX_MESSAGE_KB_CAP: usize = 64 << 10;
// Per-IP registration limits: consecutive registrations without an
// IP_BLOCK_DUR pause, and distinct IDs within DAY_SECONDS. The ID window is
// rolling: it restarts at the last accepted registration below the ID limit
// (a known-ID registration at the cap does not refresh it), not at a fixed
// time from the first ID. The defaults are the values upstream hard-coded;
// many machines behind one NAT may need more.
const DEFAULT_MAX_REGISTER_BURST_PER_IP: u32 = 30;
const DEFAULT_MAX_NEW_IDS_PER_IP: usize = 300;

fn parse_max_message_kb(value: &str) -> ResultType<usize> {
    match value.parse::<usize>() {
        Ok(kb) if (1..=MAX_MESSAGE_KB_CAP).contains(&kb) => Ok(kb << 10),
        _ => bail!("MAX_MESSAGE_KB must be an integer in 1..={MAX_MESSAGE_KB_CAP}"),
    }
}

fn parse_positive_limit<T>(name: &str, value: &str, default: T) -> ResultType<T>
where
    T: std::str::FromStr + PartialOrd + From<u8>,
{
    let value = value.trim();
    if value.is_empty() {
        return Ok(default);
    }
    match value.parse::<T>() {
        Ok(limit) if limit > T::from(0) => Ok(limit),
        _ => bail!("{name} must be a positive integer, got {value:?}"),
    }
}

fn parse_ip_blocker_limits(burst: &str, ids: &str) -> ResultType<(u32, usize)> {
    Ok((
        parse_positive_limit(
            "MAX_REGISTER_BURST_PER_IP",
            burst,
            DEFAULT_MAX_REGISTER_BURST_PER_IP,
        )?,
        parse_positive_limit("MAX_NEW_IDS_PER_IP", ids, DEFAULT_MAX_NEW_IDS_PER_IP)?,
    ))
}

fn parse_require_kx_v1(value: &str) -> ResultType<bool> {
    match value.trim().to_ascii_uppercase().as_str() {
        "" | "Y" => Ok(true),
        "N" => Ok(false),
        other => bail!("REQUIRE_KX_V1 must be Y/N, got {other:?}"),
    }
}

/// Refuse the gated v1 mode without a usable ID server signing key: HBBS
/// cannot sign a v1 offer with an empty key or a public key alone.
fn check_require_kx_v1_key(require_kx_v1: bool, key: &str, has_sk: bool) -> ResultType<()> {
    if require_kx_v1 && (key.is_empty() || !has_sk) {
        bail!("REQUIRE_KX_V1=Y requires the ID server key with its private signing key");
    }
    Ok(())
}

fn control_codec(max_message: usize) -> BytesCodec {
    let mut codec = BytesCodec::new();
    codec.set_max_packet_length(max_message);
    codec
}

fn control_websocket_config(max_message: usize) -> tungstenite::protocol::WebSocketConfig {
    tungstenite::protocol::WebSocketConfig::default()
        .max_message_size(Some(max_message))
        .max_frame_size(Some(max_message.min(16 << 20)))
        .read_buffer_size(8 * 1024)
        .write_buffer_size(8 * 1024)
}

// The wire-level ICE session key is the offerer's DTLS fingerprint. Parse the
// same upstream webrtc:// JSON envelope used by RustDesk, then read the
// session-level fingerprint or the application m-line fingerprint.
fn webrtc_offer_session_key(endpoint: &str) -> Option<String> {
    const PREFIX: &str = "webrtc://";
    if endpoint.len() > MAX_WEBRTC_ENDPOINT_BYTES {
        return None;
    }
    let encoded = endpoint.strip_prefix(PREFIX)?;
    let decoded = STANDARD.decode(encoded).ok()?;
    if decoded.len() > MAX_WEBRTC_ENDPOINT_BYTES {
        return None;
    }
    let value: serde_json::Value = serde_json::from_slice(&decoded).ok()?;
    if value.get("type")?.as_str()? != "offer" {
        return None;
    }
    let sdp = value.get("sdp")?.as_str()?;
    if sdp.is_empty() || sdp.len() > MAX_WEBRTC_ENDPOINT_BYTES {
        return None;
    }

    let mut in_media = false;
    let mut application_media = false;
    let mut session_fingerprint = None;
    let mut application_fingerprint = None;
    for line in sdp.lines() {
        let line = line.trim_end_matches('\r');
        if let Some(media) = line.strip_prefix("m=") {
            in_media = true;
            application_media = media.starts_with("application ");
            continue;
        }
        let Some(fingerprint) = line.strip_prefix("a=fingerprint:") else {
            continue;
        };
        let fingerprint = fingerprint.trim();
        if fingerprint.is_empty()
            || fingerprint.len() > 256
            || !fingerprint
                .split_once(' ')
                .is_some_and(|(algorithm, value)| !algorithm.is_empty() && !value.is_empty())
        {
            continue;
        }
        if !in_media {
            session_fingerprint.get_or_insert_with(|| fingerprint.to_owned());
        } else if application_media {
            application_fingerprint.get_or_insert_with(|| fingerprint.to_owned());
        }
    }
    session_fingerprint.or(application_fingerprint)
}

/// Whether two peers should exchange LAN addresses instead of punching.
///
/// The local-address path never relays, so it is skipped when relaying is
/// forced (by policy or by the client's request) or when the request came over
/// WebSocket. Otherwise peers behind the same NAT or on the same public IP use
/// it, because a punch between them cannot work.
fn is_same_intranet(
    ws: bool,
    force_relay: bool,
    both_lan: bool,
    peer_addr: SocketAddr,
    addr: SocketAddr,
) -> bool {
    !ws && !force_relay
        && (both_lan
            || match (peer_addr, addr) {
                (SocketAddr::V4(a), SocketAddr::V4(b)) => a.ip() == b.ip(),
                (SocketAddr::V6(a), SocketAddr::V6(b)) => a.ip() == b.ip(),
                _ => false,
            })
}

// Upper bound on UDP RegisterPk registrations in flight at once. Registrations
// are short and mostly wait on SQLite, whose pool defaults to one connection
// (MAX_DATABASE_CONNECTIONS), so a larger in-flight set only queues: 64 leaves
// headroom for bursts while the IP limiter (MAX_REGISTER_BURST_PER_IP, 30 by
// default, per IP) and the database stay the real throughput limits. Over the
// bound the client is answered immediately with TOO_FREQUENT instead of
// another queued task.
const DEFAULT_MAX_CONCURRENT_REGISTRATIONS: usize = 64;
const WS_RENDEZVOUS_QUEUE: usize = 32;
const WS_RENDEZVOUS_SEND_TIMEOUT_MS: u64 = 3_000;
// A native TCP signaling sink is kept for the lifetime of a WebRTC session, so
// every write to it is bounded: one peer that stops reading must not hold the
// sink (or the rendezvous route waiting on it) forever.
const TCP_SIGNALING_SEND_TIMEOUT_MS: u64 = 3_000;

// WebRTC signaling is short-lived: the native answerer gives up ICE setup at
// CONNECT_TIMEOUT, while the route needs a little margin for delayed candidates.
const WEBRTC_ROUTE_TTL: Duration = Duration::from_secs(30);
const MAX_WEBRTC_ROUTES: usize = 1024;
// Allow several native hosts behind one NAT without letting one source dominate the table.
const MAX_WEBRTC_ROUTES_PER_IP: usize = 128;
// Twice the native answerer's 16 setup slots, allowing completed routes to expire
// while the host accepts another wave of offers.
const MAX_WEBRTC_ROUTES_PER_PEER: usize = 32;
// Allow retries and the native ICE dedup window without unbounded forwarding.
const MAX_WEBRTC_CANDIDATES_PER_DIRECTION: usize = 256;
const MAX_WEBRTC_SESSION_KEY_BYTES: usize = 256;
const MAX_WEBRTC_ENDPOINT_BYTES: usize = 64 * 1024;
const MAX_WEBRTC_CANDIDATE_BYTES: usize = 4 * 1024;

/// One outstanding WebRTC offer, keyed by the offerer's DTLS fingerprint.
#[derive(Clone)]
struct WebRtcRoute {
    peer_id: String,
    peer_addr: SocketAddr,
    initiator_addr: SocketAddr,
    expires_at: Instant,
    offerer_candidates: usize,
    answerer_candidates: usize,
}

type TcpStreamSink = SplitSink<Framed<WsStream, BytesCodec>, Bytes>;
type WsSink = SplitSink<tokio_tungstenite::WebSocketStream<WsStream>, tungstenite::Message>;
type WsRoute = mpsc::Sender<RendezvousMessage>;
/// Native TCP signaling sink shared between its connection task and the
/// rendezvous routes that answer it later.
type SharedSink = Arc<Mutex<Sink>>;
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

/// Per-connection key-exchange state, owned by the control listener task.
#[derive(Default)]
struct KxState {
    /// The pending v1 offer; a reply is accepted only as the next frame.
    offer: Option<key_exchange::Offer>,
    /// A v1 exchange already secured this connection: at most one.
    v1_secured: bool,
}

impl Sink {
    async fn send(&mut self, msg: &RendezvousMessage) {
        if let Err(err) = self.send_checked(msg).await {
            log::warn!("Failed to send to peer: {}", err);
        }
    }

    async fn send_checked(&mut self, msg: &RendezvousMessage) -> ResultType<()> {
        let mut bytes = msg.write_to_bytes()?;
        match self {
            Sink::Wss(s) => {
                if let Some(key) = s.encrypt.as_mut() {
                    bytes = key.enc(&bytes);
                }
                timeout(
                    SEND_TIMEOUT_MS,
                    s.sink.send(tungstenite::Message::Binary(bytes.into())),
                )
                .await
                .map_err(|_| {
                    hbb_common::anyhow::anyhow!(
                        "timed out after {}ms sending to websocket peer",
                        SEND_TIMEOUT_MS
                    )
                })?
                .map_err(|err| {
                    hbb_common::anyhow::anyhow!("failed to send to websocket peer: {err}")
                })?;
            }
            Sink::Tss(s) => {
                if let Some(key) = s.encrypt.as_mut() {
                    bytes = key.enc(&bytes);
                }
                timeout(SEND_TIMEOUT_MS, s.sink.send(Bytes::from(bytes)))
                    .await
                    .map_err(|_| {
                        hbb_common::anyhow::anyhow!(
                            "timed out after {}ms sending to tcp peer",
                            SEND_TIMEOUT_MS
                        )
                    })?
                    .map_err(|err| {
                        hbb_common::anyhow::anyhow!("failed to send to tcp peer: {err}")
                    })?;
            }
        }
        Ok(())
    }
}
type Sender = mpsc::Sender<Data>;
type Receiver = mpsc::Receiver<Data>;
static ROTATION_RELAY_SERVER: AtomicUsize = AtomicUsize::new(0);
type RelayServers = Vec<String>;
const CHECK_RELAY_TIMEOUT: u64 = 3_000;

/// One relay chosen for an attempt together with the node identity used to
/// split a commercial channel cap: the entry's unique index in the configured
/// relay list and that list's length.
struct RelaySelection {
    server: String,
    index: usize,
    nodes: usize,
}

impl RelaySelection {
    /// This node's share of one scope's channel cap, or `None` when the node
    /// cannot be attributed to the configured list (for example a LAN address
    /// absent from it, or no relay configured at all). A share of zero means
    /// this node owns no capacity for the scope.
    fn channel_share(&self, channels: u32) -> Option<u32> {
        if self.nodes == 0 || self.index >= self.nodes {
            return None;
        }
        Some(relay_channel_share(channels, self.index, self.nodes))
    }
}

/// Unique index of the one entry matching `predicate`, or `None` when no entry
/// matches or several do (an ambiguous entry has no provable identity).
fn unique_index(entries: &[String], predicate: impl Fn(&str) -> bool) -> Option<usize> {
    let mut matches = entries
        .iter()
        .enumerate()
        .filter(|(_, entry)| predicate(entry))
        .map(|(index, _)| index);
    match (matches.next(), matches.next()) {
        (Some(index), None) => Some(index),
        _ => None,
    }
}

/// Split one scope's channel cap across the configured relay nodes:
/// `channels / nodes` for every node plus one extra for the first
/// `channels % nodes` nodes, so the shares sum to exactly `channels`. One node
/// keeps the full cap. The share is conservative: HBBR caps one scope at the
/// share it was granted, and no node can admit pairs another node's share
/// would have covered.
fn relay_channel_share(channels: u32, index: usize, nodes: usize) -> u32 {
    if nodes <= 1 {
        return channels;
    }
    let nodes = u32::try_from(nodes).unwrap_or(u32::MAX);
    let share = channels / nodes;
    if (index as u32) < channels % nodes {
        share + 1
    } else {
        share
    }
}

/// Apply one node's share of the channel cap to an admission context. Returns
/// false when a channel cap is present but cannot be expressed on this node
/// (an unattributable node, or a zero share the grant grammar cannot carry):
/// the caller must refuse the attempt instead of granting an uncapped relay.
fn apply_channel_share(
    commercial: &mut Option<RelayCommercial>,
    selection: &RelaySelection,
) -> bool {
    let Some(context) = commercial.as_mut() else {
        return true;
    };
    let Some(channels) = context.channels else {
        return true;
    };
    match selection.channel_share(channels) {
        Some(share) if share > 0 => {
            context.channels = Some(share);
            true
        }
        _ => false,
    }
}

// Admission defaults. These are protective infrastructure bounds, not
// licensing quotas; they are independent of any commercial entitlement.
const DEFAULT_MAX_CONNECTIONS: usize = 2048;
// hbbs connections are long-lived per device and whole NAT organizations
// share one source address, so the per-IP bound stays generous.
const DEFAULT_MAX_CONNECTIONS_PER_IP: usize = 512;
// Rendezvous control messages are small (a few KB at most, e.g. a punch
// request carrying a login token); bulk session data never passes through
// hbbs, so 1 MiB is far above anything a client legitimately sends.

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

lazy_static::lazy_static! {
    static ref ADMISSION: Arc<Admission> = Arc::new(Admission::new(AdmissionLimits::default()));
    /// TCP peers whose forwarded client-IP headers are trusted. Loopback by
    /// default so an existing local reverse proxy keeps working.
    static ref PUNCH_GATE: PunchGate = PunchGate::new(MAX_CONCURRENT_PUNCH_TASKS);
}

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

/// Resolve a forwarded client IP only when the TCP peer is a configured

/// Accept a WebSocket upgrade within `timeout_ms`, bounding a peer message and
/// frame to `max_message_bytes`. Returns `None` when the peer did not complete
/// the HTTP upgrade in time: the stream is dropped, the connection closes, and
/// the caller's admission reservations release through their RAII guards.
async fn accept_ws_upgrade<S, C>(
    stream: S,
    callback: C,
    timeout_ms: u64,
    addr: SocketAddr,
    max_message_bytes: usize,
) -> ResultType<Option<tokio_tungstenite::WebSocketStream<S>>>
where
    S: AsyncRead + AsyncWrite + Unpin,
    C: tungstenite::handshake::server::Callback + Unpin,
{
    // Both bounds, not just the message one: `max_frame_size` refuses an
    // oversized frame on its header, before any of it is buffered, while
    // `max_message_size` bounds reassembly across a fragmented message.
    let config = tungstenite::protocol::WebSocketConfig::default()
        .max_message_size(Some(max_message_bytes))
        .max_frame_size(Some(max_message_bytes));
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
    let max_tracked_ips = hbbs_env_usize("HBBS_MAX_TRACKED_IPS", DEFAULT_MAX_TRACKED_IPS);
    log::info!("HBBS_MAX_TRACKED_IPS: {}", max_tracked_ips);
    set_max_tracked_ips(max_tracked_ips);
}
static ALWAYS_USE_RELAY: AtomicBool = AtomicBool::new(false);
static MUST_LOGIN: AtomicBool = AtomicBool::new(false);

/// How long one authorized connection attempt stays matchable. A punch,
/// local or relay reply follows its request within a round trip; 30 seconds
/// covers client retries without keeping stale authorizations.
const ATTEMPT_TTL: Duration = Duration::from_secs(30);

/// Upper bound of recorded attempts. Each entry is a few small fields; the
/// cap keeps an unauthenticated flood of requests from growing the map
/// without limit. Expired entries are purged on every insert and lookup, and
/// at the cap the entry closest to expiry is evicted.
const MAX_ATTEMPTS: usize = 1024;

/// Bound for delivering one relay grant to the relay command port: connect,
/// write and the `OK` read together.
const GRANT_PUSH_TIMEOUT_MS: u64 = 500;

/// Longest accepted relay command answer. `OK` and `ERROR` are far shorter.
const MAX_GRANT_ANSWER_BYTES: usize = 16;

/// Why one relay grant could not be delivered. Typed so the caller fails
/// closed for every cause and tests can discriminate them.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum GrantPushError {
    /// The uuid cannot be represented by the command grammar.
    InvalidUuid,
    /// The target GUID is not 16 bytes.
    InvalidTargetGuid,
    /// No relay server was configured for this session.
    NoRelayServer,
    /// The relay entry has an explicit but unusable port.
    InvalidRelayAddress,
    /// The local command port refused, timed out or reset.
    Unreachable,
    /// The command port answered something other than `OK`.
    Rejected,
}

/// One authorized connection attempt: who asked (controller address), which
/// target registration answered (id, GUID and registration address), the
/// route that authorized it, the relay session uuid and relay server for a
/// relay request, and when the authorization ends.
#[derive(Clone, Debug)]
struct Attempt {
    controller: SocketAddr,
    target_id: String,
    target_guid: Vec<u8>,
    /// Target registration address when the attempt was authorized. A relay
    /// reply arrives on a separate connection, so its source port differs;
    /// only the IP is comparable.
    target_addr: SocketAddr,
    route: AdmissionRoute,
    relay_uuid: String,
    relay_server: String,
    expires: Instant,
}

/// Bounded authorizations for the replies that disclose an address or a
/// relay. A reply is forwarded only for a live attempt recorded when its
/// request was allowed, so a peer cannot make HBBS answer a controller that
/// never asked for it.
#[derive(Default)]
struct AdmissionAttempts {
    entries: HashMap<u64, Attempt>,
    next_key: u64,
    /// Last full expiry sweep, so per-event lookups do not each scan the map.
    /// Every match still checks its own attempt's expiry: the sweep only
    /// bounds memory.
    last_purge: Option<Instant>,
}

impl AdmissionAttempts {
    fn purge(&mut self, now: Instant) {
        self.last_purge = Some(now);
        self.entries.retain(|_, attempt| attempt.expires > now);
    }

    fn purge_if_due(&mut self, now: Instant) {
        if self
            .last_purge
            .is_some_and(|last| now.duration_since(last) < Duration::from_secs(1))
        {
            return;
        }
        self.purge(now);
    }

    fn record(&mut self, attempt: Attempt, now: Instant) {
        // The growth point sweeps unconditionally; lookups are time-gated.
        self.purge(now);
        if self.entries.len() >= MAX_ATTEMPTS {
            if let Some(key) = self
                .entries
                .iter()
                .min_by_key(|(_, attempt)| attempt.expires)
                .map(|(key, _)| *key)
            {
                self.entries.remove(&key);
            }
        }
        self.next_key = self.next_key.wrapping_add(1);
        self.entries.insert(self.next_key, attempt);
    }

    /// A punch/local reply is authorized by a punch attempt for the same
    /// controller address and target id, and for the current registration of
    /// that id (a re-registered GUID does not inherit old authorizations). A
    /// relay attempt never satisfies it.
    fn punch_matches(
        &mut self,
        controller: SocketAddr,
        target_id: &str,
        target_guid: &[u8],
        now: Instant,
    ) -> bool {
        self.purge_if_due(now);
        let controller = try_into_v4(controller);
        self.entries.values().any(|attempt| {
            attempt.expires > now
                && matches!(attempt.route, AdmissionRoute::Punch | AdmissionRoute::Local)
                && try_into_v4(attempt.controller) == controller
                && attempt.target_id == target_id
                && (target_guid.is_empty() || attempt.target_guid == target_guid)
        })
    }

    /// Authorize one relay reply and consume its attempt. The reply's TCP
    /// source address is bound to the target registration of the attempt by
    /// IP: the relay connection has a different source port, so a full
    /// address compare is impossible, and this IP binding plus the non-empty
    /// uuid/id agreement below is the guarantee that the reply comes from the
    /// target that was asked. A non-empty uuid or id in the reply must equal
    /// the attempt's relay uuid and target id. The claimed controller must be
    /// the attempt's controller. Returns the matched attempt, which is
    /// removed so a second reply cannot preempt or replay it.
    fn take_relay_match(
        &mut self,
        sender: SocketAddr,
        controller: SocketAddr,
        target_id: &str,
        relay_uuid: &str,
        now: Instant,
    ) -> Option<Attempt> {
        self.purge_if_due(now);
        let controller = try_into_v4(controller);
        let sender_ip = try_into_v4(sender).ip();
        let key = self.entries.iter().find_map(|(key, attempt)| {
            (attempt.expires > now
                && attempt.route == AdmissionRoute::Relay
                && try_into_v4(attempt.controller) == controller
                && try_into_v4(attempt.target_addr).ip() == sender_ip
                && (target_id.is_empty() || attempt.target_id == target_id)
                && (relay_uuid.is_empty() || attempt.relay_uuid == relay_uuid))
                .then_some(*key)
        })?;
        self.entries.remove(&key)
    }
}

/// The claimed operator of a presented session token: 0 for no token,
/// [`Err`] for a token that does not verify against the server's JWT key.
/// A failed verification never falls back to anonymous.
fn verified_operator(token: &str) -> Result<u32, ()> {
    if token.is_empty() {
        return Ok(0);
    }
    jwt::verify_token(token)
        .map(|claims| claims.user_id())
        .map_err(|_| ())
}

/// Punch refusal for an admission deny or an unavailable policy. It carries
/// only a generic failure text: no socket address, key, relay server, NAT type
/// or local address is disclosed before an allow.
fn punch_not_permitted() -> RendezvousMessage {
    let mut msg_out = RendezvousMessage::new();
    msg_out.set_punch_hole_response(PunchHoleResponse {
        other_failure: String::from("Connection not permitted"),
        ..Default::default()
    });
    msg_out
}

// A saved relay-servers policy overrides the env/CLI baseline; malformed
// command arguments fail closed instead of silently falling back. Host syntax
// validation stays delegated to get_servers, matching the Go validator.
fn resolve_startup_relay_servers(
    baseline: &str,
    commands: &[String],
) -> ResultType<(String, Vec<String>)> {
    let parsed = crate::startup::validate_id_commands(commands)?;
    let mut saved: Option<&str> = None;
    for (cmd, arg) in parsed {
        if matches!(cmd, "relay-servers" | "rs") {
            saved = Some(arg);
        }
    }
    let configured = saved.unwrap_or(baseline);
    Ok((
        configured.to_owned(),
        get_servers(configured, "relay-servers"),
    ))
}

#[derive(Clone)]
struct Inner {
    serial: i32,
    version: String,
    software_url: String,
    mask: Option<Ipv4Network>,
    local_ip: String,
    sk: Option<sign::SecretKey>,
    require_kx_v1: bool,
    stun: bool,
    secure_tcp_pk_b: PublicKey,
    secure_tcp_sk_b: SecretKey,
}

#[derive(Clone)]
pub struct RendezvousServer {
    tcp_punch: Arc<Mutex<HashMap<SocketAddr, SharedSink>>>,
    attempts: Arc<Mutex<AdmissionAttempts>>,
    pm: PeerMap,
    tx: Sender,
    relay_servers: Arc<RelayServers>,
    relay_servers0: Arc<RelayServers>,
    relay_servers_configured: String,
    rendezvous_servers: Arc<Vec<String>>,
    inner: Arc<Inner>,
    ws_map: Arc<Mutex<HashMap<SocketAddr, WsRoute>>>,
    /// Outstanding WebRTC offers, keyed by the offerer's DTLS fingerprint.
    webrtc_routes: Arc<Mutex<HashMap<String, WebRtcRoute>>>,
    policy: Arc<dyn RegistrationPolicy>,
    // Direct peers allowed to supply X-Real-IP/X-Forwarded-For. Empty by
    // default: forwarded client addresses are ignored.
    trusted_proxies: Arc<Vec<IpNetwork>>,
    // Registration work allowed at once, across UDP, TCP and WS; see
    // handle_register_pk.
    registration_slots: Arc<Semaphore>,
    max_message: usize,
    // Per-IP registration limits; see check_ip_blocker.
    ip_block_max_burst: u32,
    ip_block_max_ids: usize,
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
        // Load and validate the managed snapshot before creating state or
        // opening listeners. Saved relay-server policy overrides the env/CLI
        // baseline (-r -> RELAY-SERVERS).
        let startup_commands = crate::startup::load_commands()?;
        let max_message = parse_max_message_kb(&get_arg_or(
            "max-message-kb",
            DEFAULT_MAX_MESSAGE_KB.to_string(),
        ))?;
        log::info!("MAX_MESSAGE_KB={}", max_message >> 10);
        // Fail before creating any state or listener on an invalid value.
        let require_kx_v1 = parse_require_kx_v1(&get_arg("require-kx-v1"))?;
        log::info!("REQUIRE_KX_V1={}", if require_kx_v1 { "Y" } else { "N" });
        let stun = stun::parse_enabled(&get_arg("stun"))?;
        log::info!("STUN={}", if stun { "Y" } else { "N" });
        let metrics_config = MetricsConfig::parse(
            "HBBS_METRICS_PORT",
            &get_arg("hbbs-metrics-port"),
            &get_arg("metrics-addr"),
        )?;
        let ws_socket = get_arg("ws-socket");
        let ws_only = parse_ws_only(&get_arg("ws-only"))?;
        if ws_only {
            log::info!("WS_ONLY=Y");
        }
        let trusted_proxies = Arc::new(parse_trusted_proxies(&get_arg("trusted-proxies"))?);
        log::info!("TRUSTED_PROXIES: {:?}", trusted_proxies);
        let (ip_block_max_burst, ip_block_max_ids) = parse_ip_blocker_limits(
            &get_arg("max-register-burst-per-ip"),
            &get_arg("max-new-ids-per-ip"),
        )?;
        log::info!(
            "MAX_REGISTER_BURST_PER_IP={}, MAX_NEW_IDS_PER_IP={}",
            ip_block_max_burst,
            ip_block_max_ids
        );
        let (configured_relay_servers, startup_relay_servers) = resolve_startup_relay_servers(
            &get_arg("relay-servers"),
            startup_commands.as_deref().unwrap_or(&[]),
        )?;
        let (key, sk) = Self::get_server_sk(key)?;
        // Fail before opening any listener when the gate cannot be honored.
        check_require_kx_v1_key(require_kx_v1, &key, sk.is_some())?;
        let nat_port = port - 1;
        let ws_port = port + 2;
        let pm = PeerMap::new().await?;
        log::info!("serial={}", serial);
        let rendezvous_servers = get_servers(&get_arg("rendezvous-servers"), "rendezvous-servers");
        if !ws_only {
            log::info!("Listening on tcp/udp :{}", port);
            log::info!("Listening on tcp :{}, extra port for NAT test", nat_port);
        }
        if ws_socket.is_empty() {
            log::info!("Listening on websocket :{}", ws_port);
        } else {
            log::info!("Listening on websocket unix:{}", ws_socket);
        }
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
            attempts: Arc::new(Mutex::new(AdmissionAttempts::default())),
            pm,
            tx: tx.clone(),
            relay_servers: Default::default(),
            relay_servers0: Default::default(),
            relay_servers_configured: String::new(),
            rendezvous_servers: Arc::new(rendezvous_servers),
            inner: Arc::new(Inner {
                serial,
                version,
                software_url,
                sk,
                require_kx_v1,
                stun,
                mask,
                local_ip,
                secure_tcp_pk_b,
                secure_tcp_sk_b,
            }),
            ws_map: Arc::new(Mutex::new(HashMap::new())),
            policy: Arc::new(TcpRegistrationPolicy::from_env()),
            webrtc_routes: Arc::new(Mutex::new(HashMap::new())),
            trusted_proxies,
            registration_slots: Arc::new(Semaphore::new(DEFAULT_MAX_CONCURRENT_REGISTRATIONS)),
            max_message,
            ip_block_max_burst,
            ip_block_max_ids,
        };
        log::info!("mask: {:?}", rs.inner.mask);
        log::info!("local-ip: {:?}", rs.inner.local_ip);
        metrics::METRICS
            .hbbs
            .registration_slots_available
            .set(rs.registration_slots.available_permits() as u64);
        std::env::set_var("PORT_FOR_API", port.to_string());
        rs.relay_servers_configured = configured_relay_servers;
        rs.set_relay_servers(startup_relay_servers);
        let test_addr = if ws_only {
            "no".to_owned()
        } else {
            std::env::var("TEST_HBBS").unwrap_or_default()
        };
        if std::env::var("ALWAYS_USE_RELAY")
            .unwrap_or_default()
            .to_uppercase()
            == "Y"
        {
            ALWAYS_USE_RELAY.store(true, Ordering::SeqCst);
        }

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

        // Restore durable settings before opening any public listener.
        // Relay-server policy was already resolved against the env/CLI baseline.
        if let Some(commands) = &startup_commands {
            for command in commands {
                let (cmd, arg) = crate::startup::validate_id_command(command)?;
                match cmd {
                    "relay-servers" | "rs" => {}
                    "always-use-relay" | "aur" | "must-login" | "ml" => {
                        rs.check_cmd(format!("{cmd} {arg}").as_bytes()).await;
                    }
                    _ => bail!("invalid ID server startup policy"),
                }
            }
        }

        log::info!(
            "ALWAYS_USE_RELAY={}",
            if ALWAYS_USE_RELAY.load(Ordering::SeqCst) {
                "Y"
            } else {
                "N"
            }
        );
        log::info!(
            "MUST_LOGIN={}",
            if MUST_LOGIN.load(Ordering::SeqCst) {
                "Y"
            } else {
                "N"
            }
        );
        configure_limits();
        // Persist `last_seen` marks in one batched transaction per second, off
        // the rendezvous loop.
        rs.pm.spawn_last_seen_flusher();
        // Reclaim expired IP tracking state even when traffic stops.
        tokio::spawn(async move {
            let mut timer = interval(Duration::from_secs(IP_TRACKING_SWEEP_SECS));
            loop {
                timer.tick().await;
                sweep_ip_tracking().await;
            }
        });
        // Open the WS endpoint first: an invalid ws-socket must fail before any
        // other listener opens.
        let mut listener3 = listen_ws(&ws_socket, ws_port as u16).await?;
        let mut socket = if ws_only {
            None
        } else {
            Some(create_udp_listener(port, rmem).await?)
        };
        let mut listener = if ws_only {
            None
        } else {
            Some(create_tcp_listener(port).await?)
        };
        let mut listener2 = if ws_only {
            None
        } else {
            Some(create_tcp_listener(nat_port).await?)
        };
        if let Some(config) = metrics_config {
            metrics::start(Service::Hbbs, config).await?;
        }
        if test_addr.to_lowercase() != "no" {
            let test_addr = if test_addr.is_empty() {
                match listener.as_ref() {
                    Some(listener) => listener.local_addr()?,
                    None => bail!("no TCP listener to test"),
                }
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
                        listener.as_mut(),
                        listener2.as_mut(),
                        &mut listener3,
                        socket.as_mut(),
                        &key,
                    )
                    .await
                {
                    // Rebind only a listener that this mode opened, and only
                    // after the failed one has been dropped.
                    LoopFailure::UdpSocket => {
                        if socket.take().is_some() {
                            socket = Some(create_udp_listener(port, rmem).await?);
                        }
                    }
                    LoopFailure::Listener => {
                        if listener.take().is_some() {
                            listener = Some(create_tcp_listener(port).await?);
                        }
                    }
                    LoopFailure::Listener2 => {
                        if listener2.take().is_some() {
                            listener2 = Some(create_tcp_listener(nat_port).await?);
                        }
                    }
                    LoopFailure::Listener3 => {
                        drop(listener3);
                        listener3 = listen_ws(&ws_socket, ws_port as u16).await?;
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
        listener: Option<&mut TcpListener>,
        listener2: Option<&mut TcpListener>,
        listener3: &mut WsListener,
        mut socket: Option<&mut FramedSocket>,
        key: &str,
    ) -> LoopFailure {
        let mut timer_check_relay = interval(Duration::from_millis(CHECK_RELAY_TIMEOUT));
        let mut timer_cleanup_webrtc = interval(Duration::from_secs(5));
        loop {
            metrics::METRICS.hbbs.queue_depth.set(rx.len() as u64);
            metrics::METRICS
                .hbbs
                .registration_slots_available
                .set(self.registration_slots.available_permits() as u64);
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
                _ = timer_cleanup_webrtc.tick() => {
                    self.cleanup_expired_webrtc_routes().await;
                }
                Some(data) = rx.recv() => {
                    match data {
                        Data::Msg(msg, addr) => {
                            // An unspecified address is not a real peer: a
                            // unix WS peer is keyed that way, and the kernel
                            // would deliver it to loopback. Drop the message;
                            // a WS peer is reached only through its sink where
                            // the caller uses one.
                            if addr.ip().is_unspecified() {
                                log::debug!("dropping queued message for non-IP peer {addr}");
                            } else if let Some(socket) = socket.as_deref_mut() {
                                allow_err!(socket.send(msg.as_ref(), addr).await);
                            }
                        }
                        Data::RelayServers0(rs) => { self.parse_relay_servers(&rs); }
                        Data::RelayServers(configured, rs) => {
                            if Arc::ptr_eq(&configured, &self.relay_servers0) {
                                self.relay_servers = Arc::new(rs);
                            }
                        }
                    }
                }
                res = next_or_pending(socket.as_deref_mut()) => {
                    match res {
                        Some(Ok((bytes, addr))) => {
                            if let Some(socket) = socket.as_deref_mut() {
                                if let Err(err) = self.handle_udp(&bytes, addr, socket, key).await {
                                    log::error!("udp failure: {}", err);
                                    return LoopFailure::UdpSocket;
                                }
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
                res = accept_or_pending(listener2.as_deref()) => {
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
                res = accept_or_pending(listener.as_deref()) => {
                    match res {
                        Ok((stream, addr)) => {
                            stream.set_nodelay(true).ok();
                            self.handle_listener(WsStream::Tcp(stream), addr, key, false).await;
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
        if self.inner.stun {
            if let Some(response) = stun::binding_response(bytes, addr) {
                match socket {
                    // send_raw requires a &'static slice, so write the
                    // datagram on the underlying socket directly.
                    FramedSocket::Direct(f) => {
                        f.get_ref().send_to(&response, addr).await?;
                    }
                    FramedSocket::ProxySocks(_) => {
                        log::debug!(
                            "STUN over the SOCKS UDP proxy is unsupported; dropping datagram from {}",
                            addr
                        );
                    }
                }
                return Ok(());
            }
        }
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
                    // A registration may wait on SQLite. Its IP rate limit is
                    // in-memory, so it runs before any task exists, and the
                    // task itself is bounded; an immediate rejection is sent
                    // directly on this socket while an accepted registration
                    // answers through the channel, so one slow device cannot
                    // stall every other device and rejections cannot pile up.
                    self.handle_udp_register_pk(rk, addr, socket).await?;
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
                    self.handle_hole_sent(phs, addr, Some(socket), false)
                        .await?;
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
        sink: &mut Option<SharedSink>,
        kx: &mut KxState,
        addr: SocketAddr,
        key: &str,
        ws_tx: Option<&WsRoute>,
    ) -> bool {
        let ws = ws_tx.is_some();
        if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(bytes) {
            // log::debug!("Received TCP message from {}: {:?}", addr, msg_in);
            // A v1 offer is bound to the next parsed frame: anything else
            // drops it permanently.
            if !matches!(
                &msg_in.union,
                Some(rendezvous_message::Union::KeyExchange(_))
            ) {
                kx.offer = None;
            }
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
                Some(rendezvous_message::Union::PunchHoleRequest(mut ph)) => {
                    // Browser WSS is protected by TLS; native TCP signaling must
                    // complete the existing key exchange before carrying an offer.
                    if !ws && !Self::sink_is_encrypted(sink).await {
                        ph.webrtc_sdp_offer.clear();
                    }
                    // there maybe several attempt, so sink can be none
                    // A WebSocket connection keeps its writer: tcp_punch holds
                    // native TCP sinks only. Index its reply route first.
                    if let Some(tx) = ws_tx {
                        self.publish_ws_route(addr, tx).await;
                    } else if let Some(sink) = sink.as_ref() {
                        self.tcp_punch
                            .lock()
                            .await
                            .insert(try_into_v4(addr), sink.clone());
                    }
                    let keep_signaling =
                        match self.handle_tcp_punch_hole_request(addr, ph, key, ws).await {
                            Ok(keep_signaling) => keep_signaling,
                            Err(err) => {
                                log::error!("failed to handle TCP punch-hole request: {err}");
                                false
                            }
                        };
                    // A WebSocket writer stays with its connection task: the
                    // reply queue can only be drained there.
                    if !keep_signaling && !ws {
                        sink.take();
                    }
                    return true;
                }
                Some(rendezvous_message::Union::RequestRelay(mut rf)) => {
                    // there maybe several attempt, so sink can be none
                    // A presented token is verified before any decision: a bad
                    // one is refused here, never downgraded to anonymous.
                    let operator_id = match verified_operator(&rf.token) {
                        Ok(operator_id) => operator_id,
                        Err(()) => {
                            self.refuse_relay(sink, addr).await;
                            return true;
                        }
                    };
                    let token = if rf.token.is_empty() {
                        None
                    } else {
                        Some(rf.token.as_str())
                    };
                    // The peer's answer is addressed back here: index the route.
                    if let Some(tx) = ws_tx {
                        self.publish_ws_route(addr, tx).await;
                    } else if let Some(sink) = sink.take() {
                        self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
                    }
                    // Silent drop for a target that is not a fresh, enabled
                    // registration: RequestRelay has no failure field.
                    if let Some(peer) = self.admitted_peer(&rf.id, true).await {
                        let guid = peer.read().await.guid.clone();
                        let peer_addr = peer.read().await.socket_addr;
                        // One semantic decision for the connection; a deny and
                        // an unavailable policy are the same refusal. The
                        // answer's commercial context rides along with the
                        // grant, never as a second decision.
                        let admission = self
                            .policy
                            .admission(&guid, operator_id, AdmissionRoute::Relay, token)
                            .await;
                        let Some(admission) = admission.filter(|answer| answer.is_allowed()) else {
                            log::debug!("Relay request for {} not permitted", rf.id);
                            self.refuse_relay(sink, addr).await;
                            return true;
                        };
                        // HBBS, not either peer, chooses the relay server for
                        // this session: the controller's reply is rewritten to
                        // it and the target is told the same value. The
                        // selection also carries the node index and count the
                        // channel share is partitioned from.
                        let relay = if self.is_lan(addr) {
                            self.lan_relay_selection()
                        } else {
                            self.select_relay_server(addr.ip(), peer_addr.ip())
                        };
                        let relay_server = relay.server.clone();
                        // HBBR pairs only legs whose uuid it was granted.
                        // Deliver the grant before forwarding anything, with
                        // every needed field copied out: no attempt or peer
                        // lock is held across this exchange. A failure refuses
                        // the attempt instead of leaving an unpairable relay
                        // behind. An empty uuid cannot pair at HBBR and is
                        // forwarded as before, without a grant.
                        if !rf.uuid.is_empty() {
                            // Split the scope's channel cap across the
                            // configured relay nodes: each node enforces only
                            // its share, so parallel admissions on different
                            // nodes cannot exceed the global ceiling. A
                            // context that cannot be attributed to a node, or
                            // whose share is zero, is refused rather than
                            // granted without a cap: the grant grammar cannot
                            // express a zero channel cap.
                            let mut commercial = admission.commercial.clone();
                            if !apply_channel_share(&mut commercial, &relay) {
                                log::warn!(
                                    "Relay request for {} refused: no share of the channel cap on {} ({} of {} nodes)",
                                    rf.id,
                                    relay.server,
                                    relay.index,
                                    relay.nodes
                                );
                                self.refuse_relay(sink, addr).await;
                                return true;
                            }
                            if Self::push_relay_grant(
                                &relay_server,
                                &rf.uuid,
                                &guid,
                                operator_id,
                                commercial.as_ref(),
                            )
                            .await
                            .is_err()
                            {
                                log::warn!(
                                    "Relay request for {} refused: relay grant not delivered",
                                    rf.id
                                );
                                self.refuse_relay(sink, addr).await;
                                return true;
                            }
                        }
                        // Authorize the target's RelayResponse for this
                        // controller, relay session and registration.
                        self.attempts.lock().await.record(
                            Attempt {
                                controller: addr,
                                target_id: rf.id.clone(),
                                target_guid: guid,
                                target_addr: peer_addr,
                                route: AdmissionRoute::Relay,
                                relay_uuid: rf.uuid.clone(),
                                relay_server: relay_server.clone(),
                                expires: Instant::now() + ATTEMPT_TTL,
                            },
                            Instant::now(),
                        );
                        let mut msg_out = RendezvousMessage::new();
                        rf.socket_addr = AddrMangle::encode(addr).into();
                        rf.relay_server = relay_server;
                        // Permissions, relay token and controlled context are
                        // granted by the server, never forwarded from whatever a
                        // client put in its relay request; hbbr pairs the relay
                        // on uuid and licence_key only.
                        rf.control_permissions = MessageField::none();
                        rf.token.clear();
                        rf.controlled_context = MessageField::none();
                        msg_out.set_request_relay(rf);
                        self.send_data(Data::Msg(msg_out.into(), peer_addr)).await;
                    } else {
                        log::debug!("Drop relay request for unadmitted peer {}", rf.id);
                    }
                    return true;
                }
                Some(rendezvous_message::Union::RelayResponse(mut rr)) => {
                    let addr_b = AddrMangle::decode(&rr.socket_addr);
                    // Only a reply matching an attempt authorized by the
                    // controller's own request may reach it (and consume its
                    // sink). The attempt is consumed on a match, so one relay
                    // reply cannot be replayed.
                    let id = rr.id().to_owned();
                    let relay_uuid = rr.uuid.clone();
                    let Some(attempt) = self.attempts.lock().await.take_relay_match(
                        addr,
                        addr_b,
                        &id,
                        &relay_uuid,
                        Instant::now(),
                    ) else {
                        log::debug!("Drop relay response without a live authorized attempt");
                        return false;
                    };
                    // The attempt was authorized for one registration; a
                    // re-registered target does not inherit it.
                    match self.admitted_peer(&attempt.target_id, false).await {
                        Some(peer) if peer.read().await.guid == attempt.target_guid => {}
                        _ => {
                            log::debug!(
                                "Drop relay response for a changed registration {}",
                                attempt.target_id
                            );
                            return false;
                        }
                    }
                    rr.socket_addr = Default::default();
                    if !id.is_empty() {
                        match self.get_pk(&rr.version, id.clone()).await {
                            Ok(pk) => rr.set_pk(pk),
                            Err(err) => {
                                // Answer the initiator instead of closing the
                                // connection: the client bails with refuse_reason,
                                // while a close only costs retries and a timeout.
                                // Keep pk unset so success and refusal fields
                                // never mix.
                                log::error!("Failed to sign peer key: {err}");
                                rr.refuse_reason =
                                    String::from("server database error, please retry");
                            }
                        }
                    }
                    let mut keep_webrtc_signaling = false;
                    if !rr.webrtc_sdp_answer.is_empty() {
                        keep_webrtc_signaling = rr.refuse_reason.is_empty()
                            && (ws || Self::sink_is_encrypted(sink).await)
                            && self.note_webrtc_answer(&id, addr_b, addr, ws).await;
                        if !keep_webrtc_signaling {
                            rr.webrtc_sdp_answer.clear();
                        }
                    }
                    // The controller connects to the relay HBBS chose for the
                    // attempt, never to one the target names.
                    let relay_server = attempt.relay_server.clone();
                    if relay_server.is_empty() {
                        log::debug!("Drop relay response without a relay server");
                        self.refuse_relay_to(addr_b).await;
                        return false;
                    }
                    let mut msg_out = RendezvousMessage::new();
                    rr.relay_server = relay_server;
                    msg_out.set_relay_response(rr);
                    if keep_webrtc_signaling {
                        if !self.send_to_tcp_keep(msg_out, addr_b).await {
                            log::debug!(
                                "dropping WebRTC relay answer for {} because its TCP signaling connection is gone",
                                addr_b
                            );
                        }
                    } else {
                        allow_err!(self.send_to_tcp_sync(msg_out, addr_b).await);
                    }
                }
                Some(rendezvous_message::Union::PunchHoleSent(mut phs)) => {
                    if !ws && !Self::sink_is_encrypted(sink).await {
                        phs.webrtc_sdp_answer.clear();
                    }
                    allow_err!(self.handle_hole_sent(phs, addr, None, ws).await);
                }
                Some(rendezvous_message::Union::IceCandidate(ice)) => {
                    if !ws && !Self::sink_is_encrypted(sink).await {
                        return false;
                    }
                    return match if ice.id.is_empty() {
                        self.handle_ice_candidate_from_answerer(ice, addr, ws).await
                    } else {
                        self.handle_ice_candidate_from_offerer(ice, addr).await
                    } {
                        Ok(routed) => routed,
                        Err(err) => {
                            log::warn!(
                                "failed to route WebRTC ICE candidate from {}: {}",
                                addr,
                                err
                            );
                            false
                        }
                    };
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
                    // TCP/WS have no pre-acquired slot: handle_register_pk
                    // takes one itself, or answers TOO_FREQUENT at once.
                    let response = self.handle_register_pk(rk, addr, ws, None).await;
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
                            if let Some(tx) = ws_tx {
                                let Some(writer) = sink.as_ref() else {
                                    return false;
                                };
                                self.ws_map
                                    .lock()
                                    .await
                                    .insert(try_into_v4(addr), tx.clone());
                                return matches!(
                                    timeout(WS_RENDEZVOUS_SEND_TIMEOUT_MS, async {
                                        let mut writer = writer.lock().await;
                                        writer.send_checked(&msg_out).await
                                    })
                                    .await,
                                    Ok(Ok(()))
                                );
                            }
                            Self::send_to_sink(sink, msg_out).await;
                            return true;
                        }
                    }
                }
                Some(rendezvous_message::Union::KeyExchange(ex)) => {
                    if let Some(offer) = kx.offer.take() {
                        match key_exchange::complete(&offer, &ex) {
                            Ok(enc) => {
                                if let Some(sink) = sink.as_ref() {
                                    let mut sink = sink.lock().await;
                                    match &mut *sink {
                                        Sink::Wss(s) => s.encrypt = Some(enc),
                                        Sink::Tss(s) => s.encrypt = Some(enc),
                                    }
                                }
                                kx.v1_secured = true;
                                log::debug!("KeyExchange v1 completed from {addr}");
                                return true;
                            }
                            Err(err) => {
                                log::error!(
                                    "Handshake failed from {addr}: advertised v{}, picked v{}: {err}",
                                    offer.advertised,
                                    ex.version
                                );
                                if ex.version == 0 {
                                    log::error!(
                                        "Handshake failed from {addr}: the client sent legacy key exchange v0 and must be upgraded to a v1-capable client"
                                    );
                                }
                                return false;
                            }
                        }
                    }
                    if kx.v1_secured {
                        log::error!(
                            "Handshake failed from {addr}: a second key exchange is not allowed"
                        );
                        return false;
                    }
                    if self.inner.require_kx_v1 {
                        let transport = if ws { " over WebSocket" } else { "" };
                        log::error!(
                            "Handshake failed from {addr}: no version-1 offer is pending{transport}"
                        );
                        if ws {
                            log::error!(
                                "Handshake failed from {addr}: WebSocket connections use TLS instead of key exchange"
                            );
                        }
                        return false;
                    }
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
                    if let Some(sink) = sink.as_ref() {
                        let mut sink = sink.lock().await;
                        match &mut *sink {
                            Sink::Wss(s) => s.encrypt = Some(Encrypt::new(key)),
                            Sink::Tss(s) => s.encrypt = Some(Encrypt::new(key)),
                        }
                    }
                    log::debug!("KeyExchange symmetric key set");
                    return true;
                }
                Some(rendezvous_message::Union::OnlineRequest(or)) => {
                    let states = self.peers_online_state(or.peers).await;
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

    async fn register_webrtc_route(
        &self,
        session_key: &str,
        peer_id: &str,
        initiator_addr: SocketAddr,
        peer_addr: SocketAddr,
    ) -> bool {
        self.cleanup_expired_webrtc_routes().await;
        let now = Instant::now();
        let initiator_addr = try_into_v4(initiator_addr);
        let peer_addr = try_into_v4(peer_addr);
        let mut routes = self.webrtc_routes.lock().await;

        if let Some(route) = routes.get(session_key) {
            return route.peer_id == peer_id
                && route.initiator_addr == initiator_addr
                && route.peer_addr == peer_addr;
        }

        // PunchHoleSent and RelayResponse carry no session key. Keep one
        // outstanding offer per initiator/peer pair so their answer has one
        // unambiguous route back to the requesting connection.
        if routes.iter().any(|(key, route)| {
            key != session_key && route.initiator_addr == initiator_addr && route.peer_id == peer_id
        }) {
            return false;
        }

        let from_ip = initiator_addr.ip();
        if routes.len() >= MAX_WEBRTC_ROUTES
            || routes
                .values()
                .filter(|route| route.initiator_addr.ip() == from_ip)
                .count()
                >= MAX_WEBRTC_ROUTES_PER_IP
            || routes
                .values()
                .filter(|route| route.peer_id == peer_id)
                .count()
                >= MAX_WEBRTC_ROUTES_PER_PEER
        {
            return false;
        }

        routes.insert(
            session_key.to_owned(),
            WebRtcRoute {
                peer_id: peer_id.to_owned(),
                peer_addr,
                initiator_addr,
                expires_at: now + WEBRTC_ROUTE_TTL,
                offerer_candidates: 0,
                answerer_candidates: 0,
            },
        );
        true
    }

    async fn note_webrtc_answer(
        &self,
        peer_id: &str,
        initiator_addr: SocketAddr,
        answerer_addr: SocketAddr,
        ws: bool,
    ) -> bool {
        let initiator_addr = try_into_v4(initiator_addr);
        let answerer_addr = try_into_v4(answerer_addr);
        let now = Instant::now();
        let routes = self.webrtc_routes.lock().await;
        let Some(route) = routes.values().find(|route| {
            route.expires_at > now
                && route.peer_id == peer_id
                && route.initiator_addr == initiator_addr
        }) else {
            return false;
        };
        // A WSS answer must come from the exact registered peer connection.
        // Native TCP/UDP answer paths use a separate socket, so bind those to
        // the registered peer IP.
        if ws {
            answerer_addr == route.peer_addr
        } else {
            answerer_addr.ip() == route.peer_addr.ip()
        }
    }

    async fn authorize_webrtc_candidate(
        &self,
        ice: &IceCandidate,
        source_addr: SocketAddr,
        from_offerer: bool,
        ws: bool,
    ) -> Option<WebRtcRoute> {
        if ice.session_key.is_empty()
            || ice.candidate.is_empty()
            || ice.candidate.len() > MAX_WEBRTC_CANDIDATE_BYTES
            || ice.session_key.len() > MAX_WEBRTC_SESSION_KEY_BYTES
        {
            return None;
        }
        let now = Instant::now();
        let source_addr = try_into_v4(source_addr);
        let mut routes = self.webrtc_routes.lock().await;
        let route = routes.get_mut(&ice.session_key)?;
        if route.expires_at <= now {
            return None;
        }

        if from_offerer {
            if ice.id != route.peer_id
                || !ice.socket_addr.is_empty()
                || source_addr != route.initiator_addr
                || route.offerer_candidates >= MAX_WEBRTC_CANDIDATES_PER_DIRECTION
            {
                return None;
            }
            route.offerer_candidates += 1;
        } else {
            if !ice.id.is_empty()
                || ice.socket_addr.is_empty()
                || try_into_v4(AddrMangle::decode(&ice.socket_addr)) != route.initiator_addr
                || !(if ws {
                    source_addr == route.peer_addr
                } else {
                    source_addr.ip() == route.peer_addr.ip()
                })
                || route.answerer_candidates >= MAX_WEBRTC_CANDIDATES_PER_DIRECTION
            {
                return None;
            }
            route.answerer_candidates += 1;
        }
        Some(route.clone())
    }

    /// Forward an ICE candidate from the offerer to the answerer.
    async fn handle_ice_candidate_from_offerer(
        &self,
        ice: IceCandidate,
        source_addr: SocketAddr,
    ) -> ResultType<bool> {
        let Some(route) = self
            .authorize_webrtc_candidate(&ice, source_addr, true, false)
            .await
        else {
            return Ok(false);
        };
        let mut msg = RendezvousMessage::new();
        msg.set_ice_candidate(ice);
        self.send_to_registered_peer(route.peer_addr, msg).await?;
        Ok(true)
    }

    /// Forward an ICE candidate from the answerer to the offerer's retained
    /// signaling connection.
    async fn handle_ice_candidate_from_answerer(
        &self,
        ice: IceCandidate,
        source_addr: SocketAddr,
        ws: bool,
    ) -> ResultType<bool> {
        let Some(route) = self
            .authorize_webrtc_candidate(&ice, source_addr, false, ws)
            .await
        else {
            return Ok(false);
        };
        let mut msg = RendezvousMessage::new();
        msg.set_ice_candidate(ice);
        let initiator_addr = try_into_v4(route.initiator_addr);
        if let Some(tx) = self.ws_map.lock().await.get(&initiator_addr).cloned() {
            return Ok(Self::queue_to_ws(tx, msg, route.initiator_addr).is_ok());
        }
        let Some(sink) = self.tcp_punch.lock().await.get(&initiator_addr).cloned() else {
            return Ok(false);
        };
        Ok(Self::send_to_shared_sink(sink, msg).await)
    }

    async fn cleanup_expired_webrtc_routes(&self) {
        let now = Instant::now();
        self.webrtc_routes
            .lock()
            .await
            .retain(|_, route| route.expires_at > now);
    }

    async fn remove_webrtc_routes_for_initiator(&self, initiator_addr: SocketAddr) {
        let initiator_addr = try_into_v4(initiator_addr);
        self.webrtc_routes
            .lock()
            .await
            .retain(|_, route| route.initiator_addr != initiator_addr);
    }

    async fn peers_online_state(&mut self, peers: Vec<String>) -> BytesMut {
        let mut states = BytesMut::zeroed((peers.len() + 7) / 8);
        for (i, peer_id) in peers.iter().enumerate() {
            if let Some(peer) = self.pm.get_in_memory(peer_id).await {
                // bytes index from left to right
                let states_idx = i / 8;
                let bit_idx = 7 - i % 8;
                if is_online(&*peer.read().await, REG_TIMEOUT as u128) {
                    states[states_idx] |= 0x01 << bit_idx;
                }
            }
        }
        states
    }

    /// Handle one UDP RegisterPk without letting registrations pile up.
    ///
    /// The in-memory IP rate limit runs here, before any task exists, and a
    /// task is only spawned while a registration slot is free: at the limit
    /// the client is answered immediately instead of another task being
    /// queued. Immediate rejections are sent directly on `socket`; only an
    /// accepted registration answers through `tx`, exactly once, and the
    /// permits bound those to the configured registration limit.
    async fn handle_udp_register_pk(
        &mut self,
        rk: RegisterPk,
        addr: SocketAddr,
        socket: &mut FramedSocket,
    ) -> ResultType<()> {
        if !self.check_register_pk_ip(&rk, addr).await {
            metrics::METRICS.hbbs.rejections_total.inc();
            Self::send_register_pk_response_udp(socket, addr, TOO_FREQUENT).await?;
            return Ok(());
        }
        let permit = match self.registration_slots.clone().try_acquire_owned() {
            Ok(permit) => permit,
            Err(_) => {
                // Overload is transient like the IP rate limit above, so it
                // reports TOO_FREQUENT: SERVER_ERROR is reserved for database
                // failures, where the persisted state may be uncertain.
                metrics::METRICS.hbbs.rejections_total.inc();
                Self::send_register_pk_response_udp(socket, addr, TOO_FREQUENT).await?;
                return Ok(());
            }
        };
        let mut me = self.clone();
        let tx = self.tx.clone();
        tokio::spawn(async move {
            // The permit is held for the whole registration, including its
            // database wait, and released when the task ends.
            let response = match me.handle_register_pk(rk, addr, false, Some(permit)).await {
                Ok(res) => res,
                Err(err) => err,
            };
            Self::send_register_pk_response(&tx, addr, response).await;
        });
        Ok(())
    }

    fn register_pk_response_msg(result: register_pk_response::Result) -> RendezvousMessage {
        let mut msg_out = RendezvousMessage::new();
        msg_out.set_register_pk_response(RegisterPkResponse {
            result: result.into(),
            ..Default::default()
        });
        msg_out
    }

    async fn send_register_pk_response(
        tx: &Sender,
        addr: SocketAddr,
        result: register_pk_response::Result,
    ) {
        // The response queue is bounded: wait for space instead of dropping
        // the one answer this registration owes its client.
        let _ = tx
            .send(Data::Msg(
                Self::register_pk_response_msg(result).into(),
                addr,
            ))
            .await;
    }

    /// Answer a rejection directly on the UDP socket.
    ///
    /// A rejection carries no registration state and does not need the
    /// response queue: queueing it would let sustained overload grow the
    /// unbounded channel with messages that never required a registration.
    async fn send_register_pk_response_udp(
        socket: &mut FramedSocket,
        addr: SocketAddr,
        result: register_pk_response::Result,
    ) -> ResultType<()> {
        socket
            .send(&Self::register_pk_response_msg(result), addr)
            .await
    }

    /// Run the IP rate limit for one RegisterPk exactly once.
    ///
    /// Requests the registration body rejects first (empty uuid/pk, short id)
    /// never touched the limiter, so they still do not: the counter semantics
    /// are unchanged.
    async fn check_register_pk_ip(&self, rk: &RegisterPk, addr: SocketAddr) -> bool {
        if rk.uuid.is_empty() || rk.pk.is_empty() || rk.id.len() < 6 {
            return true;
        }
        self.check_ip_blocker(&addr.ip().to_string(), &rk.id).await
    }

    /// Handle one RegisterPk on a connection path.
    ///
    /// `permit` is a registration slot the caller already acquired after
    /// applying the IP rate limit (the UDP loop). TCP/WS pass None: the IP
    /// rate limit runs here exactly once, then a slot is try-acquired without
    /// waiting, so at the limit the request is answered immediately instead of
    /// being queued. The slot is held for the whole registration, including
    /// its database wait.
    async fn handle_register_pk(
        &mut self,
        rk: RegisterPk,
        addr: SocketAddr,
        ws: bool,
        permit: Option<OwnedSemaphorePermit>,
    ) -> Result<register_pk_response::Result, register_pk_response::Result> {
        let _permit = match permit {
            Some(permit) => permit,
            None => {
                if !self.check_register_pk_ip(&rk, addr).await {
                    metrics::METRICS.hbbs.rejections_total.inc();
                    return Err(TOO_FREQUENT);
                }
                match self.registration_slots.clone().try_acquire_owned() {
                    Ok(permit) => permit,
                    Err(_) => {
                        // Overload is transient like the IP rate limit, so it
                        // reports TOO_FREQUENT: SERVER_ERROR is reserved for
                        // database failures, where the persisted state may be
                        // uncertain.
                        metrics::METRICS.hbbs.rejections_total.inc();
                        return Err(TOO_FREQUENT);
                    }
                }
            }
        };
        let result = self.register_pk(rk, addr, ws).await;
        if matches!(result, Ok(register_pk_response::Result::OK)) {
            metrics::METRICS.hbbs.registrations_total.inc();
        } else {
            metrics::METRICS.hbbs.rejections_total.inc();
        }
        result
    }

    /// The registration body, after the IP rate limit has been applied by the
    /// caller (the UDP loop, or `handle_register_pk` for TCP/WS and tests).
    async fn register_pk(
        &mut self,
        rk: RegisterPk,
        addr: SocketAddr,
        ws: bool,
    ) -> Result<register_pk_response::Result, register_pk_response::Result> {
        validate_register_pk(&rk)?;
        let ip = addr.ip().to_string();
        // Explicit ID-change flow (`check_id`): it carries the old id and an
        // empty pk. old_id == id is not a rename, it is a normal registration.
        if !rk.old_id.is_empty() && rk.old_id != rk.id {
            if rk.uuid.is_empty() {
                return Err(INVALID_ID_FORMAT);
            }
            self.check_register_id(&rk.id, &ip, INVALID_ID_FORMAT)
                .await?;
            return match self
                .pm
                .rename(&rk.old_id, &rk.id, &rk.uuid, self.policy.as_ref())
                .await
            {
                register_pk_response::Result::OK => Ok(register_pk_response::Result::OK),
                res => Err(res),
            };
        }
        if rk.uuid.is_empty() || rk.pk.is_empty() {
            return Err(INVALID_ID_FORMAT);
        }
        let id = rk.id;
        // The IP rate limit already ran in `handle_register_pk`; only the id
        // length contract is left here (the rename flow above applies the
        // limiter itself because the wrapper skips empty-pk requests).
        if id.len() < 6 {
            return Err(UUID_MISMATCH);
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
                if peer.uuid != rk.uuid {
                    // Stock behavior, kept even for a managed registration: a
                    // UUID change (reinstall, clone) is a new registration or
                    // an explicitly authorized recovery, not continuity of the
                    // old one. The client rotates its own id into a fresh
                    // registration, which gets a new GUID; the old GUID row
                    // keeps its assignment, and no pk or id of the old
                    // registration is served to the new UUID.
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
                // A changed key for the same identity is decided under the
                // peer write lock in `update_pk`, together with the stock
                // ip/pk rule. HBBS-local registration mutations are serialized
                // there, but API-side assignment changes are not
                // distributed-locked with HBBS: the policy answer is a
                // snapshot, and the residual window is bounded and
                // fail-closed.
                let ip_changed = peer.info.ip != ip;
                (peer.pk != rk.pk || ip_changed, ip_changed)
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
            // Update peer info, fix online time not updating during TCP process.
            // The registration is only published after the database confirms it.
            let res = self
                .pm
                .update_pk(id, peer, addr, rk.uuid, rk.pk, ip, self.policy.as_ref())
                .await;
            if res != register_pk_response::Result::OK {
                return Err(res);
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

    /// Registration id rules shared by normal registration and the rename
    /// flow: minimum length, then the per-IP request limit. `malformed` is the
    /// caller's contract for a too-short id (the stock flows differ).
    async fn check_register_id(
        &self,
        id: &str,
        ip: &str,
        malformed: register_pk_response::Result,
    ) -> Result<(), register_pk_response::Result> {
        if id.len() < 6 {
            Err(malformed)
        } else if !self.check_ip_blocker(ip, id).await {
            Err(TOO_FREQUENT)
        } else {
            Ok(())
        }
    }

    #[inline]
    async fn update_addr(&mut self, id: String, socket_addr: SocketAddr) -> bool {
        let (request_pk, ip_change) = if let Some(old) = self.pm.get_in_memory(&id).await {
            let mut old = old.write().await;
            // Presence is registration contact, not admission: this path reads
            // no status marker, so it does not query the database for one.
            // Admission paths (punch, relay) refresh a cached marker within
            // its documented bound themselves.
            // A RegisterPeer is evidence the device is alive even when it is
            // disabled: presence is the registration contact, not admission.
            // The mark is persisted by the batched background flush, never on
            // this loop.
            self.pm.touch_last_seen(&id, &mut old);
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

    /// Refresh a cached registration's status within its bound and apply the
    /// single admission predicate: persisted, fresh, enabled, key material.
    /// `cached_only` keeps the stock "connected in memory" requirement used
    /// when forwarding to a target.
    async fn admitted_peer(&self, id: &str, cached_only: bool) -> Option<LockPeer> {
        let peer = if cached_only {
            self.pm.get_in_memory(id).await
        } else {
            self.pm.get(id).await
        }?;
        self.pm.refresh_status(id, &peer).await;
        if is_online(&*peer.read().await, REG_TIMEOUT as u128) {
            Some(peer)
        } else {
            None
        }
    }

    #[inline]
    async fn handle_hole_sent<'a>(
        &mut self,
        phs: PunchHoleSent,
        addr: SocketAddr,
        socket: Option<&'a mut FramedSocket>,
        ws: bool,
    ) -> ResultType<()> {
        // punch hole sent from B, tell A that B is ready to be connected
        let addr_a = AddrMangle::decode(&phs.socket_addr);
        let Some(peer) = self.admitted_peer(&phs.id, false).await else {
            // No stock failure field on this request: drop silently.
            log::debug!("Drop punch hole sent for unadmitted peer {}", phs.id);
            return Ok(());
        };
        let target_guid = peer.read().await.guid.clone();
        // Only a reply to the controller's authorized punch/local request is
        // answered.
        if !self
            .attempts
            .lock()
            .await
            .punch_matches(addr_a, &phs.id, &target_guid, Instant::now())
        {
            log::debug!("Drop punch hole sent without an authorized attempt");
            return Ok(());
        }
        let peer_id = phs.id.clone();
        let webrtc_sdp_answer = phs.webrtc_sdp_answer.clone();
        log::debug!(
            "{} punch hole response to {:?} from {:?}",
            if socket.is_none() { "TCP" } else { "UDP" },
            &addr_a,
            &addr
        );
        let mut msg_out = RendezvousMessage::new();
        let mut p = PunchHoleResponse::default();
        match self.get_pk(&phs.version, peer_id.clone()).await {
            Ok(pk) => {
                p.socket_addr = AddrMangle::encode(addr).into();
                p.relay_server = phs.relay_server.clone();
                p.pk = pk;
                p.webrtc_sdp_answer = if webrtc_sdp_answer.is_empty()
                    || self.note_webrtc_answer(&peer_id, addr_a, addr, ws).await
                {
                    webrtc_sdp_answer
                } else {
                    String::new()
                };
                if let Ok(t) = phs.nat_type.enum_value() {
                    p.set_nat_type(t);
                }
            }
            Err(err) => {
                log::error!("Failed to load peer key for punch hole response: {}", err);
                // The client reads other_failure only when socket_addr is
                // empty, so an error response must not carry success fields.
                p.other_failure = String::from("Server database error, please retry!");
            }
        }
        msg_out.set_punch_hole_response(p);
        let has_webrtc_answer = !msg_out.punch_hole_response().webrtc_sdp_answer.is_empty();
        // The controller keeps its TCP/WSS rendezvous socket for WebRTC signaling,
        // even when the answerer returned the answer over UDP. Prefer that retained
        // channel so subsequent trickled ICE arrives on the same signaling session.
        if has_webrtc_answer {
            if socket.is_some() {
                // This runs in the central UDP loop, which serves every peer:
                // never await a TCP write here.
                self.handoff_webrtc_answer(msg_out, addr_a).await;
                return Ok(());
            }
            if self.send_to_tcp_keep(msg_out, addr_a).await {
                return Ok(());
            }
            log::debug!(
                "dropping WebRTC answer for {} because its TCP signaling connection is gone",
                addr_a
            );
            return Ok(());
        }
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
        let Some(peer) = self.admitted_peer(&la.id, false).await else {
            // No stock failure field on this request: drop silently.
            log::debug!("Drop local addr for unadmitted peer {}", la.id);
            return Ok(());
        };
        let target_guid = peer.read().await.guid.clone();
        // Only a reply to the controller's authorized punch/local request is
        // answered.
        if !self
            .attempts
            .lock()
            .await
            .punch_matches(addr_a, &la.id, &target_guid, Instant::now())
        {
            log::debug!("Drop local addr without an authorized attempt");
            return Ok(());
        }
        log::debug!(
            "{} local addrs response to {:?} from {:?}",
            if socket.is_none() { "TCP" } else { "UDP" },
            &addr_a,
            &addr
        );
        let mut msg_out = RendezvousMessage::new();
        let mut p = PunchHoleResponse::default();
        match self.get_pk(&la.version, la.id).await {
            Ok(pk) => {
                p.socket_addr = la.local_addr.clone();
                p.relay_server = la.relay_server;
                p.pk = pk;
                p.set_is_local(true);
            }
            Err(err) => {
                log::error!("Failed to load peer key for local addr response: {}", err);
                p.other_failure = String::from("Server database error, please retry!");
            }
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
    async fn handle_punch_hole_request(
        &mut self,
        addr: SocketAddr,
        ph: PunchHoleRequest,
        key: &str,
        ws: bool,
        allow_webrtc: bool,
    ) -> ResultType<(RendezvousMessage, Option<SocketAddr>)> {
        let mut ph = ph;
        // RustDesk 1.5.5 carries WebRTC signaling over its authenticated TCP/WSS
        // rendezvous stream. UDP rendezvous remains the legacy hole-punch path.
        if !allow_webrtc {
            ph.webrtc_sdp_offer.clear();
        }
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
                let token = jwt::verify_token(ph.token.as_str());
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
        // A presented token is verified on every path, not only under
        // MUST_LOGIN: an invalid or expired token is never downgraded to an
        // anonymous request.
        let operator_id = match verified_operator(&ph.token) {
            Ok(operator_id) => operator_id,
            Err(()) => {
                let mut msg_out = RendezvousMessage::new();
                msg_out.set_punch_hole_response(PunchHoleResponse {
                    // Prompt to re-login
                    other_failure: String::from("Token error, please log out and log back in!"),
                    ..Default::default()
                });
                return Ok((msg_out, None));
            }
        };
        let token = if ph.token.is_empty() {
            None
        } else {
            Some(ph.token.as_str())
        };
        let id = ph.id.clone();
        // punch hole request from A, relay to B,
        // check if in same intranet first,
        // fetch local addrs if in same intranet.
        // because punch hole won't work if in the same intranet,
        // all routers will drop such self-connections.
        if let Some(peer) = self.pm.get(&id).await {
            // A persisted Disable/Enable must reach this cached registration
            // within the bound before deciding to punch or relay.
            self.pm.refresh_status(&id, &peer).await;
            let (online, disabled, peer_addr, guid) = {
                let r = peer.read().await;
                (
                    is_online(&r, REG_TIMEOUT as u128),
                    r.is_disabled(),
                    r.socket_addr,
                    r.guid.clone(),
                )
            };
            if disabled {
                let mut msg_out = RendezvousMessage::new();
                msg_out.set_punch_hole_response(PunchHoleResponse {
                    other_failure: String::from("Peer is disabled."),
                    ..Default::default()
                });
                return Ok((msg_out, None));
            }
            if !online {
                let mut msg_out = RendezvousMessage::new();
                msg_out.set_punch_hole_response(PunchHoleResponse {
                    failure: punch_hole_response::Failure::OFFLINE.into(),
                    ..Default::default()
                });
                return Ok((msg_out, None));
            }
            // One semantic decision for the connection: target registration,
            // subject (verified session or anonymous), route and token. A deny
            // and an unavailable policy are the same refusal, and nothing
            // about the target is disclosed before an allow.
            if !matches!(
                self.policy
                    .admission(&guid, operator_id, AdmissionRoute::Punch, token)
                    .await,
                Some(decision) if decision.is_allowed()
            ) {
                log::debug!("Punch hole request for {} not permitted", id);
                return Ok((punch_not_permitted(), None));
            }
            // Authorize the target's PunchHoleSent/LocalAddr reply for this
            // controller.
            self.attempts.lock().await.record(
                Attempt {
                    controller: addr,
                    target_id: id.clone(),
                    target_guid: guid,
                    target_addr: peer_addr,
                    route: AdmissionRoute::Punch,
                    relay_uuid: String::new(),
                    relay_server: String::new(),
                    expires: Instant::now() + ATTEMPT_TTL,
                },
                Instant::now(),
            );
            let mut msg_out = RendezvousMessage::new();
            let peer_is_lan = self.is_lan(peer_addr);
            let is_lan = self.is_lan(addr);
            // Do not let the new WebRTC path bypass the existing explicit server
            // relay policy. A symmetric NAT reported by the peer alone is not a
            // prohibition: only server policy and the established LAN boundary
            // suppress the offer here.
            let server_forces_relay =
                ALWAYS_USE_RELAY.load(Ordering::SeqCst) || (peer_is_lan ^ is_lan);
            if server_forces_relay {
                ph.webrtc_sdp_offer.clear();
            }
            if !ph.webrtc_sdp_offer.is_empty() {
                let session_key = webrtc_offer_session_key(&ph.webrtc_sdp_offer);
                let registered = if let Some(session_key) = session_key {
                    self.register_webrtc_route(&session_key, &id, addr, peer_addr)
                        .await
                } else {
                    false
                };
                if !registered {
                    log::debug!(
                        "declined WebRTC signaling offer from {} for {}: invalid offer or route capacity/binding limit",
                        addr,
                        id
                    );
                    ph.webrtc_sdp_offer.clear();
                }
            }
            let mut msg_out = RendezvousMessage::new();
            let mut relay_server = self.get_relay_server(addr.ip(), peer_addr.ip());
            // A client can ask for a relay (force_relay) exactly like the
            // server-wide policy; both must also rule out the LAN path below.
            let force_relay = ALWAYS_USE_RELAY.load(Ordering::SeqCst) || ph.force_relay;
            // A carried WebRTC offer keeps its signaling path: a client-requested
            // relay applies to the legacy path only, while server policy above
            // has already suppressed the offer.
            if server_forces_relay || (force_relay && ph.webrtc_sdp_offer.is_empty()) {
                if peer_is_lan {
                    // https://github.com/rustdesk/rustdesk-server/issues/24
                    relay_server = self.inner.local_ip.clone()
                }
                ph.nat_type = NatType::SYMMETRIC.into(); // will force legacy relay
            }
            // A carried WebRTC offer never takes the same-intranet shortcut.
            let same_intranet = ph.webrtc_sdp_offer.is_empty()
                && is_same_intranet(ws, force_relay, peer_is_lan && is_lan, peer_addr, addr);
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
                    udp_port: ph.udp_port,
                    force_relay: ph.force_relay,
                    upnp_port: ph.upnp_port,
                    socket_addr_v6: ph.socket_addr_v6,
                    webrtc_sdp_offer: ph.webrtc_sdp_offer,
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
        let states = self.peers_online_state(peers).await;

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
        let route = self.ws_map.lock().await.get(&try_into_v4(addr)).cloned();
        if let Some(tx) = route {
            allow_err!(Self::queue_to_ws(tx, msg, addr));
            return;
        }
        let sink = self.tcp_punch.lock().await.remove(&try_into_v4(addr));
        if let Some(sink) = sink {
            tokio::spawn(async move {
                Self::send_to_shared_sink(sink, msg).await;
            });
        }
    }

    /// Write to a shared native-TCP signaling sink under a bound. The sink is
    /// kept for the WebRTC session, so one stalled peer must not hold its lock
    /// (or the route waiting on it) forever.
    async fn send_to_shared_sink(sink: SharedSink, msg: RendezvousMessage) -> bool {
        matches!(
            timeout(TCP_SIGNALING_SEND_TIMEOUT_MS, async move {
                let mut sink = sink.lock().await;
                sink.send_checked(&msg).await
            })
            .await,
            Ok(Ok(()))
        )
    }

    #[inline]
    async fn send_to_sink(sink: &mut Option<SharedSink>, msg: RendezvousMessage) -> bool {
        let Some(sink) = sink.as_ref() else {
            return false;
        };
        Self::send_to_shared_sink(sink.clone(), msg).await
    }

    #[inline]
    async fn send_to_tcp_sync(
        &mut self,
        msg: RendezvousMessage,
        addr: SocketAddr,
    ) -> ResultType<()> {
        let route = self.ws_map.lock().await.get(&try_into_v4(addr)).cloned();
        if let Some(tx) = route {
            return Self::queue_to_ws(tx, msg, addr);
        }
        let mut sink = self.tcp_punch.lock().await.remove(&try_into_v4(addr));
        Self::send_to_sink(&mut sink, msg).await;
        Ok(())
    }

    /// Refuse one relay request on the controller's sink. The response carries
    /// only a generic reason: no uuid, socket address or key is disclosed
    /// before an allow.
    async fn refuse_relay(&mut self, sink: &mut Option<SharedSink>, addr: SocketAddr) {
        if let Some(sink) = sink.take() {
            self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
        }
        self.refuse_relay_to(addr).await;
    }

    /// Refuse one relay reply to the controller with the same generic reason.
    /// The sink, if any, is consumed by the send.
    async fn refuse_relay_to(&mut self, addr: SocketAddr) {
        let mut msg_out = RendezvousMessage::new();
        msg_out.set_relay_response(RelayResponse {
            refuse_reason: String::from("Connection not permitted"),
            ..Default::default()
        });
        allow_err!(self.send_to_tcp_sync(msg_out, addr).await);
    }

    /// A WebSocket writer is owned by its connection task, so a peer response
    /// can only be queued for it.
    fn queue_to_ws(tx: WsRoute, msg: RendezvousMessage, addr: SocketAddr) -> ResultType<()> {
        match tx.try_send(msg) {
            Ok(()) => Ok(()),
            Err(err) => bail!("WebSocket peer {addr} queue: {err}"),
        }
    }

    /// Index a WebSocket connection's writer queue for asynchronous replies.
    async fn publish_ws_route(&self, addr: SocketAddr, tx: &WsRoute) {
        self.ws_map
            .lock()
            .await
            .insert(try_into_v4(addr), tx.clone());
    }

    async fn remove_ws_route(&self, addr: SocketAddr, owner: &WsRoute) {
        let mut routes = self.ws_map.lock().await;
        let addr = try_into_v4(addr);
        if routes.get(&addr).is_some_and(|tx| tx.same_channel(owner)) {
            routes.remove(&addr);
        }
    }

    async fn send_to_registered_peer(
        &self,
        addr: SocketAddr,
        msg: RendezvousMessage,
    ) -> ResultType<()> {
        let mut routes = self.ws_map.lock().await;
        let route_addr = try_into_v4(addr);
        if let Some(tx) = routes.get(&route_addr) {
            match tx.try_send(msg) {
                Ok(()) => return Ok(()),
                Err(mpsc::error::TrySendError::Full(_)) => bail!("WebSocket rendezvous queue full"),
                Err(mpsc::error::TrySendError::Closed(_)) => {
                    routes.remove(&route_addr);
                    bail!("WebSocket rendezvous connection closed");
                }
            }
        }
        drop(routes);
        self.tx
            .send(Data::Msg(msg.into(), addr))
            .await
            .map_err(|_| hbb_common::anyhow::anyhow!("rendezvous response queue closed"))?;
        Ok(())
    }

    async fn send_to_tcp_keep(&self, msg: RendezvousMessage, addr: SocketAddr) -> bool {
        let key = try_into_v4(addr);
        let route = self.ws_map.lock().await.get(&key).cloned();
        if let Some(tx) = route {
            return Self::queue_to_ws(tx, msg, addr).is_ok();
        }
        let sink = self.tcp_punch.lock().await.get(&key).cloned();
        match sink {
            Some(sink) => Self::send_to_shared_sink(sink, msg).await,
            None => false,
        }
    }

    async fn handoff_webrtc_answer(&self, msg: RendezvousMessage, addr: SocketAddr) {
        let key = try_into_v4(addr);
        let route = self.ws_map.lock().await.get(&key).cloned();
        if let Some(tx) = route {
            if let Err(err) = Self::queue_to_ws(tx, msg, addr) {
                log::debug!("dropping WebRTC answer for {addr}: {err}");
            }
            return;
        }
        let sink = self.tcp_punch.lock().await.get(&key).cloned();
        let Some(sink) = sink else {
            log::debug!(
                "dropping WebRTC answer for {addr} because its TCP signaling connection is gone"
            );
            return;
        };
        let mut sink = match sink.try_lock_owned() {
            Ok(sink) => sink,
            Err(_) => {
                log::debug!(
                    "dropping WebRTC answer for {addr}: a signaling write is still pending"
                );
                return;
            }
        };
        tokio::spawn(async move {
            match timeout(TCP_SIGNALING_SEND_TIMEOUT_MS, sink.send_checked(&msg)).await {
                Ok(Ok(())) => {}
                Ok(Err(err)) => {
                    log::debug!("dropping WebRTC answer for {addr}: signaling write failed: {err}")
                }
                Err(_) => {
                    log::debug!("dropping WebRTC answer for {addr}: signaling write timed out")
                }
            }
        });
    }

    async fn sink_is_encrypted(sink: &Option<SharedSink>) -> bool {
        let Some(sink) = sink.as_ref() else {
            return false;
        };
        let sink = sink.lock().await;
        matches!(&*sink, Sink::Tss(stream) if stream.encrypt.is_some())
    }

    #[inline]
    async fn handle_tcp_punch_hole_request(
        &mut self,
        addr: SocketAddr,
        ph: PunchHoleRequest,
        key: &str,
        ws: bool,
    ) -> ResultType<bool> {
        let (msg, to_addr) = self
            .handle_punch_hole_request(addr, ph, key, ws, true)
            .await?;
        if let Some(peer_addr) = to_addr {
            let keep_signaling = matches!(
                &msg.union,
                Some(rendezvous_message::Union::PunchHole(p)) if !p.webrtc_sdp_offer.is_empty()
            );
            self.send_to_registered_peer(peer_addr, msg).await?;
            Ok(keep_signaling)
        } else {
            self.send_to_tcp_sync(msg, addr).await?;
            Ok(false)
        }
    }

    #[inline]
    async fn handle_udp_punch_hole_request(
        &mut self,
        addr: SocketAddr,
        ph: PunchHoleRequest,
        key: &str,
    ) -> ResultType<()> {
        // UDP rendezvous stays the legacy hole-punch path: it never carries
        // WebRTC signaling and never writes to a retained TCP sink inline.
        let (msg, to_addr) = self
            .handle_punch_hole_request(addr, ph, key, false, false)
            .await?;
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
        ip_blocker_allow(
            &mut lock,
            ip,
            id,
            Instant::now(),
            max_tracked_ips(),
            self.ip_block_max_burst,
            self.ip_block_max_ids,
        )
    }

    fn set_relay_servers(&mut self, relay_servers: Vec<String>) {
        self.relay_servers0 = Arc::new(relay_servers);
        self.relay_servers = self.relay_servers0.clone();
    }

    fn get_relay_server(&self, pa: IpAddr, pb: IpAddr) -> String {
        self.select_relay_server(pa, pb).server
    }

    fn parse_relay_servers(&mut self, relay_servers: &str) {
        self.relay_servers_configured = relay_servers.to_owned();
        self.set_relay_servers(get_servers(relay_servers, "relay-servers"));
    }

    /// Select one reachable relay for an attempt and attribute it to its
    /// stable node identity.
    fn select_relay_server(&self, _pa: IpAddr, _pb: IpAddr) -> RelaySelection {
        let reachable = &self.relay_servers;
        let server = if reachable.is_empty() {
            String::new()
        } else if reachable.len() == 1 {
            reachable[0].clone()
        } else {
            let index = ROTATION_RELAY_SERVER.fetch_add(1, Ordering::SeqCst) % reachable.len();
            reachable[index].clone()
        };
        self.relay_selection(server)
    }

    /// Stable node identity of one selected relay: its unique position in the
    /// configured relay list and that list's length.
    ///
    /// The configured list only changes on operator action, so a reachability
    /// change can only lower utilization, never raise a node's share while
    /// pairs admitted under a larger share still hold their scope counters.
    /// An entry absent from the configured list (or ambiguous because of
    /// duplicates) is unattributable: `index == nodes`, and
    /// [`RelaySelection::channel_share`] refuses it when a cap is present.
    fn relay_selection(&self, server: String) -> RelaySelection {
        let configured = self.relay_servers0.as_slice();
        RelaySelection {
            index: unique_index(configured, |entry| entry == server).unwrap_or(configured.len()),
            server,
            nodes: configured.len(),
        }
    }

    /// The relay a LAN client is told to use: this host's own address. Its
    /// node identity is resolved from the configured list, so the share
    /// partition stays exact across reachability changes.
    ///
    /// The entry at that index must be the one whose command port receives
    /// the grant: the grant always dials the local command port derived from
    /// `local_ip`, so an entry with another port is a different relay. The
    /// port therefore identifies the entry; when several configured entries
    /// share it, the host must disambiguate. An address with no such unique
    /// entry has no provable share ([`RelaySelection::channel_share`] returns
    /// `None`).
    fn lan_relay_selection(&self) -> RelaySelection {
        let server = self.inner.local_ip.clone();
        let configured = self.relay_servers0.as_slice();
        let index = match relay_command_port(&server) {
            Some(port) => unique_index(configured, |entry| {
                relay_host(entry) == relay_host(&server) && relay_command_port(entry) == Some(port)
            })
            .or_else(|| unique_index(configured, |entry| relay_command_port(entry) == Some(port)))
            .unwrap_or(configured.len()),
            // No grant destination, no provable node.
            None => configured.len(),
        };
        RelaySelection {
            server,
            index,
            nodes: configured.len(),
        }
    }

    /// Deliver one relay grant to the command port of the local HBBR. HBBR
    /// refuses to pair without it, so every failure means the relay attempt
    /// must be refused (fail closed).
    ///
    /// Admission correlation requires HBBS and HBBR to share a host/loopback
    /// namespace, as in the shipped single-image deployment. The advertised
    /// relay hostname is what clients are told and is deliberately not
    /// resolved or required to be loopback: the grant always dials
    /// `127.0.0.1` on the chosen entry's port (see [`relay_command_port`]).
    /// With HBBR on another node the push reaches only the local command port
    /// (or nothing) and the attempt fails closed; correlating a remote HBBR
    /// would need a wire/contract change. The command channel is the relay
    /// listener itself, gated to loopback and already trusting local
    /// processes; the grant travels in plaintext over that local surface.
    /// See api/README.md and docs/DEPLOYMENT.md.
    async fn push_relay_grant(
        relay_server: &str,
        uuid: &str,
        target_guid: &[u8],
        subject_id: u32,
        commercial: Option<&RelayCommercial>,
    ) -> Result<(), GrantPushError> {
        // Validate before formatting: the uuid comes from a client and must
        // not inject command tokens.
        let uuid =
            crate::command_line::parse_relay_uuid(uuid).map_err(|_| GrantPushError::InvalidUuid)?;
        if target_guid.len() != 16 {
            return Err(GrantPushError::InvalidTargetGuid);
        }
        if relay_server.trim().is_empty() {
            log::warn!("relay grant: no relay server configured; refusing the relay attempt");
            return Err(GrantPushError::NoRelayServer);
        }
        let Some(port) = relay_command_port(relay_server) else {
            log::warn!(
                "relay grant: relay server {:?} has an unusable port; refusing the relay attempt",
                relay_server
            );
            return Err(GrantPushError::InvalidRelayAddress);
        };
        let addr = SocketAddr::from(([127, 0, 0, 1], port));
        log::debug!(
            "relay grant: dialing local command port {} for advertised relay {}",
            addr,
            relay_server
        );
        let mut command = format!(
            "relay-grant {} {} {}",
            uuid,
            bin2hex(target_guid),
            subject_id
        );
        if let Some(commercial) = commercial {
            match grant_context_fields(commercial) {
                Some(fields) => {
                    command.push(' ');
                    command.push_str(&fields);
                }
                // Never refuse a relay the legacy grammar allowed: a context
                // that cannot be represented is dropped, not turned into a
                // denial. HBBR then applies no commercial cap.
                None => log::warn!(
                    "relay grant: commercial context is not representable; sending the legacy grant"
                ),
            }
        }
        command.push('\n');
        let push = async {
            let mut stream = TcpStream::connect(addr)
                .await
                .map_err(|_| GrantPushError::Unreachable)?;
            stream
                .write_all(command.as_bytes())
                .await
                .map_err(|_| GrantPushError::Unreachable)?;
            let mut answer = Vec::with_capacity(MAX_GRANT_ANSWER_BYTES);
            let mut buf = [0u8; MAX_GRANT_ANSWER_BYTES];
            loop {
                let n = stream
                    .read(&mut buf)
                    .await
                    .map_err(|_| GrantPushError::Unreachable)?;
                if n == 0 {
                    break;
                }
                if answer.len() + n > MAX_GRANT_ANSWER_BYTES {
                    return Err(GrantPushError::Rejected);
                }
                answer.extend_from_slice(&buf[..n]);
            }
            if answer == b"OK" {
                Ok(())
            } else {
                Err(GrantPushError::Rejected)
            }
        };
        match timeout(GRANT_PUSH_TIMEOUT_MS, push).await {
            Ok(result) => result,
            Err(_) => Err(GrantPushError::Unreachable),
        }
    }

    async fn check_cmd(&self, cmd: &[u8]) -> String {
        use std::fmt::Write as _;

        let Ok(command) = parse_id_command_bytes(cmd) else {
            return String::new();
        };
        let mut res = String::new();
        match command {
            IdCommand::Help => {
                res = format!(
                    "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
                    "relay-servers(rs) <separated by ,>",
                    "relay-config(rsc)",
                    "reload-geo(rg)",
                    "ip-blocker(ib) [<ip>|<number>] [-]",
                    "ip-changes(ic) [<id>|<number>] [-]",
                    "always-use-relay(aur) [Y|N]",
                    "test-geo(tg) <ip1> <ip2>",
                    "must-login(ml) [Y|N]",
                    "peer-counts",
                    "peer-status <guid> <0|1>",
                    "peer-delete <guid>",
                    "metrics",
                    "limits(l)",
                )
            }
            IdCommand::RelayServers(Some(rs)) => {
                if std::env::var("DESKFORGE_DOMAIN")
                    .unwrap_or_default()
                    .is_empty()
                {
                    self.send_data(Data::RelayServers0(rs.to_owned())).await;
                } else {
                    res = "Relay configuration is managed by standalone deployment".to_owned();
                }
            }
            IdCommand::RelayServers(None) => {
                for ip in self.relay_servers.iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
            IdCommand::RelayConfig => {
                let servers: Vec<&str> = self
                    .relay_servers_configured
                    .split(',')
                    .filter(|s| !s.is_empty())
                    .collect();
                res = serde_json::json!({
                    "servers": servers,
                    "locked": !std::env::var("DESKFORGE_DOMAIN")
                        .unwrap_or_default()
                        .is_empty()
                })
                .to_string();
            }
            IdCommand::IpBlocker(command) => {
                let mut lock = IP_BLOCKER.lock().await;
                lock.retain(|&_, (a, b)| {
                    a.1.elapsed().as_secs() <= IP_BLOCK_DUR
                        || b.1.elapsed().as_secs() <= DAY_SECONDS
                });
                res = format!("{}\n", lock.len());
                match command {
                    IpBlockerCommand::List(start) => {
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
                    IpBlockerCommand::Ip(ip, remove) => {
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
                        if remove {
                            lock.remove(ip);
                        }
                    }
                }
            }
            IdCommand::IpChanges(command) => {
                let mut lock = IP_CHANGES.lock().await;
                lock.retain(|&_, v| v.0.elapsed().as_secs() < IP_CHANGE_DUR_X2 && v.1.len() > 1);
                res = format!("{}\n", lock.len());
                match command {
                    IpChangesCommand::List(start) => {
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
                                let _ =
                                    writeln!(res, "{}: {}s {:?}", id, tm.elapsed().as_secs(), ips,);
                            }
                        }
                    }
                    IpChangesCommand::Peer(id, remove) => {
                        if let Some((tm, ips)) = lock.get(id) {
                            let _ = writeln!(res, "{}s {:?}", tm.elapsed().as_secs(), ips);
                        }
                        if remove {
                            lock.remove(id);
                        }
                    }
                }
            }
            IdCommand::AlwaysUseRelay(Some(value)) => {
                ALWAYS_USE_RELAY.store(value, Ordering::SeqCst);
            }
            IdCommand::AlwaysUseRelay(None) => {
                let _ = writeln!(
                    res,
                    "ALWAYS_USE_RELAY: {:?}",
                    ALWAYS_USE_RELAY.load(Ordering::SeqCst)
                );
            }
            IdCommand::TestGeo(a, b) => {
                res = format!("{:?}", self.get_relay_server(a, b.unwrap_or(a)));
            }
            IdCommand::PeerCounts => {
                let online = self.pm.online_count(REG_TIMEOUT as u128).await;
                match self.pm.db.count_peers().await {
                    Ok(registered) => {
                        let _ = writeln!(res, "{} {}", registered, online);
                    }
                    Err(err) => log::error!("peer-counts: {}", err),
                }
            }
            IdCommand::Metrics => {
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
            IdCommand::Limits => {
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
            IdCommand::PeerGet(command) => {
                res = match command {
                    PeerGetCommand::Id(id) => self.peer_get_by_id(id).await,
                    PeerGetCommand::Guid(guid) => self.peer_get_by_guid(&guid).await,
                }
            }
            IdCommand::PeerList(command) => {
                res = match self.peer_list_page(command.offset, command.limit).await {
                    Ok(page) => page,
                    Err(err) => {
                        log::error!("peer-list: {}", err);
                        "SERVER_ERROR".to_owned()
                    }
                }
            }
            IdCommand::PeerListLean(command) => {
                res = match self
                    .peer_list_lean_page(command.offset, command.limit)
                    .await
                {
                    Ok(page) => page,
                    Err(err) => {
                        log::error!("peer-list-lean: {}", err);
                        "SERVER_ERROR".to_owned()
                    }
                }
            }
            IdCommand::PeerStatus { guid, disabled } => {
                res = self.peer_set_status(&guid, disabled).await;
            }
            IdCommand::PeerDelete(guid) => {
                res = self.peer_delete(&guid).await;
            }
            IdCommand::MustLogin(Some(value)) => {
                MUST_LOGIN.store(value, Ordering::SeqCst);
            }
            IdCommand::MustLogin(None) => {
                let _ = writeln!(res, "MUST_LOGIN: {:?}", MUST_LOGIN.load(Ordering::SeqCst));
            }
        }
        res
    }

    async fn peer_get_by_id(&self, id: &str) -> String {
        self.peer_get(self.pm.db.get_peer_record(id).await).await
    }

    async fn peer_get_by_guid(&self, guid: &[u8]) -> String {
        self.peer_get(self.pm.db.get_peer_record_by_guid(guid).await)
            .await
    }

    /// Persist a status change and mirror it into the cached registration so
    /// admission reflects it immediately. `OK` is returned only for a
    /// confirmed database change.
    async fn peer_set_status(&self, guid: &[u8], disabled: bool) -> String {
        let status = if disabled { 1 } else { 0 };
        match self.pm.db.set_peer_status_by_guid(guid, Some(status)).await {
            Ok(PeerLifecycleOutcome::Applied) => {
                self.pm.apply_cached_status(guid, Some(status)).await;
                "OK".to_owned()
            }
            Ok(PeerLifecycleOutcome::NotFound) => "NOT_FOUND".to_owned(),
            Err(err) => {
                log::error!("peer-status: {}", err);
                "SERVER_ERROR".to_owned()
            }
        }
    }

    /// Delete the persisted registration and drop its cached peer. `OK` is
    /// returned only for a confirmed database change; a later registration
    /// starts a fresh identity.
    async fn peer_delete(&self, guid: &[u8]) -> String {
        match self.pm.db.delete_peer_by_guid(guid).await {
            Ok(PeerLifecycleOutcome::Applied) => {
                self.pm.remove_cached_by_guid(guid).await;
                "OK".to_owned()
            }
            Ok(PeerLifecycleOutcome::NotFound) => "NOT_FOUND".to_owned(),
            Err(err) => {
                log::error!("peer-delete: {}", err);
                "SERVER_ERROR".to_owned()
            }
        }
    }

    async fn peer_get(&self, result: ResultType<Option<PeerRecord>>) -> String {
        match result {
            Ok(Some(record)) => {
                let online = self
                    .pm
                    .is_peer_online(&record.id, REG_TIMEOUT as u128)
                    .await;
                match serde_json::to_string(&peer_registration_json(&record, online)) {
                    Ok(json) => json,
                    Err(err) => {
                        log::error!("peer-get: {}", err);
                        "SERVER_ERROR".to_owned()
                    }
                }
            }
            Ok(None) => "NOT_FOUND".to_owned(),
            Err(err) => {
                log::error!("peer-get: {}", err);
                "SERVER_ERROR".to_owned()
            }
        }
    }

    async fn peer_list_page(&self, offset: u32, limit: u32) -> ResultType<String> {
        let total = self.pm.db.count_peers().await?;
        let online = self.pm.online_count(REG_TIMEOUT as u128).await;
        let records = self.pm.db.list_peer_records(offset, limit).await?;
        let mut items = Vec::with_capacity(records.len());
        for record in records {
            let is_online = self
                .pm
                .is_peer_online(&record.id, REG_TIMEOUT as u128)
                .await;
            items.push(peer_registration_json(&record, is_online));
        }
        Ok(serde_json::to_string(&PeerRegistrationPageJson {
            total,
            online,
            offset,
            limit,
            items,
        })?)
    }

    /// One page of registrations without the whole-table facts `peer_list_page`
    /// reports: no `COUNT(*)`, no scan of the whole peer map and no page total.
    /// Presence is resolved only for the page's records, so the cost is one
    /// bounded SELECT plus one presence lock per returned item.
    async fn peer_list_lean_page(&self, offset: u32, limit: u32) -> ResultType<String> {
        let records = self.pm.db.list_peer_records(offset, limit).await?;
        let mut items = Vec::with_capacity(records.len());
        for record in records {
            let is_online = self
                .pm
                .is_peer_online(&record.id, REG_TIMEOUT as u128)
                .await;
            items.push(peer_registration_lean_json(&record, is_online));
        }
        Ok(serde_json::to_string(&PeerRegistrationLeanPageJson {
            offset,
            limit,
            items,
        })?)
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
                        let res = rs.check_cmd(data.as_bytes()).await;
                        if let Err(e) = write_console_reply(stream, res.as_bytes()).await {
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
        stream.codec_mut().set_max_packet_length(self.max_message);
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

    async fn handle_listener(&self, stream: WsStream, addr: SocketAddr, key: &str, ws: bool) {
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
            let _active = metrics::METRICS.hbbs.active_connections.guard();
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
        stream: WsStream,
        mut addr: SocketAddr,
        key: &str,
        ws: bool,
        admission: Arc<Admission>,
        admission_guards: ConnectionAdmission,
    ) -> ResultType<()> {
        let mut sink: Option<SharedSink>;
        let connection_sink: Option<Weak<Mutex<Sink>>>;
        if ws {
            use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
            let trusted_proxies = self.trusted_proxies.clone();
            // The callback mutably borrows `addr`, so log through a copy.
            let upgrade_addr = addr;
            let callback = |req: &Request, response: Response| {
                // Only a configured reverse proxy may speak for the client.
                addr = forwarded_client_addr(addr, req.headers(), &trusted_proxies);
                Ok(response)
            };
            let ws_stream = match accept_ws_upgrade(
                stream,
                callback,
                crate::common::WS_HANDSHAKE_TIMEOUT_MS,
                upgrade_addr,
                self.max_message,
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
            sink = Some(Arc::new(Mutex::new(Sink::Wss(SafeWsSink {
                sink: a,
                encrypt: None,
            }))));
            // The WebSocket writer belongs to this task alone: peers reach it
            // only through the bounded reply queue, never through the map.
            connection_sink = None;
            // WebSocket clients rely on TLS: no key exchange is offered here,
            // but the gate still refuses any attempt they send.
            let mut kx = KxState::default();
            // A registered peer must keep its own writer for subsequent signaling.
            let (tx, mut rx) = mpsc::channel(WS_RENDEZVOUS_QUEUE);
            let mut deadline = tokio::time::Instant::now() + Duration::from_secs(30);
            loop {
                tokio::select! {
                    incoming = b.next() => {
                        match incoming {
                            Some(Ok(tungstenite::Message::Binary(bytes))) => {
                                deadline = tokio::time::Instant::now() + Duration::from_secs(30);
                                if !self
                                    .handle_tcp(&bytes, &mut sink, &mut kx, addr, key, Some(&tx))
                                    .await
                                {
                                    break;
                                }
                            }
                            Some(Ok(tungstenite::Message::Close(_))) | Some(Err(_)) | None => break,
                            Some(Ok(_)) => {
                                deadline = tokio::time::Instant::now() + Duration::from_secs(30);
                            }
                        }
                    }
                    Some(msg) = rx.recv() => {
                        let Some(writer) = sink.as_ref() else {
                            break;
                        };
                        if !matches!(
                            timeout(WS_RENDEZVOUS_SEND_TIMEOUT_MS, async {
                                let mut writer = writer.lock().await;
                                writer.send_checked(&msg).await
                            })
                            .await,
                            Ok(Ok(()))
                        ) {
                            break;
                        }
                    }
                    _ = tokio::time::sleep_until(deadline) => break,
                }
            }
            self.remove_ws_route(addr, &tx).await;
        } else {
            let _admission = admission_guards;
            let (a, mut b) = Framed::new(stream, control_codec(self.max_message)).split();
            sink = Some(Arc::new(Mutex::new(Sink::Tss(SafeTcpStreamSink {
                sink: a,
                encrypt: None,
            }))));
            connection_sink = sink.as_ref().map(Arc::downgrade);
            let mut kx = KxState::default();
            // Avoid key exchange if answering on nat helper port
            if !key.is_empty() {
                if self.inner.require_kx_v1 {
                    kx.offer = self.key_exchange_phase1_v1(addr, &mut sink).await?;
                } else {
                    self.key_exchange_phase1(addr, &mut sink).await?;
                }
            }
            while let Ok(Some(Ok(mut bytes))) = timeout(30_000, b.next()).await {
                // log::debug!("receive tcp data from {:?} {:?}", addr, bytes);
                if let Some(sink) = sink.as_ref() {
                    let mut sink = sink.lock().await;
                    if let Sink::Tss(s) = &mut *sink {
                        if let Some(key) = s.encrypt.as_mut() {
                            if let Err(err) = key.dec(&mut bytes) {
                                log::error!("dec tcp data from {:?} err: {:?}", addr, err);
                                break;
                            }
                        }
                    }
                }
                if !self
                    .handle_tcp(&bytes, &mut sink, &mut kx, addr, key, None)
                    .await
                {
                    break;
                }
            }
        }
        if let Some(connection_sink) = connection_sink.as_ref() {
            // A reconnect may already have reused this address. Remove only
            // entries still owned by this connection; the weak reference must
            // not keep a one-shot legacy sink alive after its response.
            let addr_key = try_into_v4(addr);
            let mut tcp_punch = self.tcp_punch.lock().await;
            let tcp_owned = tcp_punch.get(&addr_key).is_some_and(|current| {
                connection_sink
                    .upgrade()
                    .is_some_and(|owned| Arc::ptr_eq(&owned, current))
            });
            if tcp_owned {
                tcp_punch.remove(&addr_key);
            }
            drop(tcp_punch);

            // UDP-originated routes have no TCP sink and age out on their own.
            // A live TCP-originated WebRTC route still owns the map entry above.
            if tcp_owned {
                self.remove_webrtc_routes_for_initiator(addr_key).await;
            }
        }
        log::debug!("Tcp connection from {:?} closed", addr);
        Ok(())
    }

    /// Sign the peer's public key for a protocol response.
    ///
    /// An empty result is not an error. Upstream hbbs answers unsigned and the
    /// client still connects without a confirmed peer identity when the client
    /// version is empty, the server has no secret key, the peer is unknown or
    /// the peer has no registered pk. Errors are reserved for a real failure
    /// (database read, protobuf or signing), which the callers report instead
    /// of connecting.
    #[inline]
    async fn get_pk(&mut self, version: &str, id: String) -> ResultType<Bytes> {
        let Some(sk) = self.inner.sk.as_ref().filter(|_| !version.is_empty()) else {
            return Ok(Bytes::new());
        };
        // Never sign a key for a registration that is disabled, stale or
        // missing; the caller decides how to refuse.
        let Some(peer) = self.admitted_peer(&id, false).await else {
            log::debug!("No key for unadmitted peer {}", id);
            return Ok(Bytes::new());
        };
        let pk = peer.read().await.pk.clone();
        if pk.is_empty() {
            return Ok(Bytes::new());
        }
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
        let mut resolved = false;
        if let Ok(sk) = decode_key_b64(&key) {
            if sk.len() == sign::SECRETKEYBYTES {
                log::info!("The key is a crypto private key");
                key = STANDARD.encode(&sk[(sign::SECRETKEYBYTES / 2)..]);
                let mut tmp = [0u8; sign::SECRETKEYBYTES];
                tmp[..].copy_from_slice(&sk);
                out_sk = Some(sign::SecretKey::from_bytes_exact(tmp));
                resolved = true;
            } else if sk.len() == sign::PUBLICKEYBYTES {
                resolved = true;
            }
        }

        if key.is_empty() || key == "-" || key == "_" {
            let (pk, sk) = crate::common::gen_sk(0)?;
            out_sk = sk;
            if !key.is_empty() {
                key = pk;
                resolved = true;
            }
        }

        if !key.is_empty() {
            if resolved {
                log::info!("Key: {}", key);
            } else {
                // Never log unverified input: it may be a private key.
                log::info!("The key is neither a valid public nor private key");
            }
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
        sink: &mut Option<SharedSink>,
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

    /// Offer key exchange v1 on a freshly accepted control connection.
    ///
    /// Returns the offer state to keep for the client's reply, or `None` when
    /// no private signing key can sign it (startup already refuses the gated
    /// mode without one).
    async fn key_exchange_phase1_v1(
        &mut self,
        addr: SocketAddr,
        sink: &mut Option<SharedSink>,
    ) -> ResultType<Option<key_exchange::Offer>> {
        log::debug!(
            "KeyExchange phase 1 (v1): send our marked pk and signed params for this tcp connection"
        );
        let Some(sk) = self.inner.sk.as_ref() else {
            log::warn!(
                "KeyExchange v1: no private signing key available, cannot offer v1 to {addr}"
            );
            return Ok(None);
        };
        let (exchange, offer) = key_exchange::offer(sk)?;
        let mut msg_out = RendezvousMessage::new();
        msg_out.set_key_exchange(exchange);
        log::trace!(
            "KeyExchange {:?} -> bytes: {:?}",
            addr,
            bin2hex(&msg_out.write_to_bytes()?)
        );
        Self::send_to_sink(sink, msg_out).await;
        Ok(Some(offer))
    }
}

/// Host part of one configured relay entry: `[v6]:port`, `host:port` or a
/// bare host. Used only to attribute a LAN address to a relay node; the port
/// stays part of the entry's identity.
fn relay_host(relay_server: &str) -> &str {
    let relay_server = relay_server.trim();
    if let Some(rest) = relay_server.strip_prefix('[') {
        return match rest.split_once(']') {
            Some((host, _)) => host,
            None => relay_server,
        };
    }
    match relay_server.rsplit_once(':') {
        Some((host, port)) if !host.contains(':') && port.bytes().all(|b| b.is_ascii_digit()) => {
            host
        }
        _ => relay_server,
    }
}

/// Command port of the local HBBR for one configured relay entry.
///
/// The advertised host is not used for delivery: admission correlation
/// requires HBBS and HBBR to share the host/loopback namespace, so the push
/// always dials `127.0.0.1`. The port is the entry's explicit port when it has
/// one, otherwise the deployment's `HBBR_PORT` (see
/// [`default_relay_command_port`]) or the default relay port. An explicit but
/// invalid port makes the entry unusable rather than silently falling back.
fn relay_command_port(relay_server: &str) -> Option<u16> {
    let relay_server = relay_server.trim();
    if relay_server.is_empty() {
        return None;
    }
    let explicit = if let Some(rest) = relay_server.strip_prefix('[') {
        let (_host, tail) = rest.split_once(']')?;
        match tail.strip_prefix(':') {
            Some(port) => Some(port),
            None if tail.is_empty() => None,
            None => return None,
        }
    } else {
        match relay_server.rsplit_once(':') {
            Some((host, port)) if !host.contains(':') => Some(port),
            // A bare host or a bare IPv6 address has no port.
            _ => None,
        }
    };
    match explicit {
        Some(port) => port.parse().ok(),
        None => Some(default_relay_command_port()),
    }
}

/// Render the commercial fields of a relay grant, or `None` when the context
/// is not representable by the bounded grammar: the caller then sends the
/// legacy three-field grant instead of refusing the relay. Values are
/// re-validated here, never trusted from the admission answer alone.
fn grant_context_fields(commercial: &RelayCommercial) -> Option<String> {
    use crate::command_line::{
        parse_relay_cap, parse_relay_scope, MAX_RELAY_BANDWIDTH_KBPS, MAX_RELAY_CHANNELS,
    };
    let scope = match &commercial.scope {
        Some(scope) => parse_relay_scope(scope).ok()?,
        None => "-",
    };
    // Never grant Pro on doubt.
    if commercial.class == RelayClass::Pro && scope == "-" {
        return None;
    }
    let channels = match commercial.channels {
        Some(channels) => {
            parse_relay_cap(&channels.to_string(), MAX_RELAY_CHANNELS).ok()?;
            channels.to_string()
        }
        None => "-".to_owned(),
    };
    // The anonymous pool cap is HBBR's own configuration.
    if scope == "-" && channels != "-" {
        return None;
    }
    let bandwidth = match commercial.bandwidth_kbps {
        Some(bandwidth) => {
            parse_relay_cap(&bandwidth.to_string(), MAX_RELAY_BANDWIDTH_KBPS).ok()?;
            bandwidth.to_string()
        }
        None => "-".to_owned(),
    };
    Some(format!(
        "{} {} {} {}",
        commercial.class.as_str(),
        scope,
        channels,
        bandwidth
    ))
}

/// Port of the local HBBR command interface when the relay entry has none:
/// the deployment's `HBBR_PORT` (the same variable the container entrypoint
/// passes to hbbr), else the default relay port.
fn default_relay_command_port() -> u16 {
    std::env::var("HBBR_PORT")
        .ok()
        .and_then(|port| port.parse::<u16>().ok())
        .filter(|port| *port > 0)
        .unwrap_or(config::RELAY_PORT as u16)
}

/// One `peer-get`/`peer-list` registration item. `status`: 0 = enabled,
/// 1 = disabled. `last_seen` is unix seconds, 0 when unknown.
#[derive(serde_derive::Serialize)]
struct PeerRegistrationJson {
    guid: String,
    id: String,
    uuid: String,
    status: i64,
    online: bool,
    created_at: i64,
    last_seen: i64,
}

#[derive(serde_derive::Serialize)]
struct PeerRegistrationPageJson {
    total: i64,
    online: usize,
    offset: u32,
    limit: u32,
    items: Vec<PeerRegistrationJson>,
}

/// One `peer-list-lean` item: exactly the fields the projection sync consumes
/// (identity, status marker and presence). `created_at` is not part of it.
#[derive(serde_derive::Serialize)]
struct PeerRegistrationLeanJson {
    guid: String,
    id: String,
    uuid: String,
    status: i64,
    online: bool,
    last_seen: i64,
}

/// One `peer-list-lean` page. It deliberately has no `total` or page-wide
/// `online` count: the caller stops on a short page.
#[derive(serde_derive::Serialize)]
struct PeerRegistrationLeanPageJson {
    offset: u32,
    limit: u32,
    items: Vec<PeerRegistrationLeanJson>,
}

/// Longest peer id echoed in a registration item. Registration itself does
/// not enforce the command grammar's limit, so cap the field to keep one page
/// bounded.
const MAX_RESPONSE_PEER_ID_BYTES: usize = crate::command_line::MAX_PEER_ID_BYTES;
/// Longest uuid (in bytes) echoed in a registration item.
const MAX_RESPONSE_UUID_BYTES: usize = 64;

/// Wire status: 0 = enabled, 1 = disabled. HBBS stores an optional marker in
/// `peer.status`; NULL or zero means enabled, any other value is disabled.
fn peer_status(status: Option<i64>) -> i64 {
    if is_status_disabled(status) {
        1
    } else {
        0
    }
}

fn peer_registration_json(record: &PeerRecord, online: bool) -> PeerRegistrationJson {
    let uuid = &record.uuid[..record.uuid.len().min(MAX_RESPONSE_UUID_BYTES)];
    PeerRegistrationJson {
        guid: bin2hex(&record.guid),
        id: truncate_utf8(&record.id, MAX_RESPONSE_PEER_ID_BYTES).to_owned(),
        uuid: bin2hex(uuid),
        status: peer_status(record.status),
        online,
        created_at: record.created_at,
        last_seen: record.last_seen,
    }
}

fn peer_registration_lean_json(record: &PeerRecord, online: bool) -> PeerRegistrationLeanJson {
    let uuid = &record.uuid[..record.uuid.len().min(MAX_RESPONSE_UUID_BYTES)];
    PeerRegistrationLeanJson {
        guid: bin2hex(&record.guid),
        id: truncate_utf8(&record.id, MAX_RESPONSE_PEER_ID_BYTES).to_owned(),
        uuid: bin2hex(uuid),
        status: peer_status(record.status),
        online,
        last_seen: record.last_seen,
    }
}

fn truncate_utf8(value: &str, max_bytes: usize) -> &str {
    if value.len() <= max_bytes {
        return value;
    }
    let mut end = max_bytes;
    while end > 0 && !value.is_char_boundary(end) {
        end -= 1;
    }
    &value[..end]
}

// Bare IPv6 must be bracketed before a port is appended; `[addr]:port` and
// host:port forms already carry one.
fn relay_check_addr(host: &str) -> String {
    if host.parse::<Ipv6Addr>().is_ok() {
        format!("[{host}]:{}", config::RELAY_PORT)
    } else if !host.contains(':') {
        format!("{host}:{}", config::RELAY_PORT)
    } else {
        host.to_owned()
    }
}

async fn check_relay_servers(rs0: Arc<RelayServers>, tx: Sender) {
    let mut futs = Vec::new();
    let rs = Arc::new(Mutex::new(Vec::new()));
    for x in rs0.iter() {
        let host = relay_check_addr(x);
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
        if let Err(err) = tx.send(Data::RelayServers(rs0, rs)).await {
            log::debug!("relay server update dropped: {}", err);
        }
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

/// Validate the registration fields before anything is stored. The bounds are
/// protective infrastructure limits, not commercial quotas.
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
    if rk.pk.is_empty() {
        // The explicit id-change flow carries no key; every other
        // registration must.
        if rk.old_id.is_empty() || rk.old_id == rk.id {
            return invalid("pk must be 1..=64 bytes");
        }
    } else if rk.pk.len() > MAX_PK_BYTES {
        return invalid(&format!("pk must be 1..={} bytes", MAX_PK_BYTES));
    }
    Ok(())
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

async fn next_or_pending(
    socket: Option<&mut FramedSocket>,
) -> Option<ResultType<(BytesMut, SocketAddr)>> {
    match socket {
        Some(socket) => socket.next().await.map(|res| {
            res.map(|(bytes, addr)| {
                let addr: SocketAddr = addr.into();
                (bytes, addr)
            })
        }),
        None => std::future::pending().await,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api_policy::test_support::{AdmissionCall, FakePolicy, GuidPolicy};
    use crate::database::Database;
    use hbb_common::tokio;
    use once_cell::sync::Lazy;
    use std::path::PathBuf;

    /// One test at a time in this module: several tests read process-wide
    /// switches (MUST_LOGIN), so a parallel test could observe another test's
    /// temporary value.
    static TEST_SERIAL: Lazy<Arc<Mutex<()>>> = Lazy::new(|| Arc::new(Mutex::new(())));

    #[test]
    fn peer_status_maps_markers_to_wire_values() {
        assert_eq!(peer_status(None), 0);
        assert_eq!(peer_status(Some(0)), 0);
        assert_eq!(peer_status(Some(1)), 1);
        assert_eq!(peer_status(Some(2)), 1);
    }

    #[test]
    fn peer_registration_json_is_bounded_and_omits_secrets() {
        let record = PeerRecord {
            guid: vec![0xab; 16],
            id: "123456789".to_owned(),
            uuid: vec![0x01, 0xfe],
            status: None,
            created_at: 42,
            last_seen: 1700000042,
        };
        let value = serde_json::to_value(peer_registration_json(&record, true)).unwrap();
        assert_eq!(value["guid"], "abababababababababababababababab");
        assert_eq!(value["id"], "123456789");
        assert_eq!(value["uuid"], "01fe");
        assert_eq!(value["status"], 0);
        assert_eq!(value["online"], true);
        assert_eq!(value["created_at"], 42);
        assert_eq!(value["last_seen"], 1700000042);
        for secret in ["pk", "user", "note", "info"] {
            assert!(value.get(secret).is_none(), "{secret} leaked");
        }

        let long = PeerRecord {
            id: "a".repeat(MAX_RESPONSE_PEER_ID_BYTES + 10),
            uuid: vec![0xff; MAX_RESPONSE_UUID_BYTES + 10],
            ..Default::default()
        };
        let value = serde_json::to_value(peer_registration_json(&long, false)).unwrap();
        assert_eq!(
            value["id"].as_str().unwrap().len(),
            MAX_RESPONSE_PEER_ID_BYTES
        );
        assert_eq!(
            value["uuid"].as_str().unwrap().len(),
            MAX_RESPONSE_UUID_BYTES * 2
        );
        assert_eq!(value["guid"], "");
        assert_eq!(value["created_at"], 0);
        assert_eq!(value["last_seen"], 0);
    }

    #[tokio::test]
    async fn peer_list_lean_page_matches_the_regular_page_without_a_full_scan() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.13:5000".parse().unwrap();
        for (index, id) in ["111111111", "222222222", "333333333"].iter().enumerate() {
            let uuid = Bytes::from(format!("uuid-{index}"));
            assert_eq!(
                register(
                    &mut ts.server,
                    addr,
                    register_pk_msg(id, "", &uuid, &Bytes::from_static(b"pk"))
                )
                .await,
                OK
            );
        }

        // Same items in the same order for the same window, but the lean page
        // carries no whole-table total or online count and no created_at.
        for (offset, limit) in [(0, 2), (1, 2), (3, 2)] {
            let regular: serde_json::Value =
                serde_json::from_str(&ts.server.peer_list_page(offset, limit).await.unwrap())
                    .unwrap();
            let lean: serde_json::Value =
                serde_json::from_str(&ts.server.peer_list_lean_page(offset, limit).await.unwrap())
                    .unwrap();
            assert!(lean.get("total").is_none());
            assert!(lean.get("online").is_none());
            // The regular command still reports the whole-table facts.
            assert_eq!(regular["total"], 3);
            assert_eq!(regular["online"], 3);
            assert_eq!(lean["offset"], regular["offset"]);
            assert_eq!(lean["limit"], regular["limit"]);
            let regular_items = regular["items"].as_array().unwrap();
            let lean_items = lean["items"].as_array().unwrap();
            assert_eq!(lean_items.len(), regular_items.len());
            for (lean_item, regular_item) in lean_items.iter().zip(regular_items) {
                let mut expected = regular_item.clone();
                expected.as_object_mut().unwrap().remove("created_at");
                assert_eq!(lean_item, &expected);
                for field in ["guid", "id", "uuid", "status", "online", "last_seen"] {
                    assert!(lean_item.get(field).is_some(), "missing {field}");
                }
            }
        }

        // A lean page resolves presence only for its own records: with three
        // peers in the map a two-item page takes two presence locks, while the
        // regular page scans the whole map and then the page.
        ts.server.pm.reset_presence_locks();
        let _ = ts.server.peer_list_lean_page(0, 2).await.unwrap();
        assert_eq!(ts.server.pm.presence_locks(), 2);
        ts.server.pm.reset_presence_locks();
        let _ = ts.server.peer_list_page(0, 2).await.unwrap();
        assert_eq!(ts.server.pm.presence_locks(), 3 + 2);
    }

    struct TestServer {
        server: RendezvousServer,
        rx: mpsc::Receiver<Data>,
        db_path: PathBuf,
        policy: Arc<FakePolicy>,
        _serial: hbb_common::tokio::sync::OwnedMutexGuard<()>,
    }

    impl Drop for TestServer {
        fn drop(&mut self) {
            self.server.pm.db.close_for_test();
            let _ = std::fs::remove_file(&self.db_path);
        }
    }

    async fn test_server() -> TestServer {
        let serial = (*TEST_SERIAL).clone().lock_owned().await;
        let db_path = std::env::temp_dir().join(format!(
            "deskforge-rendezvous-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = Database::new(db_path.to_str().unwrap()).await.unwrap();
        let (tx, rx) = mpsc::channel(16);
        let (secure_tcp_pk_b, secure_tcp_sk_b) = box_::KeyPair::generate().into_tuple();
        let (_, sk) = sign::KeyPair::generate().unwrap().into_tuple();
        let policy = Arc::new(FakePolicy::unmanaged());
        // Existing tests exercise the stock connection paths; admission is
        // allowed unless a test scripts another answer.
        policy.set_admission(Some(true));
        TestServer {
            db_path,
            rx,
            policy: policy.clone(),
            server: RendezvousServer {
                tcp_punch: Arc::new(Mutex::new(HashMap::new())),
                attempts: Arc::new(Mutex::new(AdmissionAttempts::default())),
                pm: PeerMap::with_database(db),
                tx,
                webrtc_routes: Default::default(),
                relay_servers: Default::default(),
                relay_servers0: Default::default(),
                rendezvous_servers: Default::default(),
                inner: Arc::new(Inner {
                    serial: 0,
                    version: String::new(),
                    software_url: String::new(),
                    mask: None,
                    local_ip: String::new(),
                    require_kx_v1: false,
                    stun: false,
                    sk: Some(sk),
                    secure_tcp_pk_b,
                    secure_tcp_sk_b,
                }),
                ws_map: Arc::new(Mutex::new(HashMap::new())),
                policy,
                trusted_proxies: Default::default(),
                registration_slots: Arc::new(Semaphore::new(DEFAULT_MAX_CONCURRENT_REGISTRATIONS)),
                max_message: DEFAULT_MAX_MESSAGE_KB << 10,
                relay_servers_configured: String::new(),
                ip_block_max_burst: DEFAULT_MAX_REGISTER_BURST_PER_IP,
                ip_block_max_ids: DEFAULT_MAX_NEW_IDS_PER_IP,
            },
            _serial: serial,
        }
    }

    /// Set the reachable and configured relay lists together, as the
    /// server's own relay update does. Tests that need a divergence set the
    /// fields directly.
    fn set_relay_servers(ts: &mut TestServer, relays: Vec<String>) {
        ts.server.relay_servers0 = Arc::new(relays.clone());
        ts.server.relay_servers = Arc::new(relays);
    }

    /// Put the server behind a LAN mask with its local address. The relay
    /// paths under test use neither the server key nor the TCP keys.
    fn set_lan(ts: &mut TestServer, mask: &str, local_ip: &str) {
        let (secure_tcp_pk_b, secure_tcp_sk_b) = box_::KeyPair::generate().into_tuple();
        ts.server.inner = Arc::new(Inner {
            serial: 0,
            version: String::new(),
            software_url: String::new(),
            mask: Some(mask.parse().unwrap()),
            local_ip: local_ip.to_owned(),
            require_kx_v1: false,
            stun: false,
            sk: None,
            secure_tcp_pk_b,
            secure_tcp_sk_b,
        });
    }

    fn register_pk_msg(id: &str, old_id: &str, uuid: &Bytes, pk: &Bytes) -> RegisterPk {
        RegisterPk {
            id: id.to_owned(),
            old_id: old_id.to_owned(),
            uuid: uuid.clone(),
            pk: pk.clone(),
            ..Default::default()
        }
    }

    async fn register(
        server: &mut RendezvousServer,
        addr: SocketAddr,
        rk: RegisterPk,
    ) -> register_pk_response::Result {
        match server.handle_register_pk(rk, addr, false, None).await {
            Ok(res) | Err(res) => res,
        }
    }

    #[tokio::test]
    async fn register_pk_rename_moves_the_registration() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.10:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-rename");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        let guid = ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .unwrap()
            .guid;
        let peer = ts.server.pm.get_in_memory("123456789").await.unwrap();
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "123456789", &uuid, &Bytes::new())
            )
            .await,
            OK
        );
        assert!(ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .is_none());
        let renamed = ts
            .server
            .pm
            .db
            .get_peer("987654321")
            .await
            .unwrap()
            .unwrap();
        assert_eq!(renamed.guid, guid);
        assert_eq!(renamed.pk, pk.to_vec());
        assert!(ts.server.pm.get_in_memory("123456789").await.is_none());
        assert!(ts
            .server
            .pm
            .get_in_memory("987654321")
            .await
            .is_some_and(|p| Arc::ptr_eq(&p, &peer)));
        assert!(ts.server.pm.get("123456789").await.is_none());
    }

    #[tokio::test]
    async fn register_pk_rename_to_a_taken_id_is_rejected() {
        use register_pk_response::Result::{ID_EXISTS, OK};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.11:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let other = Bytes::from_static(b"uuid-b");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("111111111", "", &uuid, &pk)
            )
            .await,
            OK
        );
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("222222222", "", &other, &pk)
            )
            .await,
            OK
        );
        let first = ts
            .server
            .pm
            .db
            .get_peer("111111111")
            .await
            .unwrap()
            .unwrap();
        let second = ts
            .server
            .pm
            .db
            .get_peer("222222222")
            .await
            .unwrap()
            .unwrap();
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("222222222", "111111111", &uuid, &Bytes::new())
            )
            .await,
            ID_EXISTS
        );
        assert_eq!(
            ts.server
                .pm
                .db
                .get_peer("111111111")
                .await
                .unwrap()
                .unwrap()
                .guid,
            first.guid
        );
        assert_eq!(
            ts.server
                .pm
                .db
                .get_peer("222222222")
                .await
                .unwrap()
                .unwrap()
                .guid,
            second.guid
        );
    }

    #[tokio::test]
    async fn register_pk_rename_checks_the_old_identity() {
        use register_pk_response::Result::{OK, SERVER_ERROR};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.12:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        // The stock ID-change flow forgets a uuid mismatch by rotating the
        // identity; a server error retries instead.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg(
                    "987654321",
                    "123456789",
                    &Bytes::from_static(b"wrong"),
                    &Bytes::new()
                )
            )
            .await,
            SERVER_ERROR
        );
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "unknown-id", &uuid, &Bytes::new())
            )
            .await,
            SERVER_ERROR
        );
        // A malformed new id is a format error, not an identity mismatch.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("12345", "123456789", &uuid, &Bytes::new())
            )
            .await,
            register_pk_response::Result::INVALID_ID_FORMAT
        );
        assert!(ts
            .server
            .pm
            .db
            .get_peer("987654321")
            .await
            .unwrap()
            .is_none());
        assert_eq!(ts.server.pm.db.count_peers().await.unwrap(), 1);
    }

    #[tokio::test]
    async fn register_pk_with_old_id_equal_to_id_registers_normally() {
        use register_pk_response::Result::{INVALID_ID_FORMAT, OK};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.13:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "123456789", &uuid, &pk)
            )
            .await,
            OK
        );
        // An empty pk with old_id == id is a normal registration, not a rename.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "123456789", &uuid, &Bytes::new())
            )
            .await,
            INVALID_ID_FORMAT
        );
    }

    #[tokio::test]
    async fn register_pk_database_failure_is_reported_and_stays_offline() {
        let mut ts = test_server().await;
        ts.server.pm.db.close_for_test();
        let addr: SocketAddr = "127.0.0.14:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            register_pk_response::Result::SERVER_ERROR
        );
        assert!(
            !ts.server
                .pm
                .is_peer_online("123456789", REG_TIMEOUT as u128)
                .await
        );
        // No placeholder is cached for an id whose durable state is unknown.
        assert!(ts.server.pm.get_in_memory("123456789").await.is_none());
    }

    #[tokio::test]
    async fn register_peer_placeholder_is_not_online_and_gets_no_punch() {
        let mut ts = test_server().await;
        let placeholder = ts.server.pm.get_or("123456789").await.unwrap();
        // Even a fresh timestamp cannot make an unregistered placeholder online.
        placeholder.write().await.last_reg_time = Instant::now();

        let states = ts
            .server
            .peers_online_state(vec!["123456789".to_owned()])
            .await;
        assert_eq!(states.as_ref(), &[0u8]);
        assert_eq!(ts.server.pm.online_count(REG_TIMEOUT as u128).await, 0);

        let (msg, to) = ts
            .server
            .handle_punch_hole_request(
                "127.0.0.2:5000".parse().unwrap(),
                PunchHoleRequest {
                    id: "123456789".to_owned(),
                    ..Default::default()
                },
                "",
                false,
                false,
            )
            .await
            .unwrap();
        assert!(to.is_none());
        let Some(rendezvous_message::Union::PunchHoleResponse(res)) = msg.union else {
            panic!("unexpected punch response");
        };
        assert_eq!(
            res.failure.enum_value().unwrap(),
            punch_hole_response::Failure::OFFLINE
        );
        assert!(res.socket_addr.is_empty());
        assert!(ts.policy.admission_calls().is_empty());
    }

    #[tokio::test]
    async fn disabled_registration_is_not_online_and_gets_no_punch() {
        let mut ts = test_server().await;
        ts.server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", r#"{"ip":"127.0.0.1"}"#)
            .await
            .unwrap();
        ts.server
            .pm
            .db
            .set_peer_status_for_test("123456789", Some(1))
            .await
            .unwrap();
        let peer = ts.server.pm.get("123456789").await.unwrap();
        peer.write().await.last_reg_time = Instant::now();

        assert_eq!(ts.server.pm.online_count(REG_TIMEOUT as u128).await, 0);
        let states = ts
            .server
            .peers_online_state(vec!["123456789".to_owned()])
            .await;
        assert_eq!(states.as_ref(), &[0u8]);

        let (msg, to) = ts
            .server
            .handle_punch_hole_request(
                "127.0.0.2:5000".parse().unwrap(),
                PunchHoleRequest {
                    id: "123456789".to_owned(),
                    ..Default::default()
                },
                "",
                false,
                false,
            )
            .await
            .unwrap();
        assert!(to.is_none());
        let Some(rendezvous_message::Union::PunchHoleResponse(res)) = msg.union else {
            panic!("unexpected punch response");
        };
        assert!(!res.other_failure.is_empty());
        assert!(res.socket_addr.is_empty());
        assert!(ts.policy.admission_calls().is_empty());
    }

    #[tokio::test]
    async fn fresh_enabled_registration_receives_a_punch() {
        let mut ts = test_server().await;
        ts.server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", r#"{"ip":"127.0.0.1"}"#)
            .await
            .unwrap();
        let peer = ts.server.pm.get("123456789").await.unwrap();
        {
            let mut p = peer.write().await;
            p.last_reg_time = Instant::now();
            p.socket_addr = "127.0.0.1:1234".parse().unwrap();
        }
        assert_eq!(ts.server.pm.online_count(REG_TIMEOUT as u128).await, 1);

        let (msg, to) = ts
            .server
            .handle_punch_hole_request(
                "127.0.0.2:5000".parse().unwrap(),
                PunchHoleRequest {
                    id: "123456789".to_owned(),
                    ..Default::default()
                },
                "",
                false,
                false,
            )
            .await
            .unwrap();
        assert_eq!(to, Some("127.0.0.1:1234".parse().unwrap()));
        let Some(rendezvous_message::Union::PunchHole(punch)) = msg.union else {
            panic!("unexpected punch response");
        };
        assert_eq!(
            AddrMangle::decode(&punch.socket_addr),
            "127.0.0.2:5000".parse().unwrap()
        );
    }

    /// Pretend the bounded status interval elapsed for a cached peer.
    async fn expire_status_check(server: &RendezvousServer, id: &str) {
        let peer = server.pm.get_in_memory(id).await.unwrap();
        peer.write().await.status_checked = Instant::now() - STATUS_REFRESH_INTERVAL;
    }

    /// Send a RequestRelay over TCP and report whether it was forwarded.
    async fn relay_request(
        server: &mut RendezvousServer,
        rx: &mut mpsc::Receiver<Data>,
        id: &str,
        addr: SocketAddr,
    ) -> bool {
        relay_request_with(server, rx, id, "", addr, &mut None).await
    }

    /// Send a RequestRelay over TCP with an explicit relay uuid and the
    /// controller's sink; report whether it was forwarded to the target.
    async fn relay_request_with(
        server: &mut RendezvousServer,
        rx: &mut mpsc::Receiver<Data>,
        id: &str,
        uuid: &str,
        addr: SocketAddr,
        sink: &mut Option<Sink>,
    ) -> bool {
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: id.to_owned(),
            uuid: uuid.to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        let mut shared = sink.take().map(|sink| Arc::new(Mutex::new(sink)));
        let forwarded = server
            .handle_tcp(&bytes, &mut shared, &mut KxState::default(), addr, "", None)
            .await;
        *sink =
            shared.and_then(|shared| Arc::try_unwrap(shared).ok().map(|mutex| mutex.into_inner()));
        assert!(forwarded);
        matches!(rx.try_recv(), Ok(Data::Msg(..)))
    }

    /// A controller's TCP sink plus the controller end that receives what
    /// HBBS sends through it.
    async fn tcp_sink() -> (Sink, Framed<TcpStream, BytesCodec>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let client = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
        let (stream, _) = listener.accept().await.unwrap();
        let (sink, _) = Framed::new(WsStream::Tcp(stream), BytesCodec::new()).split();
        (
            Sink::Tss(SafeTcpStreamSink {
                sink,
                encrypt: None,
            }),
            Framed::new(client, BytesCodec::new()),
        )
    }

    /// Next message received on the controller end of a TCP sink.
    async fn next_tcp_message(
        stream: &mut Framed<TcpStream, BytesCodec>,
    ) -> Option<RendezvousMessage> {
        let next = timeout(150, stream.next()).await.ok()?;
        let bytes = next?.ok()?;
        RendezvousMessage::parse_from_bytes(&bytes).ok()
    }

    /// A fake HBBR command port on loopback: accepts connections until the
    /// test ends, records each command line and answers `answer`.
    async fn fake_hbbr_command_port(
        answer: &'static str,
    ) -> (String, mpsc::UnboundedReceiver<String>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let (tx, rx) = mpsc::unbounded_channel();
        tokio::spawn(async move {
            loop {
                let Ok((mut stream, _)) = listener.accept().await else {
                    break;
                };
                let mut buf = [0u8; crate::command_line::MAX_LINE_BYTES];
                let Ok(n) = stream.read(&mut buf).await else {
                    continue;
                };
                let _ = tx.send(String::from_utf8_lossy(&buf[..n]).trim_end().to_owned());
                let _ = stream.write_all(answer.as_bytes()).await;
            }
        });
        (format!("127.0.0.1:{port}"), rx)
    }

    /// Send one PunchHoleRequest over the TCP path with the controller's sink.
    async fn tcp_punch_request(
        server: &mut RendezvousServer,
        id: &str,
        controller: SocketAddr,
        sink: &mut Option<Sink>,
    ) {
        let mut msg = RendezvousMessage::new();
        msg.set_punch_hole_request(PunchHoleRequest {
            id: id.to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        let mut shared = sink.take().map(|sink| Arc::new(Mutex::new(sink)));
        let forwarded = server
            .handle_tcp(
                &bytes,
                &mut shared,
                &mut KxState::default(),
                controller,
                "",
                None,
            )
            .await;
        *sink =
            shared.and_then(|shared| Arc::try_unwrap(shared).ok().map(|mutex| mutex.into_inner()));
        assert!(forwarded);
    }

    /// Send a PunchHoleSent for `id` to `controller` and return the response
    /// datagram, if any. `client_socket` must be bound to `controller`.
    async fn punch_hole_sent_response(
        client_socket: &mut FramedSocket,
        server: &mut RendezvousServer,
        id: &str,
        controller: SocketAddr,
    ) -> Option<RendezvousMessage> {
        let mut server_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        server
            .handle_hole_sent(
                PunchHoleSent {
                    socket_addr: AddrMangle::encode(controller).into(),
                    id: id.to_owned(),
                    ..Default::default()
                },
                "127.0.0.22:5000".parse().unwrap(),
                Some(&mut server_socket),
                false,
            )
            .await
            .unwrap();
        client_socket
            .next_timeout(150)
            .await
            .map(|r| RendezvousMessage::parse_from_bytes(&r.unwrap().0).unwrap())
    }

    /// Send a LocalAddr for `id` to `controller` and return the response
    /// datagram, if any. `client_socket` must be bound to `controller`.
    async fn local_addr_response(
        client_socket: &mut FramedSocket,
        server: &mut RendezvousServer,
        id: &str,
        controller: SocketAddr,
    ) -> Option<RendezvousMessage> {
        let mut server_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        server
            .handle_local_addr(
                LocalAddr {
                    socket_addr: AddrMangle::encode(controller).into(),
                    local_addr: AddrMangle::encode(controller).into(),
                    id: id.to_owned(),
                    ..Default::default()
                },
                "127.0.0.23:5000".parse().unwrap(),
                Some(&mut server_socket),
            )
            .await
            .unwrap();
        client_socket
            .next_timeout(150)
            .await
            .map(|r| RendezvousMessage::parse_from_bytes(&r.unwrap().0).unwrap())
    }

    #[tokio::test]
    async fn admission_refreshes_status_within_the_bound_but_registration_contact_does_not() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.15:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        ts.server
            .pm
            .db
            .set_peer_status_for_test("123456789", Some(1))
            .await
            .unwrap();
        expire_status_check(&ts.server, "123456789").await;

        // RegisterPeer is presence only: it must not spend a database query
        // on the status marker.
        ts.server.update_addr("123456789".to_owned(), addr).await;
        let peer = ts.server.pm.get_in_memory("123456789").await.unwrap();
        assert!(!peer.read().await.is_disabled());

        // Admission re-reads within the bound and refuses the disabled peer.
        assert!(ts.server.admitted_peer("123456789", true).await.is_none());
        assert!(peer.read().await.is_disabled());
        assert_eq!(ts.server.pm.online_count(REG_TIMEOUT as u128).await, 0);
    }

    #[tokio::test]
    async fn register_peer_touches_last_seen_for_a_disabled_registration() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.16:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        ts.server
            .pm
            .db
            .set_peer_status_for_test("123456789", Some(1))
            .await
            .unwrap();
        ts.server
            .pm
            .db
            .set_peer_last_seen_for_test("123456789", 0)
            .await
            .unwrap();
        let peer = ts.server.pm.get_in_memory("123456789").await.unwrap();
        {
            let mut p = peer.write().await;
            p.last_seen_written = get_expired_time();
        }

        ts.server.update_addr("123456789".to_owned(), addr).await;

        // Presence records contact with a disabled registration; the batched
        // flush persists it, and admission still refuses it.
        assert_eq!(ts.server.pm.flush_last_seen().await, 1);
        assert!(
            ts.server
                .pm
                .db
                .get_peer_record("123456789")
                .await
                .unwrap()
                .unwrap()
                .last_seen
                > 0
        );
        expire_status_check(&ts.server, "123456789").await;
        assert!(ts.server.admitted_peer("123456789", true).await.is_none());
        assert_eq!(ts.server.pm.online_count(REG_TIMEOUT as u128).await, 0);
    }

    #[tokio::test]
    async fn disabled_status_refuses_punch_relay_and_response() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.20:5000".parse().unwrap();
        let client: SocketAddr = "127.0.0.21:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );

        // While enabled, each path acts on the peer, so a later refusal is
        // discriminating rather than a permanently dead path.
        let ph = PunchHoleRequest {
            id: "123456789".to_owned(),
            ..Default::default()
        };
        // The punch reply is sent back to the requester address, so the
        // requester must own the receiving socket.
        let mut punch_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        let punch_controller = punch_socket.local_addr().unwrap();
        let (msg, to) = ts
            .server
            .handle_punch_hole_request(punch_controller, ph.clone(), "", false, false)
            .await
            .unwrap();
        assert_eq!(to, Some(addr));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));
        assert!(relay_request(&mut ts.server, &mut ts.rx, "123456789", client).await);
        assert!(punch_hole_sent_response(
            &mut punch_socket,
            &mut ts.server,
            "123456789",
            punch_controller
        )
        .await
        .is_some());
        assert!(local_addr_response(
            &mut punch_socket,
            &mut ts.server,
            "123456789",
            punch_controller
        )
        .await
        .is_some());
        assert!(!ts
            .server
            .get_pk("1", "123456789".to_owned())
            .await
            .unwrap()
            .is_empty());

        // Disable after the peer is cached and let the bounded window pass.
        ts.server
            .pm
            .db
            .set_peer_status_for_test("123456789", Some(1))
            .await
            .unwrap();
        tokio::time::sleep(STATUS_REFRESH_INTERVAL + Duration::from_millis(100)).await;

        let (msg, to) = ts
            .server
            .handle_punch_hole_request(punch_controller, ph, "", false, false)
            .await
            .unwrap();
        assert!(to.is_none());
        let Some(rendezvous_message::Union::PunchHoleResponse(res)) = msg.union else {
            panic!("unexpected punch response");
        };
        assert_eq!(res.other_failure, "Peer is disabled.");
        assert!(res.socket_addr.is_empty());

        assert!(!relay_request(&mut ts.server, &mut ts.rx, "123456789", client).await);
        assert!(punch_hole_sent_response(
            &mut punch_socket,
            &mut ts.server,
            "123456789",
            punch_controller
        )
        .await
        .is_none());
        assert!(local_addr_response(
            &mut punch_socket,
            &mut ts.server,
            "123456789",
            punch_controller
        )
        .await
        .is_none());
        assert!(ts
            .server
            .get_pk("1", "123456789".to_owned())
            .await
            .unwrap()
            .is_empty());
    }

    /// Send a PunchHoleRequest for id and return the response and target.
    async fn punch_request(
        server: &mut RendezvousServer,
        id: &str,
        requester: SocketAddr,
    ) -> (RendezvousMessage, Option<SocketAddr>) {
        server
            .handle_punch_hole_request(
                requester,
                PunchHoleRequest {
                    id: id.to_owned(),
                    ..Default::default()
                },
                "",
                false,
                false,
            )
            .await
            .unwrap()
    }

    #[tokio::test]
    async fn peer_status_command_applies_to_the_cached_peer_immediately() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.30:5000".parse().unwrap();
        let client: SocketAddr = "127.0.0.31:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        let guid = bin2hex(
            &ts.server
                .pm
                .db
                .get_peer_record("123456789")
                .await
                .unwrap()
                .unwrap()
                .guid,
        );
        let (msg, to) = punch_request(&mut ts.server, "123456789", client).await;
        assert_eq!(to, Some(addr));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));

        // The command refreshes the cached marker, so admission refuses the
        // peer immediately instead of after the bounded status interval.
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-status {guid} 1").as_bytes())
                .await,
            "OK"
        );
        assert!(ts
            .server
            .pm
            .get_in_memory("123456789")
            .await
            .unwrap()
            .read()
            .await
            .is_disabled());
        let (msg, to) = punch_request(&mut ts.server, "123456789", client).await;
        assert!(to.is_none());
        let Some(rendezvous_message::Union::PunchHoleResponse(res)) = msg.union else {
            panic!("unexpected punch response");
        };
        assert_eq!(res.other_failure, "Peer is disabled.");

        // Enabling restores admission with the same immediacy.
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-status {guid} 0").as_bytes())
                .await,
            "OK"
        );
        assert!(!ts
            .server
            .pm
            .get_in_memory("123456789")
            .await
            .unwrap()
            .read()
            .await
            .is_disabled());
        let (msg, to) = punch_request(&mut ts.server, "123456789", client).await;
        assert_eq!(to, Some(addr));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));
    }

    #[tokio::test]
    async fn peer_delete_command_removes_row_and_cache_and_reregistration_gets_a_new_guid() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.32:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        let old_guid = ts
            .server
            .pm
            .db
            .get_peer_record("123456789")
            .await
            .unwrap()
            .unwrap()
            .guid;
        // Disable first: the fresh registration must not inherit it.
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-status {} 1", bin2hex(&old_guid)).as_bytes())
                .await,
            "OK"
        );

        assert_eq!(
            ts.server
                .check_cmd(format!("peer-delete {}", bin2hex(&old_guid)).as_bytes())
                .await,
            "OK"
        );
        assert!(ts
            .server
            .pm
            .db
            .get_peer_record_by_guid(&old_guid)
            .await
            .unwrap()
            .is_none());
        assert!(ts.server.pm.get_in_memory("123456789").await.is_none());

        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        let row = ts
            .server
            .pm
            .db
            .get_peer_record("123456789")
            .await
            .unwrap()
            .unwrap();
        assert_ne!(row.guid, old_guid);
        let peer = ts.server.pm.get_in_memory("123456789").await.unwrap();
        assert!(!peer.read().await.is_disabled());
    }

    #[tokio::test]
    async fn peer_lifecycle_commands_report_not_found_and_errors() {
        let ts = test_server().await;
        let unknown = "00".repeat(16);
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-status {unknown} 1").as_bytes())
                .await,
            "NOT_FOUND"
        );
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-delete {unknown}").as_bytes())
                .await,
            "NOT_FOUND"
        );
        // Malformed lines keep the historical empty response.
        assert_eq!(ts.server.check_cmd(b"peer-status short 1").await, "");
        assert_eq!(ts.server.check_cmd(b"peer-delete").await, "");

        ts.server.pm.db.close_for_test();
        // Database failures use the same SERVER_ERROR token as every other ID
        // server command (peer-get, peer-list); the Go client parses it.
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-status {unknown} 1").as_bytes())
                .await,
            "SERVER_ERROR"
        );
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-delete {unknown}").as_bytes())
                .await,
            "SERVER_ERROR"
        );
    }

    #[tokio::test]
    async fn register_pk_managed_key_change_is_refused_and_keeps_the_key() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.16:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        // The first registration creates the GUID: no policy query.
        assert_eq!(ts.policy.calls(), 0);
        ts.policy.set(Some(true));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &Bytes::from_static(b"pk2"))
            )
            .await,
            NOT_SUPPORT
        );
        assert_eq!(ts.policy.calls(), 1);
        assert_eq!(
            ts.server
                .pm
                .db
                .get_peer("123456789")
                .await
                .unwrap()
                .unwrap()
                .pk,
            pk.to_vec()
        );
        assert_eq!(
            ts.server
                .pm
                .get_in_memory("123456789")
                .await
                .unwrap()
                .read()
                .await
                .pk
                .to_vec(),
            pk.to_vec()
        );
    }

    #[tokio::test]
    async fn register_pk_identical_key_refresh_does_not_query_the_policy() {
        use register_pk_response::Result::OK;

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.17:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        ts.policy.set(Some(true));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        assert_eq!(ts.policy.calls(), 0);
    }

    #[tokio::test]
    async fn register_pk_unavailable_policy_is_refused() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.18:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        ts.policy.set(None);
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &Bytes::from_static(b"pk2"))
            )
            .await,
            NOT_SUPPORT
        );
        assert_eq!(
            ts.server
                .pm
                .db
                .get_peer("123456789")
                .await
                .unwrap()
                .unwrap()
                .pk,
            pk.to_vec()
        );
    }

    #[tokio::test]
    async fn register_pk_rename_of_a_managed_registration_is_refused() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.19:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        let peer = ts.server.pm.get_in_memory("123456789").await.unwrap();
        let guid = ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .unwrap()
            .guid;
        ts.policy.set(Some(true));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "123456789", &uuid, &Bytes::new())
            )
            .await,
            NOT_SUPPORT
        );
        assert_eq!(ts.policy.calls(), 1);
        assert!(ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .is_some());
        assert!(ts
            .server
            .pm
            .db
            .get_peer("987654321")
            .await
            .unwrap()
            .is_none());
        assert!(ts.server.pm.get_in_memory("123456789").await.is_some());
        assert!(ts.server.pm.get_in_memory("987654321").await.is_none());
        assert!(Arc::ptr_eq(
            &ts.server.pm.get_in_memory("123456789").await.unwrap(),
            &peer
        ));

        // Authorized recovery: clearing the assignment through the management
        // plane lets the device rename normally.
        ts.policy.set(Some(false));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "123456789", &uuid, &Bytes::new())
            )
            .await,
            OK
        );
        assert_eq!(
            ts.server
                .pm
                .db
                .get_peer("987654321")
                .await
                .unwrap()
                .unwrap()
                .guid,
            guid
        );
    }

    #[tokio::test]
    async fn register_pk_managed_ip_and_key_change_is_refused_before_uuid_mismatch() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.25:5000".parse().unwrap();
        let moved: SocketAddr = "127.0.0.26:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        ts.policy.set(Some(true));
        // The stock rule answers UUID_MISMATCH for a changed ip *and* key,
        // which makes the client rotate its identity. A managed registration
        // is refused before that.
        assert_eq!(
            register(
                &mut ts.server,
                moved,
                register_pk_msg("123456789", "", &uuid, &Bytes::from_static(b"pk2"))
            )
            .await,
            NOT_SUPPORT
        );
        assert_eq!(ts.policy.calls(), 1);
        let row = ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .unwrap();
        assert_eq!(row.pk, pk.to_vec());
        let cached = ts.server.pm.get_in_memory("123456789").await.unwrap();
        let cached = cached.read().await;
        assert_eq!(cached.pk, pk);
        assert_eq!(cached.info.ip, "127.0.0.25");
    }

    #[tokio::test]
    async fn register_pk_managed_uuid_change_keeps_the_assignment_on_the_old_guid() {
        use register_pk_response::Result::{NOT_SUPPORT, OK, UUID_MISMATCH};

        let mut ts = test_server().await;
        let policy = Arc::new(GuidPolicy::new());
        ts.server.policy = policy.clone();
        let addr: SocketAddr = "127.0.0.24:5000".parse().unwrap();
        let old_uuid = Bytes::from_static(b"uuid-old");
        let new_uuid = Bytes::from_static(b"uuid-new");
        let old_pk = Bytes::from_static(b"pk-old");
        let new_pk = Bytes::from_static(b"pk-new");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &old_uuid, &old_pk)
            )
            .await,
            OK
        );
        let old_guid = ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .unwrap()
            .guid;
        policy.assign(&old_guid);

        // A UUID change keeps the stock UUID_MISMATCH answer even for a
        // managed registration: it is a new registration or an explicitly
        // authorized recovery, not continuity of the old one.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &new_uuid, &new_pk)
            )
            .await,
            UUID_MISMATCH
        );
        assert_eq!(policy.calls(), 0);
        let row = ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .unwrap();
        assert_eq!(row.guid, old_guid);
        assert_eq!(row.uuid, old_uuid.to_vec());
        assert_eq!(row.pk, old_pk.to_vec());
        // No pk or id of the old registration is served to the new UUID.
        let cached = ts.server.pm.get_in_memory("123456789").await.unwrap();
        let cached = cached.read().await;
        assert_eq!(cached.uuid, old_uuid);
        assert_eq!(cached.pk, old_pk);
        drop(cached);

        // The rotated client registers under a fresh id, which gets a fresh
        // GUID: a new registration starts with no assignment of its own.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "", &new_uuid, &new_pk)
            )
            .await,
            OK
        );
        assert_eq!(policy.calls(), 0);
        let rotated = ts
            .server
            .pm
            .db
            .get_peer("987654321")
            .await
            .unwrap()
            .unwrap();
        assert_ne!(rotated.guid, old_guid);
        assert_eq!(rotated.uuid, new_uuid.to_vec());
        assert_eq!(rotated.pk, new_pk.to_vec());
        {
            let cached = ts.server.pm.get_in_memory("987654321").await.unwrap();
            let cached = cached.read().await;
            assert_eq!(cached.uuid, new_uuid);
            assert_eq!(cached.pk, new_pk);
        }

        // A later key change on the new GUID is unmanaged ...
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "", &new_uuid, &Bytes::from_static(b"pk-newer"))
            )
            .await,
            OK
        );
        assert_eq!(policy.calls(), 2);
        // ... while the old GUID keeps its assignment.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &old_uuid, &Bytes::from_static(b"pk-other"))
            )
            .await,
            NOT_SUPPORT
        );
        assert_eq!(policy.calls(), 3);
    }

    /// Register an enabled peer and return its persisted GUID.
    async fn online_peer(ts: &mut TestServer, id: &str, addr: SocketAddr) -> Vec<u8> {
        use register_pk_response::Result::OK;

        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from_static(b"pk");
        assert_eq!(
            register(&mut ts.server, addr, register_pk_msg(id, "", &uuid, &pk)).await,
            OK
        );
        ts.server
            .pm
            .db
            .get_peer_record(id)
            .await
            .unwrap()
            .unwrap()
            .guid
    }

    fn punch_response(msg: RendezvousMessage) -> PunchHoleResponse {
        match msg.union {
            Some(rendezvous_message::Union::PunchHoleResponse(response)) => response,
            _ => panic!("unexpected punch response"),
        }
    }

    /// Send a PunchHoleRequest carrying `token` for id.
    async fn punch_request_with_token(
        server: &mut RendezvousServer,
        id: &str,
        requester: SocketAddr,
        token: &str,
    ) -> (RendezvousMessage, Option<SocketAddr>) {
        server
            .handle_punch_hole_request(
                requester,
                PunchHoleRequest {
                    id: id.to_owned(),
                    token: token.to_owned(),
                    ..Default::default()
                },
                "",
                false,
                false,
            )
            .await
            .unwrap()
    }

    /// A RelayResponse from the target for `controller`.
    fn relay_response_msg(id: &str, uuid: &str, controller: SocketAddr) -> RendezvousMessage {
        let mut rr = RelayResponse {
            socket_addr: AddrMangle::encode(controller).into(),
            uuid: uuid.to_owned(),
            version: "1".to_owned(),
            ..Default::default()
        };
        if !id.is_empty() {
            rr.set_id(id.to_owned());
        }
        let mut msg = RendezvousMessage::new();
        msg.set_relay_response(rr);
        msg
    }

    #[tokio::test]
    async fn punch_admission_allows_denies_and_fails_closed_without_disclosure() {
        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.30:5000".parse().unwrap();
        let client: SocketAddr = "127.0.0.31:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", addr).await;

        // One scripted answer per query: allow, deny, then an unavailable
        // policy.
        ts.policy.script_admission(&[Some(true), Some(false), None]);
        // Allow: today's punch, and the policy saw the anonymous subject.
        let (msg, to) = punch_request(&mut ts.server, "123456789", client).await;
        assert_eq!(to, Some(addr));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));
        assert_eq!(
            ts.policy.admission_calls(),
            vec![AdmissionCall {
                guid: guid.clone(),
                operator_id: 0,
                route: AdmissionRoute::Punch,
                token: None,
            }]
        );

        // Deny and unavailable are the same refusal: a generic failure with
        // no address, key, relay server, NAT type or local address.
        for _ in 0..2 {
            let (msg, to) = punch_request(&mut ts.server, "123456789", client).await;
            assert!(to.is_none());
            let response = punch_response(msg);
            assert_eq!(response.other_failure, "Connection not permitted");
            assert!(response.socket_addr.is_empty());
            assert!(response.socket_addr_v6.is_empty());
            assert!(response.pk.is_empty());
            assert!(response.relay_server.is_empty());
            assert!(response.union.is_none());
            // Nothing was forwarded to the target through the server channel.
            assert!(ts.rx.try_recv().is_err());
        }
        assert_eq!(ts.policy.admission_calls().len(), 3);
    }

    #[tokio::test]
    async fn an_invalid_token_is_never_downgraded_to_anonymous() {
        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.32:5000".parse().unwrap();
        let client: SocketAddr = "127.0.0.33:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", addr).await;
        ts.policy.set_admission(Some(true));

        let (msg, to) =
            punch_request_with_token(&mut ts.server, "123456789", client, "not-a-jwt").await;
        assert!(to.is_none());
        let response = punch_response(msg);
        assert_eq!(
            response.other_failure,
            "Token error, please log out and log back in!"
        );
        assert!(response.socket_addr.is_empty());
        assert!(ts.policy.admission_calls().is_empty());

        // The relay path refuses too, without asking the policy.
        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(Arc::new(Mutex::new(sink)));
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: "123456789".to_owned(),
            token: "not-a-jwt".to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            ts.server
                .handle_tcp(&bytes, &mut sink, &mut KxState::default(), client, "", None)
                .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected relay response");
        };
        assert_eq!(rr.refuse_reason, "Connection not permitted");
        assert!(rr.uuid.is_empty());
        assert!(rr.socket_addr.is_empty());
        assert!(!rr.has_pk());
        assert!(ts.policy.admission_calls().is_empty());
        assert!(ts.rx.try_recv().is_err());
    }

    #[tokio::test]
    async fn must_login_without_a_token_keeps_the_existing_response() {
        struct Restore;
        impl Drop for Restore {
            fn drop(&mut self) {
                MUST_LOGIN.store(false, Ordering::SeqCst);
            }
        }

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.34:5000".parse().unwrap();
        let client: SocketAddr = "127.0.0.35:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", addr).await;
        MUST_LOGIN.store(true, Ordering::SeqCst);
        let _restore = Restore;

        let (msg, to) = punch_request(&mut ts.server, "123456789", client).await;
        assert!(to.is_none());
        let response = punch_response(msg);
        assert_eq!(response.other_failure, "Connection failed, please login!");
        assert!(response.socket_addr.is_empty());
        assert!(ts.policy.admission_calls().is_empty());

        // A presented token is still refused: with an empty JWT key it cannot
        // be verified, and a bad one never was. It is never accepted just
        // because MUST_LOGIN is set.
        let (msg, to) =
            punch_request_with_token(&mut ts.server, "123456789", client, "not-a-jwt").await;
        assert!(to.is_none());
        let response = punch_response(msg);
        assert_eq!(
            response.other_failure,
            "Token error, please log out and log back in!"
        );
        assert!(response.socket_addr.is_empty());
        assert!(ts.policy.admission_calls().is_empty());
    }

    #[tokio::test]
    async fn relay_admission_refusal_reaches_the_controller_and_forwards_nothing() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.36:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.37:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;

        for answer in [Some(false), None] {
            ts.policy.set_admission(answer);
            let (sink, mut controller_end) = tcp_sink().await;
            let mut sink = Some(sink);
            assert!(
                !relay_request_with(
                    &mut ts.server,
                    &mut ts.rx,
                    "123456789",
                    "relay-uuid",
                    controller,
                    &mut sink,
                )
                .await
            );
            let response = next_tcp_message(&mut controller_end).await.unwrap();
            let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
                panic!("unexpected relay response");
            };
            assert_eq!(rr.refuse_reason, "Connection not permitted");
            assert!(rr.uuid.is_empty());
            assert!(rr.socket_addr.is_empty());
            assert!(!rr.has_pk());
        }
        let calls = ts.policy.admission_calls();
        assert_eq!(calls.len(), 2);
        assert!(calls.iter().all(|call| call.guid == guid
            && call.operator_id == 0
            && call.route == AdmissionRoute::Relay
            && call.token.is_none()));
    }

    #[tokio::test]
    async fn relay_response_requires_a_live_authorized_attempt() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.38:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.39:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, _commands) = fake_hbbr_command_port("OK").await;
        set_relay_servers(&mut ts, vec![relay]);

        // No attempt: dropped, and the controller's sink is kept.
        let (sink, mut controller_end) = tcp_sink().await;
        ts.server
            .tcp_punch
            .lock()
            .await
            .insert(controller, Arc::new(Mutex::new(sink)));
        let bytes = relay_response_msg("123456789", "relay-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        assert!(next_tcp_message(&mut controller_end).await.is_none());
        assert!(ts.server.tcp_punch.lock().await.contains_key(&controller));

        // A mismatching uuid is dropped even with a live attempt.
        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut None,
            )
            .await
        );
        let bytes = relay_response_msg("123456789", "other-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        assert!(next_tcp_message(&mut controller_end).await.is_none());
        assert!(ts.server.tcp_punch.lock().await.contains_key(&controller));

        // A matching response is signed and forwarded.
        let bytes = relay_response_msg("123456789", "relay-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected relay response");
        };
        assert_eq!(rr.uuid, "relay-uuid");
        assert!(!rr.pk().is_empty());
        assert!(ts.server.tcp_punch.lock().await.is_empty());

        // Consumed: the same response again is dropped.
        let bytes = relay_response_msg("123456789", "relay-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        assert!(next_tcp_message(&mut controller_end).await.is_none());
    }

    #[tokio::test]
    async fn relay_response_binds_the_sender_target_session_and_is_forced_and_consumed() {
        let mut ts = test_server().await;
        let (relay, _commands) = fake_hbbr_command_port("OK").await;
        set_relay_servers(&mut ts, vec![relay.clone()]);
        let target: SocketAddr = "127.0.0.50:5000".parse().unwrap();
        let other_target: SocketAddr = "127.0.0.51:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.52:5000".parse().unwrap();
        let spoofed: SocketAddr = "127.0.0.53:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        online_peer(&mut ts, "987654321", other_target).await;

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut sink,
            )
            .await
        );

        // A relay reply is bound to the target registration that was asked:
        // a spoofed sender IP, another target, a wrong session uuid and a
        // cross-target id are all dropped, and the controller's sink stays.
        for (id, uuid, sender) in [
            ("123456789", "relay-uuid", spoofed),
            ("123456789", "relay-uuid", other_target),
            ("", "", spoofed),
            ("123456789", "wrong-uuid", target),
            ("987654321", "relay-uuid", target),
        ] {
            let bytes = relay_response_msg(id, uuid, controller)
                .write_to_bytes()
                .unwrap();
            assert!(
                !ts.server
                    .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                    .await,
                "{id} {uuid} {sender}"
            );
            assert!(next_tcp_message(&mut controller_end).await.is_none());
            assert!(ts.server.tcp_punch.lock().await.contains_key(&controller));
        }

        // A reply for another controller is dropped even from the target IP,
        // and that controller's sink is never touched.
        let other_controller: SocketAddr = "127.0.0.54:5000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "relay-uuid", other_controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        assert!(next_tcp_message(&mut controller_end).await.is_none());
        assert!(ts.server.tcp_punch.lock().await.contains_key(&controller));

        // Empty id/uuid are accepted from the target IP; the target's relay
        // server is replaced by the one HBBS stored.
        let mut msg = relay_response_msg("", "", controller);
        if let Some(rendezvous_message::Union::RelayResponse(rr)) = msg.union.as_mut() {
            rr.relay_server = "attacker.example:9999".to_owned();
        }
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected relay response");
        };
        assert_eq!(rr.relay_server, relay.as_str());
        assert!(rr.socket_addr.is_empty());
        assert!(!ts.server.tcp_punch.lock().await.contains_key(&controller));

        // A second attempt with id/uuid: the pk is signed and the target's
        // relay server is still replaced.
        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid-2",
                controller,
                &mut sink,
            )
            .await
        );
        let mut msg = relay_response_msg("123456789", "relay-uuid-2", controller);
        if let Some(rendezvous_message::Union::RelayResponse(rr)) = msg.union.as_mut() {
            rr.relay_server = "attacker.example:9999".to_owned();
        }
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected relay response");
        };
        assert_eq!(rr.relay_server, relay.as_str());
        assert!(!rr.pk().is_empty());
    }

    #[tokio::test]
    async fn relay_grant_is_pushed_before_the_request_is_forwarded() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.55:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.56:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        set_relay_servers(&mut ts, vec![relay]);

        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut None,
            )
            .await
        );
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!("relay-grant relay-uuid {} 0", bin2hex(&guid))
        );
    }

    #[tokio::test]
    async fn relay_grant_carries_the_admission_commercial_context() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.66:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.67:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        ts.policy.set_admission_commercial(Some(RelayCommercial {
            class: RelayClass::Pro,
            scope: Some("license:0123456789abcdef".to_owned()),
            channels: Some(10),
            bandwidth_kbps: Some(32768),
        }));
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        set_relay_servers(&mut ts, vec![relay]);

        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut None,
            )
            .await
        );
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!(
                "relay-grant relay-uuid {} 0 pro license:0123456789abcdef 10 32768",
                bin2hex(&guid)
            )
        );
    }

    #[test]
    fn relay_channel_shares_partition_the_cap() {
        // One node keeps the whole cap.
        assert_eq!(relay_channel_share(10, 0, 1), 10);
        // Exact division.
        assert_eq!(
            (0..4)
                .map(|index| relay_channel_share(8, index, 4))
                .collect::<Vec<_>>(),
            vec![2, 2, 2, 2]
        );
        // The remainder goes to the first nodes, one each.
        assert_eq!(
            (0..4)
                .map(|index| relay_channel_share(10, index, 4))
                .collect::<Vec<_>>(),
            vec![3, 3, 2, 2]
        );
        // Fewer channels than nodes: the last nodes get zero, never negative.
        assert_eq!(
            (0..4)
                .map(|index| relay_channel_share(3, index, 4))
                .collect::<Vec<_>>(),
            vec![1, 1, 1, 0]
        );
        assert_eq!(
            (0..4)
                .map(|index| relay_channel_share(1, index, 4))
                .collect::<Vec<_>>(),
            vec![1, 0, 0, 0]
        );
        // The sum is exactly the cap for every node count and cap.
        for nodes in 1..=4 {
            for channels in [1u32, 2, 3, 5, 7, 10, 999, 1_000_000] {
                let sum: u32 = (0..nodes)
                    .map(|index| relay_channel_share(channels, index, nodes))
                    .sum();
                assert_eq!(sum, channels, "channels {channels}, nodes {nodes}");
            }
        }
    }

    #[test]
    fn an_unattributable_or_zero_share_is_refused() {
        let commercial = |channels| {
            Some(RelayCommercial {
                class: RelayClass::Pro,
                scope: Some("license:aa".to_owned()),
                channels,
                bandwidth_kbps: None,
            })
        };
        let selection = |index, nodes| RelaySelection {
            server: "relay.example:21117".to_owned(),
            index,
            nodes,
        };
        // No channel cap: untouched and allowed.
        let mut context = commercial(None);
        assert!(apply_channel_share(&mut context, &selection(1, 2)));
        assert_eq!(context.unwrap().channels, None);
        // A single node keeps the full cap.
        let mut context = commercial(Some(10));
        assert!(apply_channel_share(&mut context, &selection(0, 1)));
        assert_eq!(context.unwrap().channels, Some(10));
        // Two nodes: 5 splits 3/2.
        for (index, share) in [(0, 3), (1, 2)] {
            let mut context = commercial(Some(5));
            assert!(apply_channel_share(&mut context, &selection(index, 2)));
            assert_eq!(context.unwrap().channels, Some(share));
        }
        // channels < nodes: the node past the remainder has a zero share,
        // which the grant grammar cannot express, so the attempt is refused.
        let mut context = commercial(Some(1));
        assert!(!apply_channel_share(&mut context, &selection(1, 2)));
        // An address outside a multi-node list cannot be attributed a share.
        let mut context = commercial(Some(5));
        assert!(!apply_channel_share(&mut context, &selection(2, 2)));
        // No configured relay at all: a cap is never granted in full.
        let mut context = commercial(Some(5));
        assert!(!apply_channel_share(&mut context, &selection(0, 0)));
    }

    #[tokio::test]
    async fn the_channel_share_does_not_change_with_reachability() {
        let mut ts = test_server().await;
        let relays: Vec<String> = (1..=3).map(|i| format!("10.0.0.{i}:21117")).collect();
        ts.server.relay_servers0 = Arc::new(relays.clone());
        let addr: SocketAddr = "127.0.0.70:5000".parse().unwrap();
        // The same configured entry keeps the same share under every
        // reachable set: a relay recovering can never raise it while pairs
        // admitted under a larger share are still active.
        for reachable in [
            vec![relays[1].clone()],
            relays.clone(),
            vec![relays[1].clone(), relays[2].clone()],
            vec![relays[2].clone(), relays[1].clone()],
        ] {
            ts.server.relay_servers = Arc::new(reachable);
            for _ in 0..4 {
                let selection = ts.server.select_relay_server(addr.ip(), addr.ip());
                let index = unique_index(&relays, |entry| entry == selection.server).unwrap();
                assert_eq!(selection.nodes, relays.len());
                assert_eq!(
                    selection.channel_share(10),
                    Some(relay_channel_share(10, index, relays.len())),
                    "{} selected",
                    selection.server
                );
            }
        }
    }

    #[tokio::test]
    async fn the_share_is_attributed_to_the_configured_entry_that_receives_the_grant() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.71:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.72:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        ts.policy.set_admission_commercial(Some(RelayCommercial {
            class: RelayClass::Pro,
            scope: Some("license:0123456789abcdef".to_owned()),
            channels: Some(5),
            bandwidth_kbps: None,
        }));
        let (relay1, mut commands1) = fake_hbbr_command_port("OK").await;
        let (relay2, mut commands2) = fake_hbbr_command_port("OK").await;
        // Configured order is relay1, relay2; only relay2 is reachable.
        ts.server.relay_servers0 = Arc::new(vec![relay1.clone(), relay2.clone()]);
        ts.server.relay_servers = Arc::new(vec![relay2.clone()]);

        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: "123456789".to_owned(),
            uuid: "relay-uuid".to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            ts.server
                .handle_tcp(
                    &bytes,
                    &mut None,
                    &mut KxState::default(),
                    controller,
                    "",
                    None
                )
                .await
        );
        let Ok(Data::Msg(forwarded, _)) = ts.rx.try_recv() else {
            panic!("relay request not forwarded");
        };
        let Some(rendezvous_message::Union::RequestRelay(rf)) = forwarded.union else {
            panic!("unexpected forwarded message");
        };
        assert_eq!(rf.relay_server, relay2);
        // relay2 is configured second: it carries the second share, and the
        // grant lands on its command port, not relay1's.
        let command = timeout(1000, commands2.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!(
                "relay-grant relay-uuid {} 0 pro license:0123456789abcdef {} -",
                bin2hex(&guid),
                relay_channel_share(5, 1, 2)
            )
        );
        assert!(commands1.try_recv().is_err());
    }

    #[tokio::test]
    async fn an_unattributable_capped_attempt_is_refused_without_a_grant() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.73:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.74:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        ts.policy.set_admission_commercial(Some(RelayCommercial {
            class: RelayClass::Pro,
            scope: Some("license:0123456789abcdef".to_owned()),
            channels: Some(5),
            bandwidth_kbps: None,
        }));
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        // A live command port is reachable, but the configured list does not
        // contain it: no provable share, so nothing is granted.
        ts.server.relay_servers0 = Arc::new(Vec::new());
        ts.server.relay_servers = Arc::new(vec![relay]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        assert!(
            !relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut sink,
            )
            .await
        );
        assert!(commands.try_recv().is_err());
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected relay response");
        };
        assert_eq!(rr.refuse_reason, "Connection not permitted");
        assert!(ts.rx.try_recv().is_err());
    }

    #[tokio::test]
    async fn a_lan_client_gets_the_configured_entry_share_on_its_command_port() {
        let mut ts = test_server().await;
        let target: SocketAddr = "192.168.1.20:5000".parse().unwrap();
        let controller: SocketAddr = "192.168.1.30:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        ts.policy.set_admission_commercial(Some(RelayCommercial {
            class: RelayClass::Pro,
            scope: Some("license:0123456789abcdef".to_owned()),
            channels: Some(5),
            bandwidth_kbps: None,
        }));
        let (relay1, mut commands1) = fake_hbbr_command_port("OK").await;
        let (relay2, mut commands2) = fake_hbbr_command_port("OK").await;
        let port1 = relay1.rsplit_once(':').unwrap().1;
        let port2 = relay2.rsplit_once(':').unwrap().1;
        // The first configured entry is this host, the second another LAN
        // relay. Reachability is empty: the LAN share must not depend on it.
        ts.server.relay_servers0 = Arc::new(vec![
            format!("192.168.1.5:{port1}"),
            format!("192.168.1.6:{port2}"),
        ]);
        ts.server.relay_servers = Arc::new(Vec::new());
        set_lan(&mut ts, "192.168.1.0/24", &format!("192.168.1.5:{port1}"));

        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut None,
            )
            .await
        );
        let command = timeout(1000, commands1.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!(
                "relay-grant relay-uuid {} 0 pro license:0123456789abcdef {} -",
                bin2hex(&guid),
                relay_channel_share(5, 0, 2)
            )
        );
        assert!(commands2.try_recv().is_err());

        // Port identity alone attributes the entry when the advertised host
        // is not the local address: one configured relay keeps the full cap.
        set_relay_servers(&mut ts, vec![format!("relay.example:{port1}")]);
        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid-2",
                controller,
                &mut None,
            )
            .await
        );
        let command = timeout(1000, commands1.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!(
                "relay-grant relay-uuid-2 {} 0 pro license:0123456789abcdef 5 -",
                bin2hex(&guid)
            )
        );
        assert!(commands2.try_recv().is_err());
    }

    #[tokio::test]
    async fn a_lan_capped_attempt_without_a_consistent_entry_is_refused() {
        let mut ts = test_server().await;
        let target: SocketAddr = "192.168.1.20:5000".parse().unwrap();
        let controller: SocketAddr = "192.168.1.30:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        ts.policy.set_admission_commercial(Some(RelayCommercial {
            class: RelayClass::Pro,
            scope: Some("license:0123456789abcdef".to_owned()),
            channels: Some(5),
            bandwidth_kbps: None,
        }));
        let (relay1, mut commands1) = fake_hbbr_command_port("OK").await;
        let (relay2, mut commands2) = fake_hbbr_command_port("OK").await;
        let port1 = relay1.rsplit_once(':').unwrap().1;
        let port2 = relay2.rsplit_once(':').unwrap().1;
        set_lan(&mut ts, "192.168.1.0/24", &format!("192.168.1.5:{port1}"));

        // No configured relay: the cap is refused, not granted in full even
        // though the local command port is live.
        for configured in [
            Vec::new(),
            // This host's entry owns another command port than the grant
            // destination.
            vec![format!("192.168.1.5:{port2}")],
            // This host's entry is another node.
            vec![format!("192.168.1.6:{port2}")],
            // Two entries share the command port and neither is this host:
            // the grant destination is ambiguous.
            vec![
                format!("192.168.1.6:{port1}"),
                format!("192.168.1.7:{port1}"),
            ],
            // Duplicate entries cannot be told apart either.
            vec![
                format!("192.168.1.5:{port1}"),
                format!("192.168.1.5:{port1}"),
            ],
        ] {
            set_relay_servers(&mut ts, configured);
            assert!(
                !relay_request_with(
                    &mut ts.server,
                    &mut ts.rx,
                    "123456789",
                    "relay-uuid",
                    controller,
                    &mut None,
                )
                .await
            );
            assert!(commands1.try_recv().is_err());
            assert!(commands2.try_recv().is_err());
        }
    }

    #[tokio::test]
    async fn the_grant_channel_cap_is_partitioned_across_the_relay_nodes() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.68:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.69:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        ts.policy.set_admission_commercial(Some(RelayCommercial {
            class: RelayClass::Pro,
            scope: Some("license:0123456789abcdef".to_owned()),
            channels: Some(5),
            bandwidth_kbps: None,
        }));
        let (relay1, mut commands1) = fake_hbbr_command_port("OK").await;
        let (relay2, mut commands2) = fake_hbbr_command_port("OK").await;
        set_relay_servers(&mut ts, vec![relay1.clone(), relay2.clone()]);

        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: "123456789".to_owned(),
            uuid: "relay-uuid".to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            ts.server
                .handle_tcp(
                    &bytes,
                    &mut None,
                    &mut KxState::default(),
                    controller,
                    "",
                    None
                )
                .await
        );
        let Ok(Data::Msg(forwarded, _)) = ts.rx.try_recv() else {
            panic!("relay request not forwarded");
        };
        let Some(rendezvous_message::Union::RequestRelay(rf)) = forwarded.union else {
            panic!("unexpected forwarded message");
        };
        // Rotating selection may pick either entry; the grant carries that
        // entry's share and lands on its command port.
        let index = if rf.relay_server == relay1 {
            0
        } else {
            assert_eq!(rf.relay_server, relay2);
            1
        };
        let (chosen, other) = if index == 0 {
            (&mut commands1, &mut commands2)
        } else {
            (&mut commands2, &mut commands1)
        };
        let command = timeout(1000, chosen.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!(
                "relay-grant relay-uuid {} 0 pro license:0123456789abcdef {} -",
                bin2hex(&guid),
                relay_channel_share(5, index, 2)
            )
        );
        assert!(other.try_recv().is_err());
    }

    #[tokio::test]
    async fn the_grant_lands_on_the_relay_chosen_for_the_attempt() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.64:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.65:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay1, mut commands1) = fake_hbbr_command_port("OK").await;
        let (relay2, mut commands2) = fake_hbbr_command_port("OK").await;
        set_relay_servers(&mut ts, vec![relay1.clone(), relay2.clone()]);

        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: "123456789".to_owned(),
            uuid: "relay-uuid".to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            ts.server
                .handle_tcp(
                    &bytes,
                    &mut None,
                    &mut KxState::default(),
                    controller,
                    "",
                    None
                )
                .await
        );
        let Ok(Data::Msg(forwarded, _)) = ts.rx.try_recv() else {
            panic!("relay request not forwarded");
        };
        let Some(rendezvous_message::Union::RequestRelay(rf)) = forwarded.union else {
            panic!("unexpected forwarded message");
        };
        // Rotating selection may pick either entry; the grant must go to the
        // command port of the one the target was told to use.
        let (chosen, other) = if rf.relay_server == relay1 {
            (&mut commands1, &mut commands2)
        } else {
            assert_eq!(rf.relay_server, relay2);
            (&mut commands2, &mut commands1)
        };
        let command = timeout(1000, chosen.recv()).await.unwrap().unwrap();
        assert!(command.starts_with("relay-grant relay-uuid "));
        assert!(other.try_recv().is_err());
    }

    #[tokio::test]
    async fn a_failed_grant_push_refuses_the_relay_request() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.57:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.58:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("ERROR").await;
        set_relay_servers(&mut ts, vec![relay]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        assert!(
            !relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut sink,
            )
            .await
        );
        // The push was attempted with the attempt's values...
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!("relay-grant relay-uuid {} 0", bin2hex(&guid))
        );
        // ...and the controller is refused instead of being forwarded.
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected relay response");
        };
        assert_eq!(rr.refuse_reason, "Connection not permitted");
        assert!(rr.uuid.is_empty());
        assert!(rr.socket_addr.is_empty());
        assert!(ts.rx.try_recv().is_err());
    }

    #[tokio::test]
    async fn the_grant_goes_to_the_local_command_port_not_the_advertised_host() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.59:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.60:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        let port = relay.rsplit_once(':').unwrap().1;
        // The advertised host is public and need not resolve: only the port
        // selects the local HBBR command interface.
        set_relay_servers(&mut ts, vec![format!("relay.example:{port}")]);

        assert!(
            relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut None,
            )
            .await
        );
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert!(command.starts_with("relay-grant relay-uuid "));
    }

    #[tokio::test]
    async fn an_unreachable_local_command_port_refuses_the_relay_request() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.61:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.62:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        // Nothing listens on this local port.
        set_relay_servers(&mut ts, vec!["relay.example:1".to_owned()]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        assert!(
            !relay_request_with(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut sink,
            )
            .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected relay response");
        };
        assert_eq!(rr.refuse_reason, "Connection not permitted");
        assert!(ts.rx.try_recv().is_err());
    }

    #[tokio::test]
    async fn the_grant_push_takes_no_attempts_lock() {
        let (relay, _commands) = fake_hbbr_command_port("OK").await;
        // Holding the attempts lock across the push would deadlock if the
        // push (or the caller's field copy) took it again; the timeout makes
        // that a failure instead of a hang.
        let attempts = Arc::new(Mutex::new(AdmissionAttempts::default()));
        let guard = attempts.lock().await;
        let pushed = timeout(
            2000,
            RendezvousServer::push_relay_grant(&relay, "lock-uuid", &[0xab; 16], 3, None),
        )
        .await;
        assert_eq!(pushed.unwrap(), Ok(()));
        drop(guard);
    }

    #[tokio::test]
    async fn the_grant_push_carries_the_bounded_commercial_context() {
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        let guid = [0xab; 16];
        let commercial = RelayCommercial {
            class: RelayClass::Pro,
            scope: Some("license:0123456789abcdef".to_owned()),
            channels: Some(100),
            bandwidth_kbps: Some(32768),
        };
        assert_eq!(
            RendezvousServer::push_relay_grant(&relay, "ctx-uuid", &guid, 7, Some(&commercial))
                .await,
            Ok(())
        );
        assert_eq!(
            commands.recv().await.unwrap(),
            format!(
                "relay-grant ctx-uuid {} 7 pro license:0123456789abcdef 100 32768",
                bin2hex(&guid)
            )
        );

        // The legacy line is unchanged without a context.
        assert_eq!(
            RendezvousServer::push_relay_grant(&relay, "legacy-uuid", &guid, 7, None).await,
            Ok(())
        );
        assert_eq!(
            commands.recv().await.unwrap(),
            format!("relay-grant legacy-uuid {} 7", bin2hex(&guid))
        );

        // An unrepresentable context is dropped, not turned into a refusal.
        let pro_without_scope = RelayCommercial {
            class: RelayClass::Pro,
            scope: None,
            channels: Some(1),
            bandwidth_kbps: Some(1),
        };
        assert_eq!(
            RendezvousServer::push_relay_grant(
                &relay,
                "doubt-uuid",
                &guid,
                1,
                Some(&pro_without_scope)
            )
            .await,
            Ok(())
        );
        assert_eq!(
            commands.recv().await.unwrap(),
            format!("relay-grant doubt-uuid {} 1", bin2hex(&guid))
        );
    }

    #[tokio::test]
    async fn push_rejects_unrepresentable_arguments() {
        assert_eq!(
            RendezvousServer::push_relay_grant("127.0.0.1:1", "bad uuid", &[0xab; 16], 0, None)
                .await,
            Err(GrantPushError::InvalidUuid)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("127.0.0.1:1", "uuid", &[0xab; 15], 0, None).await,
            Err(GrantPushError::InvalidTargetGuid)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("", "uuid", &[0xab; 16], 0, None).await,
            Err(GrantPushError::NoRelayServer)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("host:not-a-port", "uuid", &[0xab; 16], 0, None)
                .await,
            Err(GrantPushError::InvalidRelayAddress)
        );
    }

    #[test]
    fn relay_command_port_uses_the_entry_port_or_the_deployment_default() {
        assert_eq!(relay_command_port("127.0.0.1:21117"), Some(21117));
        assert_eq!(relay_command_port("[::1]:21117"), Some(21117));
        assert_eq!(
            relay_command_port("relay.example"),
            Some(default_relay_command_port())
        );
        assert_eq!(
            relay_command_port("::1"),
            Some(default_relay_command_port())
        );
        assert_eq!(relay_command_port(""), None);
        assert_eq!(relay_command_port("host:not-a-port"), None);
        assert_eq!(relay_command_port("[::1]junk"), None);
    }

    #[test]
    fn relay_host_strips_an_optional_port() {
        assert_eq!(relay_host("127.0.0.1:21117"), "127.0.0.1");
        assert_eq!(relay_host("[::1]:21117"), "::1");
        assert_eq!(relay_host("relay.example"), "relay.example");
        assert_eq!(relay_host("::1"), "::1");
        assert_eq!(relay_host(" relay.example:21117 "), "relay.example");
    }

    #[tokio::test]
    async fn a_punch_attempt_cannot_be_consumed_by_a_relay_response() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.62:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.63:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        set_relay_servers(&mut ts, vec![relay]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

        // A punch attempt authorizes punch/local replies only. A relay reply
        // carrying a uuid is dropped: it reaches no controller and pushes no
        // grant.
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), target, "", None)
                .await
        );
        assert!(next_tcp_message(&mut controller_end).await.is_none());
        assert!(commands.try_recv().is_err());
        // The punch attempt is still available for the punch reply.
        assert!(ts.server.attempts.lock().await.punch_matches(
            controller,
            "123456789",
            &[],
            Instant::now()
        ));
    }

    #[tokio::test]
    async fn hole_sent_and_local_addr_require_an_authorized_attempt() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.40:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let mut client_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        let controller = client_socket.local_addr().unwrap();

        // No attempt: both replies are dropped silently.
        assert!(punch_hole_sent_response(
            &mut client_socket,
            &mut ts.server,
            "123456789",
            controller
        )
        .await
        .is_none());
        assert!(
            local_addr_response(&mut client_socket, &mut ts.server, "123456789", controller)
                .await
                .is_none()
        );

        // An attempt for another controller does not authorize this one.
        let other: SocketAddr = "127.0.0.41:5000".parse().unwrap();
        let (_, to) = punch_request(&mut ts.server, "123456789", other).await;
        assert_eq!(to, Some(target));
        assert!(punch_hole_sent_response(
            &mut client_socket,
            &mut ts.server,
            "123456789",
            controller
        )
        .await
        .is_none());

        // The same controller's authorized request is answered.
        let (_, to) = punch_request(&mut ts.server, "123456789", controller).await;
        assert_eq!(to, Some(target));
        assert!(punch_hole_sent_response(
            &mut client_socket,
            &mut ts.server,
            "123456789",
            controller
        )
        .await
        .is_some());
        assert!(
            local_addr_response(&mut client_socket, &mut ts.server, "123456789", controller)
                .await
                .is_some()
        );
    }

    #[tokio::test]
    async fn admission_attempts_are_route_bound_expire_consume_and_stay_bounded() {
        let now = Instant::now();
        let controller: SocketAddr = "127.0.0.1:5000".parse().unwrap();
        let target: SocketAddr = "127.0.0.2:5000".parse().unwrap();
        let guid = vec![0xab; 16];
        let base = Attempt {
            controller,
            target_id: "123456789".to_owned(),
            target_guid: guid.clone(),
            target_addr: target,
            route: AdmissionRoute::Punch,
            relay_uuid: String::new(),
            relay_server: String::new(),
            expires: now + ATTEMPT_TTL,
        };

        // A punch attempt answers punch/local replies only.
        let mut attempts = AdmissionAttempts::default();
        attempts.record(base.clone(), now);
        assert!(attempts.punch_matches(controller, "123456789", &guid, now));
        assert!(!attempts.punch_matches(controller, "123456789", &[0u8; 16], now));
        assert!(attempts
            .take_relay_match(target, controller, "123456789", "", now)
            .is_none());

        // Expired at the boundary, and purged on lookup.
        let later = now + ATTEMPT_TTL + Duration::from_millis(1);
        assert!(!attempts.punch_matches(controller, "123456789", &guid, later));
        assert!(attempts.entries.is_empty());

        // A relay attempt answers relay replies only, once: the match is
        // consumed, a mismatching uuid or target id is not matched, and the
        // sender IP must be the recorded target's.
        let mut relay = AdmissionAttempts::default();
        relay.record(
            Attempt {
                route: AdmissionRoute::Relay,
                relay_uuid: "relay".to_owned(),
                relay_server: "relay.example:21117".to_owned(),
                ..base.clone()
            },
            now,
        );
        assert!(!relay.punch_matches(controller, "123456789", &guid, now));
        assert!(relay
            .take_relay_match(target, controller, "123456789", "other", now)
            .is_none());
        assert!(relay
            .take_relay_match(target, controller, "987654321", "relay", now)
            .is_none());
        assert!(relay
            .take_relay_match(
                "127.0.0.3:5000".parse().unwrap(),
                controller,
                "123456789",
                "relay",
                now
            )
            .is_none());
        let matched = relay
            .take_relay_match(target, controller, "123456789", "relay", now)
            .unwrap();
        assert_eq!(matched.relay_server, "relay.example:21117");
        assert!(relay
            .take_relay_match(target, controller, "123456789", "relay", now)
            .is_none());

        // A punch attempt never satisfies a relay reply, even one that brings
        // a uuid: only a relay-route attempt authorizes RelayResponse.
        let mut punch = AdmissionAttempts::default();
        punch.record(base.clone(), now);
        assert!(punch
            .take_relay_match(target, controller, "123456789", "", now)
            .is_none());
        assert!(punch
            .take_relay_match(target, controller, "123456789", "punch-uuid", now)
            .is_none());
        assert!(punch.punch_matches(controller, "123456789", &guid, now));

        // Bounded: extra inserts evict instead of growing.
        for i in 0..MAX_ATTEMPTS + 10 {
            attempts.record(
                Attempt {
                    target_id: i.to_string(),
                    target_guid: Vec::new(),
                    ..base.clone()
                },
                now,
            );
        }
        assert_eq!(attempts.entries.len(), MAX_ATTEMPTS);
    }

    /// A gated sweep may leave an expired attempt in the map for a moment; it
    /// must still never authorize a reply.
    #[tokio::test]
    async fn an_expired_attempt_is_unmatched_before_the_gated_sweep_runs() {
        let now = Instant::now();
        let controller: SocketAddr = "127.0.0.1:5000".parse().unwrap();
        let target: SocketAddr = "127.0.0.2:5000".parse().unwrap();
        let guid = vec![0xab; 16];
        let mut attempts = AdmissionAttempts::default();
        attempts.record(
            Attempt {
                controller,
                target_id: "123456789".to_owned(),
                target_guid: guid.clone(),
                target_addr: target,
                route: AdmissionRoute::Punch,
                relay_uuid: String::new(),
                relay_server: String::new(),
                expires: now + ATTEMPT_TTL,
            },
            now,
        );
        for attempt in attempts.entries.values_mut() {
            attempt.expires = now - Duration::from_millis(1);
        }
        // Inside the sweep interval: no purge, but the expiry check refuses.
        assert!(!attempts.punch_matches(controller, "123456789", &guid, now));
        assert_eq!(attempts.entries.len(), 1);
        // After it the sweep reclaims the entry.
        assert!(!attempts.punch_matches(
            controller,
            "123456789",
            &guid,
            now + Duration::from_secs(2)
        ));
        assert!(attempts.entries.is_empty());
    }

    #[tokio::test]
    async fn a_token_with_a_space_is_refused_before_the_policy() {
        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.42:5000".parse().unwrap();
        let client: SocketAddr = "127.0.0.43:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", addr).await;
        ts.policy.set_admission(Some(true));

        let (msg, to) =
            punch_request_with_token(&mut ts.server, "123456789", client, "abc def").await;
        assert!(to.is_none());
        assert_eq!(
            punch_response(msg).other_failure,
            "Token error, please log out and log back in!"
        );
        assert!(ts.policy.admission_calls().is_empty());
    }

    // ---- Restored admission, metrics and registration-bound coverage ----

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    fn admission_limits(connections: usize, per_ip: usize) -> AdmissionLimits {
        AdmissionLimits {
            max_connections: connections,
            max_connections_per_ip: per_ip,
        }
    }

    #[test]
    fn connection_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(admission_limits(2, 100)));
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
        let admission = Arc::new(Admission::new(admission_limits(100, 2)));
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
        let admission = Arc::new(Admission::new(admission_limits(100, 1)));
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
        let admission = Arc::new(Admission::new(admission_limits(1, 1)));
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

    #[tokio::test]
    async fn ws_map_entry_is_removed_only_by_a_ws_connection() {
        let map: Mutex<HashMap<SocketAddr, u32>> = Mutex::new(HashMap::new());
        let addr: SocketAddr = "198.51.100.9:4000".parse().unwrap();
        let other: SocketAddr = "198.51.100.10:4000".parse().unwrap();
        {
            let mut map = map.lock().await;
            map.insert(addr, 1);
            map.insert(other, 2);
        }
        // A TCP connection ending at the same address must not remove the WS
        // connection's parked entry.
        assert!(!remove_ws_entry(&map, addr, false).await);
        assert!(map.lock().await.contains_key(&addr));
        assert!(remove_ws_entry(&map, addr, true).await);
        // Removing twice is a no-op, and the other connection's entry survives.
        assert!(!remove_ws_entry(&map, addr, true).await);
        let map = map.lock().await;
        assert_eq!(map.len(), 1);
        assert!(map.contains_key(&other));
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
        let raw = server.check_cmd(b"metrics").await;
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
        let ts = test_server().await;
        let value = metrics(&ts.server).await;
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
            ts.server.tx.max_capacity() as u64
        );
        assert_eq!(
            value["punch_tasks_limit"],
            MAX_CONCURRENT_PUNCH_TASKS as u64
        );
    }

    #[tokio::test]
    async fn metrics_counters_track_admission_state() {
        init_start_time();
        let ts = test_server().await;
        let admission = admission();
        let before = metrics(&ts.server).await["connections"].as_u64().unwrap();
        let connection = admission.try_connection().unwrap();
        let ip_guard = admission.try_ip(ip("203.0.113.77")).unwrap();
        let value = metrics(&ts.server).await;
        assert_eq!(value["connections"].as_u64().unwrap(), before + 1);
        assert_eq!(value["per_ip_entries"].as_u64(), Some(1));
        drop((connection, ip_guard));
        let value = metrics(&ts.server).await;
        assert_eq!(value["connections"].as_u64().unwrap(), before);
        assert_eq!(value["per_ip_entries"].as_u64(), Some(0));
    }

    #[tokio::test]
    async fn metrics_omits_unavailable_fields_instead_of_zeroing_them() {
        init_start_time();
        let ts = test_server().await;
        assert!(metrics(&ts.server).await.get("registered_peers").is_some());
        // An unreadable database means the persisted peer count is unknown:
        // the field is omitted, never reported as zero.
        ts.server.pm.db.close_for_test();
        let value = metrics(&ts.server).await;
        assert!(
            value.get("registered_peers").is_none(),
            "registered_peers must be omitted when the database cannot be read: {value}"
        );
        // The rest of the document is still served.
        assert!(value.get("online_peers").is_some());
        assert!(value.get("peers_in_memory").is_some());
    }

    #[tokio::test]
    async fn metrics_command_parses_through_the_admin_cli() {
        init_start_time();
        let ts = test_server().await;
        assert!(
            ts.server.check_cmd(b"h").await.contains("metrics"),
            "help must list metrics"
        );
        // The Go API sends the command and its (empty) argument
        // space-separated; the first token selects the command.
        let raw = ts.server.check_cmd(b"metrics ").await;
        assert!(raw.trim_start().starts_with('{'));
        metrics(&ts.server).await;
    }

    #[tokio::test]
    async fn invalid_registration_is_rejected_without_a_db_write() {
        let mut ts = test_server().await;
        let addr: SocketAddr = "198.51.100.70:21116".parse().unwrap();
        let cases = vec![
            register_pk_msg(
                "12345",
                "",
                &Bytes::from_static(b"uuid"),
                &Bytes::from_static(b"pk"),
            ),
            register_pk_msg(
                &"1".repeat(MAX_ID_BYTES + 1),
                "",
                &Bytes::from_static(b"uuid"),
                &Bytes::from_static(b"pk"),
            ),
            register_pk_msg(
                "12345\n",
                "",
                &Bytes::from_static(b"uuid"),
                &Bytes::from_static(b"pk"),
            ),
            register_pk_msg(
                "12345 id",
                "",
                &Bytes::from_static(b"uuid"),
                &Bytes::from_static(b"pk"),
            ),
            register_pk_msg("123456", "", &Bytes::new(), &Bytes::from_static(b"pk")),
            register_pk_msg(
                "123456",
                "",
                &Bytes::from(vec![1; MAX_UUID_BYTES + 1]),
                &Bytes::from_static(b"pk"),
            ),
            register_pk_msg("123456", "", &Bytes::from_static(b"uuid"), &Bytes::new()),
            register_pk_msg(
                "123456",
                "",
                &Bytes::from_static(b"uuid"),
                &Bytes::from(vec![1; MAX_PK_BYTES + 1]),
            ),
        ];
        for case in cases {
            assert_eq!(
                register(&mut ts.server, addr, case).await,
                register_pk_response::Result::INVALID_ID_FORMAT
            );
        }
        assert_eq!(ts.server.pm.db.count_peers().await.unwrap(), 0);
        assert!(!ts.server.pm.is_in_memory("123456").await);
    }

    #[tokio::test]
    async fn hostname_length_id_is_accepted() {
        let mut ts = test_server().await;
        // hbb_common can derive the id from the hostname; 255 bytes is the
        // DNS hostname limit on macOS and Windows, so a smaller bound would
        // refuse real clients.
        let id = "a".repeat(255);
        let addr: SocketAddr = "198.51.100.71:21116".parse().unwrap();
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg(
                    &id,
                    "",
                    &Bytes::from_static(b"uuid"),
                    &Bytes::from_static(b"pk")
                )
            )
            .await,
            register_pk_response::Result::OK
        );
        assert_eq!(ts.server.pm.db.count_peers().await.unwrap(), 1);
    }

    async fn ws_tcp_pair() -> (TcpStream, TcpStream, SocketAddr) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let connect = TcpStream::connect(addr);
        let accept = listener.accept();
        let (accepted, client) = tokio::join!(accept, connect);
        (accepted.unwrap().0, client.unwrap(), addr)
    }

    /// Restores `ALWAYS_USE_RELAY` on drop, so a panic cannot leak the
    /// process-global flag into other tests.
    struct AlwaysUseRelayGuard(bool);

    impl AlwaysUseRelayGuard {
        fn set(value: bool) -> Self {
            Self(ALWAYS_USE_RELAY.swap(value, Ordering::SeqCst))
        }
    }

    impl Drop for AlwaysUseRelayGuard {
        fn drop(&mut self) {
            ALWAYS_USE_RELAY.store(self.0, Ordering::SeqCst);
        }
    }

    #[tokio::test]
    async fn upgrade_times_out_when_the_peer_stalls() {
        use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};

        let (server, _client, addr) = ws_tcp_pair().await;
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
        use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};

        let (server, mut client, addr) = ws_tcp_pair().await;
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
        use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};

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
            .send(tungstenite::Message::Binary(vec![7u8; cap].into()))
            .await
            .unwrap();
        match server.next().await.unwrap().unwrap() {
            tungstenite::Message::Binary(bytes) => assert_eq!(bytes.len(), cap),
            other => panic!("unexpected message: {:?}", other),
        }
        // One byte over is refused instead of being buffered.
        let _ = client
            .send(tungstenite::Message::Binary(vec![7u8; cap + 1].into()))
            .await;
        let err = server.next().await.unwrap().unwrap_err();
        assert!(
            matches!(err, tungstenite::Error::Capacity(_)),
            "unexpected error: {err}"
        );
    }
    #[test]
    fn require_kx_v1_parses_strictly() {
        for value in ["", "Y", "y", " Y "] {
            assert!(
                parse_require_kx_v1(value).unwrap(),
                "accepted {value:?} as on"
            );
        }
        for value in ["N", "n", " N "] {
            assert!(
                !parse_require_kx_v1(value).unwrap(),
                "accepted {value:?} as off"
            );
        }
        for invalid in ["maybe", "2", "true"] {
            let err = parse_require_kx_v1(invalid).unwrap_err().to_string();
            assert!(
                err.contains("REQUIRE_KX_V1") && err.contains("Y/N"),
                "unclear error for {invalid:?}: {err}"
            );
        }
    }

    #[test]
    fn require_kx_v1_needs_a_usable_signing_key() {
        // Off: the key state stays irrelevant, as before.
        assert!(check_require_kx_v1_key(false, "", false).is_ok());
        assert!(check_require_kx_v1_key(false, "key", true).is_ok());
        // On: only a non-empty key with its private signing part is usable.
        assert!(check_require_kx_v1_key(true, "key", true).is_ok());
        for (key, has_sk) in [("", true), ("key", false), ("", false)] {
            let err = check_require_kx_v1_key(true, key, has_sk)
                .unwrap_err()
                .to_string();
            assert!(
                err.contains("REQUIRE_KX_V1") && err.contains("private signing key"),
                "unclear error: {err}"
            );
        }
    }
    #[test]
    fn relay_check_addr_brackets_bare_ipv6() {
        let port = config::RELAY_PORT;
        assert_eq!(
            relay_check_addr("2001:db8::1"),
            format!("[2001:db8::1]:{port}")
        );
        assert_eq!(
            relay_check_addr("[2001:db8::1]:21117"),
            "[2001:db8::1]:21117"
        );
        assert_eq!(
            relay_check_addr("relay.example.invalid"),
            format!("relay.example.invalid:{port}")
        );
        assert_eq!(relay_check_addr("192.0.2.1"), format!("192.0.2.1:{port}"));
        assert_eq!(relay_check_addr("192.0.2.1:21117"), "192.0.2.1:21117");
    }
}
