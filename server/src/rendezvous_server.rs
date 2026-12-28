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
        io::{AsyncReadExt, AsyncWriteExt},
        net::{TcpListener, TcpStream},
        sync::{mpsc, Mutex, OwnedSemaphorePermit, Semaphore},
        time::{interval, Duration, MissedTickBehavior},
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
const REG_TIMEOUT: i32 = REG_TIMEOUT_MS as i32;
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
// Concurrent database-backed punch-hole lookups. Without a cap, every
// datagram for an id not in memory spawns a task.
const MAX_CONCURRENT_PUNCH_TASKS: usize = 256;
const WS_RENDEZVOUS_QUEUE: usize = 32;
const WS_RENDEZVOUS_SEND_TIMEOUT_MS: u64 = 3_000;
// A native TCP signaling sink is kept for the lifetime of a WebRTC session, so
// every write to it is bounded: one peer that stops reading must not hold the
// sink (or the rendezvous route waiting on it) forever.
const TCP_SIGNALING_SEND_TIMEOUT_MS: u64 = 3_000;
// The consumer loop and every connection task feed this queue. Each entry is
// one small protobuf control message plus its destination address, so the
// bound caps the queue at roughly a few MiB no matter how many peers connect.
const DATA_CHANNEL_CAPACITY: usize = 1024;
// hbbs only sends small control messages. A peer that stops reading must not
// pin a connection task forever: 30 s matches the existing read timeout and is
// far beyond what a healthy client needs for a control message.
const SEND_TIMEOUT_MS: u64 = 30_000;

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
static ALWAYS_USE_RELAY: AtomicBool = AtomicBool::new(false);
static MUST_LOGIN: AtomicBool = AtomicBool::new(false);
lazy_static::lazy_static! {
    static ref PUNCH_GATE: PunchGate = PunchGate::new(MAX_CONCURRENT_PUNCH_TASKS);
    static ref ADMISSION: Arc<Admission> = Arc::new(Admission::new(AdmissionLimits::default()));
}
static PUNCH_DROPS: DropCounter = DropCounter::new("punch-hole lookup (task cap)");
static INVALID_REGISTRATIONS: DropCounter = DropCounter::new("invalid registration");
static DATA_DROPS: DropCounter = DropCounter::new("rendezvous control message (queue full)");
static ADMISSION_REJECTIONS: DropCounter = DropCounter::new("admission rejection");

// Admission defaults. These are protective infrastructure bounds, not
// licensing quotas; they are independent of any commercial entitlement.
const DEFAULT_MAX_CONNECTIONS: usize = 2048;
// hbbs connections are long-lived per device and whole NAT organizations
// share one source address, so the per-IP bound stays generous.
const DEFAULT_MAX_CONNECTIONS_PER_IP: usize = 512;

/// Parse one admission cap: unset or empty keeps the default, an explicit
/// value must be a positive integer (an invalid one aborts startup instead of
/// silently becoming the default).
fn parse_admission_limit(name: &str, default: usize) -> ResultType<usize> {
    admission_limit(name, env_with_dash_alias(name), default)
}

fn admission_limit(name: &str, raw: Option<String>, default: usize) -> ResultType<usize> {
    match raw {
        None => Ok(default),
        Some(raw) if raw.trim().is_empty() => Ok(default),
        Some(raw) => match raw.trim().parse::<usize>() {
            Ok(value) if value > 0 => Ok(value),
            _ => bail!("{name} must be a positive integer, got {raw:?}"),
        },
    }
}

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
    /// The relay entry has no usable local command port (`HBBR_PORT` is
    /// invalid or unavailable).
    InvalidRelayPort,
    /// The local command port refused, timed out or reset.
    Unreachable,
    /// The command port answered something other than `OK`.
    Rejected,
}

/// One authorized connection attempt: who asked (controller address), which
/// target registration answered (id, GUID and registration address), the
/// route that authorized it, the verified operator, presented session token
/// and switch code, the relay session uuid and relay server for a relay
/// request, and when the authorization ends.
#[derive(Clone)]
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
    /// Verified operator of the presented session token, 0 when anonymous.
    operator: u32,
    /// Session token presented with the request. Kept in memory only: it is
    /// never logged, and [`Debug`] redacts it.
    token: String,
    /// Switch code presented with the request, kept for the Relay
    /// re-admission. Like the token it is memory-only and redacted.
    switch_code: String,
    /// The target already answered this attempt with a relay decision that
    /// was granted and forwarded. A repeat must not mint another grant or
    /// forward again.
    relay_replied: bool,
    expires: Instant,
}

impl std::fmt::Debug for Attempt {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Attempt")
            .field("controller", &self.controller)
            .field("target_id", &self.target_id)
            .field("target_guid", &self.target_guid)
            .field("target_addr", &self.target_addr)
            .field("route", &self.route)
            .field("relay_uuid", &self.relay_uuid)
            .field("relay_server", &self.relay_server)
            .field("operator", &self.operator)
            .field("token", &"<redacted>")
            .field("switch_code", &"<redacted>")
            .field("relay_replied", &self.relay_replied)
            .field("expires", &self.expires)
            .finish()
    }
}

/// Bounded authorizations for the replies that disclose an address or a
/// relay. A reply is forwarded only for a live attempt recorded when its
/// request was allowed, so a peer cannot make HBBS answer a controller that
/// never asked for it.
#[derive(Default)]
struct AdmissionAttempts {
    entries: HashMap<u64, Attempt>,
    next_key: u64,
}

impl AdmissionAttempts {
    fn purge(&mut self, now: Instant) {
        self.entries.retain(|_, attempt| attempt.expires > now);
    }

    fn record(&mut self, attempt: Attempt, now: Instant) {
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
        self.purge(now);
        let controller = try_into_v4(controller);
        self.entries.values().any(|attempt| {
            matches!(attempt.route, AdmissionRoute::Punch | AdmissionRoute::Local)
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
        self.purge(now);
        let controller = try_into_v4(controller);
        let sender_ip = try_into_v4(sender).ip();
        let key = self.entries.iter().find_map(|(key, attempt)| {
            (attempt.route == AdmissionRoute::Relay
                && try_into_v4(attempt.controller) == controller
                && try_into_v4(attempt.target_addr).ip() == sender_ip
                && (target_id.is_empty() || attempt.target_id == target_id)
                && (relay_uuid.is_empty() || attempt.relay_uuid == relay_uuid))
                .then_some(*key)
        })?;
        self.entries.remove(&key)
    }

    /// Select the live punch/local attempt that a target's relay decision
    /// answers. The attempt is not marked here: a failed admission, grant push
    /// or send leaves it reusable, and [`Self::mark_punch_relay_replied`]
    /// closes every equivalent attempt only after the reply was granted and
    /// forwarded.
    ///
    /// The reply arrives on the target's own connection, so only its IP can be
    /// bound to the attempt's target registration. The claimed controller must
    /// be the attempt's controller, and the relay uuid must be non-empty: a
    /// punch decision alone never becomes a relay.
    ///
    /// Several matching attempts are ordinary punch retries when they are
    /// equivalent (same target GUID, operator, token and switch code). The
    /// relay server is deliberately not part of that key: HBBS rotates it per
    /// punch request, so retries can differ only in the internal relay choice.
    /// The attempt with the newest expiry is used, and its relay server is the
    /// one forwarded. Attempts that differ materially are ambiguous and are
    /// dropped rather than guessed.
    fn take_punch_relay_match(
        &mut self,
        sender: SocketAddr,
        controller: SocketAddr,
        relay_uuid: &str,
        now: Instant,
    ) -> Option<Attempt> {
        self.purge(now);
        if relay_uuid.is_empty() {
            return None;
        }
        let controller = try_into_v4(controller);
        let sender_ip = try_into_v4(sender).ip();
        let mut matched = self.entries.iter().filter(|(_, attempt)| {
            !attempt.relay_replied
                && matches!(attempt.route, AdmissionRoute::Punch | AdmissionRoute::Local)
                && try_into_v4(attempt.controller) == controller
                && try_into_v4(attempt.target_addr).ip() == sender_ip
        });
        let mut chosen = matched.next()?.1;
        for (_, attempt) in matched {
            if attempt.target_guid != chosen.target_guid
                || attempt.operator != chosen.operator
                || attempt.token != chosen.token
                || attempt.switch_code != chosen.switch_code
            {
                log::debug!("Drop relay response: conflicting punch attempts match");
                return None;
            }
            if attempt.expires > chosen.expires {
                chosen = attempt;
            }
        }
        Some(chosen.clone())
    }

    /// Mark every attempt equivalent to `matched` as relay-replied, in one
    /// lock operation. Equivalent means the same controller, target
    /// registration IP, target GUID, operator, token and switch code: exactly
    /// the set one relay decision could have matched (the relay server is
    /// excluded because HBBS rotates it per punch request). A repeat then
    /// cannot mint another grant or forward again.
    fn mark_punch_relay_replied(&mut self, matched: &Attempt) {
        let controller = try_into_v4(matched.controller);
        let target_ip = try_into_v4(matched.target_addr).ip();
        for attempt in self.entries.values_mut() {
            if !attempt.relay_replied
                && matches!(attempt.route, AdmissionRoute::Punch | AdmissionRoute::Local)
                && try_into_v4(attempt.controller) == controller
                && try_into_v4(attempt.target_addr).ip() == target_ip
                && attempt.target_guid == matched.target_guid
                && attempt.operator == matched.operator
                && attempt.token == matched.token
                && attempt.switch_code == matched.switch_code
            {
                attempt.relay_replied = true;
            }
        }
    }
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

/// The relay request as the target device may see it: the controller's session
/// material (bearer token, permission overrides, audit context) is cleared,
/// because the target must not receive the controller's live session and the
/// relay server supplies those values itself. The licence key and the switch
/// code stay part of the relayed handshake.
fn relay_request_for_peer(request: RequestRelay, addr: SocketAddr) -> RequestRelay {
    RequestRelay {
        socket_addr: AddrMangle::encode(addr).into(),
        token: String::new(),
        control_permissions: MessageField::none(),
        controlled_context: MessageField::none(),
        ..request
    }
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
    policy: Arc<dyn RegistrationPolicy>,
    /// Local HBBR command port for relay grants, resolved once at startup
    /// from `HBBR_PORT` (the single owner). `None` when that value is
    /// unusable: grants then fail closed instead of using another port.
    relay_command_port: Option<u16>,
    /// Outstanding WebRTC offers, keyed by the offerer's DTLS fingerprint.
    webrtc_routes: Arc<Mutex<HashMap<String, WebRtcRoute>>>,
    // Direct peers allowed to supply X-Real-IP/X-Forwarded-For. Empty by
    // default: forwarded client addresses are ignored.
    trusted_proxies: Arc<Vec<IpNetwork>>,
    // Registration work allowed at once, across UDP, TCP and WS; see
    // handle_register_pk. `registration_limit` is that semaphore's total,
    // which the semaphore itself does not expose.
    registration_slots: Arc<Semaphore>,
    registration_limit: usize,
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
        let admission_limits = AdmissionLimits {
            max_connections: parse_admission_limit(
                "HBBS_MAX_CONNECTIONS",
                DEFAULT_MAX_CONNECTIONS,
            )?,
            max_connections_per_ip: parse_admission_limit(
                "HBBS_MAX_CONNECTIONS_PER_IP",
                DEFAULT_MAX_CONNECTIONS_PER_IP,
            )?,
        };
        log::info!(
            "HBBS_MAX_CONNECTIONS={}, HBBS_MAX_CONNECTIONS_PER_IP={}",
            admission_limits.max_connections,
            admission_limits.max_connections_per_ip
        );
        admission().set_limits(admission_limits);
        // The IP tracking maps are bounded by this cap and swept every
        // IP_TRACKING_SWEEP_SECS; see peer.rs.
        set_max_tracked_ips(positive_usize_or_default(
            "HBBS_MAX_TRACKED_IPS",
            std::env::var("HBBS_MAX_TRACKED_IPS")
                .or_else(|_| std::env::var("HBBS-MAX-TRACKED-IPS"))
                .ok(),
            DEFAULT_MAX_TRACKED_IPS,
        ));
        log::info!("HBBS_MAX_TRACKED_IPS: {}", max_tracked_ips());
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
        let relay_command_port = local_relay_command_port_from_env();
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
            relay_command_port,
            webrtc_routes: Arc::new(Mutex::new(HashMap::new())),
            trusted_proxies,
            registration_slots: Arc::new(Semaphore::new(DEFAULT_MAX_CONCURRENT_REGISTRATIONS)),
            registration_limit: DEFAULT_MAX_CONCURRENT_REGISTRATIONS,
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
        // The database is authoritative: evict idle entries so the in-memory
        // map stays bounded by recent activity instead of every id ever seen.
        // Spawned after every fallible startup step and aborted below, so a
        // failed startup or shutdown cannot leak the task.
        let sweep_task = spawn_peer_sweeper(rs.pm.clone());
        // Expire and cap the IP tracking maps on a timer instead of only when
        // the next new source happens to arrive.
        let ip_sweep_task = spawn_ip_tracking_sweeper();
        // One batched conditional UPDATE per second instead of one per
        // registration packet; see `PeerMap::flush_last_seen`.
        let last_seen_task = rs.pm.spawn_last_seen_flusher();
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
        let result = tokio::select!(
            res = main_task => res,
            res = listen_signal => res,
        );
        sweep_task.abort();
        ip_sweep_task.abort();
        last_seen_task.abort();
        result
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
        let admission = admission();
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
                            self.handle_listener2(stream, addr, &admission).await;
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
                            self.handle_listener(stream, addr, key, true, &admission).await;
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
                            self.handle_listener(WsStream::Tcp(stream), addr, key, false, &admission)
                                .await;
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
                    // The uuid is HBBR's pairing key and its grant grammar is
                    // the accepted domain, so a value HBBR could never pair is
                    // dropped before anything is recorded or forwarded.
                    if !rf.uuid.is_empty()
                        && crate::command_line::parse_relay_uuid(&rf.uuid).is_err()
                    {
                        log::warn!(
                            "Relay request from {} dropped: invalid relay uuid ({} bytes)",
                            addr,
                            rf.uuid.len()
                        );
                        return false;
                    }
                    // there maybe several attempt, so sink can be none
                    // The peer's answer is addressed back here: index the route.
                    if let Some(tx) = ws_tx {
                        self.publish_ws_route(addr, tx).await;
                    } else if let Some(sink) = sink.take() {
                        self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
                    }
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
                    // Silent drop for a target that is not a fresh, enabled
                    // registration: RequestRelay has no failure field.
                    if let Some(peer) = self.admitted_peer(&rf.id, true).await {
                        let guid = peer.read().await.guid.clone();
                        let peer_addr = peer.read().await.socket_addr;
                        let switch_code = if rf.switch_code.is_empty() {
                            None
                        } else {
                            Some(rf.switch_code.as_str())
                        };
                        // One semantic decision for the connection; a deny and
                        // an unavailable policy are the same refusal. The
                        // answer's commercial context rides along with the
                        // grant, never as a second decision.
                        let admission = self
                            .policy
                            .admission(
                                &guid,
                                operator_id,
                                AdmissionRoute::Relay,
                                token,
                                switch_code,
                            )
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
                            self.relay_selection(self.get_relay_server(addr.ip(), peer_addr.ip()))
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
                                self.relay_command_port,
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
                                operator: operator_id,
                                // This path never re-admits from the attempt,
                                // so the controller's session is not kept.
                                token: String::new(),
                                switch_code: String::new(),
                                relay_replied: false,
                                expires: Instant::now() + ATTEMPT_TTL,
                            },
                            Instant::now(),
                        );
                        let mut msg_out = RendezvousMessage::new();
                        rf.relay_server = relay_server;
                        msg_out.set_request_relay(relay_request_for_peer(rf, addr));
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
                    // sink). An explicit relay attempt is matched first and is
                    // consumed on a match, so one relay reply cannot be
                    // replayed.
                    let id = rr.id().to_owned();
                    let relay_uuid = rr.uuid.clone();
                    let now = Instant::now();
                    let relay_attempt = self.attempts.lock().await.take_relay_match(
                        addr,
                        addr_b,
                        &id,
                        &relay_uuid,
                        now,
                    );
                    let mut punch_initiated = false;
                    let attempt = match relay_attempt {
                        Some(attempt) => attempt,
                        None => {
                            // The stock client's punch-initiated relay
                            // decision answers a punch/local attempt, but it
                            // is admitted again on the Relay route: a punch
                            // decision alone never becomes a relay.
                            let Some(attempt) = self.attempts.lock().await.take_punch_relay_match(
                                addr,
                                addr_b,
                                &relay_uuid,
                                now,
                            ) else {
                                log::debug!(
                                    "Drop relay response without a live authorized attempt"
                                );
                                return false;
                            };
                            punch_initiated = true;
                            // The attempt was authorized for one registration;
                            // a re-registered target does not inherit it.
                            match self.admitted_peer(&attempt.target_id, false).await {
                                Some(peer) if peer.read().await.guid == attempt.target_guid => {}
                                _ => {
                                    log::debug!(
                                        "Drop relay response for a changed registration {}",
                                        attempt.target_id
                                    );
                                    self.refuse_punch_relay(addr_b).await;
                                    return false;
                                }
                            }
                            let token = if attempt.token.is_empty() {
                                None
                            } else {
                                Some(attempt.token.as_str())
                            };
                            // The switch code presented with the punch keeps
                            // its authorization on the relay decision.
                            let switch_code = if attempt.switch_code.is_empty() {
                                None
                            } else {
                                Some(attempt.switch_code.as_str())
                            };
                            let admission = self
                                .policy
                                .admission(
                                    &attempt.target_guid,
                                    attempt.operator,
                                    AdmissionRoute::Relay,
                                    token,
                                    switch_code,
                                )
                                .await;
                            let Some(admission) = admission.filter(|answer| answer.is_allowed())
                            else {
                                log::debug!(
                                    "Punch-initiated relay for {} not permitted",
                                    attempt.target_id
                                );
                                self.refuse_punch_relay(addr_b).await;
                                return false;
                            };
                            // Split the scope's channel cap across the
                            // configured relay nodes exactly like the relay
                            // request path: the punch-selected server keeps its
                            // node identity, and an unprovable share is refused
                            // instead of granted uncapped.
                            let relay = if attempt.relay_server == self.inner.local_ip {
                                self.lan_relay_selection()
                            } else {
                                self.relay_selection(attempt.relay_server.clone())
                            };
                            let mut commercial = admission.commercial.clone();
                            if !apply_channel_share(&mut commercial, &relay) {
                                log::warn!(
                                    "Punch-initiated relay for {} refused: no share of the channel cap on {} ({} of {} nodes)",
                                    attempt.target_id,
                                    relay.server,
                                    relay.index,
                                    relay.nodes
                                );
                                self.refuse_punch_relay(addr_b).await;
                                return false;
                            }
                            // HBBR pairs only legs whose uuid it was granted:
                            // deliver the create-once grant before forwarding
                            // anything.
                            if Self::push_relay_grant(
                                &attempt.relay_server,
                                self.relay_command_port,
                                &relay_uuid,
                                &attempt.target_guid,
                                attempt.operator,
                                commercial.as_ref(),
                            )
                            .await
                            .is_err()
                            {
                                log::warn!(
                                    "Relay response for {} refused: relay grant not delivered",
                                    attempt.target_id
                                );
                                self.refuse_punch_relay(addr_b).await;
                                return false;
                            }
                            attempt
                        }
                    };
                    // An explicit relay attempt's registration is re-checked
                    // here, right before forwarding; the punch path checked it
                    // before its second admission and grant push.
                    if matches!(attempt.route, AdmissionRoute::Relay) {
                        match self.admitted_peer(&attempt.target_id, false).await {
                            Some(peer) if peer.read().await.guid == attempt.target_guid => {}
                            _ => {
                                log::debug!(
                                    "Drop relay response for a changed registration {}",
                                    attempt.target_id
                                );
                                // Never leave the initiator with a silent close.
                                self.refuse_relay_to(addr_b, &attempt.relay_server).await;
                                return false;
                            }
                        }
                    }
                    rr.socket_addr = Default::default();
                    if !id.is_empty() {
                        match self.get_pk(&rr.version, id.clone()).await {
                            Ok(pk) => rr.set_pk(pk),
                            Err(err) => {
                                log::error!("Failed to sign peer key: {err}");
                                // The stock client ignores refuse_reason on the
                                // punch-initiated path, so answer it visibly.
                                if punch_initiated {
                                    self.refuse_punch_relay(addr_b).await;
                                    return false;
                                }
                                // Answer the initiator instead of closing the
                                // connection: the client bails with refuse_reason,
                                // while a close only costs retries and a timeout.
                                // Keep pk unset so success and refusal fields
                                // never mix.
                                rr.refuse_reason =
                                    String::from("server database error, please retry");
                            }
                        }
                    }
                    // The controller connects to the relay HBBS chose for the
                    // attempt, never to one the target names.
                    let relay_server = attempt.relay_server.clone();
                    if relay_server.is_empty() {
                        log::debug!("Drop relay response without a relay server");
                        if matches!(attempt.route, AdmissionRoute::Relay) {
                            self.refuse_relay_to(addr_b, "").await;
                        } else {
                            self.refuse_punch_relay(addr_b).await;
                        }
                        return false;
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
                    let mut msg_out = RendezvousMessage::new();
                    rr.relay_server = relay_server;
                    msg_out.set_relay_response(rr);
                    let forwarded = if keep_webrtc_signaling {
                        let forwarded = self.send_to_tcp_keep(msg_out, addr_b).await;
                        if !forwarded {
                            log::debug!(
                                "dropping WebRTC relay answer for {} because its TCP signaling connection is gone",
                                addr_b
                            );
                        }
                        forwarded
                    } else {
                        match self.send_to_tcp_sync(msg_out, addr_b).await {
                            Ok(forwarded) => forwarded,
                            Err(err) => {
                                log::debug!("dropping relay answer for {}: {err}", addr_b);
                                false
                            }
                        }
                    };
                    // Close every equivalent punch attempt only now: a failed
                    // admission, grant push or send above left them reusable.
                    // One lock marks the whole equivalent set, and the
                    // create-once grant keeps a concurrent repeat harmless.
                    if punch_initiated && forwarded {
                        self.attempts
                            .lock()
                            .await
                            .mark_punch_relay_replied(&attempt);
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
        let mut routes = self.webrtc_routes.lock().await;
        let Some(session_key) = routes
            .iter()
            .find(|(_, route)| {
                route.expires_at > now
                    && route.peer_id == peer_id
                    && route.initiator_addr == initiator_addr
            })
            .map(|(session_key, _)| session_key.clone())
        else {
            return false;
        };
        let Some(route) = routes.get(&session_key) else {
            return false;
        };
        // Policy can change after registration: retire the route instead of
        // signaling for a session that must now relay.
        if self.relay_required(route.initiator_addr, route.peer_addr) {
            routes.remove(&session_key);
            return false;
        }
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
        // Retire the route if server policy now requires relay.
        if self.relay_required(route.initiator_addr, route.peer_addr) {
            routes.remove(&ice.session_key);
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
        if tx
            .send(Data::Msg(
                Self::register_pk_response_msg(result).into(),
                addr,
            ))
            .await
            .is_err()
        {
            log::debug!("rendezvous control queue closed");
        }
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
        if id.len() < 6 {
            return Err(UUID_MISMATCH);
        }
        // Registration is one operation per id: serialize it on a per-id guard
        // held across the identity check, persistence and publication. Different
        // ids use different guards and stay independent. The guard is not the
        // peer state lock: that one is only held for short in-memory sections
        // below, never across the database write.
        let _registration = self.pm.lock_registration(&id).await;
        // Keep the entry alive while this registration is in flight: eviction
        // must never drop a peer that is about to be registered.
        let _pin = self.pm.pin_registration(&id).await;
        let peer = match self.pm.get_or(&id).await {
            Ok(peer) => peer,
            Err(GetOrError::AtCapacity) => return Err(TOO_FREQUENT),
            Err(GetOrError::Database) => {
                log::error!("Failed to load peer {} from database", id);
                return Err(SERVER_ERROR);
            }
        };
        // Short in-memory section: identity check and rate limit against the
        // accepted state. The peer lock is released before any database await.
        let (changed, ip_changed, prev_socket_addr) = {
            let mut peer = peer.write().await;
            let (changed, ip_changed) = if peer.uuid.is_empty() {
                (true, false)
            } else {
                // A changed ip and key for the same identity is decided in
                // `update_pk` after the registration policy: the policy gate
                // must run before the stock UUID_MISMATCH answer.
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
                    return Err(UUID_MISMATCH);
                }
                // A changed key for the same identity is decided under the
                // peer write lock in `update_pk`, together with the stock
                // ip/pk rule. HBBS-local registration mutations are serialized
                // there, but API-side assignment changes are not
                // distributed-locked with HBBS: the policy answer is a
                // snapshot, and the residual window is bounded and
                // fail-closed.
                let ip_changed = peer.info.ip != ip;
                (
                    peer.uuid != rk.uuid || peer.pk != rk.pk || ip_changed,
                    ip_changed,
                )
            };
            let mut req_pk = peer.reg_pk;
            if req_pk.1.elapsed().as_secs() > 6 {
                req_pk.0 = 0;
            } else if req_pk.0 > 2 {
                return Err(TOO_FREQUENT);
            }
            req_pk.0 += 1;
            req_pk.1 = Instant::now();
            peer.reg_pk = req_pk;
            (changed, ip_changed, peer.socket_addr)
        };
        if ip_changed {
            record_ip_change(&id, &ip).await;
        }
        if changed || ws {
            // Update peer info, fix online time not updating during TCP process.
            // The registration is only published after the database confirms
            // it; the registration guard keeps the identity decision above
            // valid until that confirmed state is published.
            match self
                .pm
                .update_pk(
                    id,
                    &peer,
                    addr,
                    rk.uuid,
                    rk.pk,
                    ip,
                    self.policy.as_ref(),
                    prev_socket_addr,
                )
                .await
            {
                register_pk_response::Result::OK => Ok(register_pk_response::Result::OK),
                err => Err(err),
            }
        } else {
            Ok(register_pk_response::Result::OK)
        }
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
            // A registration contact keeps the entry out of the eviction
            // sweep's reach.
            old.stamp.touch_access();
            // A persisted Disable/Enable must reach the cached registration
            // within the bound, without a query per registration packet.
            self.pm.refresh_status_locked(&id, &mut old).await;
            // A RegisterPeer is evidence the device is alive even when it is
            // disabled: presence is the registration contact, not admission.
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
            match self.pm.get(id).await {
                Ok(peer) => peer,
                Err(err) => {
                    log::error!("Failed to load peer {} from database: {}", id, err);
                    return None;
                }
            }
        }?;
        self.pm.refresh_status(id, &peer).await;
        // Resolving the target is an access: keep it cached for its TTL even
        // when the answer below is a refusal.
        self.pm.touch(&peer);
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
        let peer_id = phs.id.clone();
        let webrtc_sdp_answer = phs.webrtc_sdp_answer.clone();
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

    /// Whether server policy requires relay between `initiator` and `peer`.
    ///
    /// This decision is server-owned: a peer-declared ICE policy (`ice_policy`
    /// in the offer envelope), a reported NAT type, or a client `force_relay`
    /// request never widens or narrows it.
    #[inline]
    fn relay_required(&self, initiator: SocketAddr, peer: SocketAddr) -> bool {
        ALWAYS_USE_RELAY.load(Ordering::SeqCst) || (self.is_lan(peer) ^ self.is_lan(initiator))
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
        let peer = match self.pm.get(&id).await {
            Ok(peer) => peer,
            Err(err) => {
                log::error!("Failed to load peer {} from database: {}", id, err);
                let mut msg_out = RendezvousMessage::new();
                msg_out.set_punch_hole_response(PunchHoleResponse {
                    other_failure: String::from("Server database error, please retry!"),
                    ..Default::default()
                });
                return Ok((msg_out, None));
            }
        };
        if let Some(peer) = peer {
            // A persisted Disable/Enable must reach this cached registration
            // within the bound before deciding to punch or relay.
            self.pm.refresh_status(&id, &peer).await;
            // Resolving the target is an access: keep it cached for its TTL.
            self.pm.touch(&peer);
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
            // subject (verified session or anonymous), route, token and switch
            // code. A deny and an unavailable policy are the same refusal, and
            // nothing about the target is disclosed before an allow.
            let switch_code = if ph.switch_code.is_empty() {
                None
            } else {
                Some(ph.switch_code.as_str())
            };
            if !self
                .policy
                .admission(
                    &guid,
                    operator_id,
                    AdmissionRoute::Punch,
                    token,
                    switch_code,
                )
                .await
                .is_some_and(|answer| answer.is_allowed())
            {
                log::debug!("Punch hole request for {} not permitted", id);
                return Ok((punch_not_permitted(), None));
            }
            // Authorize the target's PunchHoleSent/LocalAddr reply for this
            // controller.
            let peer_is_lan = self.is_lan(peer_addr);
            let is_lan = self.is_lan(addr);
            // Do not let the new WebRTC path bypass the existing explicit server
            // relay policy. A symmetric NAT reported by the peer alone is not a
            // prohibition: only server policy and the established LAN boundary
            // suppress the offer here.
            let server_forces_relay = self.relay_required(addr, peer_addr);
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
            // Authorize the target's PunchHoleSent/LocalAddr reply and its
            // later punch-initiated relay decision for this controller. The
            // attempt keeps the verified operator, the presented token (memory
            // only) and the relay server HBBS chose here, so a relay decision
            // is re-admitted for the same subject and forwarded to the same
            // server.
            self.attempts.lock().await.record(
                Attempt {
                    controller: addr,
                    target_id: id.clone(),
                    target_guid: guid,
                    target_addr: peer_addr,
                    route: AdmissionRoute::Punch,
                    relay_uuid: String::new(),
                    relay_server: relay_server.clone(),
                    operator: operator_id,
                    token: ph.token.clone(),
                    switch_code: ph.switch_code.clone(),
                    relay_replied: false,
                    expires: Instant::now() + ATTEMPT_TTL,
                },
                Instant::now(),
            );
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

    /// Deliver to a native-TCP signaling sink or WebSocket route. Reports
    /// whether a route actually accepted the message: `Ok(false)` means the
    /// controller's signaling connection is gone.
    #[inline]
    async fn send_to_tcp_sync(
        &mut self,
        msg: RendezvousMessage,
        addr: SocketAddr,
    ) -> ResultType<bool> {
        let route = self.ws_map.lock().await.get(&try_into_v4(addr)).cloned();
        if let Some(tx) = route {
            return Self::queue_to_ws(tx, msg, addr).map(|_| true);
        }
        let mut sink = self.tcp_punch.lock().await.remove(&try_into_v4(addr));
        Ok(Self::send_to_sink(&mut sink, msg).await)
    }

    /// Refuse one relay request on the controller's sink. The response carries
    /// only a generic reason: no uuid, socket address or key is disclosed
    /// before an allow.
    async fn refuse_relay(&mut self, sink: &mut Option<SharedSink>, addr: SocketAddr) {
        if let Some(sink) = sink.take() {
            self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
        }
        self.refuse_relay_to(addr, "").await;
    }

    /// Refuse one relay reply to the controller with the same generic reason.
    /// The sink, if any, is consumed by the send.
    async fn refuse_relay_to(&mut self, addr: SocketAddr, relay_server: &str) {
        let mut msg_out = RendezvousMessage::new();
        msg_out.set_relay_response(RelayResponse {
            refuse_reason: String::from("Connection not permitted"),
            relay_server: relay_server.to_owned(),
            ..Default::default()
        });
        allow_err!(self.send_to_tcp_sync(msg_out, addr).await);
    }

    /// Refuse one punch-initiated relay decision to the controller. The stock
    /// client reads `other_failure` on this path, not `refuse_reason`, so the
    /// refusal is a PunchHoleResponse with a generic reason: no uuid, address,
    /// key or relay server is disclosed.
    async fn refuse_punch_relay(&mut self, addr: SocketAddr) {
        allow_err!(self.send_to_tcp_sync(punch_not_permitted(), addr).await);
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
        self.send_data(Data::Msg(msg.into(), addr)).await;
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

    fn parse_relay_servers(&mut self, relay_servers: &str) {
        self.relay_servers_configured = relay_servers.to_owned();
        self.set_relay_servers(get_servers(relay_servers, "relay-servers"));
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
    /// the grant: the grant always dials the local command port, so an entry
    /// with another port is a different relay. The port therefore identifies
    /// the entry; when several configured entries share it, the host must
    /// disambiguate. An address with no such unique entry has no provable
    /// share ([`RelaySelection::channel_share`] returns `None`).
    fn lan_relay_selection(&self) -> RelaySelection {
        let server = self.inner.local_ip.clone();
        let configured = self.relay_servers0.as_slice();
        let index = match self.relay_command_port {
            Some(port) => unique_index(configured, |entry| {
                relay_host(entry) == relay_host(&server)
                    && relay_entry_command_port(entry, Some(port)) == Some(port)
            })
            .or_else(|| {
                unique_index(configured, |entry| {
                    relay_entry_command_port(entry, Some(port)) == Some(port)
                })
            })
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
    /// relay hostname/port is what clients are told and is deliberately not
    /// resolved or used for delivery: the grant always dials `127.0.0.1` on
    /// the deployment's `HBBR_PORT` (see [`local_relay_command_port`]).
    /// With HBBR on another node the push reaches only the local command port
    /// (or nothing) and the attempt fails closed; correlating a remote HBBR
    /// would need a wire/contract change. The command channel is the relay
    /// listener itself, gated to loopback and already trusting local
    /// processes; the grant travels in plaintext over that local surface.
    /// See api/README.md and docs/DEPLOYMENT.md.
    async fn push_relay_grant(
        relay_server: &str,
        relay_command_port: Option<u16>,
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
        let Some(port) = relay_command_port else {
            log::warn!(
                "relay grant: local HBBR command port is unavailable; refusing the relay attempt"
            );
            return Err(GrantPushError::InvalidRelayPort);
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
                    "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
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
                    "peer-list <offset> <limit>",
                    "peer-list-lean <offset> <limit>",
                    "peer-status <guid> <0|1>",
                    "peer-delete <guid>",
                )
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
                let peers_in_memory = self.pm.in_memory_count().await;
                let online_peers = self.pm.online_count(REG_TIMEOUT as u128).await;
                let registered_peers = match self.pm.db.count_peers().await {
                    Ok(count) => Some(count),
                    Err(err) => {
                        // Unknown is omitted, never reported as zero.
                        log::debug!("metrics: registered peers unavailable: {}", err);
                        None
                    }
                };
                let ip_blocker_entries = IP_BLOCKER.lock().await.len();
                let ip_changes_entries = IP_CHANGES.lock().await.len();
                let attempt_entries = self.attempts.lock().await.entries.len();
                let webrtc_routes = self.webrtc_routes.lock().await.len();
                let ws_routes = self.ws_map.lock().await.len();
                let tcp_punch_entries = self.tcp_punch.lock().await.len();
                let mut metrics = serde_json::Map::new();
                metrics.insert("version".into(), crate::version::VERSION.into());
                // The HTTP exporter owns the connection, queue and uptime
                // gauges; this command reports only what it does not expose.
                metrics.insert(
                    "registration_slots_limit".into(),
                    (self.registration_limit as u64).into(),
                );
                metrics.insert(
                    "registration_slots_in_flight".into(),
                    ((self.registration_limit - self.registration_slots.available_permits())
                        as u64)
                        .into(),
                );
                metrics.insert("peers_in_memory".into(), (peers_in_memory as u64).into());
                metrics.insert("online_peers".into(), (online_peers as u64).into());
                if let Some(registered_peers) = registered_peers {
                    metrics.insert("registered_peers".into(), registered_peers.into());
                }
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
                    "ip_block_max_burst".into(),
                    (self.ip_block_max_burst as u64).into(),
                );
                metrics.insert(
                    "ip_block_max_ids".into(),
                    (self.ip_block_max_ids as u64).into(),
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
                    "invalid_registrations".into(),
                    (INVALID_REGISTRATIONS.total() as u64).into(),
                );
                metrics.insert(
                    "admission_rejections".into(),
                    (ADMISSION_REJECTIONS.total() as u64).into(),
                );
                metrics.insert(
                    "data_queue_capacity".into(),
                    (DATA_CHANNEL_CAPACITY as u64).into(),
                );
                metrics.insert(
                    "data_queue_drops".into(),
                    (DATA_DROPS.total() as u64).into(),
                );
                metrics.insert("peer_map_limit".into(), (self.pm.max_peers() as u64).into());
                metrics.insert(
                    "peer_map_rejections".into(),
                    (crate::peer::PEER_MAP_REJECTIONS.total() as u64).into(),
                );
                metrics.insert(
                    "registered_peer_limit".into(),
                    (self.pm.max_registered_peers() as u64).into(),
                );
                metrics.insert(
                    "registered_peer_rejections".into(),
                    (crate::peer::REGISTERED_PEER_REJECTIONS.total() as u64).into(),
                );
                metrics.insert("attempt_entries".into(), (attempt_entries as u64).into());
                metrics.insert("attempt_limit".into(), (MAX_ATTEMPTS as u64).into());
                metrics.insert("webrtc_routes".into(), (webrtc_routes as u64).into());
                metrics.insert(
                    "webrtc_routes_limit".into(),
                    (MAX_WEBRTC_ROUTES as u64).into(),
                );
                metrics.insert(
                    "webrtc_routes_per_ip_limit".into(),
                    (MAX_WEBRTC_ROUTES_PER_IP as u64).into(),
                );
                metrics.insert(
                    "webrtc_routes_per_peer_limit".into(),
                    (MAX_WEBRTC_ROUTES_PER_PEER as u64).into(),
                );
                metrics.insert("ws_routes".into(), (ws_routes as u64).into());
                metrics.insert(
                    "tcp_punch_entries".into(),
                    (tcp_punch_entries as u64).into(),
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
                let available = self.registration_slots.available_permits();
                let _ = writeln!(
                    res,
                    "registrations: {}/{}",
                    self.registration_limit - available,
                    self.registration_limit
                );
                let punch_in_use = MAX_CONCURRENT_PUNCH_TASKS - PUNCH_GATE.available();
                let _ = writeln!(
                    res,
                    "punch tasks: {}/{}",
                    punch_in_use, MAX_CONCURRENT_PUNCH_TASKS
                );
                let attempts = self.attempts.lock().await.entries.len();
                let _ = writeln!(res, "attempts: {}/{}", attempts, MAX_ATTEMPTS);
                let routes = self.webrtc_routes.lock().await.len();
                let _ = writeln!(
                    res,
                    "webrtc routes: {}/{} (per ip {}, per peer {})",
                    routes, MAX_WEBRTC_ROUTES, MAX_WEBRTC_ROUTES_PER_IP, MAX_WEBRTC_ROUTES_PER_PEER
                );
                let _ = writeln!(
                    res,
                    "peers in memory: {}/{}",
                    self.pm.in_memory_count().await,
                    self.pm.max_peers()
                );
                let _ = writeln!(
                    res,
                    "ip tracked: {} blocker / {} changes, cap {}",
                    IP_BLOCKER.lock().await.len(),
                    IP_CHANGES.lock().await.len(),
                    max_tracked_ips()
                );
                let _ = writeln!(
                    res,
                    "ip per source: burst {}, ids {}",
                    self.ip_block_max_burst, self.ip_block_max_ids
                );
                // Busiest sources first, at most 20, aggregate fields only.
                let mut per_ip: Vec<(String, u32, usize)> = IP_BLOCKER
                    .lock()
                    .await
                    .iter()
                    .map(|(ip, (attempt, ids))| (ip.clone(), attempt.0, ids.0.len()))
                    .collect();
                per_ip.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.cmp(&b.0)));
                for (ip, burst, ids) in per_ip.iter().take(20) {
                    let _ = writeln!(res, "  {}: burst {}, ids {}", ip, burst, ids);
                }
                if per_ip.len() > 20 {
                    let _ = writeln!(res, "  ... {} more", per_ip.len() - 20);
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
            IdCommand::PeerDeployReceipt(guid) => {
                res = self.peer_deploy_receipt(&guid).await;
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
    ///
    /// The mutation runs under the same per-peer write lock as registration,
    /// so a status change cannot land between a registration's persisted
    /// pre-read and its insert.
    async fn peer_set_status(&self, guid: &[u8], disabled: bool) -> String {
        let status = if disabled { 1 } else { 0 };
        // The registration lock is per id, so resolve the id that owns the
        // GUID first.
        let mut id = match self.pm.db.get_peer_record_by_guid(guid).await {
            Ok(Some(record)) => record.id,
            Ok(None) => return "NOT_FOUND".to_owned(),
            Err(err) => {
                log::error!("peer-status: {}", err);
                return "SERVER_ERROR".to_owned();
            }
        };
        // A concurrent rename can move the row between the resolve and the
        // lock; retry on the id that now owns the GUID instead of mutating
        // under another id's lock.
        for _ in 0..3 {
            // The registration guard serializes with registration; the peer
            // lock is never held across a database await.
            let _registration = self.pm.lock_registration(&id).await;
            // Re-read under the guard: the row may have been deleted or moved
            // while this command waited for the registration critical section.
            match self.pm.db.get_peer_record_by_guid(guid).await {
                Ok(Some(record)) => {
                    if record.id != id {
                        id = record.id;
                        continue;
                    }
                }
                Ok(None) => return "NOT_FOUND".to_owned(),
                Err(err) => {
                    log::error!("peer-status: {}", err);
                    return "SERVER_ERROR".to_owned();
                }
            }
            match self.pm.db.set_peer_status_by_guid(guid, Some(status)).await {
                Ok(PeerLifecycleOutcome::Applied) => {
                    // Refresh every cached key for the GUID, including the
                    // registration itself.
                    self.pm.apply_cached_status(guid, Some(status)).await;
                    return "OK".to_owned();
                }
                Ok(PeerLifecycleOutcome::NotFound) => return "NOT_FOUND".to_owned(),
                Err(err) => {
                    log::error!("peer-status: {}", err);
                    return "SERVER_ERROR".to_owned();
                }
            }
        }
        "SERVER_ERROR".to_owned()
    }

    /// Delete the persisted registration and drop its cached peer. `OK` is
    /// returned only for a confirmed database change; a later registration
    /// starts a fresh identity.
    ///
    /// The mutation runs under the same per-peer write lock as registration,
    /// so a delete cannot land between a registration's persisted pre-read and
    /// its insert, which would resurrect the device without a deployment
    /// consult.
    async fn peer_delete(&self, guid: &[u8]) -> String {
        // The registration lock is per id, so resolve the id that owns the
        // GUID first.
        let mut id = match self.pm.db.get_peer_record_by_guid(guid).await {
            Ok(Some(record)) => record.id,
            Ok(None) => return "NOT_FOUND".to_owned(),
            Err(err) => {
                log::error!("peer-delete: {}", err);
                return "SERVER_ERROR".to_owned();
            }
        };
        // A concurrent rename can move the row between the resolve and the
        // lock; retry on the id that now owns the GUID instead of mutating
        // under another id's lock.
        for _ in 0..3 {
            // The registration guard serializes with registration; the peer
            // lock is never held across a database await.
            let _registration = self.pm.lock_registration(&id).await;
            // Re-read under the guard: the row may have been deleted or moved
            // while this command waited for the registration critical section.
            match self.pm.db.get_peer_record_by_guid(guid).await {
                Ok(Some(record)) => {
                    if record.id != id {
                        id = record.id;
                        continue;
                    }
                }
                Ok(None) => return "NOT_FOUND".to_owned(),
                Err(err) => {
                    log::error!("peer-delete: {}", err);
                    return "SERVER_ERROR".to_owned();
                }
            }
            let outcome = self.pm.db.delete_peer_by_guid(guid).await;
            return match outcome {
                Ok(PeerLifecycleOutcome::Applied) => {
                    // The sweep takes the map lock, so it runs after the peer
                    // lock is released (the established order is map -> peer).
                    // A registration that reuses this id in between gets a new
                    // GUID, which the sweep never removes.
                    self.pm.remove_cached_by_guid(guid).await;
                    "OK".to_owned()
                }
                Ok(PeerLifecycleOutcome::NotFound) => "NOT_FOUND".to_owned(),
                Err(err) => {
                    log::error!("peer-delete: {}", err);
                    "SERVER_ERROR".to_owned()
                }
            };
        }
        "SERVER_ERROR".to_owned()
    }

    /// Read one persisted deployment receipt by registration GUID. Only the
    /// exact v1 JSON answer is returned; the stored IP and any other peer
    /// info never leave this command.
    async fn peer_deploy_receipt(&self, guid: &[u8; 16]) -> String {
        let info = match self.pm.db.get_peer_info_by_guid(guid).await {
            Ok(Some(info)) => info,
            Ok(None) => return "NOT_FOUND".to_owned(),
            Err(_) => {
                log::error!("peer-deploy-receipt: database read failed");
                return "SERVER_ERROR".to_owned();
            }
        };
        let parsed = parse_peer_info(&info);
        let Some(receipt) = parsed.deploy_receipt.as_deref() else {
            return "NOT_FOUND".to_owned();
        };
        if !crate::api_policy::valid_deploy_receipt_for_guid(receipt, guid) {
            return "NOT_FOUND".to_owned();
        }
        match serde_json::to_string(&PeerDeployReceiptJson { v: 1, receipt }) {
            Ok(json) => json,
            Err(_) => {
                log::error!("peer-deploy-receipt: serialization failed");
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
                match serde_json::to_string(&peer_get_json(&record, online)) {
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

    async fn handle_listener2(
        &self,
        stream: TcpStream,
        addr: SocketAddr,
        admission: &Arc<Admission>,
    ) {
        let mut rs = self.clone();
        let ip = try_into_v4(addr).ip();
        if ip.is_loopback() {
            // The loopback admin CLI on the NAT port is exempt from admission.
            tokio::spawn(async move {
                let mut stream = stream;
                let mut buffer = [0; 1024];
                if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                    let res = rs.check_cmd(&buffer[..n]).await;
                    if let Err(e) = write_console_reply(stream, res.as_bytes()).await {
                        log::warn!("Failed to write ID server command response: {}", e);
                    }
                }
            });
            return;
        }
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

    async fn handle_listener(
        &self,
        stream: WsStream,
        addr: SocketAddr,
        key: &str,
        ws: bool,
        admission: &Arc<Admission>,
    ) {
        log::debug!("Tcp connection from {:?}, ws: {}", addr, ws);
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
        metrics::METRICS.hbbs.connections_total.inc();
        let active = metrics::METRICS.hbbs.active_connections.guard();
        let mut rs = self.clone();
        let key = key.to_owned();
        let admission = admission.clone();
        tokio::spawn(async move {
            let _active = active;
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
            let callback = |req: &Request, response: Response| {
                addr = forwarded_client_addr(addr, req.headers(), &trusted_proxies);
                Ok(response)
            };
            let ws_stream = crate::common::accept_websocket(
                stream,
                callback,
                control_websocket_config(self.max_message),
                crate::common::WS_HANDSHAKE_TIMEOUT_MS,
            )
            .await?;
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
                // A one-shot punch moves the writer into tcp_punch. Read through
                // this connection's weak handle while its reply is pending, so
                // retries use the same receive state without retaining the writer.
                {
                    let Some(sink) = connection_sink.as_ref().and_then(Weak::upgrade) else {
                        break;
                    };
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
        // missing; the caller decides how to refuse. A database error is
        // reported to the caller.
        let peer = match self.pm.get(&id).await? {
            Some(peer) => peer,
            None => {
                log::debug!("No key for unadmitted peer {}", id);
                return Ok(Bytes::new());
            }
        };
        self.pm.refresh_status(&id, &peer).await;
        if !is_online(&*peer.read().await, REG_TIMEOUT as u128) {
            log::debug!("No key for unadmitted peer {}", id);
            return Ok(Bytes::new());
        }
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

/// Local HBBR command port. The advertised relay entry is only what clients
/// are told, never where a local grant goes, so `HBBR_PORT` is the single
/// owner. An absent or empty value selects the default relay port; a value
/// that is not a usable TCP port is unavailable (fail closed), never silently
/// replaced by the default.
fn local_relay_command_port(value: Option<&str>) -> Option<u16> {
    match value.map(str::trim) {
        None | Some("") => Some(config::RELAY_PORT as u16),
        Some(value) => value.parse::<u16>().ok().filter(|port| *port != 0),
    }
}

/// [`local_relay_command_port`] from the deployment environment, with one
/// fixed log line when the explicit value is unusable.
fn local_relay_command_port_from_env() -> Option<u16> {
    let port = local_relay_command_port(std::env::var("HBBR_PORT").ok().as_deref());
    if port.is_none() {
        log::error!(
            "HBBR_PORT is not a usable TCP port; relay grants cannot be delivered (fail closed)"
        );
    }
    port
}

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

/// Command port of one configured relay entry: its explicit port, or the
/// deployment's local HBBR command port when it has none.
fn relay_entry_command_port(entry: &str, deployment: Option<u16>) -> Option<u16> {
    let entry = entry.trim();
    let explicit = if let Some(rest) = entry.strip_prefix('[') {
        let (_host, tail) = rest.split_once(']')?;
        match tail.strip_prefix(':') {
            Some(port) => Some(port),
            None if tail.is_empty() => None,
            None => return None,
        }
    } else {
        match entry.rsplit_once(':') {
            Some((host, port)) if !host.contains(':') => Some(port),
            // A bare host or a bare IPv6 address has no port.
            _ => None,
        }
    };
    match explicit {
        Some(port) => port.parse().ok(),
        None => deployment,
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

/// The `peer-deploy-receipt` answer: the v1 marker and the stored receipt
/// only, never the stored peer info or IP.
#[derive(serde_derive::Serialize)]
struct PeerDeployReceiptJson<'a> {
    v: u8,
    receipt: &'a str,
}

/// One `peer-get` registration item: the shared projection plus the
/// registration public key as lower-case hex. The key is public material,
/// never a private key; `peer-list` stays without it.
#[derive(serde_derive::Serialize)]
struct PeerGetJson {
    #[serde(flatten)]
    registration: PeerRegistrationJson,
    pk: String,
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
/// Length of one Ed25519 registration public key in bytes. Registration does
/// not enforce it, and the API parser accepts an empty key or exactly this
/// many bytes as hex, never a truncated one.
const ED25519_PK_BYTES: usize = 32;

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

/// The `peer-get` item: the shared projection plus the registration public key
/// as lower-case hex. Only a complete Ed25519 key is echoed: registration does
/// not enforce the length, and the API parser accepts an empty key or exactly
/// one key, never a truncated one. An empty string keeps a stored short or
/// oversized value from breaking the command response and the projection sync.
fn peer_get_json(record: &PeerRecord, online: bool) -> PeerGetJson {
    let pk = if record.pk.len() == ED25519_PK_BYTES {
        bin2hex(&record.pk)
    } else {
        String::new()
    };
    PeerGetJson {
        registration: peer_registration_json(record, online),
        pk,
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

/// Spawn the peer-cache eviction task. The caller keeps the handle so
/// shutdown can abort it.
fn spawn_peer_sweeper(pm: PeerMap) -> tokio::task::JoinHandle<()> {
    spawn_peer_sweeper_with_interval(pm, PEER_SWEEP_INTERVAL)
}

/// [`spawn_peer_sweeper`] with an explicit period, for tests.
fn spawn_peer_sweeper_with_interval(pm: PeerMap, period: Duration) -> tokio::task::JoinHandle<()> {
    tokio::spawn(async move {
        let mut ticker = interval(period);
        // An overrunning sweep delays the next one instead of bursting.
        ticker.set_missed_tick_behavior(MissedTickBehavior::Delay);
        loop {
            ticker.tick().await;
            let removed = pm.sweep(REG_TIMEOUT as u128, SweepLimits::default()).await;
            if removed > 0 {
                log::debug!("peer sweep evicted {} cached entries", removed);
            }
        }
    })
}

/// Periodic maintenance of `IP_BLOCKER`/`IP_CHANGES`: expired entries go and
/// both maps stay under the configured cap even when no new source arrives.
fn spawn_ip_tracking_sweeper() -> tokio::task::JoinHandle<()> {
    spawn_ip_tracking_sweeper_with_interval(Duration::from_secs(IP_TRACKING_SWEEP_SECS))
}

/// [`spawn_ip_tracking_sweeper`] with an explicit period, for tests.
fn spawn_ip_tracking_sweeper_with_interval(period: Duration) -> tokio::task::JoinHandle<()> {
    tokio::spawn(async move {
        let mut ticker = interval(period);
        // An overrunning sweep delays the next one instead of bursting.
        ticker.set_missed_tick_behavior(MissedTickBehavior::Delay);
        loop {
            ticker.tick().await;
            sweep_ip_tracking().await;
        }
    })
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
        let _ = tx.send(Data::RelayServers(rs0, rs)).await;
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
    use crate::api_policy::DeployDecision;
    use crate::database::Database;
    use hbb_common::tokio;
    use once_cell::sync::Lazy;
    use std::path::PathBuf;

    /// One test at a time in this module: several tests read process-wide
    /// switches (MUST_LOGIN), so a parallel test could observe another test's
    /// temporary value.
    static TEST_SERIAL: Lazy<Arc<Mutex<()>>> = Lazy::new(|| Arc::new(Mutex::new(())));

    /// Fresh admission state and the guards one accepted test socket carries,
    /// so direct `handle_listener_inner` calls do not touch the process-wide
    /// admission shared with other tests.
    fn test_connection_admission(addr: SocketAddr) -> (Arc<Admission>, ConnectionAdmission) {
        let admission = Arc::new(Admission::new(AdmissionLimits::default()));
        let guards = ConnectionAdmission {
            _connection: admission.try_connection().unwrap(),
            _ip: admission.try_ip(try_into_v4(addr).ip()).unwrap(),
        };
        (admission, guards)
    }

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
            pk: vec![0xcd; ED25519_PK_BYTES],
        };
        let value = serde_json::to_value(peer_registration_json(&record, true)).unwrap();
        assert_eq!(value["guid"], "abababababababababababababababab");
        assert_eq!(value["id"], "123456789");
        assert_eq!(value["uuid"], "01fe");
        assert_eq!(value["status"], 0);
        assert_eq!(value["online"], true);
        assert_eq!(value["created_at"], 42);
        assert_eq!(value["last_seen"], 1700000042);
        for secret in ["user", "note", "info"] {
            assert!(value.get(secret).is_none(), "{secret} leaked");
        }

        // The peer-get item adds the registration public key, lower-case hex.
        let value = serde_json::to_value(peer_get_json(&record, true)).unwrap();
        assert_eq!(value["pk"], "cd".repeat(ED25519_PK_BYTES));
        assert_eq!(value["guid"], "abababababababababababababababab");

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

        // A full page of maximum-size items stays far below the Go API's 1 MiB
        // loopback command-response cap (`maxCommandResponseSize` in
        // api/service/serverCmd.go). Worst case for the byte bounds: a control
        // character expands to six JSON bytes, the uuid is 128 hex characters,
        // and every integer is at its maximum.
        let worst = PeerRecord {
            guid: vec![0xab; 16],
            id: "\u{1}".repeat(MAX_RESPONSE_PEER_ID_BYTES),
            uuid: vec![0xff; MAX_RESPONSE_UUID_BYTES],
            status: Some(i64::MAX),
            created_at: i64::MAX,
            last_seen: i64::MAX,
            pk: vec![0xcd; ED25519_PK_BYTES],
        };
        let items = (0..crate::command_line::MAX_PEER_LIST_LIMIT)
            .map(|_| peer_registration_json(&worst, true))
            .collect();
        let page = serde_json::to_string(&PeerRegistrationPageJson {
            total: i64::MAX,
            online: usize::MAX,
            offset: u32::MAX,
            limit: crate::command_line::MAX_PEER_LIST_LIMIT,
            items,
        })
        .unwrap();
        assert!(
            page.len() < 1 << 20,
            "a full page serialized to {} bytes",
            page.len()
        );
    }

    /// A stored key is echoed only when it is exactly one Ed25519 key: the API
    /// parser accepts an empty key or exactly 64 lower-case hex characters,
    /// and a truncated key deterministically breaks switch-grant/claim/import
    /// and aborts the projection absence pass.
    #[test]
    fn peer_get_pk_is_exactly_an_ed25519_key_or_empty() {
        for len in [
            0,
            1,
            ED25519_PK_BYTES - 1,
            ED25519_PK_BYTES + 1,
            ED25519_PK_BYTES + 8,
        ] {
            let record = PeerRecord {
                pk: vec![0xcd; len],
                ..Default::default()
            };
            let value = serde_json::to_value(peer_get_json(&record, false)).unwrap();
            assert_eq!(value["pk"], "", "a {len}-byte key must not be echoed");
        }
        let record = PeerRecord {
            pk: vec![0xcd; ED25519_PK_BYTES],
            ..Default::default()
        };
        let value = serde_json::to_value(peer_get_json(&record, false)).unwrap();
        assert_eq!(value["pk"], "cd".repeat(ED25519_PK_BYTES));
    }

    /// The target never receives the controller's session: the forwarded relay
    /// request keeps the relayed handshake fields only.
    #[test]
    fn relay_request_for_peer_clears_the_controller_session() {
        let addr: SocketAddr = "127.0.0.9:5000".parse().unwrap();
        let request = RequestRelay {
            id: "123456789".to_owned(),
            uuid: "relay-uuid".to_owned(),
            token: "controller-session".to_owned(),
            licence_key: "licence".to_owned(),
            switch_code: "switch".to_owned(),
            control_permissions: MessageField::some(ControlPermissions {
                permissions: 0b101,
                ..Default::default()
            }),
            controlled_context: MessageField::some(ControlledContext {
                conn_audit_ref: "audit-ref".to_owned(),
                ..Default::default()
            }),
            ..Default::default()
        };
        let forwarded = relay_request_for_peer(request, addr);
        assert_eq!(AddrMangle::decode(&forwarded.socket_addr), addr);
        assert!(forwarded.token.is_empty());
        assert!(forwarded.control_permissions.is_none());
        assert!(forwarded.controlled_context.is_none());
        assert_eq!(forwarded.licence_key, "licence");
        assert_eq!(forwarded.switch_code, "switch");
        assert_eq!(forwarded.id, "123456789");
        assert_eq!(forwarded.uuid, "relay-uuid");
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

    async fn test_server_policy() -> TestServer {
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
                relay_servers: Default::default(),
                relay_servers0: Default::default(),
                rendezvous_servers: Default::default(),
                inner: Arc::new(Inner {
                    serial: 0,
                    version: String::new(),
                    software_url: String::new(),
                    mask: None,
                    local_ip: String::new(),
                    sk: Some(sk),
                    require_kx_v1: false,
                    stun: false,
                    secure_tcp_pk_b,
                    secure_tcp_sk_b,
                }),
                ws_map: Arc::new(Mutex::new(HashMap::new())),
                policy,
                relay_command_port: None,
                webrtc_routes: Default::default(),
                trusted_proxies: Default::default(),
                relay_servers_configured: String::new(),
                registration_slots: Arc::new(Semaphore::new(DEFAULT_MAX_CONCURRENT_REGISTRATIONS)),
                registration_limit: DEFAULT_MAX_CONCURRENT_REGISTRATIONS,
                max_message: DEFAULT_MAX_MESSAGE_KB << 10,
                ip_block_max_burst: DEFAULT_MAX_REGISTER_BURST_PER_IP,
                ip_block_max_ids: DEFAULT_MAX_NEW_IDS_PER_IP,
            },
            _serial: serial,
        }
    }

    /// Point the single local HBBR command port at a fake listener. The
    /// advertised relay entry no longer selects it.
    fn use_fake_hbbr_port(server: &mut RendezvousServer, relay: &str) {
        let port = relay.rsplit_once(':').unwrap().1.parse().unwrap();
        server.relay_command_port = Some(port);
    }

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
            sk: None,
            require_kx_v1: false,
            stun: false,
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

        let mut ts = test_server_policy().await;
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
        assert!(ts.server.pm.get("123456789").await.unwrap().is_none());
    }

    #[tokio::test]
    async fn register_pk_rename_to_a_taken_id_is_rejected() {
        use register_pk_response::Result::{ID_EXISTS, OK};

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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
        let mut ts = test_server_policy().await;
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
        // A database error is surfaced and never cached as a placeholder.
        assert!(ts.server.pm.get_in_memory("123456789").await.is_none());
    }

    /// A failed public-key write for an existing registration is answered as
    /// SERVER_ERROR on the wire, never OK.
    #[tokio::test]
    async fn register_pk_update_failure_is_answered_as_an_error() {
        use register_pk_response::Result::{OK, SERVER_ERROR};

        let mut ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.15:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &Bytes::from_static(b"pk"))
            )
            .await,
            OK
        );
        ts.server.pm.db.close_for_test();

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        let mut msg = RendezvousMessage::new();
        msg.set_register_pk(register_pk_msg(
            "123456789",
            "",
            &uuid,
            &Bytes::from_static(b"pk2"),
        ));
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut sink, &mut KxState::default(), addr, "", None)
                .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RegisterPkResponse(res)) = response.union else {
            panic!("unexpected register-pk response");
        };
        assert_eq!(res.result.enum_value().unwrap(), SERVER_ERROR);
    }

    #[tokio::test]
    async fn register_pk_new_registration_is_gated_by_deployment() {
        use register_pk_response::Result::{NOT_DEPLOYED, OK};

        let mut ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.26:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        // The API denies while no deployment record matches the identity.
        ts.policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            NOT_DEPLOYED
        );
        assert_eq!(ts.policy.deploy_calls().len(), 1);
        assert!(ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .is_none());
        assert!(
            !ts.server
                .pm
                .is_peer_online("123456789", REG_TIMEOUT as u128)
                .await
        );

        // After a successful deploy the same registration is accepted.
        ts.policy.set_deploy(Some(DeployDecision::Allow));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        assert_eq!(ts.policy.deploy_calls().len(), 2);
        assert!(ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .is_some());

        // A refresh of the existing registration never asks again, even
        // while the API would deny.
        ts.policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        assert_eq!(ts.policy.deploy_calls().len(), 2);
    }

    #[tokio::test]
    async fn register_pk_rename_queries_no_deployment() {
        use register_pk_response::Result::OK;

        let mut ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.27:5000".parse().unwrap();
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
        assert_eq!(ts.policy.deploy_calls().len(), 1);
        ts.policy.set_deploy(Some(DeployDecision::Deny));
        // A rename moves an existing registration; it consumes nothing.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "123456789", &uuid, &Bytes::new())
            )
            .await,
            OK
        );
        assert_eq!(ts.policy.deploy_calls().len(), 1);
    }

    #[tokio::test]
    async fn concurrent_register_pk_for_a_new_id_yields_one_row() {
        use register_pk_response::Result::{OK, TOO_FREQUENT};

        let ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.28:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"same-uuid");
        let pk = Bytes::from(vec![0xab; 32]);
        let mut tasks = Vec::new();
        for _ in 0..8 {
            let mut server = ts.server.clone();
            let uuid = uuid.clone();
            let pk = pk.clone();
            tasks.push(tokio::spawn(async move {
                register(
                    &mut server,
                    addr,
                    register_pk_msg("123456789", "", &uuid, &pk),
                )
                .await
            }));
        }
        let mut results = Vec::new();
        for task in tasks {
            results.push(task.await.unwrap());
        }
        // The registration critical section defines every answer; a rate
        // limit refusal is possible, a deployment refusal is not.
        assert!(
            results.iter().all(|r| matches!(*r, OK | TOO_FREQUENT)),
            "{results:?}"
        );
        assert!(results.iter().any(|r| *r == OK), "{results:?}");
        assert_eq!(ts.server.pm.db.count_peers().await.unwrap(), 1);
        // At most one first registration consumed a deployment authorization.
        assert_eq!(ts.policy.deploy_calls().len(), 1);
    }

    #[tokio::test]
    async fn register_peer_placeholder_is_not_online_and_gets_no_punch() {
        let mut ts = test_server_policy().await;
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
        let mut ts = test_server_policy().await;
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
        let peer = ts.server.pm.get("123456789").await.unwrap().unwrap();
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
        let mut ts = test_server_policy().await;
        ts.server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", r#"{"ip":"127.0.0.1"}"#)
            .await
            .unwrap();
        let peer = ts.server.pm.get("123456789").await.unwrap().unwrap();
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
        sink: &mut Option<SharedSink>,
    ) -> bool {
        relay_request_with_switch(server, rx, id, uuid, addr, sink, "").await
    }

    async fn relay_request_with_switch(
        server: &mut RendezvousServer,
        rx: &mut mpsc::Receiver<Data>,
        id: &str,
        uuid: &str,
        addr: SocketAddr,
        sink: &mut Option<SharedSink>,
        switch_code: &str,
    ) -> bool {
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: id.to_owned(),
            uuid: uuid.to_owned(),
            switch_code: switch_code.to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            server
                .handle_tcp(&bytes, sink, &mut KxState::default(), addr, "", None)
                .await
        );
        matches!(rx.try_recv(), Ok(Data::Msg(..)))
    }

    /// A controller's TCP sink plus the controller end that receives what
    /// HBBS sends through it.
    async fn tcp_sink() -> (SharedSink, Framed<TcpStream, BytesCodec>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let client = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
        let (stream, _) = listener.accept().await.unwrap();
        let (sink, _) = Framed::new(WsStream::Tcp(stream), BytesCodec::new()).split();
        (
            Arc::new(Mutex::new(Sink::Tss(SafeTcpStreamSink {
                sink,
                encrypt: None,
            }))),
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
        sink: &mut Option<SharedSink>,
    ) {
        let mut msg = RendezvousMessage::new();
        msg.set_punch_hole_request(PunchHoleRequest {
            id: id.to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            server
                .handle_tcp(&bytes, sink, &mut KxState::default(), controller, "", None)
                .await
        );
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
    async fn register_peer_refreshes_status_within_the_bound() {
        use register_pk_response::Result::OK;

        let mut ts = test_server_policy().await;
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

        ts.server.update_addr("123456789".to_owned(), addr).await;

        assert!(ts
            .server
            .pm
            .get_in_memory("123456789")
            .await
            .unwrap()
            .read()
            .await
            .is_disabled());
        assert_eq!(ts.server.pm.online_count(REG_TIMEOUT as u128).await, 0);
    }

    #[tokio::test]
    async fn register_peer_touches_last_seen_for_a_disabled_registration() {
        use register_pk_response::Result::OK;

        let mut ts = test_server_policy().await;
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
            p.status_checked = get_expired_time();
            p.last_seen_written = get_expired_time();
        }

        ts.server.update_addr("123456789".to_owned(), addr).await;

        // Presence records contact with a disabled registration; admission
        // still refuses it. The mark is persisted by the batched flush.
        assert!(peer.read().await.is_disabled());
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
        assert_eq!(ts.server.pm.online_count(REG_TIMEOUT as u128).await, 0);
    }

    #[tokio::test]
    async fn disabled_status_refuses_punch_relay_and_response() {
        use register_pk_response::Result::OK;

        let mut ts = test_server_policy().await;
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
        punch_request_full(server, id, requester, "", "").await
    }

    /// Send a PunchHoleRequest carrying `token` and `switch_code` for id.
    async fn punch_request_full(
        server: &mut RendezvousServer,
        id: &str,
        requester: SocketAddr,
        token: &str,
        switch_code: &str,
    ) -> (RendezvousMessage, Option<SocketAddr>) {
        server
            .handle_punch_hole_request(
                requester,
                PunchHoleRequest {
                    id: id.to_owned(),
                    token: token.to_owned(),
                    switch_code: switch_code.to_owned(),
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

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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

    /// A delete that interleaves with a registration between its persisted
    /// pre-read and its insert must not remove the row under that critical
    /// section: the registration would then insert a replacement without
    /// asking the deployment policy, resurrecting a device whose deployment
    /// was already consumed.
    #[tokio::test]
    async fn peer_delete_serializes_with_a_registration_pre_read() {
        use crate::database::InsertPeerOutcome;
        use register_pk_response::Result::{NOT_DEPLOYED, OK};

        let mut ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.33:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        // A placeholder cached before the row exists, then an already
        // deployed persisted registration: the next registration pre-reads
        // the row and takes the insert path.
        ts.server.pm.get_or("123456789").await.unwrap();
        let guid = match ts
            .server
            .pm
            .db
            .insert_peer("123456789", &uuid, &pk, "{}")
            .await
            .unwrap()
        {
            InsertPeerOutcome::Inserted(guid) => guid,
            InsertPeerOutcome::IdExists => panic!("fresh database already has the id"),
            InsertPeerOutcome::Full => panic!("unbounded insert reported a full table"),
        };
        // The deployment was already consumed; a resurrection must not get a
        // second consult.
        ts.policy.set_deploy(Some(DeployDecision::Deny));

        let (reached_tx, mut reached_rx) = mpsc::unbounded_channel();
        let (resume_tx, resume_rx) = tokio::sync::oneshot::channel();
        ts.server.pm.install_pre_read_pause(PreReadPause {
            reached: reached_tx,
            resume: resume_rx,
        });
        let pm = ts.server.pm.clone();
        let policy = ts.policy.clone();
        let registration_uuid = uuid.clone();
        let registration_pk = pk.clone();
        let registration = tokio::spawn(async move {
            // Production holds the per-id registration guard around the whole
            // registration; peer-delete takes the same guard.
            let _registration = pm.lock_registration("123456789").await;
            let peer = pm.get_or("123456789").await.unwrap();
            let prev_socket_addr = peer.read().await.socket_addr;
            pm.update_pk(
                "123456789".to_owned(),
                &peer,
                "127.0.0.1:1000".parse().unwrap(),
                registration_uuid,
                registration_pk,
                "127.0.0.1".to_owned(),
                policy.as_ref(),
                prev_socket_addr,
            )
            .await
        });
        // The registration holds the per-id guard between its pre-read and
        // its insert.
        reached_rx.recv().await.unwrap();

        let server = ts.server.clone();
        let delete_guid = guid.clone();
        let mut delete = tokio::spawn(async move {
            server
                .check_cmd(format!("peer-delete {}", bin2hex(&delete_guid)).as_bytes())
                .await
        });
        // The delete must wait for that lock instead of mutating the row under
        // the paused registration.
        assert!(
            timeout(100, &mut delete).await.is_err(),
            "peer-delete completed inside the registration critical section"
        );
        assert!(
            ts.server
                .pm
                .db
                .get_peer_record_by_guid(&guid)
                .await
                .unwrap()
                .is_some(),
            "peer-delete removed the row inside the registration critical section"
        );

        resume_tx.send(()).unwrap();
        assert_eq!(registration.await.unwrap(), OK);
        assert_eq!(delete.await.unwrap(), "OK");
        // The delete ran after the registration: nothing is left to serve.
        assert!(ts
            .server
            .pm
            .db
            .get_peer_record_by_guid(&guid)
            .await
            .unwrap()
            .is_none());
        assert!(ts.server.pm.get_in_memory("123456789").await.is_none());
        // A later registration is genuinely new and must consult deployment.
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            NOT_DEPLOYED
        );
        assert_eq!(ts.policy.deploy_calls().len(), 1);
    }

    #[tokio::test]
    async fn peer_lifecycle_commands_report_not_found_and_errors() {
        let ts = test_server_policy().await;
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
    async fn peer_deploy_receipt_command_reports_only_valid_stored_receipts() {
        use crate::database::InsertPeerOutcome;
        use register_pk_response::Result::OK;

        let mut ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.40:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        let guid = [0x41u8; 16];
        let guid_hex = bin2hex(&guid);
        let receipt = format!("v1:{guid_hex}:9:77:{}", "b".repeat(64));
        ts.policy.set_deploy(Some(DeployDecision::Grant {
            guid,
            receipt: receipt.clone(),
        }));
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
            ts.server
                .check_cmd(format!("peer-deploy-receipt 1 {guid_hex}").as_bytes())
                .await,
            format!(r#"{{"v":1,"receipt":"{receipt}"}}"#)
        );

        // peer-get/peer-list output is unchanged and never exposes the
        // receipt or the info field.
        for command in [
            "peer-get id 123456789".to_owned(),
            format!("peer-get guid {guid_hex}"),
            "peer-list 0 10".to_owned(),
            "peer-list-lean 0 10".to_owned(),
        ] {
            let answer = ts.server.check_cmd(command.as_bytes()).await;
            assert!(
                !answer.contains(&receipt) && !answer.contains("deploy_receipt"),
                "{command} exposed the receipt: {answer}"
            );
        }

        // A row without a receipt and a missing row are NOT_FOUND.
        ts.policy.set_deploy(Some(DeployDecision::Allow));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("987654321", "", &uuid, &pk)
            )
            .await,
            OK
        );
        let no_receipt_guid = ts
            .server
            .pm
            .db
            .get_peer("987654321")
            .await
            .unwrap()
            .unwrap()
            .guid;
        assert_eq!(
            ts.server
                .check_cmd(
                    format!("peer-deploy-receipt 1 {}", bin2hex(&no_receipt_guid)).as_bytes()
                )
                .await,
            "NOT_FOUND"
        );
        assert_eq!(
            ts.server
                .check_cmd(b"peer-deploy-receipt 1 00000000000000000000000000000000")
                .await,
            "NOT_FOUND"
        );

        // Legacy, corrupt, invalid, wrongly bound and oversized stored info
        // all fail closed as NOT_FOUND.
        let other_receipt = format!("v1:{}:9:77:{}", "0a".repeat(16), "c".repeat(64));
        let rows: Vec<([u8; 16], String)> = vec![
            ([0x42; 16], r#"{"ip":"127.0.0.1"}"#.to_owned()),
            ([0x43; 16], "not json".to_owned()),
            (
                [0x44; 16],
                r#"{"ip":"127.0.0.1","deploy_receipt":7}"#.to_owned(),
            ),
            (
                [0x45; 16],
                r#"{"ip":"127.0.0.1","deploy_receipt":"v1:bad"}"#.to_owned(),
            ),
            (
                [0x46; 16],
                format!(r#"{{"ip":"127.0.0.1","deploy_receipt":"{other_receipt}"}}"#),
            ),
            (
                [0x47; 16],
                format!(
                    r#"{{"ip":"127.0.0.1","deploy_receipt":"{other_receipt}","pad":"{}"}}"#,
                    "x".repeat(crate::peer::MAX_PEER_INFO_BYTES)
                ),
            ),
        ];
        for (index, (bad_guid, info)) in rows.iter().enumerate() {
            let id = format!("bad-peer-{index}");
            assert!(matches!(
                ts.server
                    .pm
                    .db
                    .insert_peer_bounded_with_guid(bad_guid, &id, &uuid, &pk, info, 0)
                    .await
                    .unwrap(),
                InsertPeerOutcome::Inserted(_)
            ));
            assert_eq!(
                ts.server
                    .check_cmd(format!("peer-deploy-receipt 1 {}", bin2hex(bad_guid)).as_bytes())
                    .await,
                "NOT_FOUND",
                "{info}"
            );
        }

        // Malformed and unknown-version commands keep the historical empty
        // response.
        for line in [
            "peer-deploy-receipt",
            "peer-deploy-receipt 1",
            "peer-deploy-receipt 2 0123456789abcdef0123456789abcdef",
            "peer-deploy-receipt 01 0123456789abcdef0123456789abcdef",
            "peer-deploy-receipt 1 short",
            "peer-deploy-receipt 1 0123456789abcdef0123456789abcdef extra",
            "peer-deploy-receipt 1  0123456789abcdef0123456789abcdef",
        ] {
            assert_eq!(ts.server.check_cmd(line.as_bytes()).await, "", "{line}");
        }

        // A database failure is SERVER_ERROR for the Go client.
        ts.server.pm.db.close_for_test();
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-deploy-receipt 1 {guid_hex}").as_bytes())
                .await,
            "SERVER_ERROR"
        );
    }

    #[tokio::test]
    async fn peer_delete_command_clears_receipt_and_reregistration_consumes_again() {
        use register_pk_response::Result::{NOT_DEPLOYED, OK};

        let mut ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.41:5000".parse().unwrap();
        let ip = addr.ip().to_string();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        let first_guid = [0x51u8; 16];
        let first_receipt = format!("v1:{}:9:1:{}", bin2hex(&first_guid), "b".repeat(64));
        ts.policy.set_deploy(Some(DeployDecision::Grant {
            guid: first_guid,
            receipt: first_receipt.clone(),
        }));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        assert_eq!(ts.policy.deploy_calls().len(), 1);
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-delete {}", bin2hex(&first_guid)).as_bytes())
                .await,
            "OK"
        );
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-deploy-receipt 1 {}", bin2hex(&first_guid)).as_bytes())
                .await,
            "NOT_FOUND"
        );

        // Re-registration consults deployment again; a deny creates nothing.
        ts.policy.set_deploy(Some(DeployDecision::Deny));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            NOT_DEPLOYED
        );
        assert_eq!(ts.policy.deploy_calls().len(), 2);
        // An allow without grant gets a new GUID and no inherited receipt.
        ts.policy.set_deploy(Some(DeployDecision::Allow));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg("123456789", "", &uuid, &pk)
            )
            .await,
            OK
        );
        assert_eq!(ts.policy.deploy_calls().len(), 3);
        let row = ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .unwrap();
        assert_ne!(row.guid, first_guid);
        assert_eq!(row.info, format!(r#"{{"ip":"{ip}"}}"#));
        let second_guid = row.guid.clone();
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-deploy-receipt 1 {}", bin2hex(&second_guid)).as_bytes())
                .await,
            "NOT_FOUND"
        );

        // Delete again and re-register with a different tuple under a fresh
        // grant: only the new GUID and receipt persist.
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-delete {}", bin2hex(&second_guid)).as_bytes())
                .await,
            "OK"
        );
        let third_guid = [0x52u8; 16];
        let third_receipt = format!("v1:{}:9:3:{}", bin2hex(&third_guid), "d".repeat(64));
        ts.policy.set_deploy(Some(DeployDecision::Grant {
            guid: third_guid,
            receipt: third_receipt.clone(),
        }));
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg(
                    "123456789",
                    "",
                    &Bytes::from_static(b"uuid-b"),
                    &Bytes::from_static(b"pk2"),
                )
            )
            .await,
            OK
        );
        assert_eq!(ts.policy.deploy_calls().len(), 4);
        let row = ts
            .server
            .pm
            .db
            .get_peer("123456789")
            .await
            .unwrap()
            .unwrap();
        assert_eq!(row.guid, third_guid);
        assert_eq!(
            crate::peer::parse_peer_info(&row.info)
                .deploy_receipt
                .as_deref(),
            Some(third_receipt.as_str())
        );
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-deploy-receipt 1 {}", bin2hex(&third_guid)).as_bytes())
                .await,
            format!(r#"{{"v":1,"receipt":"{third_receipt}"}}"#)
        );
        assert_eq!(
            ts.server
                .check_cmd(format!("peer-deploy-receipt 1 {}", bin2hex(&first_guid)).as_bytes())
                .await,
            "NOT_FOUND"
        );
    }

    #[tokio::test]
    async fn register_pk_managed_key_change_is_refused_and_keeps_the_key() {
        use register_pk_response::Result::{NOT_SUPPORT, OK};

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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

        let mut ts = test_server_policy().await;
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
        punch_request_full(server, id, requester, token, "").await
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
        let mut ts = test_server_policy().await;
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
                switch_code: None,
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
        let mut ts = test_server_policy().await;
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
        let mut sink = Some(sink);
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

        let mut ts = test_server_policy().await;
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
        let mut ts = test_server_policy().await;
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
            && call.token.is_none()
            && call.switch_code.is_none()));
    }

    #[tokio::test]
    async fn admission_carries_the_presented_switch_code_for_punch_and_relay() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.40:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.41:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        ts.policy.set_admission(Some(true));
        const CODE: &str = "c3dpdGNoLWNvZGU=";

        let (msg, to) = punch_request_full(&mut ts.server, "123456789", controller, "", CODE).await;
        assert_eq!(to, Some(target));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));

        let (relay, _commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);
        let (sink, _controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        assert!(
            relay_request_with_switch(
                &mut ts.server,
                &mut ts.rx,
                "123456789",
                "relay-uuid",
                controller,
                &mut sink,
                CODE,
            )
            .await
        );

        let calls = ts.policy.admission_calls();
        assert_eq!(calls.len(), 2);
        assert!(calls
            .iter()
            .all(|call| call.switch_code.as_deref() == Some(CODE)));
    }

    #[tokio::test]
    async fn relay_response_requires_a_live_authorized_attempt() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.38:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.39:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, _commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);

        // No attempt: dropped, and the controller's sink is kept.
        let (sink, mut controller_end) = tcp_sink().await;
        ts.server.tcp_punch.lock().await.insert(controller, sink);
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
        let mut ts = test_server_policy().await;
        let (relay, _commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay.clone()]);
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
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.55:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.56:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);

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
        let mut ts = test_server_policy().await;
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
        use_fake_hbbr_port(&mut ts.server, &relay);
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
        let mut ts = test_server_policy().await;
        let relays: Vec<String> = (1..=3).map(|i| format!("10.0.0.{i}:21117")).collect();
        ts.server.relay_servers0 = Arc::new(relays.clone());
        let ip: IpAddr = "127.0.0.70".parse().unwrap();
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
                let selection = ts
                    .server
                    .relay_selection(ts.server.get_relay_server(ip, ip));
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
        let mut ts = test_server_policy().await;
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
        // Configured order is relay1, relay2; only relay2 is reachable and
        // owns the local command port.
        ts.server.relay_servers0 = Arc::new(vec![relay1.clone(), relay2.clone()]);
        ts.server.relay_servers = Arc::new(vec![relay2.clone()]);
        use_fake_hbbr_port(&mut ts.server, &relay2);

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
        let mut ts = test_server_policy().await;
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
        ts.server.relay_servers = Arc::new(vec![relay.clone()]);
        use_fake_hbbr_port(&mut ts.server, &relay);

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
    async fn invalid_relay_uuid_is_dropped_before_forwarding() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.42:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.43:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        // A space can never appear in a relay grant: HBBR could never pair it.
        let uuid = format!("bad uuid {}", uuid::Uuid::new_v4());
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: "123456789".to_owned(),
            uuid,
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(
            !ts.server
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
        assert!(ts.rx.try_recv().is_err());
    }

    #[tokio::test]
    async fn a_lan_client_gets_the_configured_entry_share_on_its_command_port() {
        let mut ts = test_server_policy().await;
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
        ts.server.relay_command_port = Some(port1.parse().unwrap());
        set_lan(&mut ts, "192.168.1.0/24", "192.168.1.5");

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
        ts.server.relay_servers0 = Arc::new(vec![format!("relay.example:{port1}")]);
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
        let mut ts = test_server_policy().await;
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
        ts.server.relay_command_port = Some(port1.parse().unwrap());
        set_lan(&mut ts, "192.168.1.0/24", "192.168.1.5");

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
    async fn the_grant_lands_on_the_single_local_command_port() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.64:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.65:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        // Two advertised entries, one local HBBR: HBBR_PORT owns delivery,
        // so rotation between entries cannot change where the grant goes.
        ts.server.relay_servers = Arc::new(vec![
            "relay-a.example:21117".to_owned(),
            "relay-b.example:21117".to_owned(),
        ]);
        use_fake_hbbr_port(&mut ts.server, &relay);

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
        assert!(
            rf.relay_server == "relay-a.example:21117"
                || rf.relay_server == "relay-b.example:21117"
        );
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert!(command.starts_with("relay-grant relay-uuid "));
        assert!(commands.try_recv().is_err());
    }

    /// The target receives the relay attempt, not the controller's session:
    /// the forwarded request keeps routing and handshake fields while the
    /// bearer token, permission overrides and audit context are cleared. The
    /// admission decision before forwarding still sees the switch code.
    #[tokio::test]
    async fn relay_request_is_forwarded_without_the_controller_session() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.66:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.67:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        ts.server.relay_servers = Arc::new(vec!["relay.example:21117".to_owned()]);

        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: "123456789".to_owned(),
            licence_key: "licence".to_owned(),
            switch_code: "switch".to_owned(),
            control_permissions: MessageField::some(ControlPermissions {
                permissions: 0b101,
                ..Default::default()
            }),
            controlled_context: MessageField::some(ControlledContext {
                conn_audit_ref: "audit-ref".to_owned(),
                ..Default::default()
            }),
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

        // The decision before forwarding still saw the switch code.
        let calls = ts.policy.admission_calls();
        assert_eq!(calls.len(), 1);
        assert_eq!(calls[0].switch_code.as_deref(), Some("switch"));

        // Target-facing routing is unchanged.
        let Ok(Data::Msg(forwarded, to)) = ts.rx.try_recv() else {
            panic!("relay request not forwarded");
        };
        assert_eq!(to, target);
        let Some(rendezvous_message::Union::RequestRelay(rf)) = forwarded.union else {
            panic!("unexpected forwarded message");
        };
        assert_eq!(AddrMangle::decode(&rf.socket_addr), controller);
        assert_eq!(rf.relay_server, "relay.example:21117");
        assert_eq!(rf.id, "123456789");
        // Controller session material never reaches the target.
        assert!(rf.token.is_empty());
        assert!(rf.control_permissions.is_none());
        assert!(rf.controlled_context.is_none());
        // The licence key and switch code remain part of the handshake.
        assert_eq!(rf.licence_key, "licence");
        assert_eq!(rf.switch_code, "switch");
    }

    #[tokio::test]
    async fn a_failed_grant_push_refuses_the_relay_request() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.57:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.58:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("ERROR").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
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
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.59:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.60:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        // The advertised host and port are public and need not resolve or
        // match the local listener: only HBBR_PORT selects delivery.
        ts.server.relay_servers = Arc::new(vec!["relay.example:1".to_owned()]);
        use_fake_hbbr_port(&mut ts.server, &relay);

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
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.61:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.62:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        // Nothing listens on this local port; the advertised entry is valid.
        ts.server.relay_servers = Arc::new(vec!["relay.example:21117".to_owned()]);
        ts.server.relay_command_port = Some(1);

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
        let port = relay.rsplit_once(':').unwrap().1.parse().unwrap();
        // Holding the attempts lock across the push would deadlock if the
        // push (or the caller's field copy) took it again; the timeout makes
        // that a failure instead of a hang.
        let attempts = Arc::new(Mutex::new(AdmissionAttempts::default()));
        let guard = attempts.lock().await;
        let pushed = timeout(
            2000,
            RendezvousServer::push_relay_grant(
                &relay,
                Some(port),
                "lock-uuid",
                &[0xab; 16],
                3,
                None,
            ),
        )
        .await;
        assert_eq!(pushed.unwrap(), Ok(()));
        drop(guard);
    }

    #[tokio::test]
    async fn push_rejects_unrepresentable_arguments() {
        assert_eq!(
            RendezvousServer::push_relay_grant(
                "relay.example",
                Some(1),
                "bad uuid",
                &[0xab; 16],
                0,
                None
            )
            .await,
            Err(GrantPushError::InvalidUuid)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant(
                "relay.example",
                Some(1),
                "uuid",
                &[0xab; 15],
                0,
                None
            )
            .await,
            Err(GrantPushError::InvalidTargetGuid)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("", Some(1), "uuid", &[0xab; 16], 0, None).await,
            Err(GrantPushError::NoRelayServer)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("relay.example", None, "uuid", &[0xab; 16], 0, None)
                .await,
            Err(GrantPushError::InvalidRelayPort)
        );
    }

    #[test]
    fn local_relay_command_port_is_owned_by_the_deployment_env() {
        assert_eq!(local_relay_command_port(None), Some(21117));
        assert_eq!(local_relay_command_port(Some("")), Some(21117));
        assert_eq!(local_relay_command_port(Some("31117")), Some(31117));
        // Invalid explicit values are unavailable, never the default.
        assert_eq!(local_relay_command_port(Some("0")), None);
        assert_eq!(local_relay_command_port(Some("not-a-port")), None);
        assert_eq!(local_relay_command_port(Some("65536")), None);
    }

    #[tokio::test]
    async fn a_punch_attempt_authorizes_one_punch_initiated_relay_response() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.62:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.63:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay.clone()]);
        // The punch and the target's later relay decision are both admitted.
        ts.policy.script_admission(&[Some(true), Some(true)]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

        // The target answers the punch with a relay decision on its own TCP
        // connection: same registration IP, different port.
        let sender: SocketAddr = "127.0.0.62:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );

        // The decision was admitted again on the Relay route with the
        // remembered subject, and a create-once grant reached HBBR before
        // anything was forwarded.
        let calls = ts.policy.admission_calls();
        assert_eq!(calls.len(), 2);
        assert_eq!(calls[0].route, AdmissionRoute::Punch);
        assert_eq!(
            calls[1],
            AdmissionCall {
                guid: guid.clone(),
                operator_id: 0,
                route: AdmissionRoute::Relay,
                token: None,
                switch_code: None,
            }
        );
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!("relay-grant punch-uuid {} 0", bin2hex(&guid))
        );

        // The controller receives the response with the server-chosen relay.
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected response");
        };
        assert_eq!(rr.relay_server, relay);
        assert!(rr.refuse_reason.is_empty());

        // A repeat can neither mint another grant nor forward again.
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        assert_eq!(ts.policy.admission_calls().len(), 2);
        assert!(timeout(150, commands.recv()).await.is_err());
        assert!(next_tcp_message(&mut controller_end).await.is_none());
    }

    #[tokio::test]
    async fn a_denied_punch_initiated_relay_answers_a_generic_failure() {
        for answer in [Some(false), None] {
            let mut ts = test_server_policy().await;
            let target: SocketAddr = "127.0.0.64:5000".parse().unwrap();
            let controller: SocketAddr = "127.0.0.65:5000".parse().unwrap();
            online_peer(&mut ts, "123456789", target).await;
            let (relay, mut commands) = fake_hbbr_command_port("OK").await;
            use_fake_hbbr_port(&mut ts.server, &relay);
            ts.server.relay_servers = Arc::new(vec![relay]);
            ts.policy.script_admission(&[Some(true), answer]);

            let (sink, mut controller_end) = tcp_sink().await;
            let mut sink = Some(sink);
            tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
            assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

            let sender: SocketAddr = "127.0.0.64:40000".parse().unwrap();
            let bytes = relay_response_msg("123456789", "punch-uuid", controller)
                .write_to_bytes()
                .unwrap();
            assert!(
                !ts.server
                    .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                    .await
            );

            // Deny and unavailable are the same generic refusal: the stock
            // client reads other_failure on this path, not refuse_reason.
            let response = next_tcp_message(&mut controller_end).await.unwrap();
            let Some(rendezvous_message::Union::PunchHoleResponse(p)) = response.union else {
                panic!("unexpected response");
            };
            assert_eq!(p.other_failure, "Connection not permitted");
            assert!(p.socket_addr.is_empty());
            assert!(p.relay_server.is_empty());
            // No grant was pushed and nothing was forwarded to the target.
            assert!(commands.try_recv().is_err());
            assert!(ts.rx.try_recv().is_err());
            assert_eq!(ts.policy.admission_calls().len(), 2);
        }
    }

    #[tokio::test]
    async fn a_punch_relay_response_without_uuid_is_dropped() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.62:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.63:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

        // A punch decision without a uuid cannot become a relay.
        let sender: SocketAddr = "127.0.0.62:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        assert_eq!(ts.policy.admission_calls().len(), 1);
        assert!(commands.try_recv().is_err());
        assert!(next_tcp_message(&mut controller_end).await.is_none());
        // The attempt still authorizes the punch reply.
        assert!(ts.server.attempts.lock().await.punch_matches(
            controller,
            "123456789",
            &[],
            Instant::now()
        ));
    }

    #[tokio::test]
    async fn equivalent_punch_retries_do_not_make_a_relay_response_ambiguous() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.66:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.67:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);
        ts.policy
            .script_admission(&[Some(true), Some(true), Some(true)]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        // Two ordinary punch retries for the same request.
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

        // Equivalent attempts are not ambiguous: one is used (the newest
        // expiry) and the relay decision is granted and forwarded once.
        let sender: SocketAddr = "127.0.0.66:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        assert_eq!(ts.policy.admission_calls().len(), 3);
        assert!(timeout(1000, commands.recv()).await.is_ok());
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        assert!(matches!(
            response.union,
            Some(rendezvous_message::Union::RelayResponse(_))
        ));
    }

    #[tokio::test]
    async fn an_ambiguous_punch_relay_response_is_dropped() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.66:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.67:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);
        ts.policy.script_admission(&[Some(true), Some(true)]);

        let (sink, mut controller_end) = tcp_sink().await;
        ts.server
            .tcp_punch
            .lock()
            .await
            .insert(try_into_v4(controller), sink);
        // Two punch requests for the same controller that differ in the
        // switch code carry materially different authorizations.
        let (_, to) =
            punch_request_full(&mut ts.server, "123456789", controller, "", "switch-a").await;
        assert!(to.is_some());
        let (_, to) =
            punch_request_full(&mut ts.server, "123456789", controller, "", "switch-b").await;
        assert!(to.is_some());

        // Conflicting matching attempts: dropped, never guessed.
        let sender: SocketAddr = "127.0.0.66:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        assert_eq!(ts.policy.admission_calls().len(), 2);
        assert!(commands.try_recv().is_err());
        assert!(next_tcp_message(&mut controller_end).await.is_none());
    }

    #[tokio::test]
    async fn a_local_attempt_authorizes_a_punch_initiated_relay_response() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.68:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.69:5000".parse().unwrap();
        let guid = online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        // A local admission records the verified subject and the presented
        // token, exactly as the punch path does.
        ts.server.attempts.lock().await.record(
            Attempt {
                controller,
                target_id: "123456789".to_owned(),
                target_guid: guid.clone(),
                target_addr: target,
                route: AdmissionRoute::Local,
                relay_uuid: String::new(),
                relay_server: "relay.example:21117".to_owned(),
                operator: 7,
                token: "presented-token".to_owned(),
                switch_code: "presented-switch-code".to_owned(),
                relay_replied: false,
                expires: Instant::now() + ATTEMPT_TTL,
            },
            Instant::now(),
        );
        let (sink, mut controller_end) = tcp_sink().await;
        ts.server
            .tcp_punch
            .lock()
            .await
            .insert(try_into_v4(controller), sink);

        let sender: SocketAddr = "127.0.0.68:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        // The second admission reuses the stored subject, token and switch
        // code.
        assert_eq!(
            ts.policy.admission_calls(),
            vec![AdmissionCall {
                guid: guid.clone(),
                operator_id: 7,
                route: AdmissionRoute::Relay,
                token: Some("presented-token".to_owned()),
                switch_code: Some("presented-switch-code".to_owned()),
            }]
        );
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert_eq!(
            command,
            format!("relay-grant punch-uuid {} 7", bin2hex(&guid))
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected response");
        };
        assert_eq!(rr.relay_server, "relay.example:21117");
    }

    #[tokio::test]
    async fn a_failed_punch_relay_admission_leaves_the_attempt_reusable() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.72:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.73:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);
        // Punch allowed, first relay decision denied, second allowed.
        ts.policy
            .script_admission(&[Some(true), Some(false), Some(true)]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

        let sender: SocketAddr = "127.0.0.72:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        // First decision: denied. The controller is refused and no grant is
        // pushed, but the attempt stays reusable.
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        assert!(matches!(
            response.union,
            Some(rendezvous_message::Union::PunchHoleResponse(_))
        ));
        assert!(commands.try_recv().is_err());

        // The controller reconnects and the target retries: this decision is
        // allowed, granted and forwarded once.
        let (sink, mut controller_end) = tcp_sink().await;
        ts.server
            .tcp_punch
            .lock()
            .await
            .insert(try_into_v4(controller), sink);
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert!(command.starts_with("relay-grant punch-uuid "));
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        assert!(matches!(
            response.union,
            Some(rendezvous_message::Union::RelayResponse(_))
        ));

        // A third reply is closed by the mark: no admission, no grant, no
        // forward.
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        assert_eq!(ts.policy.admission_calls().len(), 3);
        assert!(commands.try_recv().is_err());
        assert!(next_tcp_message(&mut controller_end).await.is_none());
    }

    #[tokio::test]
    async fn punch_retries_with_rotated_relay_servers_forward_once() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.74:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.75:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay_cmd, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay_cmd);
        let relay_a = "relay-a.example:21117".to_owned();
        let relay_b = "relay-b.example:21117".to_owned();

        // Two ordinary punch retries. HBBS rotates its relay entries between
        // them, so the attempts differ only in that internal choice.
        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        ts.server.relay_servers = Arc::new(vec![relay_a.clone()]);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        ts.server.relay_servers = Arc::new(vec![relay_b.clone()]);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

        // Not conflicting: the retry pair is equivalent and forwards once,
        // with the newest attempt's relay server.
        let sender: SocketAddr = "127.0.0.74:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        assert_eq!(ts.policy.admission_calls().len(), 3);
        assert!(timeout(1000, commands.recv()).await.is_ok());
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::RelayResponse(rr)) = response.union else {
            panic!("unexpected response");
        };
        assert_eq!(rr.relay_server, relay_b);

        // Every equivalent attempt was marked in one operation: no retry can
        // mint another grant or forward again.
        assert!(ts
            .server
            .attempts
            .lock()
            .await
            .take_punch_relay_match(sender, controller, "punch-uuid", Instant::now())
            .is_none());
    }

    #[tokio::test]
    async fn a_failed_forward_leaves_the_punch_attempt_reusable() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.76:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.77:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);

        let (sink, _controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));
        // The controller's signaling connection is gone when the reply
        // arrives.
        ts.server
            .tcp_punch
            .lock()
            .await
            .remove(&try_into_v4(controller));

        let sender: SocketAddr = "127.0.0.76:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        // The grant reached HBBR, but the forward failed: the attempts stay
        // reusable.
        assert!(timeout(1000, commands.recv()).await.is_ok());
        assert!(ts
            .server
            .attempts
            .lock()
            .await
            .take_punch_relay_match(sender, controller, "punch-uuid", Instant::now())
            .is_some());

        // A reconnected controller gets the retried reply.
        let (sink, mut controller_end) = tcp_sink().await;
        ts.server
            .tcp_punch
            .lock()
            .await
            .insert(try_into_v4(controller), sink);
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        assert!(matches!(
            response.union,
            Some(rendezvous_message::Union::RelayResponse(_))
        ));
        // The successful forward closes the attempt set.
        assert!(ts
            .server
            .attempts
            .lock()
            .await
            .take_punch_relay_match(sender, controller, "punch-uuid", Instant::now())
            .is_none());
        assert_eq!(ts.policy.admission_calls().len(), 3);
    }

    #[tokio::test]
    async fn a_punch_relay_key_failure_answers_other_failure() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.78:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.79:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, _commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));
        // The target registration stays cached and fresh; the reply names an
        // uncached id, and the database is gone, so get_pk fails.
        ts.server.pm.db.pool.close().await;

        let sender: SocketAddr = "127.0.0.78:40000".parse().unwrap();
        let bytes = relay_response_msg("111111111", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        // The stock client ignores refuse_reason here: the punch path must
        // answer other_failure instead.
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        let Some(rendezvous_message::Union::PunchHoleResponse(p)) = response.union else {
            panic!("unexpected response");
        };
        assert_eq!(p.other_failure, "Connection not permitted");
    }

    #[tokio::test]
    async fn a_re_registered_target_does_not_inherit_a_punch_relay_attempt() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.70:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.71:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay]);
        ts.policy.script_admission(&[Some(true), Some(true)]);

        let (sink, mut controller_end) = tcp_sink().await;
        let mut sink = Some(sink);
        tcp_punch_request(&mut ts.server, "123456789", controller, &mut sink).await;
        assert!(matches!(ts.rx.try_recv(), Ok(Data::Msg(..))));

        // The target re-registers with a new GUID under the same id.
        ts.server
            .pm
            .get_in_memory("123456789")
            .await
            .unwrap()
            .write()
            .await
            .guid = vec![0xcd; 16];

        let sender: SocketAddr = "127.0.0.70:40000".parse().unwrap();
        let bytes = relay_response_msg("123456789", "punch-uuid", controller)
            .write_to_bytes()
            .unwrap();
        assert!(
            !ts.server
                .handle_tcp(&bytes, &mut None, &mut KxState::default(), sender, "", None)
                .await
        );
        // The stale registration was not re-admitted and no grant was pushed.
        assert_eq!(ts.policy.admission_calls().len(), 1);
        assert!(commands.try_recv().is_err());
        let response = next_tcp_message(&mut controller_end).await.unwrap();
        assert!(matches!(
            response.union,
            Some(rendezvous_message::Union::PunchHoleResponse(_))
        ));
    }

    #[tokio::test]
    async fn hole_sent_and_local_addr_require_an_authorized_attempt() {
        let mut ts = test_server_policy().await;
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

    #[test]
    fn attempt_debug_redacts_the_session_token() {
        let attempt = Attempt {
            controller: "127.0.0.1:5000".parse().unwrap(),
            target_id: "123456789".to_owned(),
            target_guid: vec![0xab; 16],
            target_addr: "127.0.0.2:5000".parse().unwrap(),
            route: AdmissionRoute::Punch,
            relay_uuid: String::new(),
            relay_server: "relay.example:21117".to_owned(),
            operator: 7,
            token: "secret-session-token".to_owned(),
            switch_code: "secret-switch-code".to_owned(),
            relay_replied: false,
            expires: Instant::now() + ATTEMPT_TTL,
        };
        let formatted = format!("{attempt:?}");
        assert!(!formatted.contains("secret-session-token"));
        assert!(!formatted.contains("secret-switch-code"));
        assert!(formatted.contains("<redacted>"));
        assert!(formatted.contains("relay.example:21117"));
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
            relay_server: "relay.example:21117".to_owned(),
            operator: 0,
            token: String::new(),
            switch_code: String::new(),
            relay_replied: false,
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

        // ... but a punch attempt authorizes one punch-initiated relay
        // decision through the separate matcher: a non-empty uuid is
        // required, the sender IP and controller must agree, and the mark
        // closes it only after a granted, forwarded reply.
        let mut relay_punch = AdmissionAttempts::default();
        relay_punch.record(base.clone(), now);
        assert!(relay_punch
            .take_punch_relay_match(target, controller, "", now)
            .is_none());
        assert!(relay_punch
            .take_punch_relay_match(
                "127.0.0.3:5000".parse().unwrap(),
                controller,
                "punch-uuid",
                now
            )
            .is_none());
        assert!(relay_punch
            .take_punch_relay_match(target, "127.0.0.9:5000".parse().unwrap(), "punch-uuid", now)
            .is_none());
        let matched = relay_punch
            .take_punch_relay_match(target, controller, "punch-uuid", now)
            .unwrap();
        assert_eq!(matched.target_id, "123456789");
        // Matching does not mark: a failed admission leaves the attempt
        // reusable.
        assert!(relay_punch
            .take_punch_relay_match(target, controller, "punch-uuid", now)
            .is_some());
        // The mark closes it only after the grant and forward succeeded.
        relay_punch.mark_punch_relay_replied(&matched);
        assert!(relay_punch
            .take_punch_relay_match(target, controller, "punch-uuid", now)
            .is_none());

        // Ordinary punch retries duplicate an attempt, and HBBS may rotate the
        // relay server between them. Such equivalents are not ambiguous: the
        // newest expiry is used, with its relay server.
        let mut equivalent = AdmissionAttempts::default();
        equivalent.record(base.clone(), now);
        equivalent.record(
            Attempt {
                relay_server: "relay2.example:21117".to_owned(),
                expires: now + ATTEMPT_TTL + Duration::from_secs(1),
                ..base.clone()
            },
            now,
        );
        let matched = equivalent
            .take_punch_relay_match(target, controller, "punch-uuid", now)
            .unwrap();
        assert_eq!(matched.expires, now + ATTEMPT_TTL + Duration::from_secs(1));
        assert_eq!(matched.relay_server, "relay2.example:21117");

        // Marking closes the whole equivalent set, including the rotated
        // entry, in one operation.
        equivalent.mark_punch_relay_replied(&matched);
        assert!(equivalent
            .take_punch_relay_match(target, controller, "punch-uuid", now)
            .is_none());

        // Attempts that differ materially stay ambiguous: dropped rather than
        // guessed.
        let mut ambiguous = AdmissionAttempts::default();
        ambiguous.record(base.clone(), now);
        ambiguous.record(
            Attempt {
                operator: 1,
                ..base.clone()
            },
            now,
        );
        assert!(ambiguous
            .take_punch_relay_match(target, controller, "punch-uuid", now)
            .is_none());
        assert_eq!(ambiguous.entries.len(), 2);

        // A local-route attempt is eligible too.
        let mut local = AdmissionAttempts::default();
        local.record(
            Attempt {
                route: AdmissionRoute::Local,
                ..base.clone()
            },
            now,
        );
        assert!(local
            .take_punch_relay_match(target, controller, "punch-uuid", now)
            .is_some());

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

    #[tokio::test]
    async fn a_token_with_a_space_is_refused_before_the_policy() {
        let mut ts = test_server_policy().await;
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
    use hbb_common::{
        futures::{join, poll},
        tcp::{KxTranscript, KX_PARAMS_DOMAIN, KX_VERSION_LATEST},
    };
    use sqlx::Connection as _;
    use std::task::Poll;
    use tokio_tungstenite::client_async;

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
    fn control_message_limit_bounds_and_config() {
        let limit = parse_max_message_kb("64").unwrap();
        assert_eq!(limit, 65536);
        assert_eq!(parse_max_message_kb("65536").unwrap(), 64 << 20);
        for invalid in ["", "0", "-1", "65537", "abc", "999999999999999999999"] {
            assert!(parse_max_message_kb(invalid).is_err());
        }
        let config = control_websocket_config(limit);
        assert_eq!(config.max_message_size, Some(limit));
        assert_eq!(config.max_frame_size, Some(limit));
        assert_eq!(
            control_websocket_config(64 << 20).max_frame_size,
            Some(16 << 20)
        );
    }

    #[test]
    fn control_codec_checks_wire_length_before_payload() {
        use hbb_common::tokio_util::codec::{Decoder, Encoder};
        let limit = DEFAULT_MAX_MESSAGE_KB << 10;
        let mut frame = BytesMut::new();
        BytesCodec::new()
            .encode(Bytes::from(vec![0; limit]), &mut frame)
            .unwrap();
        assert_eq!(
            control_codec(limit)
                .decode(&mut frame)
                .unwrap()
                .unwrap()
                .len(),
            limit
        );
        let mut frame = BytesMut::new();
        BytesCodec::new()
            .encode(Bytes::from(vec![0; limit + 1]), &mut frame)
            .unwrap();
        frame.truncate(3); // only the declared length, no payload
        assert!(control_codec(limit).decode(&mut frame).is_err());
    }

    #[tokio::test]
    async fn registered_websocket_receives_multiple_punch_requests_and_cleans_up() {
        use tungstenite::client::IntoClientRequest;

        let path = temp_db_path("registered-ws-route");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut udp_rx) = test_server(db).await;
        server.trusted_proxies = Arc::new(parse_trusted_proxies("127.0.0.1").unwrap());
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let listen_addr = listener.local_addr().unwrap();
        let mut task_server = server.clone();
        let task = tokio::spawn(async move {
            let (socket, addr) = listener.accept().await.unwrap();
            let (admission, guards) = test_connection_admission(addr);
            task_server
                .handle_listener_inner(WsStream::Tcp(socket), addr, "", true, admission, guards)
                .await
                .unwrap();
        });

        let stream = TcpStream::connect(listen_addr).await.unwrap();
        let forwarded_addr = SocketAddr::new(
            "192.0.2.77".parse().unwrap(),
            stream.local_addr().unwrap().port(),
        );
        let mut request = format!("ws://{listen_addr}").into_client_request().unwrap();
        request
            .headers_mut()
            .insert("X-Real-IP", "192.0.2.77".parse().unwrap());
        let (mut client, _) = tokio_tungstenite::client_async(request, stream)
            .await
            .unwrap();
        let mut register = RendezvousMessage::new();
        register.set_register_pk(register_pk("464000001", b"pk-ws"));
        client
            .send(tungstenite::Message::Binary(
                register.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();
        let response = timeout(5000, client.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        assert_eq!(
            register_pk_result(Box::new(response)),
            register_pk_response::Result::OK
        );
        assert!(server.ws_map.lock().await.contains_key(&forwarded_addr));

        for initiator in ["192.0.2.10:12345", "192.0.2.11:12346"] {
            let initiator: SocketAddr = initiator.parse().unwrap();
            server
                .handle_tcp_punch_hole_request(
                    initiator,
                    PunchHoleRequest {
                        id: "464000001".to_owned(),
                        ..Default::default()
                    },
                    "",
                    true,
                )
                .await
                .unwrap();
            let response = timeout(1000, client.next())
                .await
                .unwrap()
                .unwrap()
                .unwrap();
            let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
            let Some(rendezvous_message::Union::PunchHole(punch)) = response.union else {
                panic!("expected PunchHole")
            };
            assert_eq!(AddrMangle::decode(&punch.socket_addr), initiator);
            assert!(udp_rx.try_recv().is_err());
        }

        client.close(None).await.unwrap();
        timeout(1000, task).await.unwrap().unwrap();
        assert!(!server.ws_map.lock().await.contains_key(&forwarded_addr));
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registered_websocket_keeps_writer_after_its_own_punch_request() {
        use tungstenite::client::IntoClientRequest;

        let path = temp_db_path("registered-ws-punch-owner");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut udp_rx) = test_server(db).await;
        server.trusted_proxies = Arc::new(parse_trusted_proxies("127.0.0.1").unwrap());
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let listen_addr = listener.local_addr().unwrap();
        let mut task_server = server.clone();
        let task = tokio::spawn(async move {
            let (socket, addr) = listener.accept().await.unwrap();
            let (admission, guards) = test_connection_admission(addr);
            task_server
                .handle_listener_inner(WsStream::Tcp(socket), addr, "", true, admission, guards)
                .await
                .unwrap();
        });

        let stream = TcpStream::connect(listen_addr).await.unwrap();
        let forwarded_addr = SocketAddr::new(
            "192.0.2.80".parse().unwrap(),
            stream.local_addr().unwrap().port(),
        );
        let mut request = format!("ws://{listen_addr}").into_client_request().unwrap();
        request
            .headers_mut()
            .insert("X-Real-IP", "192.0.2.80".parse().unwrap());
        let (mut client, _) = tokio_tungstenite::client_async(request, stream)
            .await
            .unwrap();
        let mut register = RendezvousMessage::new();
        register.set_register_pk(register_pk("464000010", b"pk-ws-owner"));
        client
            .send(tungstenite::Message::Binary(
                register.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();
        let response = timeout(5000, client.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        assert_eq!(
            register_pk_result(Box::new(response)),
            register_pk_response::Result::OK
        );
        assert!(server.ws_map.lock().await.contains_key(&forwarded_addr));

        // The peer's own PunchHoleRequest must not move its writer out of the
        // WebSocket task: the response to the requester still arrives.
        let mut punch = RendezvousMessage::new();
        punch.set_punch_hole_request(PunchHoleRequest {
            id: "464000099".to_owned(),
            ..Default::default()
        });
        client
            .send(tungstenite::Message::Binary(
                punch.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();
        let response = timeout(5000, client.next())
            .await
            .expect("no response to the PunchHoleRequest")
            .expect("the WebSocket connection closed after the PunchHoleRequest")
            .expect("WebSocket error");
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        let Some(rendezvous_message::Union::PunchHoleResponse(p)) = response.union else {
            panic!("expected PunchHoleResponse")
        };
        assert_eq!(
            p.failure.enum_value(),
            Ok(punch_hole_response::Failure::ID_NOT_EXIST)
        );

        // A punch routed to the peer through ws_map is the next queued
        // message: it must be delivered instead of ending the connection.
        let mut punch = RendezvousMessage::new();
        punch.set_punch_hole_request(PunchHoleRequest {
            id: "464000010".to_owned(),
            ..Default::default()
        });
        client
            .send(tungstenite::Message::Binary(
                punch.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();
        let response = timeout(5000, client.next())
            .await
            .expect("the queued punch was not delivered")
            .expect("the WebSocket connection closed instead of delivering the queued punch")
            .expect("WebSocket error");
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        assert!(matches!(
            response.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));

        // The connection is still registered and serving.
        let initiator: SocketAddr = "192.0.2.12:12347".parse().unwrap();
        server
            .handle_tcp_punch_hole_request(
                initiator,
                PunchHoleRequest {
                    id: "464000010".to_owned(),
                    ..Default::default()
                },
                "",
                true,
            )
            .await
            .unwrap();
        let response = timeout(1000, client.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        let Some(rendezvous_message::Union::PunchHole(punch)) = response.union else {
            panic!("expected PunchHole")
        };
        assert_eq!(AddrMangle::decode(&punch.socket_addr), initiator);
        assert!(udp_rx.try_recv().is_err());

        client.close(None).await.unwrap();
        timeout(1000, task).await.unwrap().unwrap();
        assert!(!server.ws_map.lock().await.contains_key(&forwarded_addr));
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn websocket_route_is_bounded_and_cleanup_respects_ownership() {
        let path = temp_db_path("ws-route-ownership");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, mut udp_rx) = test_server(db).await;
        let addr = "192.0.2.78:1234".parse().unwrap();
        let (old_tx, _old_rx) = mpsc::channel(1);
        let (new_tx, new_rx) = mpsc::channel(1);
        server.ws_map.lock().await.insert(addr, old_tx.clone());
        server.ws_map.lock().await.insert(addr, new_tx.clone());

        server.remove_ws_route(addr, &old_tx).await;
        assert!(server
            .ws_map
            .lock()
            .await
            .get(&addr)
            .unwrap()
            .same_channel(&new_tx));
        let msg = RendezvousMessage::new();
        server
            .send_to_registered_peer(addr, msg.clone())
            .await
            .unwrap();
        assert!(server
            .send_to_registered_peer(addr, msg.clone())
            .await
            .is_err());
        assert!(udp_rx.try_recv().is_err());

        drop(new_rx);
        assert!(server
            .send_to_registered_peer(addr, msg.clone())
            .await
            .is_err());
        assert!(!server.ws_map.lock().await.contains_key(&addr));
        assert!(udp_rx.try_recv().is_err());

        server.send_to_registered_peer(addr, msg).await.unwrap();
        assert!(matches!(udp_rx.try_recv(), Ok(Data::Msg(_, to)) if to == addr));
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    /// Open a WebSocket rendezvous connection served by `server`, returning
    /// the client, the address the server sees for it and the serving task.
    async fn connect_websocket(
        server: &RendezvousServer,
    ) -> (
        tokio_tungstenite::WebSocketStream<TcpStream>,
        SocketAddr,
        tokio::task::JoinHandle<()>,
    ) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let listen_addr = listener.local_addr().unwrap();
        let mut task_server = server.clone();
        let task = tokio::spawn(async move {
            let (socket, addr) = listener.accept().await.unwrap();
            let (admission, guards) = test_connection_admission(addr);
            task_server
                .handle_listener_inner(WsStream::Tcp(socket), addr, "", true, admission, guards)
                .await
                .unwrap();
        });
        let stream = TcpStream::connect(listen_addr).await.unwrap();
        let peer_addr = SocketAddr::new(
            "127.0.0.1".parse().unwrap(),
            stream.local_addr().unwrap().port(),
        );
        let (ws, _) = tokio_tungstenite::client_async("ws://localhost/", stream)
            .await
            .unwrap();
        (ws, peer_addr, task)
    }

    #[tokio::test]
    async fn unregistered_websocket_receives_punch_hole_error_response() {
        let path = temp_db_path("unregistered-ws-error-reply");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let (mut client, addr, task) = connect_websocket(&server).await;

        // The same-origin WSS web client never sends RegisterPk before its
        // punch, but still expects the single server reply.
        let mut punch = RendezvousMessage::new();
        punch.set_punch_hole_request(PunchHoleRequest {
            id: "464000404".to_owned(),
            ..Default::default()
        });
        client
            .send(tungstenite::Message::Binary(
                punch.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();

        let response = timeout(5000, client.next())
            .await
            .expect("no response to the unregistered PunchHoleRequest")
            .expect("the WebSocket connection closed after the PunchHoleRequest")
            .expect("WebSocket error");
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        let Some(rendezvous_message::Union::PunchHoleResponse(p)) = response.union else {
            panic!("expected PunchHoleResponse")
        };
        assert_eq!(
            p.failure.enum_value(),
            Ok(punch_hole_response::Failure::ID_NOT_EXIST)
        );

        client.close(None).await.unwrap();
        timeout(1000, task).await.unwrap().unwrap();
        assert!(!server.ws_map.lock().await.contains_key(&addr));
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn unregistered_websocket_receives_forwarded_relay_response() {
        let path = temp_db_path("unregistered-ws-relay-reply");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;

        // A registered peer that answers the punch over its own WebSocket.
        let (mut peer, peer_addr, peer_task) = connect_websocket(&server).await;
        let mut register = RendezvousMessage::new();
        register.set_register_pk(register_pk("464000020", b"pk-ws-answer"));
        peer.send(tungstenite::Message::Binary(
            register.write_to_bytes().unwrap().into(),
        ))
        .await
        .unwrap();
        let response = timeout(5000, peer.next()).await.unwrap().unwrap().unwrap();
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        assert_eq!(
            register_pk_result(Box::new(response)),
            register_pk_response::Result::OK
        );
        assert!(server.ws_map.lock().await.contains_key(&peer_addr));

        // The unregistered web client punches the peer and awaits one answer.
        let (mut initiator, initiator_addr, initiator_task) = connect_websocket(&server).await;
        let mut punch = RendezvousMessage::new();
        punch.set_punch_hole_request(PunchHoleRequest {
            id: "464000020".to_owned(),
            ..Default::default()
        });
        initiator
            .send(tungstenite::Message::Binary(
                punch.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();

        let punch = timeout(5000, peer.next())
            .await
            .expect("the registered peer did not receive the punch")
            .expect("the peer WebSocket closed")
            .expect("WebSocket error");
        let punch = RendezvousMessage::parse_from_bytes(&punch.into_data()).unwrap();
        let punch = match punch.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => punch,
            other => panic!("expected PunchHole, got {other:?}"),
        };
        assert_eq!(AddrMangle::decode(&punch.socket_addr), initiator_addr);

        // The peer accepts and answers; the answer must reach the initiator
        // even though it never registered.
        authorize_test_reply(
            &mut server,
            "464000020",
            peer_addr,
            initiator_addr,
            AdmissionRoute::Relay,
        )
        .await;
        let mut answer = RendezvousMessage::new();
        answer.set_relay_response(RelayResponse {
            socket_addr: punch.socket_addr,
            ..Default::default()
        });
        peer.send(tungstenite::Message::Binary(
            answer.write_to_bytes().unwrap().into(),
        ))
        .await
        .unwrap();

        let response = timeout(5000, initiator.next())
            .await
            .expect("no forwarded RelayResponse to the unregistered initiator")
            .expect("the initiator WebSocket closed")
            .expect("WebSocket error");
        let response = RendezvousMessage::parse_from_bytes(&response.into_data()).unwrap();
        assert!(matches!(
            response.union,
            Some(rendezvous_message::Union::RelayResponse(_))
        ));

        initiator.close(None).await.unwrap();
        timeout(1000, initiator_task).await.unwrap().unwrap();
        assert!(!server.ws_map.lock().await.contains_key(&initiator_addr));
        peer.close(None).await.unwrap();
        timeout(1000, peer_task).await.unwrap().unwrap();
        assert!(!server.ws_map.lock().await.contains_key(&peer_addr));
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn bounded_control_transport_preserves_legacy_encrypted_nat_query() {
        let path = temp_db_path("bounded-encrypted-nat");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (sign_pk, sign_sk) = sign::KeyPair::generate().unwrap().into_tuple();
        Arc::make_mut(&mut server.inner).sk = Some(sign_sk);

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let client = TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let (socket, addr) = listener.accept().await.unwrap();
        let (admission, guards) = test_connection_admission(addr);
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(
                    WsStream::Tcp(socket),
                    addr,
                    "server-key",
                    false,
                    admission,
                    guards,
                )
                .await
                .unwrap();
        });
        let mut client = FramedStream::from(client, addr);

        // Stock-client version 0 exchange: verify the signed public key,
        // return our public key and the sealed symmetric key, then encrypt.
        let bytes = client.next_timeout(5000).await.unwrap().unwrap();
        let challenge = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        let offer = challenge.key_exchange();
        // The default path stays the legacy offer: no version, no params.
        assert_eq!(offer.version, 0);
        assert!(offer.signed_params.is_empty());
        let signed = &offer.keys[0];
        let verified = sign::verify(signed, &sign_pk).unwrap();
        let remote_pk = box_::PublicKey::from_bytes(&verified).unwrap();
        let (pk, sk) = box_::KeyPair::generate().into_tuple();
        let key = libsodium_rs::crypto_secretbox::Key::generate();
        let nonce = box_::Nonce::from_bytes_exact([0; box_::NONCEBYTES]);
        let sealed = box_::seal(key.as_bytes(), &nonce, &remote_pk, &sk).unwrap();
        let mut exchange = RendezvousMessage::new();
        exchange.set_key_exchange(KeyExchange {
            keys: vec![Bytes::copy_from_slice(pk.as_bytes()), Bytes::from(sealed)],
            ..Default::default()
        });
        client.send(&exchange).await.unwrap();
        client.set_key(key);

        let mut request = RendezvousMessage::new();
        request.set_test_nat_request(TestNatRequest::new());
        client.send(&request).await.unwrap();
        let bytes = client.next_timeout(5000).await.unwrap().unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(response.test_nat_response().port, i32::from(addr.port()));
        timeout(5000, task).await.unwrap().unwrap();
        let _ = std::fs::remove_file(path);
    }

    struct KxTestConn {
        client: FramedStream,
        server_addr: SocketAddr,
        server_pk: sign::PublicKey,
        task: tokio::task::JoinHandle<()>,
        path: std::path::PathBuf,
    }

    impl KxTestConn {
        async fn finish(self) {
            drop(self.client);
            timeout(5000, self.task).await.unwrap().unwrap();
            let _ = std::fs::remove_file(self.path);
        }
    }

    /// Run `handle_listener_inner` on a loopback TCP pair with a signing key
    /// and the requested gate setting.
    async fn start_kx_server(name: &str, require_kx_v1: bool) -> KxTestConn {
        start_kx_server_with_routes(name, require_kx_v1).await.0
    }

    async fn start_kx_server_with_routes(
        name: &str,
        require_kx_v1: bool,
    ) -> (KxTestConn, RendezvousServer, Receiver) {
        let path = temp_db_path(name);
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, rx) = test_server(db).await;
        let (sign_pk, sign_sk) = sign::KeyPair::generate().unwrap().into_tuple();
        let inner = Arc::make_mut(&mut server.inner);
        inner.sk = Some(sign_sk);
        inner.require_kx_v1 = require_kx_v1;
        let routes = server.clone();
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let client = TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let (socket, addr) = listener.accept().await.unwrap();
        let (admission, guards) = test_connection_admission(addr);
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(
                    WsStream::Tcp(socket),
                    addr,
                    "server-key",
                    false,
                    admission,
                    guards,
                )
                .await
                .unwrap();
        });
        let conn = KxTestConn {
            client: FramedStream::from(client, addr),
            server_addr: addr,
            server_pk: sign_pk,
            task,
            path,
        };
        (conn, routes, rx)
    }

    /// Read the server's v1 offer and verify it like the merged client: the
    /// signed marked key, then the signed parameters bound to it and to the
    /// advertised version.
    async fn read_v1_offer(conn: &mut KxTestConn) -> (Vec<u8>, u32) {
        let bytes = conn.client.next_timeout(5000).await.unwrap().unwrap();
        let challenge = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        let ex = challenge.key_exchange();
        assert_eq!(ex.keys.len(), 1);
        assert_eq!(ex.version, KX_VERSION_LATEST);
        let marked = sign::verify(&ex.keys[0], &conn.server_pk).expect("keys[0] is signed");
        assert_eq!(marked.len(), box_::PUBLICKEYBYTES);
        assert_eq!(marked[31] & 0x80, 0x80);
        let signed =
            sign::verify(&ex.signed_params, &conn.server_pk).expect("signed_params is signed");
        assert_eq!(&signed[..KX_PARAMS_DOMAIN.len()], KX_PARAMS_DOMAIN);
        let params = KxParams::parse_from_bytes(&signed[KX_PARAMS_DOMAIN.len()..]).unwrap();
        assert_eq!(params.pk.as_ref(), marked.as_slice());
        assert_eq!(params.version, ex.version);
        (marked, ex.version)
    }

    /// The merged client's reply: seal a fresh secretbox key to the marked
    /// server key with a zero nonce, and pick `version`.
    fn v1_reply(
        marked: &[u8],
        version: u32,
    ) -> (
        KeyExchange,
        libsodium_rs::crypto_secretbox::Key,
        [u8; box_::PUBLICKEYBYTES],
    ) {
        let (client_pk, client_sk) = box_::KeyPair::generate().into_tuple();
        let key = libsodium_rs::crypto_secretbox::Key::generate();
        let nonce = box_::Nonce::from_bytes_exact([0; box_::NONCEBYTES]);
        let sealed = box_::seal(
            key.as_bytes(),
            &nonce,
            &box_::PublicKey::from_bytes(marked).unwrap(),
            &client_sk,
        )
        .unwrap();
        (
            KeyExchange {
                keys: vec![
                    Bytes::copy_from_slice(client_pk.as_bytes()),
                    Bytes::from(sealed),
                ],
                version,
                ..Default::default()
            },
            key,
            *client_pk.as_bytes(),
        )
    }

    fn key_exchange_msg(exchange: KeyExchange) -> RendezvousMessage {
        let mut msg = RendezvousMessage::new();
        msg.set_key_exchange(exchange);
        msg
    }

    /// The server must close the connection without answering in plaintext.
    async fn assert_closed_without_answer(client: &mut FramedStream) {
        let closed = timeout(5000, async {
            while let Some(res) = client.next().await {
                let Ok(bytes) = res else { return };
                let msg = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
                assert!(
                    !msg.has_test_nat_response(),
                    "server answered after a refused key exchange: {msg:?}"
                );
            }
        })
        .await;
        assert!(closed.is_ok(), "connection was not closed");
    }

    async fn complete_v1_handshake(conn: &mut KxTestConn) {
        let (marked, advertised) = read_v1_offer(conn).await;
        let (reply, key, client_pk) = v1_reply(&marked, KX_VERSION_LATEST);
        conn.client.send(&key_exchange_msg(reply)).await.unwrap();
        conn.client
            .set_key_split(
                key,
                true,
                &KxTranscript {
                    initiator_pk: &client_pk,
                    responder_pk: &marked,
                    advertised,
                    picked: KX_VERSION_LATEST,
                },
            )
            .unwrap();
    }

    #[tokio::test]
    async fn encrypted_tcp_punch_retries_share_one_reply_route() {
        let _serial = TEST_SERIAL.lock().await;
        let (mut conn, mut server, mut rx) =
            start_kx_server_with_routes("encrypted-punch-retries", true).await;
        complete_v1_handshake(&mut conn).await;
        let id = "123456789";
        let target: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        server
            .pm
            .db
            .insert_peer(id, b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or(id).await.unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = target;
            peer.last_reg_time = Instant::now();
        }

        let mut request = RendezvousMessage::new();
        request.set_punch_hole_request(PunchHoleRequest {
            id: id.to_owned(),
            licence_key: "server-key".to_owned(),
            ..Default::default()
        });
        // Withhold the peer's answer until all three client attempts arrive.
        for _ in 0..3 {
            conn.client.send(&request).await.unwrap();
            let Some(Data::Msg(msg, addr)) = timeout(5000, rx.recv()).await.unwrap() else {
                panic!("expected a forwarded punch");
            };
            assert_eq!(addr, target);
            assert!(msg.has_punch_hole());
            assert_eq!(
                AddrMangle::decode(&msg.punch_hole().socket_addr),
                conn.server_addr
            );
        }
        let mut reply = RendezvousMessage::new();
        reply.set_punch_hole_response(PunchHoleResponse {
            socket_addr: AddrMangle::encode(target).into(),
            ..Default::default()
        });
        server
            .send_to_tcp_sync(reply, conn.server_addr)
            .await
            .unwrap();
        let bytes = conn.client.next_timeout(5000).await.unwrap().unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(
            AddrMangle::decode(&response.punch_hole_response().socket_addr),
            target
        );
        assert!(server.tcp_punch.lock().await.is_empty());
        drop(server);
        conn.finish().await;
    }

    #[tokio::test]
    async fn require_kx_v1_accepts_split_handshake() {
        let mut conn = start_kx_server("require-kx-v1-accept", true).await;
        complete_v1_handshake(&mut conn).await;
        // Two encrypted request/response rounds exercise the send and receive
        // counters. RegisterPk is the only answered request that keeps the
        // connection open (a TestNatRequest closes it after its response).
        let mut request = RendezvousMessage::new();
        request.set_register_pk(register_pk_with("547000001", b"uuid", b"pk"));
        conn.client.send(&request).await.unwrap();
        let bytes = conn.client.next_timeout(5000).await.unwrap().unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(
            response.register_pk_response().result.enum_value(),
            Ok(register_pk_response::Result::OK)
        );
        let mut request = RendezvousMessage::new();
        request.set_test_nat_request(TestNatRequest::new());
        conn.client.send(&request).await.unwrap();
        let bytes = conn.client.next_timeout(5000).await.unwrap().unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(
            response.test_nat_response().port,
            i32::from(conn.server_addr.port())
        );
        conn.finish().await;
    }

    #[tokio::test]
    async fn require_kx_v1_rejects_legacy_version_0() {
        let mut conn = start_kx_server("require-kx-v1-v0", true).await;
        let (marked, _advertised) = read_v1_offer(&mut conn).await;
        let (reply, _key, _pk) = v1_reply(&marked, 0);
        conn.client.send(&key_exchange_msg(reply)).await.unwrap();
        // Nothing after the refused exchange may be handled in plaintext.
        let mut request = RendezvousMessage::new();
        request.set_test_nat_request(TestNatRequest::new());
        let _ = conn.client.send(&request).await;
        assert_closed_without_answer(&mut conn.client).await;
        conn.finish().await;
    }

    #[tokio::test]
    async fn require_kx_v1_rejects_newer_picked_version() {
        let mut conn = start_kx_server("require-kx-v1-newer", true).await;
        let (marked, _advertised) = read_v1_offer(&mut conn).await;
        let (reply, _key, _pk) = v1_reply(&marked, KX_VERSION_LATEST + 1);
        conn.client.send(&key_exchange_msg(reply)).await.unwrap();
        assert_closed_without_answer(&mut conn.client).await;
        conn.finish().await;
    }

    #[tokio::test]
    async fn require_kx_v1_accepts_plaintext_client_without_kx() {
        // The gate governs key-exchange attempts, not every connection: a
        // plaintext first frame is served as before.
        let mut conn = start_kx_server("require-kx-v1-plaintext", true).await;
        let _ = conn.client.next_timeout(5000).await.unwrap().unwrap();
        let mut request = RendezvousMessage::new();
        request.set_test_nat_request(TestNatRequest::new());
        conn.client.send(&request).await.unwrap();
        let bytes = conn.client.next_timeout(5000).await.unwrap().unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(
            response.test_nat_response().port,
            i32::from(conn.server_addr.port())
        );
        conn.finish().await;

        // Any other first parsed frame drops the pending offer permanently:
        // a later key exchange is refused instead of being matched to it.
        // RegisterPk is used because an answered TestNatRequest closes the
        // connection, leaving nothing to send the later exchange on.
        let mut conn = start_kx_server("require-kx-v1-dropped", true).await;
        let (marked, _advertised) = read_v1_offer(&mut conn).await;
        let mut request = RendezvousMessage::new();
        request.set_register_pk(register_pk_with("547000002", b"uuid", b"pk"));
        conn.client.send(&request).await.unwrap();
        let bytes = conn.client.next_timeout(5000).await.unwrap().unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert!(response.has_register_pk_response());
        // A valid reply to that offer: without the explicit offer drop it
        // would complete the exchange and keep the connection open, so the
        // closure assertion distinguishes the drop.
        let (reply, _key, _pk) = v1_reply(&marked, KX_VERSION_LATEST);
        conn.client.send(&key_exchange_msg(reply)).await.unwrap();
        assert_closed_without_answer(&mut conn.client).await;
        conn.finish().await;
    }

    #[tokio::test]
    async fn require_kx_v1_rejects_repeated_key_exchange() {
        let mut conn = start_kx_server("require-kx-v1-repeat", true).await;
        let (marked, advertised) = read_v1_offer(&mut conn).await;
        let (reply, key, client_pk) = v1_reply(&marked, KX_VERSION_LATEST);
        conn.client.send(&key_exchange_msg(reply)).await.unwrap();
        conn.client
            .set_key_split(
                key,
                true,
                &KxTranscript {
                    initiator_pk: &client_pk,
                    responder_pk: &marked,
                    advertised,
                    picked: KX_VERSION_LATEST,
                },
            )
            .unwrap();
        // A second exchange after v1 is refused, even though it is encrypted.
        let (reply, _key, _pk) = v1_reply(&marked, KX_VERSION_LATEST);
        conn.client.send(&key_exchange_msg(reply)).await.unwrap();
        assert_closed_without_answer(&mut conn.client).await;
        conn.finish().await;
    }

    struct WsTestConn {
        ws: tokio_tungstenite::WebSocketStream<TcpStream>,
        client_port: u16,
        /// The server's process-wide legacy box public key.
        server_pk: [u8; box_::PUBLICKEYBYTES],
        task: tokio::task::JoinHandle<()>,
        path: std::path::PathBuf,
    }

    impl WsTestConn {
        async fn finish(self) {
            drop(self.ws);
            timeout(5000, self.task).await.unwrap().unwrap();
            let _ = std::fs::remove_file(self.path);
        }
    }

    /// Run `handle_listener_inner` in WebSocket mode with the gate on.
    async fn start_ws_server(name: &str) -> WsTestConn {
        let path = temp_db_path(name);
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let server_pk = *server.inner.secure_tcp_pk_b.as_bytes();
        let (_, sign_sk) = sign::KeyPair::generate().unwrap().into_tuple();
        let inner = Arc::make_mut(&mut server.inner);
        inner.sk = Some(sign_sk);
        inner.require_kx_v1 = true;
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let client = TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let client_port = client.local_addr().unwrap().port();
        let (socket, addr) = listener.accept().await.unwrap();
        let (admission, guards) = test_connection_admission(addr);
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(
                    WsStream::Tcp(socket),
                    addr,
                    "server-key",
                    true,
                    admission,
                    guards,
                )
                .await
                .unwrap();
        });
        let (ws, _) = client_async("ws://localhost/", client).await.unwrap();
        WsTestConn {
            ws,
            client_port,
            server_pk,
            task,
            path,
        }
    }

    async fn assert_ws_closed(ws: &mut tokio_tungstenite::WebSocketStream<TcpStream>) {
        match timeout(5000, ws.next()).await {
            Ok(None) | Ok(Some(Err(_))) | Ok(Some(Ok(tungstenite::Message::Close(_)))) => {}
            Ok(Some(Ok(other))) => {
                panic!("WebSocket server sent {other:?} instead of closing")
            }
            Err(_) => panic!("WebSocket connection was not closed"),
        }
    }

    /// Run `handle_listener_inner` in WebSocket mode with the given trusted
    /// proxies and a client that sends a forwarded header. Keeps a handle to
    /// the shared state for assertions and returns the real peer address and
    /// the forwarded address the header claims.
    async fn start_ws_forwarded_server(
        name: &str,
        trusted_proxies: Vec<IpNetwork>,
    ) -> (WsTestConn, RendezvousServer, SocketAddr, SocketAddr) {
        use tokio_tungstenite::tungstenite::client::IntoClientRequest;

        let path = temp_db_path(name);
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        server.trusted_proxies = Arc::new(trusted_proxies);
        let probe = server.clone();
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let client = TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let client_port = client.local_addr().unwrap().port();
        let (socket, addr) = listener.accept().await.unwrap();
        let (admission, guards) = test_connection_admission(addr);
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(
                    WsStream::Tcp(socket),
                    addr,
                    "server-key",
                    true,
                    admission,
                    guards,
                )
                .await
                .unwrap();
        });
        let mut request = "ws://localhost/".into_client_request().unwrap();
        request
            .headers_mut()
            .insert("X-Real-IP", "203.0.113.9".parse().unwrap());
        let (ws, _) = client_async(request, client).await.unwrap();
        let forwarded = SocketAddr::new("203.0.113.9".parse().unwrap(), client_port);
        (
            WsTestConn {
                ws,
                client_port,
                server_pk: Default::default(),
                task,
                path,
            },
            probe,
            addr,
            forwarded,
        )
    }

    async fn register_and_expect_addr(
        conn: &mut WsTestConn,
        probe: &RendezvousServer,
        id: &str,
        expected: SocketAddr,
    ) {
        let mut request = RendezvousMessage::new();
        request.set_register_pk(register_pk_with(id, b"uuid", b"pk"));
        conn.ws
            .send(tungstenite::Message::Binary(
                request.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();
        let msg = timeout(5000, conn.ws.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let response = RendezvousMessage::parse_from_bytes(msg.into_data().as_ref()).unwrap();
        assert!(response.has_register_pk_response());
        // Registration publishes the confirmed address before answering.
        let peer = probe.pm.get(id).await.unwrap().expect("peer registered");
        assert_eq!(peer.read().await.socket_addr, expected);
    }

    #[tokio::test]
    async fn ws_forwarded_header_is_ignored_from_untrusted_peer() {
        let (mut conn, probe, peer, forwarded) =
            start_ws_forwarded_server("ws-untrusted-forwarded", Vec::new()).await;
        assert_ne!(peer.ip(), forwarded.ip());
        register_and_expect_addr(&mut conn, &probe, "547000010", peer).await;
        conn.finish().await;
    }

    #[tokio::test]
    async fn ws_forwarded_header_is_honored_from_trusted_proxy() {
        let trusted = parse_trusted_proxies("127.0.0.1").unwrap();
        let (mut conn, probe, _peer, forwarded) =
            start_ws_forwarded_server("ws-trusted-forwarded", trusted).await;
        register_and_expect_addr(&mut conn, &probe, "547000011", forwarded).await;
        conn.finish().await;
    }

    #[tokio::test]
    async fn websocket_without_key_exchange_still_serves() {
        let mut conn = start_ws_server("ws-no-kx").await;
        // No offer is sent over WebSocket: nothing arrives until the client speaks.
        assert!(
            timeout(300, conn.ws.next()).await.is_err(),
            "WebSocket server sent a frame before the client spoke"
        );
        let mut request = RendezvousMessage::new();
        request.set_test_nat_request(TestNatRequest::new());
        conn.ws
            .send(tungstenite::Message::Binary(
                request.write_to_bytes().unwrap().into(),
            ))
            .await
            .unwrap();
        let msg = timeout(5000, conn.ws.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let bytes = match msg {
            tungstenite::Message::Binary(bytes) => bytes,
            other => panic!("unexpected WebSocket reply: {other:?}"),
        };
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(
            response.test_nat_response().port,
            i32::from(conn.client_port)
        );
        conn.finish().await;
    }

    #[tokio::test]
    async fn websocket_key_exchange_is_rejected() {
        // The reply is valid for the legacy path: a fresh box key sealed to
        // the server's process-wide key. Without the require_kx_v1 branch the
        // server would accept it and keep the WebSocket open, so the closure
        // assertion distinguishes the gate rather than an invalid box.
        for (name, version) in [("ws-kx-v0", 0), ("ws-kx-v1", KX_VERSION_LATEST)] {
            let mut conn = start_ws_server(name).await;
            let (client_pk, client_sk) = box_::KeyPair::generate().into_tuple();
            let key = libsodium_rs::crypto_secretbox::Key::generate();
            let nonce = box_::Nonce::from_bytes_exact([0; box_::NONCEBYTES]);
            let sealed = box_::seal(
                key.as_bytes(),
                &nonce,
                &box_::PublicKey::from_bytes(&conn.server_pk).unwrap(),
                &client_sk,
            )
            .unwrap();
            conn.ws
                .send(tungstenite::Message::Binary(
                    key_exchange_msg(KeyExchange {
                        keys: vec![
                            Bytes::copy_from_slice(client_pk.as_bytes()),
                            Bytes::from(sealed),
                        ],
                        version,
                        ..Default::default()
                    })
                    .write_to_bytes()
                    .unwrap()
                    .into(),
                ))
                .await
                .unwrap();
            assert_ws_closed(&mut conn.ws).await;
            conn.finish().await;
        }
    }

    #[tokio::test]
    async fn bounded_nat_helper_accepts_large_native_online_query() {
        let path = temp_db_path("bounded-online-query");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        for (limit_kb, count, accepted) in
            [(64, 5000, true), (64, 10000, false), (256, 10000, true)]
        {
            server.max_message = parse_max_message_kb(&limit_kb.to_string()).unwrap();
            let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
            let client = TcpStream::connect(listener.local_addr().unwrap())
                .await
                .unwrap();
            let (socket, _) = listener.accept().await.unwrap();
            // Exercise the non-management path of the NAT helper with loopback
            // sockets, independent of external network availability.
            let addr = "192.0.2.1:12345".parse().unwrap();
            server
                .handle_listener2(
                    socket,
                    addr,
                    &Arc::new(Admission::new(AdmissionLimits::default())),
                )
                .await;
            let mut client = FramedStream::from(client, addr);

            let mut request = RendezvousMessage::new();
            request.set_online_request(OnlineRequest {
                id: "1234567890".to_owned(),
                peers: (0..count).map(|id| format!("{id:010}")).collect(),
                ..Default::default()
            });
            assert_eq!(
                request.write_to_bytes().unwrap().len() <= server.max_message,
                accepted
            );
            // The oversized request may be rejected before the full frame has
            // been written, depending on the socket buffer and scheduling.
            let sent = client.send(&request).await;
            if accepted {
                sent.unwrap();
                let bytes = client.next_timeout(5000).await.unwrap().unwrap();
                let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
                assert_eq!(response.online_response().states.len(), count / 8);
            } else {
                assert!(!matches!(
                    timeout(5000, client.next()).await.unwrap(),
                    Some(Ok(_))
                ));
            }
        }
        drop(server);
        let _ = std::fs::remove_file(path);
    }

    /// The loopback admin CLI on the NAT port keeps working even when the
    /// admission caps are exhausted.
    #[tokio::test]
    async fn nat_helper_loopback_admin_is_exempt_from_admission() {
        let path = temp_db_path("nat-admin-exempt");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 1,
            max_connections_per_ip: 1,
        }));
        // Fill the only slots with another connection.
        let _connection = admission.try_connection().unwrap();
        let _ip = admission.try_ip(admission_ip("198.51.100.9")).unwrap();

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let mut client = TcpStream::connect(addr).await.unwrap();
        let (socket, peer_addr) = listener.accept().await.unwrap();
        assert!(peer_addr.ip().is_loopback());
        server.handle_listener2(socket, peer_addr, &admission).await;
        client.write_all(b"h\n").await.unwrap();
        let mut buf = [0u8; 4096];
        let n = timeout(2000, client.read(&mut buf)).await.unwrap().unwrap();
        assert!(String::from_utf8_lossy(&buf[..n]).contains("limits"));
        let _ = std::fs::remove_file(path);
    }

    /// The same NAT helper path from a non-loopback source is refused at the
    /// cap: the socket is closed without spawning a task.
    #[tokio::test]
    async fn nat_helper_non_loopback_path_is_refused_when_admission_is_full() {
        let path = temp_db_path("nat-admin-refused");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 1,
            max_connections_per_ip: 1,
        }));
        let _connection = admission.try_connection().unwrap();
        let _ip = admission.try_ip(admission_ip("198.51.100.9")).unwrap();

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let mut client = TcpStream::connect(addr).await.unwrap();
        let (socket, _) = listener.accept().await.unwrap();
        let source: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        server.handle_listener2(socket, source, &admission).await;
        let _ = client.write_all(b"h\n").await;
        let mut buf = [0u8; 64];
        match timeout(2000, client.read(&mut buf)).await {
            Ok(Ok(n)) => assert_eq!(n, 0, "a refused connection must be closed"),
            // A reset is an equally closed socket.
            Ok(Err(_)) | Err(_) => {}
        }
        let _ = std::fs::remove_file(path);
    }

    /// A WS connection over the cap is closed before its upgrade starts: the
    /// reservation is taken on the accept path, not inside the handshake.
    #[tokio::test]
    async fn ws_listener_admission_rejects_before_the_upgrade() {
        let path = temp_db_path("ws-admission-reject");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 1,
            max_connections_per_ip: 1,
        }));
        let _connection = admission.try_connection().unwrap();
        let _ip = admission.try_ip(admission_ip("198.51.100.9")).unwrap();

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let mut client = TcpStream::connect(addr).await.unwrap();
        let (socket, peer_addr) = listener.accept().await.unwrap();
        server
            .handle_listener(WsStream::Tcp(socket), peer_addr, "", true, &admission)
            .await;
        let _ = client
            .write_all(b"GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
            .await;
        let mut buf = [0u8; 64];
        match timeout(2000, client.read(&mut buf)).await {
            Ok(Ok(n)) => assert_eq!(n, 0, "a refused connection must be closed"),
            Ok(Err(_)) | Err(_) => {}
        }
        let _ = std::fs::remove_file(path);
    }

    async fn test_server(db: Database) -> (RendezvousServer, Receiver) {
        test_server_with_registration_limit(db, DEFAULT_MAX_CONCURRENT_REGISTRATIONS).await
    }
    async fn test_server_with_registration_limit(
        db: Database,
        limit: usize,
    ) -> (RendezvousServer, Receiver) {
        test_server_with_limits(
            db,
            limit,
            DEFAULT_MAX_REGISTER_BURST_PER_IP,
            DEFAULT_MAX_NEW_IDS_PER_IP,
        )
        .await
    }

    async fn test_server_with_limits(
        db: Database,
        limit: usize,
        ip_block_max_burst: u32,
        ip_block_max_ids: usize,
    ) -> (RendezvousServer, Receiver) {
        let (tx, rx) = mpsc::channel(16);
        let (secure_tcp_pk_b, secure_tcp_sk_b) = box_::KeyPair::generate().into_tuple();
        let server = RendezvousServer {
            tcp_punch: Default::default(),
            pm: PeerMap::with_db(db),
            tx,
            relay_servers: Default::default(),
            relay_servers0: Default::default(),
            relay_servers_configured: String::new(),
            rendezvous_servers: Default::default(),
            inner: Arc::new(Inner {
                serial: 0,
                version: String::new(),
                software_url: String::new(),
                mask: None,
                local_ip: String::new(),
                sk: None,
                require_kx_v1: false,
                stun: false,
                secure_tcp_pk_b,
                secure_tcp_sk_b,
            }),
            ws_map: Default::default(),
            webrtc_routes: Default::default(),
            trusted_proxies: Default::default(),
            registration_slots: Arc::new(Semaphore::new(limit)),
            registration_limit: limit,
            max_message: DEFAULT_MAX_MESSAGE_KB << 10,
            attempts: Default::default(),
            policy: {
                let policy = Arc::new(FakePolicy::unmanaged());
                // Registration mechanics tests: admission allowed and the
                // deployment gate open unless a test scripts otherwise.
                policy.set_admission(Some(true));
                policy
            },
            relay_command_port: None,
            ip_block_max_burst,
            ip_block_max_ids,
        };
        (server, rx)
    }

    const TEST_WEBRTC_OFFER_FINGERPRINT: &str =
        "sha-256 00:01:02:03:04:05:06:07:08:09:0A:0B:0C:0D:0E:0F:10:11:12:13:14:15:16:17:18:19:1A:1B:1C:1D:1E:1F";

    fn test_webrtc_offer_endpoint(session_key: &str) -> String {
        let payload = serde_json::json!({
            "type": "offer",
            "ice_policy": "all",
            "sdp": format!(
                "v=0\r\na=fingerprint:{session_key}\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n"
            )
        });
        format!(
            "webrtc://{}",
            STANDARD.encode(payload.to_string().as_bytes())
        )
    }

    fn test_webrtc_answer_endpoint() -> String {
        let payload = serde_json::json!({
            "type": "answer",
            "sdp": "v=0\r\na=fingerprint:sha-256 20:21:22:23:24:25:26:27:28:29:2A:2B:2C:2D:2E:2F:30:31:32:33:34:35:36:37:38:39:3A:3B:3C:3D:3E:3F\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n"
        });
        format!(
            "webrtc://{}",
            STANDARD.encode(payload.to_string().as_bytes())
        )
    }

    /// A native TCP signaling sink whose key exchange already completed, so it
    /// can carry WebRTC offers like an authenticated client connection.
    async fn encrypted_tcp_sink_pair(
        server: &RendezvousServer,
    ) -> (
        SocketAddr,
        Framed<TcpStream, BytesCodec>,
        hbb_common::futures_util::stream::SplitStream<Framed<WsStream, BytesCodec>>,
    ) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let client = TcpStream::connect(addr).await.unwrap();
        let (stream, _) = listener.accept().await.unwrap();
        let (sink, read_half) = Framed::new(WsStream::Tcp(stream), BytesCodec::new()).split();
        let key = libsodium_rs::crypto_secretbox::Key::from_bytes(&[0x11u8; 32]).unwrap();
        server.tcp_punch.lock().await.insert(
            try_into_v4(addr),
            Arc::new(Mutex::new(Sink::Tss(SafeTcpStreamSink {
                sink,
                encrypt: Some(Encrypt::new(key)),
            }))),
        );
        (addr, Framed::new(client, BytesCodec::new()), read_half)
    }

    #[test]
    fn webrtc_offer_session_key_matches_the_upstream_envelope() {
        let key = TEST_WEBRTC_OFFER_FINGERPRINT;
        assert_eq!(
            webrtc_offer_session_key(&test_webrtc_offer_endpoint(key)),
            Some(key.to_owned())
        );

        let answer = serde_json::json!({
            "type": "answer",
            "sdp": format!("v=0\r\na=fingerprint:{key}\r\n")
        });
        let answer = format!(
            "webrtc://{}",
            STANDARD.encode(answer.to_string().as_bytes())
        );
        assert_eq!(webrtc_offer_session_key(&answer), None);

        let video_only = serde_json::json!({
            "type": "offer",
            "sdp": format!("v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=fingerprint:{key}\r\n")
        });
        let video_only = format!(
            "webrtc://{}",
            STANDARD.encode(video_only.to_string().as_bytes())
        );
        assert_eq!(webrtc_offer_session_key(&video_only), None);
        assert_eq!(webrtc_offer_session_key("webrtc://%%%"), None);
    }

    fn register_pk(id: &str, pk: &'static [u8]) -> RegisterPk {
        register_pk_with(id, b"uuid", pk)
    }

    fn register_pk_with(id: &str, uuid: &'static [u8], pk: &'static [u8]) -> RegisterPk {
        RegisterPk {
            id: id.to_owned(),
            uuid: Bytes::from_static(uuid),
            pk: Bytes::from_static(pk),
            ..Default::default()
        }
    }

    fn temp_db_path(name: &str) -> std::path::PathBuf {
        std::env::temp_dir().join(format!(
            "deskforge-{}-{}.sqlite3",
            name,
            uuid::Uuid::new_v4()
        ))
    }

    /// A second connection holding SQLite's EXCLUSIVE lock, like an external
    /// process that briefly owns the database. Rolling it back releases the
    /// lock; the server's pool is untouched and keeps working afterwards.
    async fn exclusive_lock(path: &std::path::Path) -> sqlx::SqliteConnection {
        let mut conn = sqlx::SqliteConnection::connect(path.to_str().unwrap())
            .await
            .unwrap();
        sqlx::query("BEGIN EXCLUSIVE")
            .execute(&mut conn)
            .await
            .unwrap();
        conn
    }

    async fn release_lock(mut conn: sqlx::SqliteConnection) {
        sqlx::query("ROLLBACK").execute(&mut conn).await.unwrap();
    }

    /// Shorten SQLite's busy wait so a contended operation fails promptly
    /// instead of sleeping for the default five seconds.
    async fn set_busy_timeout(db: &Database) {
        let mut conn = db.pool.acquire().await.unwrap();
        sqlx::query("PRAGMA busy_timeout = 50")
            .execute(&mut *conn)
            .await
            .unwrap();
    }

    async fn recv_punch_hole_response(socket: &mut FramedSocket) -> PunchHoleResponse {
        let (bytes, _) = timeout(1000, socket.next())
            .await
            .expect("timed out waiting for a rendezvous response")
            .expect("rendezvous socket closed")
            .expect("rendezvous socket error");
        match RendezvousMessage::parse_from_bytes(&bytes).unwrap().union {
            Some(rendezvous_message::Union::PunchHoleResponse(p)) => p,
            other => panic!("unexpected rendezvous response: {other:?}"),
        }
    }

    async fn recv_register_pk_response(socket: &mut FramedSocket) -> register_pk_response::Result {
        let (bytes, _) = timeout(5000, socket.next())
            .await
            .expect("timed out waiting for a registration response")
            .expect("rendezvous socket closed")
            .expect("rendezvous socket error");
        match RendezvousMessage::parse_from_bytes(&bytes).unwrap().union {
            Some(rendezvous_message::Union::RegisterPkResponse(r)) => {
                r.result.enum_value_or_default()
            }
            other => panic!("unexpected rendezvous response: {other:?}"),
        }
    }

    fn register_pk_result(msg: Box<RendezvousMessage>) -> register_pk_response::Result {
        match (*msg).union {
            Some(rendezvous_message::Union::RegisterPkResponse(r)) => {
                r.result.enum_value_or_default()
            }
            other => panic!("unexpected rendezvous response: {other:?}"),
        }
    }

    /// Run the real network loop and check that a registration whose database
    /// write is stuck does not stall device B.
    #[tokio::test]
    async fn slow_registration_for_one_device_does_not_stall_the_network_loop() {
        let path = temp_db_path("slow-registration");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        db.insert_peer("111111111", b"uuid-a", b"pk-a0", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        db.insert_peer("222222222", b"uuid-b", b"pk-b", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let (server, mut rx) = test_server(db).await;
        // Both peers are cached, so neither registration needs a database
        // read; only A's changed key needs the database write.
        let _ = server.pm.get_or("111111111").await.unwrap();
        let _ = server.pm.get_or("222222222").await.unwrap();

        // Hold every pool connection: A's write can start but never finish.
        let mut held = Vec::new();
        for _ in 0..server.pm.db.pool.options().get_max_connections() {
            held.push(server.pm.db.pool.acquire().await.unwrap());
        }

        let mut listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let mut listener2 = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let mut listener3 = WsListener::Tcp(TcpListener::bind("127.0.0.1:0").await.unwrap());
        let mut socket = FramedSocket::new("127.0.0.1:0".parse::<SocketAddr>().unwrap())
            .await
            .unwrap();
        let server_addr = socket.local_addr().unwrap();
        let key = String::new();
        let mut server_loop = server.clone();
        let loop_task = tokio::spawn(async move {
            server_loop
                .io_loop(
                    &mut rx,
                    Some(&mut listener),
                    Some(&mut listener2),
                    &mut listener3,
                    Some(&mut socket),
                    &key,
                )
                .await;
        });

        let mut client = FramedSocket::new("127.0.0.1:0".parse::<SocketAddr>().unwrap())
            .await
            .unwrap();
        // A: the changed key forces a database write blocked by the held
        // connections.
        let mut msg = RendezvousMessage::new();
        msg.set_register_pk(register_pk_with("111111111", b"uuid-a", b"pk-a1"));
        client.send(&msg, server_addr).await.unwrap();
        // B: an unchanged registration is fully in memory.
        let mut msg = RendezvousMessage::new();
        msg.set_register_pk(register_pk_with("222222222", b"uuid-b", b"pk-b"));
        client.send(&msg, server_addr).await.unwrap();

        // B must be answered while A's write is still blocked. If registration
        // were awaited on the loop, this response would never arrive.
        assert_eq!(
            recv_register_pk_response(&mut client).await,
            register_pk_response::Result::OK
        );

        // Release the database: A completes and answers exactly once.
        drop(held);
        assert_eq!(
            recv_register_pk_response(&mut client).await,
            register_pk_response::Result::OK
        );

        loop_task.abort();
        let _ = loop_task.await;
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    /// Send one RegisterPk datagram through the real UDP entry point.
    async fn send_udp_register_pk(
        server: &mut RendezvousServer,
        socket: &mut FramedSocket,
        rk: RegisterPk,
        addr: SocketAddr,
    ) {
        let mut msg = RendezvousMessage::new();
        msg.set_register_pk(rk);
        let bytes = BytesMut::from(&msg.write_to_bytes().unwrap()[..]);
        server.handle_udp(&bytes, addr, socket, "").await.unwrap();
    }

    /// Registration overload must bound the work, not queue it: sustained
    /// excess RegisterPk datagrams are answered immediately on the UDP socket,
    /// never through the response channel, and every accepted registration
    /// still answers exactly once when the database unblocks.
    #[tokio::test]
    async fn registration_overload_is_bounded_and_answered_immediately() {
        const LIMIT: usize = 2;
        const EXCESS: usize = 6;
        let path = temp_db_path("registration-overload");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut rx) = test_server_with_registration_limit(db, LIMIT).await;

        // Hold every pool connection: accepted registrations reach the
        // database boundary and stay in flight.
        let mut held = Vec::new();
        for _ in 0..server.pm.db.pool.options().get_max_connections() {
            held.push(server.pm.db.pool.acquire().await.unwrap());
        }

        // The test socket is its own client, so the rejections sent on it can
        // be read back in order. A dedicated loopback IP keeps this test's
        // IP-limiter window independent of the other tests' 127.0.0.1 traffic.
        let mut socket = FramedSocket::new("127.0.0.9:0".parse::<SocketAddr>().unwrap())
            .await
            .unwrap();
        let addr = socket.local_addr().unwrap();
        for i in 0..LIMIT {
            send_udp_register_pk(
                &mut server,
                &mut socket,
                register_pk_with(&format!("overload-{i}"), b"uuid", b"pk"),
                addr,
            )
            .await;
            // The permit is taken before the task exists, so the bound is
            // observable synchronously.
            assert_eq!(server.registration_slots.available_permits(), LIMIT - 1 - i);
        }
        // Sustained excess: each is rejected at once, no task spawned and
        // nothing queued.
        for i in 0..EXCESS {
            send_udp_register_pk(
                &mut server,
                &mut socket,
                register_pk_with(&format!("overload-excess-{i}"), b"uuid", b"pk"),
                addr,
            )
            .await;
        }
        assert_eq!(server.registration_slots.available_permits(), 0);
        for _ in 0..EXCESS {
            assert_eq!(recv_register_pk_response(&mut socket).await, TOO_FREQUENT);
        }
        assert!(
            rx.try_recv().is_err(),
            "rejections must not grow the response queue"
        );

        // Release the database: each accepted registration completes and
        // answers exactly once through the channel.
        drop(held);
        for _ in 0..LIMIT {
            match rx.recv().await {
                Some(Data::Msg(msg, a)) => {
                    assert_eq!(a, addr);
                    assert_eq!(register_pk_result(msg), register_pk_response::Result::OK);
                }
                other => panic!("expected an accepted registration response, got {other:?}"),
            }
        }
        assert!(
            rx.try_recv().is_err(),
            "every registration answers exactly once"
        );

        // The permits come back when the tasks end.
        for _ in 0..1000 {
            if server.registration_slots.available_permits() == LIMIT {
                break;
            }
            tokio::task::yield_now().await;
        }
        assert_eq!(server.registration_slots.available_permits(), LIMIT);

        // Completed registrations do not accumulate registration locks: the
        // amortized prune keeps the map bounded independently of the count.
        for i in 0..(REGISTRATION_LOCK_PRUNE_EVERY * 3) {
            drop(server.pm.lock_registration(&format!("prune-{i}")).await);
        }
        assert!(server.pm.registration_lock_count().await <= REGISTRATION_LOCK_PRUNE_EVERY);

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    /// A STUN Binding request on the real UDP entry point is answered on the
    /// same socket with XOR-MAPPED-ADDRESS, and only when STUN is enabled.
    #[tokio::test]
    async fn stun_binding_request_is_answered_on_the_udp_socket() {
        let path = temp_db_path("stun-udp");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let mut socket = FramedSocket::new("127.0.0.1:0".parse::<SocketAddr>().unwrap())
            .await
            .unwrap();
        let addr = socket.local_addr().unwrap();
        let txid = [0x5A; 12];
        let mut request = Vec::new();
        request.extend_from_slice(&0x0001u16.to_be_bytes());
        request.extend_from_slice(&0u16.to_be_bytes());
        request.extend_from_slice(&0x2112A442u32.to_be_bytes());
        request.extend_from_slice(&txid);

        // Off by default: the datagram falls through to the rendezvous
        // parser, which does not answer it.
        server
            .handle_udp(&BytesMut::from(&request[..]), addr, &mut socket, "")
            .await
            .unwrap();
        assert!(
            timeout(100, socket.next()).await.is_err(),
            "STUN disabled must not answer"
        );

        let mut inner = (*server.inner).clone();
        inner.stun = true;
        server.inner = Arc::new(inner);
        server
            .handle_udp(&BytesMut::from(&request[..]), addr, &mut socket, "")
            .await
            .unwrap();
        let (response, _) = timeout(1000, socket.next())
            .await
            .expect("timed out waiting for a STUN response")
            .expect("STUN socket closed")
            .expect("STUN socket error");

        // Binding Success, echoed cookie and transaction ID, and one
        // 8-byte IPv4 XOR-MAPPED-ADDRESS attribute.
        assert_eq!(response.len(), 32);
        assert_eq!(&response[..2], &[0x01, 0x01]);
        assert_eq!(&response[2..4], &12u16.to_be_bytes());
        assert_eq!(&response[4..8], &0x2112A442u32.to_be_bytes());
        assert_eq!(&response[8..20], &txid);
        assert_eq!(&response[20..22], &0x0020u16.to_be_bytes());
        assert_eq!(&response[22..24], &8u16.to_be_bytes());
        assert_eq!(response[24], 0);
        assert_eq!(response[25], 1);
        assert_eq!(
            u16::from_be_bytes([response[26], response[27]]) ^ 0x2112,
            addr.port()
        );
        assert_eq!(
            Ipv4Addr::new(
                response[28] ^ 0x21,
                response[29] ^ 0x12,
                response[30] ^ 0xA4,
                response[31] ^ 0x42,
            ),
            Ipv4Addr::LOCALHOST
        );

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    /// TCP/WS registrations are bounded by the same slots as UDP even without
    /// a pre-acquired permit: at the limit the next request is answered
    /// TOO_FREQUENT instead of waiting for a slot.
    #[tokio::test]
    async fn tcp_registration_overload_is_bounded_and_answered_immediately() {
        const LIMIT: usize = 1;
        let path = temp_db_path("tcp-registration-overload");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server_with_registration_limit(db, LIMIT).await;

        // Hold every pool connection: the accepted registration reaches the
        // database boundary and stays in flight, holding its slot.
        let mut held = Vec::new();
        for _ in 0..server.pm.db.pool.options().get_max_connections() {
            held.push(server.pm.db.pool.acquire().await.unwrap());
        }

        // A dedicated IP keeps the process-wide IP limiter independent of the
        // other tests running in parallel.
        let addr: SocketAddr = "10.9.9.8:12345".parse().unwrap();
        // A poll can come back Pending before reaching the slot or the
        // decision under test: the IP limiter is one process-wide async mutex
        // shared with every test in this binary, so the first poll may wait
        // for another test to release it. Re-poll with a hard bound instead
        // of assuming the first poll gets past the limiter. The loop exits on
        // the first poll that observes the expected state, so it costs
        // nothing when uncontended.
        const POLL_BOUND: usize = 100_000;
        let mut accepted = server.clone();
        let mut first = Box::pin(accepted.handle_register_pk(
            register_pk_with("tcp-overload-0", b"uuid", b"pk"),
            addr,
            false,
            None,
        ));
        // Drive it to the database wait: once past the limiter the poll takes
        // the only slot and parks on the pool.
        let mut polls = 0;
        loop {
            assert!(
                poll!(first.as_mut()).is_pending(),
                "the accepted registration must stay in flight while the pool is held"
            );
            if server.registration_slots.available_permits() == 0 {
                break;
            }
            polls += 1;
            assert!(
                polls < POLL_BOUND,
                "the accepted registration never took its slot after {POLL_BOUND} polls"
            );
            tokio::task::yield_now().await;
        }

        // Over the limit: the next TCP/WS registration is rejected as soon as
        // it gets past the limiter, so it neither waits for a slot nor reaches
        // the database.
        let mut second = Box::pin(server.handle_register_pk(
            register_pk_with("tcp-overload-1", b"uuid", b"pk"),
            addr,
            true,
            None,
        ));
        let mut polls = 0;
        loop {
            match poll!(second.as_mut()) {
                Poll::Ready(result) => {
                    assert_eq!(
                        result,
                        Err(TOO_FREQUENT),
                        "an over-limit TCP/WS registration must be answered at once, not queued"
                    );
                    break;
                }
                Poll::Pending => {
                    polls += 1;
                    assert!(
                        polls < POLL_BOUND,
                        "the over-limit registration was never answered after {POLL_BOUND} polls"
                    );
                    tokio::task::yield_now().await;
                }
            }
        }
        drop(second);

        // Release the database: the accepted registration completes and
        // returns its slot.
        drop(held);
        assert_eq!(first.await, Ok(register_pk_response::Result::OK));
        assert_eq!(server.registration_slots.available_permits(), LIMIT);

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    /// A heartbeat that refreshes the peer's port while a registration is
    /// waiting on the database must not leave socket_addr on the old IP: the
    /// publication keeps a newer port only for the accepted registration IP,
    /// so socket_addr, info.ip and the persisted row agree again.
    #[tokio::test]
    async fn concurrent_heartbeat_does_not_desync_the_registered_address() {
        let path = temp_db_path("address-desync");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        // Dedicated IPs keep the process-wide rate limiter independent of the
        // other tests running in parallel.
        let a: SocketAddr = "10.8.0.1:1111".parse().unwrap();
        let a_new_port: SocketAddr = "10.8.0.1:1112".parse().unwrap();
        let b: SocketAddr = "10.8.0.2:2222".parse().unwrap();
        let id = "desync-000001";

        // Registered at A.
        assert_eq!(
            server
                .clone()
                .handle_register_pk(register_pk_with(id, b"uuid", b"pk"), a, false, None)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        let peer = server.pm.get_in_memory(id).await.unwrap();
        {
            let r = peer.read().await;
            assert_eq!(r.socket_addr, a);
            assert_eq!(r.info.ip, "10.8.0.1");
        }

        // Hold every pool connection: B's registration passes the identity
        // check and blocks on the database write.
        let mut held = Vec::new();
        for _ in 0..server.pm.db.pool.options().get_max_connections() {
            held.push(server.pm.db.pool.acquire().await.unwrap());
        }
        let mut registering = server.clone();
        let mut registration = Box::pin(registering.handle_register_pk(
            register_pk_with(id, b"uuid", b"pk"),
            b,
            false,
            None,
        ));
        assert!(poll!(registration.as_mut()).is_pending());

        // While the write is in flight, a heartbeat from A with a changed port
        // refreshes socket_addr. It must not survive B's publication.
        let mut heartbeat = server.clone();
        assert!(!heartbeat.update_addr(id.to_owned(), a_new_port).await);
        {
            let r = peer.read().await;
            assert_eq!(r.socket_addr, a_new_port);
            assert_eq!(r.info.ip, "10.8.0.1");
        }

        drop(held);
        assert_eq!(registration.await, Ok(register_pk_response::Result::OK));
        {
            let r = peer.read().await;
            assert_eq!(r.socket_addr, b);
            assert_eq!(r.info.ip, "10.8.0.2");
        }
        let row = server.pm.db.get_peer(id).await.unwrap().unwrap();
        assert!(
            row.info.contains("10.8.0.2"),
            "the persisted row must carry the accepted registration IP: {}",
            row.info
        );

        // The next registration from B sees no change and must keep B, not
        // revert to a stale address it can no longer repair.
        assert_eq!(
            server
                .clone()
                .handle_register_pk(register_pk_with(id, b"uuid", b"pk"), b, false, None)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        {
            let r = peer.read().await;
            assert_eq!(r.socket_addr, b);
            assert_eq!(r.info.ip, "10.8.0.2");
        }

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    /// A registration blocked on the database must not keep the peer's state
    /// lock, otherwise other work for the same device (e.g. RegisterPeer's
    /// address update) would still be stalled behind the write.
    #[tokio::test]
    async fn blocked_registration_keeps_the_peer_state_lock_free() {
        let path = temp_db_path("registration-peer-lock");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        db.insert_peer("111111111", b"uuid-a", b"pk-a0", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let (mut server, _rx) = test_server(db).await;
        let peer = server.pm.get_or("111111111").await.unwrap();

        // Hold every pool connection: the write can start but never finish.
        let mut held = Vec::new();
        for _ in 0..server.pm.db.pool.options().get_max_connections() {
            held.push(server.pm.db.pool.acquire().await.unwrap());
        }
        let mut registration = Box::pin(server.handle_register_pk(
            register_pk_with("111111111", b"uuid-a", b"pk-a1"),
            "127.0.0.1:12345".parse().unwrap(),
            false,
            None,
        ));
        // Drive it to the database wait: the first poll runs through every
        // uncontended in-memory step and parks on the pool.
        assert!(poll!(registration.as_mut()).is_pending());
        assert!(peer.try_write().is_ok());

        drop(held);
        assert_eq!(registration.await, Ok(register_pk_response::Result::OK));
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn concurrent_same_id_registrations_keep_db_and_cache_consistent() {
        let path = temp_db_path("concurrent-registration");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let addr: SocketAddr = "127.0.0.1:12345".parse().unwrap();
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk0", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();

        // Hold every pool connection: both registrations run up to the
        // database boundary but cannot pass it, so their critical sections
        // overlap with certainty instead of by scheduling luck. The limit is
        // read from the pool itself (MAX_DATABASE_CONNECTIONS, default 1)
        // rather than assuming the default, and the environment is never
        // mutated from a test (unsafe since Rust 2024 and racy across
        // parallel tests).
        let mut held = Vec::new();
        for _ in 0..server.pm.db.pool.options().get_max_connections() {
            held.push(server.pm.db.pool.acquire().await.unwrap());
        }
        let mut a = server.clone();
        let mut b = server.clone();
        let mut fa =
            Box::pin(a.handle_register_pk(register_pk("123456789", b"pk1"), addr, false, None));
        let mut fb =
            Box::pin(b.handle_register_pk(register_pk("123456789", b"pk2"), addr, false, None));
        assert!(poll!(fa.as_mut()).is_pending());
        assert!(poll!(fb.as_mut()).is_pending());
        drop(held);

        let (ra, rb) = join!(fa.as_mut(), fb.as_mut());
        assert_eq!(ra, Ok(register_pk_response::Result::OK));
        assert_eq!(rb, Ok(register_pk_response::Result::OK));
        let row = server.pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.uuid, b"uuid".to_vec());
        let cached = peer.read().await;
        assert_eq!(row.uuid, cached.uuid);
        assert_eq!(row.pk, cached.pk);
        assert_eq!(row.guid, cached.guid);
        drop(cached);
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn conflicting_uuid_registrations_do_not_bypass_the_identity_check() {
        let path = temp_db_path("conflicting-uuid");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let addr: SocketAddr = "127.0.0.1:12345".parse().unwrap();

        // Both registrations see the same not-yet-registered id before either
        // can persist, the historical window in which the second uuid could
        // slip past the identity check. Hold every pool connection so the
        // overlap is deterministic for any MAX_DATABASE_CONNECTIONS (read from
        // the pool, never by mutating the environment from a test).
        let mut held = Vec::new();
        for _ in 0..server.pm.db.pool.options().get_max_connections() {
            held.push(server.pm.db.pool.acquire().await.unwrap());
        }
        let mut a = server.clone();
        let mut b = server.clone();
        let mut fa = Box::pin(a.handle_register_pk(
            register_pk_with("123456789", b"uuid-a", b"pk"),
            addr,
            false,
            None,
        ));
        let mut fb = Box::pin(b.handle_register_pk(
            register_pk_with("123456789", b"uuid-b", b"pk"),
            addr,
            false,
            None,
        ));
        assert!(poll!(fa.as_mut()).is_pending());
        assert!(poll!(fb.as_mut()).is_pending());
        drop(held);

        let (ra, rb) = join!(fa.as_mut(), fb.as_mut());
        let accepted_uuid = match (&ra, &rb) {
            (
                Ok(register_pk_response::Result::OK),
                Err(register_pk_response::Result::UUID_MISMATCH),
            ) => b"uuid-a".to_vec(),
            (
                Err(register_pk_response::Result::UUID_MISMATCH),
                Ok(register_pk_response::Result::OK),
            ) => b"uuid-b".to_vec(),
            other => panic!("expected exactly one accepted registration, got {other:?}"),
        };
        assert_eq!(server.pm.db.count_peers().await.unwrap(), 1);
        let row = server.pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.uuid, accepted_uuid);
        let cached = server.pm.get_in_memory("123456789").await.unwrap();
        let cached = cached.read().await;
        assert_eq!(cached.uuid, accepted_uuid);
        assert_eq!(row.pk, cached.pk);
        assert_eq!(row.guid, cached.guid);
        drop(cached);
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn transient_database_failure_preserves_state_and_recovers() {
        let path = temp_db_path("transient-database");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        db.insert_peer("123456789", b"uuid", b"pk0", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let (mut server, _rx) = test_server(db).await;
        let addr: SocketAddr = "127.0.0.1:12345".parse().unwrap();

        // Read failure: an external writer owns the database, so the peer
        // cannot be loaded. A read error must not be interpreted as "absent":
        // the client gets SERVER_ERROR and no placeholder is cached.
        set_busy_timeout(&server.pm.db).await;
        let lock = exclusive_lock(&path).await;
        assert_eq!(
            server
                .handle_register_pk(register_pk("123456789", b"pk1"), addr, false, None)
                .await,
            Err(register_pk_response::Result::SERVER_ERROR)
        );
        assert!(server.pm.get_in_memory("123456789").await.is_none());
        release_lock(lock).await;
        assert_eq!(
            server
                .pm
                .db
                .get_peer("123456789")
                .await
                .unwrap()
                .unwrap()
                .pk,
            b"pk0".to_vec()
        );

        // The same server instance (no restart) recovers once the lock is gone.
        assert_eq!(
            server
                .handle_register_pk(register_pk("123456789", b"pk1"), addr, false, None)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        let peer = server.pm.get_in_memory("123456789").await.unwrap();
        {
            let r = peer.read().await;
            assert_eq!(r.uuid, Bytes::from_static(b"uuid"));
            assert_eq!(r.pk, Bytes::from_static(b"pk1"));
            assert_eq!(r.info.ip, "127.0.0.1");
        }
        let row = server.pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.pk, b"pk1".to_vec());

        // Write failure: the peer is cached, an update cannot be persisted.
        // The client gets SERVER_ERROR and no confirmed state changes.
        set_busy_timeout(&server.pm.db).await;
        let lock = exclusive_lock(&path).await;
        assert_eq!(
            server
                .handle_register_pk(register_pk("123456789", b"pk2"), addr, false, None)
                .await,
            Err(register_pk_response::Result::SERVER_ERROR)
        );
        {
            let r = peer.read().await;
            assert_eq!(r.pk, Bytes::from_static(b"pk1"));
            assert_eq!(r.uuid, Bytes::from_static(b"uuid"));
        }
        release_lock(lock).await;
        let row = server.pm.db.get_peer("123456789").await.unwrap().unwrap();
        assert_eq!(row.pk, b"pk1".to_vec());

        // Same instance again: the retry succeeds and cache and row agree.
        assert_eq!(
            server
                .handle_register_pk(register_pk("123456789", b"pk2"), addr, false, None)
                .await,
            Ok(register_pk_response::Result::OK)
        );
        let row = server.pm.db.get_peer("123456789").await.unwrap().unwrap();
        let cached = peer.read().await;
        assert_eq!(row.pk, cached.pk);
        assert_eq!(row.uuid, cached.uuid);
        assert_eq!(cached.pk, Bytes::from_static(b"pk2"));
        drop(cached);
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[derive(Clone, Copy, PartialEq)]
    enum Punch {
        Hole,
        Local,
    }

    enum Request {
        Hole(PunchHoleSent),
        Local(LocalAddr),
    }

    async fn send_punch(
        server: &mut RendezvousServer,
        socket: &mut FramedSocket,
        request: Request,
        sender: SocketAddr,
    ) -> PunchHoleResponse {
        match request {
            Request::Hole(phs) => {
                server
                    .handle_hole_sent(phs, sender, Some(socket), false)
                    .await
            }
            Request::Local(la) => server.handle_local_addr(la, sender, Some(socket)).await,
        }
        .unwrap();
        recv_punch_hole_response(socket).await
    }

    #[tokio::test]
    async fn punch_hole_responses_follow_the_client_protocol() {
        let path = temp_db_path("punch-hole-response");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let unsigned_inner = server.inner.clone();
        let (server_pk, sk) = sign::keypair_from_seed(&[7u8; sign::SEEDBYTES])
            .unwrap()
            .into_tuple();
        let peer_pk = b"pk";
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", peer_pk, "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        peer.write().await.last_reg_time = Instant::now();
        // A cached peer that never registered a pk.
        let _ = server.pm.get_or("111111111").await.unwrap();

        let mut socket = FramedSocket::new("127.0.0.1:0".parse::<SocketAddr>().unwrap())
            .await
            .unwrap();
        let my_addr = socket.local_addr().unwrap();
        let sender: SocketAddr = "127.0.0.1:23456".parse().unwrap();
        let local: SocketAddr = "192.168.1.2:1234".parse().unwrap();
        // A punch reply is only forwarded for an attempt authorized by this
        // controller; record one as the punch request path would.
        {
            let p = peer.read().await;
            server.attempts.lock().await.record(
                Attempt {
                    // The controller is this test's socket, not the peer that
                    // answers the punch.
                    controller: my_addr,
                    target_id: "123456789".to_owned(),
                    target_guid: p.guid.clone(),
                    target_addr: p.socket_addr,
                    route: AdmissionRoute::Punch,
                    relay_uuid: String::new(),
                    relay_server: String::new(),
                    operator: 0,
                    token: String::new(),
                    switch_code: String::new(),
                    relay_replied: false,
                    expires: Instant::now() + ATTEMPT_TTL,
                },
                Instant::now(),
            );
        }

        // Client contract: a response carrying socket_addr is a successful
        // punch; other_failure is read only when socket_addr is empty, and pk
        // is an optional peer-identity check. Upstream hbbs therefore answers
        // unsigned and connectable whenever no signature can be produced, and
        // an error response never carries success fields. Error cases come
        // last: they close the pool for the rest of the test.
        struct Case {
            punch: Punch,
            id: &'static str,
            version: &'static str,
            server_sk: bool,
            addr: Option<SocketAddr>,
            signed: bool,
        }
        #[rustfmt::skip]
        let cases = [
            Case { punch: Punch::Hole, id: "123456789", version: "test", server_sk: true, addr: Some(sender), signed: true },
            Case { punch: Punch::Local, id: "123456789", version: "test", server_sk: true, addr: Some(local), signed: true },
            Case { punch: Punch::Hole, id: "404", version: "test", server_sk: true, addr: None, signed: false },
            Case { punch: Punch::Local, id: "404", version: "test", server_sk: true, addr: None, signed: false },
            Case { punch: Punch::Hole, id: "111111111", version: "test", server_sk: true, addr: None, signed: false },
            Case { punch: Punch::Local, id: "111111111", version: "test", server_sk: true, addr: None, signed: false },
            Case { punch: Punch::Hole, id: "123456789", version: "test", server_sk: false, addr: Some(sender), signed: false },
            Case { punch: Punch::Hole, id: "123456789", version: "", server_sk: true, addr: Some(sender), signed: false },
            Case { punch: Punch::Hole, id: "987654321", version: "test", server_sk: true, addr: None, signed: false },
            Case { punch: Punch::Local, id: "987654321", version: "test", server_sk: true, addr: None, signed: false },
        ];

        let mut pool_closed = false;
        for case in cases {
            if case.addr.is_none() && !pool_closed {
                server.pm.db.pool.close().await;
                pool_closed = true;
            }
            server.inner = Arc::new(Inner {
                sk: if case.server_sk {
                    Some(sk.clone())
                } else {
                    None
                },
                ..(*unsigned_inner).clone()
            });
            let id = case.id.to_owned();
            let version = case.version.to_owned();
            let socket_addr = AddrMangle::encode(my_addr).into();
            let request = match case.punch {
                Punch::Hole => Request::Hole(PunchHoleSent {
                    socket_addr,
                    id,
                    version,
                    ..Default::default()
                }),
                Punch::Local => Request::Local(LocalAddr {
                    socket_addr,
                    local_addr: AddrMangle::encode(local).into(),
                    id,
                    version,
                    ..Default::default()
                }),
            };
            let p = match case.addr {
                Some(_) => Some(send_punch(&mut server, &mut socket, request, sender).await),
                None => {
                    match request {
                        Request::Hole(phs) => {
                            server
                                .handle_hole_sent(phs, sender, Some(&mut socket), false)
                                .await
                        }
                        Request::Local(la) => {
                            server
                                .handle_local_addr(la, sender, Some(&mut socket))
                                .await
                        }
                    }
                    .unwrap();
                    None
                }
            };
            match case.addr {
                Some(addr) => {
                    let p = p.unwrap();
                    assert_eq!(AddrMangle::decode(&p.socket_addr), addr);
                    assert!(p.other_failure.is_empty());
                    assert_eq!(!p.pk.is_empty(), case.signed);
                    assert_eq!(p.is_local(), case.punch == Punch::Local);
                    if case.signed {
                        // Verify like the client: server signature over IdPk.
                        let id_pk =
                            IdPk::parse_from_bytes(&sign::verify(&p.pk, &server_pk).unwrap())
                                .unwrap();
                        assert_eq!(id_pk.id, case.id);
                        assert_eq!(id_pk.pk, Bytes::from_static(peer_pk));
                    }
                }
                None => {
                    // Unadmitted or unknown target: dropped silently, so no
                    // address, key or failure detail is disclosed.
                    assert!(p.is_none());
                    assert!(
                        timeout(100, socket.next()).await.is_err(),
                        "unexpected reply for unadmitted {}",
                        case.id
                    );
                }
            }
        }

        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn webrtc_offer_is_forwarded_and_bypasses_legacy_local_address_lookup() {
        let path = temp_db_path("webrtc-offer-forwarding");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut rx) = test_server(db).await;
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"198.51.100.10\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        let initiator_addr: SocketAddr = "198.51.100.10:30000".parse().unwrap();
        let peer_addr: SocketAddr = "198.51.100.10:21116".parse().unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            peer.last_reg_time = Instant::now();
        }

        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        // RustDesk 1.5.5 permits direct ICE when force_relay is paired with
        // ice_policy="all"; only server-owned relay policy suppresses the offer.
        let offer = test_webrtc_offer_endpoint(session_key);
        let request = PunchHoleRequest {
            id: "123456789".to_owned(),
            nat_type: NatType::SYMMETRIC.into(),
            udp_port: 52123,
            force_relay: true,
            upnp_port: 21118,
            socket_addr_v6: AddrMangle::encode(
                "[2001:db8::1]:52123".parse::<SocketAddr>().unwrap(),
            )
            .into(),
            webrtc_sdp_offer: offer.clone(),
            ..Default::default()
        };
        let (message, target) = server
            .handle_punch_hole_request(initiator_addr, request, "", false, true)
            .await
            .unwrap();

        assert_eq!(target, Some(peer_addr));
        match message.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => {
                assert_eq!(punch.webrtc_sdp_offer, offer);
                assert_eq!(punch.nat_type.enum_value().unwrap(), NatType::SYMMETRIC);
                assert_eq!((punch.udp_port, punch.upnp_port), (52123, 21118));
                assert!(punch.force_relay);
                assert_eq!(
                    AddrMangle::decode(&punch.socket_addr_v6),
                    "[2001:db8::1]:52123".parse::<SocketAddr>().unwrap()
                );
            }
            other => panic!("expected PunchHole with SDP offer, got {other:?}"),
        }
        assert!(server.webrtc_routes.lock().await.contains_key(session_key));

        let udp_request = PunchHoleRequest {
            id: "123456789".to_owned(),
            webrtc_sdp_offer: offer,
            ..Default::default()
        };
        let udp_initiator: SocketAddr = "198.51.100.11:30001".parse().unwrap();
        server
            .handle_udp_punch_hole_request(udp_initiator, udp_request, "")
            .await
            .unwrap();

        let Some(Data::Msg(udp_message, udp_target)) = rx.recv().await else {
            panic!("expected legacy UDP PunchHole forwarding");
        };
        assert_eq!(udp_target, peer_addr);
        match udp_message.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => {
                assert!(punch.webrtc_sdp_offer.is_empty());
            }
            other => panic!("expected PunchHole without WebRTC offer, got {other:?}"),
        }
        assert_eq!(server.webrtc_routes.lock().await.len(), 1);

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn server_forced_relay_suppresses_the_webrtc_offer() {
        let path = temp_db_path("webrtc-server-relay-policy");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        server.inner = Arc::new(Inner {
            mask: Some(Ipv4Network::new(Ipv4Addr::new(10, 0, 0, 0), 24).unwrap()),
            ..(*server.inner).clone()
        });
        let peer_addr: SocketAddr = "10.0.0.20:21116".parse().unwrap();
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"10.0.0.20\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            peer.last_reg_time = Instant::now();
        }

        let request = PunchHoleRequest {
            id: "123456789".to_owned(),
            webrtc_sdp_offer: test_webrtc_offer_endpoint(TEST_WEBRTC_OFFER_FINGERPRINT),
            ..Default::default()
        };
        let (message, target) = server
            .handle_punch_hole_request(
                "198.51.100.10:30000".parse().unwrap(),
                request,
                "",
                false,
                true,
            )
            .await
            .unwrap();

        assert_eq!(target, Some(peer_addr));
        match message.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => {
                assert!(punch.webrtc_sdp_offer.is_empty());
                assert_eq!(punch.nat_type.enum_value().unwrap(), NatType::SYMMETRIC);
            }
            other => panic!("expected legacy PunchHole fallback, got {other:?}"),
        }
        assert!(server.webrtc_routes.lock().await.is_empty());

        // The client-side force-relay flag must also bypass the same-LAN local
        // address shortcut when no usable WebRTC offer is available.
        let request = PunchHoleRequest {
            id: "123456789".to_owned(),
            force_relay: true,
            ..Default::default()
        };
        let (message, target) = server
            .handle_punch_hole_request("10.0.0.10:30000".parse().unwrap(), request, "", false, true)
            .await
            .unwrap();
        assert_eq!(target, Some(peer_addr));
        match message.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => {
                assert_eq!(punch.nat_type.enum_value().unwrap(), NatType::SYMMETRIC);
            }
            other => panic!("forced relay must bypass FetchLocalAddr, got {other:?}"),
        }

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn always_use_relay_overrides_peer_ice_policy_and_force_relay() {
        // Regression guard for C1 offer suppression; it does not prove delivery-time retirement.
        let path = temp_db_path("webrtc-forced-relay-policy");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            peer.last_reg_time = Instant::now();
        }
        let (initiator_addr, mut receiver, _read_half) = tcp_sink_pair(&server).await;

        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        // The offer envelope declares ice_policy "all" and the request asks for
        // a relay: neither may override the server's relay decision.
        let request = PunchHoleRequest {
            id: "123456789".to_owned(),
            force_relay: true,
            webrtc_sdp_offer: test_webrtc_offer_endpoint(session_key),
            ..Default::default()
        };
        let (message, target) = {
            let _guard = AlwaysUseRelayGuard::set(true).await;
            server
                .handle_punch_hole_request(initiator_addr, request, "", false, true)
                .await
                .unwrap()
        };
        assert_eq!(target, Some(peer_addr));
        match message.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => {
                assert!(punch.webrtc_sdp_offer.is_empty());
                assert_eq!(punch.nat_type.enum_value().unwrap(), NatType::SYMMETRIC);
            }
            other => panic!("expected legacy PunchHole fallback, got {other:?}"),
        }
        assert!(server.webrtc_routes.lock().await.is_empty());

        // No route was registered, so the answer must not reach the initiator as
        // WebRTC signaling.
        let phs = PunchHoleSent {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            id: "123456789".to_owned(),
            version: "test".to_owned(),
            webrtc_sdp_answer: test_webrtc_answer_endpoint(),
            ..Default::default()
        };
        server
            .handle_hole_sent(phs, peer_addr, None, true)
            .await
            .unwrap();
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for PunchHoleResponse")
            .unwrap()
            .unwrap();
        assert!(RendezvousMessage::parse_from_bytes(&bytes)
            .unwrap()
            .punch_hole_response()
            .webrtc_sdp_answer
            .is_empty());

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn enabling_relay_retires_a_live_webrtc_route_for_answers_and_candidates() {
        let path = temp_db_path("webrtc-route-retired-on-relay");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (initiator_addr, mut receiver, _read_half) = tcp_sink_pair(&server).await;
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            peer.last_reg_time = Instant::now();
        }

        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        let request = || PunchHoleRequest {
            id: "123456789".to_owned(),
            webrtc_sdp_offer: test_webrtc_offer_endpoint(session_key),
            ..Default::default()
        };
        let answer = || PunchHoleSent {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            id: "123456789".to_owned(),
            version: "test".to_owned(),
            webrtc_sdp_answer: test_webrtc_answer_endpoint(),
            ..Default::default()
        };

        // The real punch flow records the attempt the answer must match.
        let (message, target) = server
            .handle_punch_hole_request(initiator_addr, request(), "", true, true)
            .await
            .unwrap();
        assert_eq!(target, Some(peer_addr));
        match message.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => assert_eq!(
                punch.webrtc_sdp_offer,
                test_webrtc_offer_endpoint(session_key)
            ),
            other => panic!("expected forwarded WebRTC offer, got {other:?}"),
        }
        assert!(server.webrtc_routes.lock().await.contains_key(session_key));

        // Direct signaling delivers the answer and keeps the route for ICE.
        server
            .handle_hole_sent(answer(), peer_addr, None, true)
            .await
            .unwrap();
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for the WebRTC answer")
            .unwrap()
            .unwrap();
        assert_eq!(
            RendezvousMessage::parse_from_bytes(&bytes)
                .unwrap()
                .punch_hole_response()
                .webrtc_sdp_answer,
            test_webrtc_answer_endpoint()
        );
        assert!(server.webrtc_routes.lock().await.contains_key(session_key));

        // With the initiator inside the LAN mask and the peer outside it,
        // server policy now requires relay.
        server.inner = Arc::new(Inner {
            mask: Some(Ipv4Network::new(Ipv4Addr::new(127, 0, 0, 0), 8).unwrap()),
            ..(*server.inner).clone()
        });
        // A UDP socket on the initiator's port keeps the TCP signaling sink
        // alive for the ICE check below while making the answer visible.
        let mut udp_socket = FramedSocket::new(format!("127.0.0.1:{}", initiator_addr.port()))
            .await
            .unwrap();
        server
            .handle_hole_sent(answer(), peer_addr, Some(&mut udp_socket), true)
            .await
            .unwrap();
        let (bytes, _) = udp_socket
            .next_timeout(1000)
            .await
            .expect("timed out waiting for the legacy PunchHoleResponse")
            .unwrap();
        assert!(RendezvousMessage::parse_from_bytes(&bytes)
            .unwrap()
            .punch_hole_response()
            .webrtc_sdp_answer
            .is_empty());
        assert!(server.webrtc_routes.lock().await.is_empty());

        // A fresh route under direct policy is retired by an ICE candidate once
        // the mask makes relay required again.
        server.inner = Arc::new(Inner {
            mask: None,
            ..(*server.inner).clone()
        });
        let (_, target) = server
            .handle_punch_hole_request(initiator_addr, request(), "", true, true)
            .await
            .unwrap();
        assert_eq!(target, Some(peer_addr));
        assert!(server.webrtc_routes.lock().await.contains_key(session_key));
        server.inner = Arc::new(Inner {
            mask: Some(Ipv4Network::new(Ipv4Addr::new(127, 0, 0, 0), 8).unwrap()),
            ..(*server.inner).clone()
        });
        let (answerer_tx, _answerer_rx) = mpsc::channel(WS_RENDEZVOUS_QUEUE);
        let mut message = RendezvousMessage::new();
        message.set_ice_candidate(IceCandidate {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            session_key: session_key.to_owned(),
            candidate: "candidate:1 1 UDP 1 192.0.2.1 5000 typ host".to_owned(),
            ..Default::default()
        });
        let mut kx = KxState::default();
        assert!(
            !server
                .handle_tcp(
                    &message.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    peer_addr,
                    "",
                    Some(&answerer_tx)
                )
                .await,
            "rejected WebRTC signaling must be terminal for the connection"
        );
        assert!(
            timeout(100, receiver.next()).await.is_err(),
            "a retired route must not deliver ICE to the initiator"
        );
        assert!(server.webrtc_routes.lock().await.is_empty());

        // RelayResponse answers follow the same policy: register a fresh route
        // under direct policy, then require relay before the answer arrives.
        server.inner = Arc::new(Inner {
            mask: None,
            ..(*server.inner).clone()
        });
        let (_, target) = server
            .handle_punch_hole_request(initiator_addr, request(), "", true, true)
            .await
            .unwrap();
        assert_eq!(target, Some(peer_addr));
        assert!(server.webrtc_routes.lock().await.contains_key(session_key));
        server.inner = Arc::new(Inner {
            mask: Some(Ipv4Network::new(Ipv4Addr::new(127, 0, 0, 0), 8).unwrap()),
            ..(*server.inner).clone()
        });
        // A RelayResponse is admitted only for a relay attempt authorized by
        // the controller's own request.
        authorize_test_reply(
            &mut server,
            "123456789",
            peer_addr,
            initiator_addr,
            AdmissionRoute::Relay,
        )
        .await;
        let mut relay_response = RelayResponse {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            version: "test".to_owned(),
            webrtc_sdp_answer: test_webrtc_answer_endpoint(),
            ..Default::default()
        };
        relay_response.set_id("123456789".to_owned());
        let mut message = RendezvousMessage::new();
        message.set_relay_response(relay_response);
        let mut kx = KxState::default();
        server
            .handle_tcp(
                &message.write_to_bytes().unwrap(),
                &mut None,
                &mut kx,
                peer_addr,
                "",
                Some(&answerer_tx),
            )
            .await;
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for the RelayResponse")
            .unwrap()
            .unwrap();
        assert!(RendezvousMessage::parse_from_bytes(&bytes)
            .unwrap()
            .relay_response()
            .webrtc_sdp_answer
            .is_empty());
        assert!(server.webrtc_routes.lock().await.is_empty());

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn both_lan_peers_keep_direct_webrtc_signaling() {
        // Positive control for the XOR policy: both peers in the LAN mask stay direct.
        let path = temp_db_path("webrtc-both-lan");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        server.inner = Arc::new(Inner {
            mask: Some(Ipv4Network::new(Ipv4Addr::new(127, 0, 0, 0), 8).unwrap()),
            ..(*server.inner).clone()
        });
        let peer_addr: SocketAddr = "127.0.0.2:21116".parse().unwrap();
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"127.0.0.2\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            peer.last_reg_time = Instant::now();
        }
        let (initiator_addr, mut receiver, _read_half) = tcp_sink_pair(&server).await;
        assert!(server.is_lan(initiator_addr) && server.is_lan(peer_addr));

        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        let request = PunchHoleRequest {
            id: "123456789".to_owned(),
            webrtc_sdp_offer: test_webrtc_offer_endpoint(session_key),
            ..Default::default()
        };
        let (message, target) = server
            .handle_punch_hole_request(initiator_addr, request, "", true, true)
            .await
            .unwrap();
        assert_eq!(target, Some(peer_addr));
        match message.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => assert_eq!(
                punch.webrtc_sdp_offer,
                test_webrtc_offer_endpoint(session_key)
            ),
            other => panic!("both-LAN peers must keep the WebRTC offer, got {other:?}"),
        }
        assert!(server.webrtc_routes.lock().await.contains_key(session_key));

        // The answer is delivered and the route stays for trickled ICE.
        server
            .handle_hole_sent(
                PunchHoleSent {
                    socket_addr: AddrMangle::encode(initiator_addr).into(),
                    id: "123456789".to_owned(),
                    version: "test".to_owned(),
                    webrtc_sdp_answer: test_webrtc_answer_endpoint(),
                    ..Default::default()
                },
                peer_addr,
                None,
                true,
            )
            .await
            .unwrap();
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for the WebRTC answer")
            .unwrap()
            .unwrap();
        assert_eq!(
            RendezvousMessage::parse_from_bytes(&bytes)
                .unwrap()
                .punch_hole_response()
                .webrtc_sdp_answer,
            test_webrtc_answer_endpoint()
        );
        assert!(server.webrtc_routes.lock().await.contains_key(session_key));

        // One answerer ICE candidate reaches the initiator as well.
        let candidate = IceCandidate {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            session_key: session_key.to_owned(),
            candidate: "candidate:1 1 UDP 1 192.0.2.1 5000 typ host".to_owned(),
            ..Default::default()
        };
        assert!(server
            .handle_ice_candidate_from_answerer(candidate, peer_addr, true)
            .await
            .unwrap());
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for the trickled ICE candidate")
            .unwrap()
            .unwrap();
        assert!(matches!(
            RendezvousMessage::parse_from_bytes(&bytes).unwrap().union,
            Some(rendezvous_message::Union::IceCandidate(_))
        ));

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn unencrypted_tcp_punch_request_falls_back_without_registering_webrtc() {
        let path = temp_db_path("webrtc-unauthenticated-tcp");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut rx) = test_server(db).await;
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            peer.last_reg_time = Instant::now();
        }

        let request = PunchHoleRequest {
            id: "123456789".to_owned(),
            webrtc_sdp_offer: test_webrtc_offer_endpoint(TEST_WEBRTC_OFFER_FINGERPRINT),
            ..Default::default()
        };
        let mut message = RendezvousMessage::new();
        message.set_punch_hole_request(request);
        let mut kx = KxState::default();
        assert!(
            server
                .handle_tcp(
                    &message.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    "198.51.100.10:30000".parse().unwrap(),
                    "",
                    None
                )
                .await
        );

        match rx.recv().await.unwrap() {
            Data::Msg(message, addr) => {
                assert_eq!(addr, peer_addr);
                match message.union.as_ref() {
                    Some(rendezvous_message::Union::PunchHole(punch)) => {
                        assert!(punch.webrtc_sdp_offer.is_empty());
                    }
                    other => panic!("expected legacy PunchHole fallback, got {other:?}"),
                }
            }
            other => panic!("expected legacy PunchHole datagram, got {other:?}"),
        }
        assert!(server.webrtc_routes.lock().await.is_empty());

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn tcp_signaling_sink_lifetime_tracks_webrtc_route() {
        let path = temp_db_path("webrtc-tcp-sink-lifetime");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        {
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            peer.last_reg_time = Instant::now();
        }

        // A WebRTC offer on an authenticated native TCP connection keeps the
        // sink local: the answer and trickled ICE reuse it later.
        let (webrtc_addr, _webrtc_receiver, _webrtc_read) = encrypted_tcp_sink_pair(&server).await;
        let mut webrtc_sink = server.tcp_punch.lock().await.get(&webrtc_addr).cloned();
        let mut offer = RendezvousMessage::new();
        offer.set_punch_hole_request(PunchHoleRequest {
            id: "123456789".to_owned(),
            webrtc_sdp_offer: test_webrtc_offer_endpoint(TEST_WEBRTC_OFFER_FINGERPRINT),
            ..Default::default()
        });
        let mut kx = KxState::default();
        assert!(
            server
                .handle_tcp(
                    &offer.write_to_bytes().unwrap(),
                    &mut webrtc_sink,
                    &mut kx,
                    webrtc_addr,
                    "",
                    None
                )
                .await
        );
        assert!(
            webrtc_sink.is_some(),
            "a live WebRTC offer needs its TCP sink"
        );

        let (relay_addr, _relay_receiver, _relay_read) = tcp_sink_pair(&server).await;
        let mut relay_sink = server.tcp_punch.lock().await.get(&relay_addr).cloned();
        let mut relay = RendezvousMessage::new();
        relay.set_request_relay(RequestRelay {
            id: "123456789".to_owned(),
            ..Default::default()
        });
        let mut kx = KxState::default();
        assert!(
            server
                .handle_tcp(
                    &relay.write_to_bytes().unwrap(),
                    &mut relay_sink,
                    &mut kx,
                    relay_addr,
                    "",
                    None
                )
                .await
        );
        assert!(
            relay_sink.is_none(),
            "RequestRelay uses a fresh one-shot rendezvous connection"
        );

        let (legacy_addr, _legacy_receiver, _legacy_read) = tcp_sink_pair(&server).await;
        let mut legacy_sink = server.tcp_punch.lock().await.get(&legacy_addr).cloned();
        let mut legacy = RendezvousMessage::new();
        legacy.set_punch_hole_request(PunchHoleRequest {
            id: "123456789".to_owned(),
            ..Default::default()
        });
        let mut kx = KxState::default();
        assert!(
            server
                .handle_tcp(
                    &legacy.write_to_bytes().unwrap(),
                    &mut legacy_sink,
                    &mut kx,
                    legacy_addr,
                    "",
                    None
                )
                .await
        );
        assert!(
            legacy_sink.is_none(),
            "legacy one-shot requests must release the local sink"
        );
        assert_eq!(server.webrtc_routes.lock().await.len(), 1);

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn webrtc_ice_candidates_are_bound_to_the_offer_and_both_participants() {
        let path = temp_db_path("webrtc-ice-routing");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut rx) = test_server(db).await;
        let (initiator_addr, mut initiator_receiver, _initiator_read) =
            tcp_sink_pair(&server).await;
        let mut initiator_sink = server.tcp_punch.lock().await.get(&initiator_addr).cloned();
        let (initiator_tx, _initiator_rx) = mpsc::channel(WS_RENDEZVOUS_QUEUE);
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        assert!(
            server
                .register_webrtc_route(session_key, "123456789", initiator_addr, peer_addr)
                .await
        );
        assert!(
            !server
                .register_webrtc_route("sha-256 40:41:42:43:44:45:46:47:48:49:4A:4B:4C:4D:4E:4F:50:51:52:53:54:55:56:57:58:59:5A:5B:5C:5D:5E:5F", "123456789", initiator_addr, peer_addr)
                .await,
            "a second answer-ambiguous session for the same initiator/peer must be declined"
        );

        let offerer_ice = IceCandidate {
            id: "123456789".to_owned(),
            session_key: session_key.to_owned(),
            candidate: "{\"candidate\":\"candidate:1 1 UDP 1 192.0.2.1 5000 typ host\"}".to_owned(),
            ..Default::default()
        };
        let mut offerer_message = RendezvousMessage::new();
        offerer_message.set_ice_candidate(offerer_ice);
        let mut kx = KxState::default();
        assert!(
            server
                .handle_tcp(
                    &offerer_message.write_to_bytes().unwrap(),
                    &mut initiator_sink,
                    &mut kx,
                    initiator_addr,
                    "",
                    Some(&initiator_tx)
                )
                .await,
            "WSS offerer signaling connection should remain open"
        );
        match rx.recv().await.unwrap() {
            Data::Msg(message, addr) => {
                assert_eq!(addr, peer_addr);
                assert!(matches!(
                    message.union.as_ref(),
                    Some(rendezvous_message::Union::IceCandidate(_))
                ));
            }
            other => panic!("expected ICE candidate to be routed to the answerer, got {other:?}"),
        }

        assert!(
            server
                .note_webrtc_answer("123456789", initiator_addr, peer_addr, false)
                .await
        );
        let answerer_ice = IceCandidate {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            session_key: session_key.to_owned(),
            candidate: "{\"candidate\":\"candidate:2 1 UDP 1 192.0.2.2 5001 typ host\"}".to_owned(),
            ..Default::default()
        };
        let mut answerer_message = RendezvousMessage::new();
        answerer_message.set_ice_candidate(answerer_ice);
        let (answerer_tx, _answerer_rx) = mpsc::channel(WS_RENDEZVOUS_QUEUE);
        let mut kx = KxState::default();
        assert!(
            server
                .handle_tcp(
                    &answerer_message.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    peer_addr,
                    "",
                    Some(&answerer_tx)
                )
                .await,
            "TLS answerer signaling connection should remain open"
        );
        let routed = timeout(1_000, initiator_receiver.next())
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let routed = RendezvousMessage::parse_from_bytes(&routed).unwrap();
        assert!(matches!(
            routed.union.as_ref(),
            Some(rendezvous_message::Union::IceCandidate(_))
        ));

        assert!(
            !server
                .handle_tcp(
                    &answerer_message.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    "203.0.113.20:21117".parse().unwrap(),
                    "",
                    Some(&answerer_tx)
                )
                .await,
            "WSS answerer signaling must match the registered peer connection, not just its IP"
        );
        assert!(
            timeout(100, initiator_receiver.next()).await.is_err(),
            "a candidate from another WSS connection must not be forwarded"
        );

        assert!(
            !server
                .handle_tcp(
                    &answerer_message.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    "192.0.2.99:50000".parse().unwrap(),
                    "",
                    None
                )
                .await,
            "unencrypted TCP must not be accepted as an answerer ICE channel"
        );
        assert!(
            timeout(100, initiator_receiver.next()).await.is_err(),
            "a candidate from an unbound transport must not be forwarded"
        );

        server
            .webrtc_routes
            .lock()
            .await
            .get_mut(session_key)
            .unwrap()
            .expires_at = Instant::now() - Duration::from_secs(1);
        server.cleanup_expired_webrtc_routes().await;
        assert!(server.webrtc_routes.lock().await.is_empty());

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn webrtc_route_limits_bound_peer_and_source_fanout() {
        let path = temp_db_path("webrtc-route-limits");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        let peer_id = "123456789";

        for index in 0..MAX_WEBRTC_ROUTES_PER_PEER {
            let initiator_addr: SocketAddr =
                format!("198.51.100.10:{}", 30000 + index).parse().unwrap();
            let session_key = format!("peer-cap-{index}");
            assert!(
                server
                    .register_webrtc_route(&session_key, peer_id, initiator_addr, peer_addr)
                    .await
            );
        }
        assert!(
            !server
                .register_webrtc_route(
                    "peer-cap-overflow",
                    peer_id,
                    "198.51.100.10:40000".parse().unwrap(),
                    peer_addr
                )
                .await,
            "one peer must not exceed its concurrent signaling route cap"
        );

        for index in 0..MAX_WEBRTC_ROUTES_PER_IP {
            let initiator_addr: SocketAddr =
                format!("192.0.2.10:{}", 30000 + index).parse().unwrap();
            let session_key = format!("ip-cap-{index}");
            let peer_id = format!("peer-{index}");
            assert!(
                server
                    .register_webrtc_route(&session_key, &peer_id, initiator_addr, peer_addr)
                    .await
            );
        }
        assert!(
            !server
                .register_webrtc_route(
                    "ip-cap-overflow",
                    "peer-overflow",
                    "192.0.2.10:40000".parse().unwrap(),
                    peer_addr
                )
                .await,
            "one source IP must not exceed its concurrent signaling route cap"
        );

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn webrtc_candidate_limits_reject_oversized_and_excessive_candidates() {
        let path = temp_db_path("webrtc-candidate-limits");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _rx) = test_server(db).await;
        let initiator_addr: SocketAddr = "198.51.100.10:30000".parse().unwrap();
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        assert!(
            server
                .register_webrtc_route(session_key, "123456789", initiator_addr, peer_addr)
                .await
        );

        let oversized = IceCandidate {
            id: "123456789".to_owned(),
            session_key: session_key.to_owned(),
            candidate: "x".repeat(MAX_WEBRTC_CANDIDATE_BYTES + 1),
            ..Default::default()
        };
        assert!(
            server
                .authorize_webrtc_candidate(&oversized, initiator_addr, true, false)
                .await
                .is_none(),
            "oversized ICE candidates must be rejected"
        );

        let candidate = IceCandidate {
            id: "123456789".to_owned(),
            session_key: session_key.to_owned(),
            candidate: "candidate:1 1 UDP 1 192.0.2.1 5000 typ host".to_owned(),
            ..Default::default()
        };
        for _ in 0..MAX_WEBRTC_CANDIDATES_PER_DIRECTION {
            assert!(server
                .authorize_webrtc_candidate(&candidate, initiator_addr, true, false)
                .await
                .is_some());
        }
        assert!(
            server
                .authorize_webrtc_candidate(&candidate, initiator_addr, true, false)
                .await
                .is_none(),
            "candidate forwarding must stop at the per-direction limit"
        );

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn webrtc_punch_hole_answer_keeps_the_tcp_signaling_sink_for_ice() {
        let path = temp_db_path("webrtc-punch-answer");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (initiator_addr, mut receiver, _read_half) = tcp_sink_pair(&server).await;
        // The native offerer keeps its TCP signaling socket, while the answerer
        // may return PunchHoleSent through UDP when the UDP NAT probe succeeded.
        // Bind UDP to the same local port to prove HBBS prefers the retained TCP sink.
        let mut udp_socket = FramedSocket::new(format!("127.0.0.1:{}", initiator_addr.port()))
            .await
            .unwrap();
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        let session_key = "sha-256 60:61:62:63:64:65:66:67:68:69:6A:6B:6C:6D:6E:6F:70:71:72:73:74:75:76:77:78:79:7A:7B:7C:7D:7E:7F";
        assert!(
            server
                .register_webrtc_route(session_key, "123456789", initiator_addr, peer_addr)
                .await
        );
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        authorize_test_reply(
            &mut server,
            "123456789",
            peer_addr,
            initiator_addr,
            AdmissionRoute::Punch,
        )
        .await;

        let answer = test_webrtc_answer_endpoint();
        let phs = PunchHoleSent {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            id: "123456789".to_owned(),
            version: "test".to_owned(),
            webrtc_sdp_answer: answer.clone(),
            ..Default::default()
        };
        server
            .handle_hole_sent(phs, peer_addr, Some(&mut udp_socket), false)
            .await
            .unwrap();

        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for PunchHoleResponse")
            .unwrap()
            .unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(response.punch_hole_response().webrtc_sdp_answer, answer);
        assert!(
            udp_socket.next_timeout(100).await.is_none(),
            "a retained TCP signaling sink must receive the answer instead of UDP"
        );
        assert!(server
            .tcp_punch
            .lock()
            .await
            .contains_key(&try_into_v4(initiator_addr)));

        let candidate = IceCandidate {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            session_key: session_key.to_owned(),
            candidate: "candidate:1 1 UDP 1 192.0.2.1 5000 typ host".to_owned(),
            ..Default::default()
        };
        assert!(server
            .handle_ice_candidate_from_answerer(
                candidate,
                "203.0.113.20:40000".parse().unwrap(),
                false
            )
            .await
            .unwrap());
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for the trickled ICE candidate")
            .unwrap()
            .unwrap();
        assert!(matches!(
            RendezvousMessage::parse_from_bytes(&bytes).unwrap().union,
            Some(rendezvous_message::Union::IceCandidate(_))
        ));

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn udp_webrtc_answer_does_not_wait_for_a_blocked_tcp_signaling_write() {
        let path = temp_db_path("webrtc-udp-answer-nonblocking");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (initiator_addr, mut receiver, _read_half) = tcp_sink_pair(&server).await;
        let mut udp_socket = FramedSocket::new("127.0.0.1:0".parse::<SocketAddr>().unwrap())
            .await
            .unwrap();
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        let session_key = "sha-256 A0:A1:A2:A3:A4:A5:A6:A7:A8:A9:AA:AB:AC:AD:AE:AF:B0:B1:B2:B3:B4:B5:B6:B7:B8:B9:BA:BB:BC:BD:BE:BF";
        assert!(
            server
                .register_webrtc_route(session_key, "123456789", initiator_addr, peer_addr)
                .await
        );
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        authorize_test_reply(
            &mut server,
            "123456789",
            peer_addr,
            initiator_addr,
            AdmissionRoute::Punch,
        )
        .await;

        // A peer that stopped reading holds its signaling sink exactly like this.
        let sink = server
            .tcp_punch
            .lock()
            .await
            .get(&try_into_v4(initiator_addr))
            .cloned()
            .unwrap();
        let held = sink.lock().await;

        let answer = |answer: &str| PunchHoleSent {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            id: "123456789".to_owned(),
            version: "test".to_owned(),
            webrtc_sdp_answer: answer.to_owned(),
            ..Default::default()
        };
        let endpoint = test_webrtc_answer_endpoint();
        for _ in 0..3 {
            timeout(
                500,
                server.handle_hole_sent(answer(&endpoint), peer_addr, Some(&mut udp_socket), false),
            )
            .await
            .expect("the UDP loop waited for a blocked TCP signaling write")
            .unwrap();
        }

        // Releasing the sink restores delivery: the answers were dropped, not queued.
        drop(held);
        server
            .handle_hole_sent(
                answer(&test_webrtc_answer_endpoint()),
                peer_addr,
                Some(&mut udp_socket),
                false,
            )
            .await
            .unwrap();
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for the WebRTC answer")
            .unwrap()
            .unwrap();
        assert_eq!(
            RendezvousMessage::parse_from_bytes(&bytes)
                .unwrap()
                .punch_hole_response()
                .webrtc_sdp_answer,
            test_webrtc_answer_endpoint()
        );
        assert!(
            timeout(100, receiver.next()).await.is_err(),
            "answers sent while the sink was busy must be dropped, not queued"
        );

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn webrtc_relay_response_keeps_the_tcp_signaling_sink_for_ice() {
        let path = temp_db_path("webrtc-relay-answer");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (initiator_addr, mut receiver, _read_half) = tcp_sink_pair(&server).await;
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        let session_key = "sha-256 80:81:82:83:84:85:86:87:88:89:8A:8B:8C:8D:8E:8F:90:91:92:93:94:95:96:97:98:99:9A:9B:9C:9D:9E:9F";
        assert!(
            server
                .register_webrtc_route(session_key, "123456789", initiator_addr, peer_addr)
                .await
        );
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        authorize_test_reply(
            &mut server,
            "123456789",
            peer_addr,
            initiator_addr,
            AdmissionRoute::Relay,
        )
        .await;

        let mut relay_response = RelayResponse {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            version: "test".to_owned(),
            webrtc_sdp_answer: test_webrtc_answer_endpoint(),
            ..Default::default()
        };
        relay_response.set_id("123456789".to_owned());
        let mut message = RendezvousMessage::new();
        message.set_relay_response(relay_response);
        let (answerer_tx, _answerer_rx) = mpsc::channel(WS_RENDEZVOUS_QUEUE);
        let mut kx = KxState::default();
        assert!(
            !server
                .handle_tcp(
                    &message.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    peer_addr,
                    "",
                    Some(&answerer_tx)
                )
                .await
        );

        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for RelayResponse")
            .unwrap()
            .unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert_eq!(
            response.relay_response().webrtc_sdp_answer,
            test_webrtc_answer_endpoint()
        );
        assert!(server
            .tcp_punch
            .lock()
            .await
            .contains_key(&try_into_v4(initiator_addr)));

        let candidate = IceCandidate {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            session_key: session_key.to_owned(),
            candidate: "candidate:2 1 UDP 1 192.0.2.2 5001 typ host".to_owned(),
            ..Default::default()
        };
        assert!(server
            .handle_ice_candidate_from_answerer(
                candidate,
                "203.0.113.20:40001".parse().unwrap(),
                false
            )
            .await
            .unwrap());
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for the trickled ICE candidate")
            .unwrap()
            .unwrap();
        assert!(matches!(
            RendezvousMessage::parse_from_bytes(&bytes).unwrap().union,
            Some(rendezvous_message::Union::IceCandidate(_))
        ));

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn webrtc_signaling_is_not_downgraded_to_udp_without_tcp_sink() {
        let path = temp_db_path("webrtc-no-udp-downgrade");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut rx) = test_server(db).await;
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"203.0.113.20\"}")
            .await
            .unwrap();
        let initiator_addr: SocketAddr = "198.51.100.10:30000".parse().unwrap();
        let peer_addr: SocketAddr = "203.0.113.20:21116".parse().unwrap();
        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        assert!(
            server
                .register_webrtc_route(session_key, "123456789", initiator_addr, peer_addr)
                .await
        );

        let mut relay_response = RelayResponse {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            version: "test".to_owned(),
            webrtc_sdp_answer: test_webrtc_answer_endpoint(),
            ..Default::default()
        };
        relay_response.set_id("123456789".to_owned());
        let mut message = RendezvousMessage::new();
        message.set_relay_response(relay_response);
        let (answerer_tx, _answerer_rx) = mpsc::channel(WS_RENDEZVOUS_QUEUE);
        let mut kx = KxState::default();
        assert!(
            !server
                .handle_tcp(
                    &message.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    peer_addr,
                    "",
                    Some(&answerer_tx)
                )
                .await
        );
        assert!(
            timeout(100, rx.recv()).await.is_err(),
            "a WebRTC answer must not be sent to a UDP socket when its TCP signaling sink is gone"
        );

        server
            .handle_hole_sent(
                PunchHoleSent {
                    socket_addr: AddrMangle::encode(initiator_addr).into(),
                    id: "123456789".to_owned(),
                    version: "test".to_owned(),
                    webrtc_sdp_answer: test_webrtc_answer_endpoint(),
                    ..Default::default()
                },
                peer_addr,
                None,
                true,
            )
            .await
            .unwrap();
        assert!(timeout(100, rx.recv()).await.is_err());

        let answerer_ice = IceCandidate {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            session_key: session_key.to_owned(),
            candidate: "{\"candidate\":\"candidate:2 1 UDP 1 192.0.2.2 5001 typ host\"}".to_owned(),
            ..Default::default()
        };
        assert!(!server
            .handle_ice_candidate_from_answerer(answerer_ice, peer_addr, true)
            .await
            .unwrap());
        assert!(
            timeout(100, rx.recv()).await.is_err(),
            "an ICE candidate must not be sent to UDP when the original TCP signaling sink is gone"
        );

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn unencrypted_tcp_relay_answer_does_not_forward_webrtc_sdp() {
        let path = temp_db_path("webrtc-unauthenticated-answer");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let (initiator_addr, mut initiator_receiver, _initiator_read) =
            tcp_sink_pair(&server).await;
        let (peer_addr, _peer_receiver, _peer_read) = tcp_sink_pair(&server).await;
        authorize_test_reply(
            &mut server,
            "123456789",
            peer_addr,
            initiator_addr,
            AdmissionRoute::Relay,
        )
        .await;
        let peer_sink = server
            .tcp_punch
            .lock()
            .await
            .get(&peer_addr)
            .cloned()
            .unwrap();
        let mut peer_local_sink = Some(peer_sink);
        let session_key = TEST_WEBRTC_OFFER_FINGERPRINT;
        assert!(
            server
                .register_webrtc_route(session_key, "123456789", initiator_addr, peer_addr)
                .await
        );

        let mut relay_response = RelayResponse {
            socket_addr: AddrMangle::encode(initiator_addr).into(),
            version: "test".to_owned(),
            webrtc_sdp_answer: test_webrtc_answer_endpoint(),
            ..Default::default()
        };
        relay_response.set_id("123456789".to_owned());
        let mut message = RendezvousMessage::new();
        message.set_relay_response(relay_response);
        let mut kx = KxState::default();
        assert!(
            !server
                .handle_tcp(
                    &message.write_to_bytes().unwrap(),
                    &mut peer_local_sink,
                    &mut kx,
                    peer_addr,
                    "",
                    None
                )
                .await
        );

        let bytes = timeout(1000, initiator_receiver.next())
            .await
            .expect("timed out waiting for legacy RelayResponse")
            .unwrap()
            .unwrap();
        let response = RendezvousMessage::parse_from_bytes(&bytes).unwrap();
        assert!(
            response.relay_response().webrtc_sdp_answer.is_empty(),
            "unencrypted TCP must not carry a WebRTC answer"
        );

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    /// A connected TCP pair whose server end is installed in `tcp_punch` under
    /// the returned address, so RelayResponse forwarding to it is observable.
    /// The read half must stay alive while the sink is used.
    /// Put a peer online and authorize one signaling reply from it, as an
    /// admitted controller request would. Tests that drive a reply handler
    /// directly need this before the admission checks will answer them.
    async fn authorize_test_reply(
        server: &mut RendezvousServer,
        id: &str,
        peer_addr: SocketAddr,
        controller: SocketAddr,
        route: AdmissionRoute,
    ) {
        let peer = server.pm.get_or(id).await.unwrap();
        peer.write().await.last_reg_time = Instant::now();
        let target_guid = peer.read().await.guid.clone();
        server.attempts.lock().await.record(
            Attempt {
                controller,
                target_id: id.to_owned(),
                target_guid,
                target_addr: peer_addr,
                route,
                relay_uuid: String::new(),
                relay_server: "relay.example:21117".to_owned(),
                operator: 0,
                token: String::new(),
                switch_code: String::new(),
                relay_replied: false,
                expires: Instant::now() + ATTEMPT_TTL,
            },
            Instant::now(),
        );
    }

    async fn tcp_sink_pair(
        server: &RendezvousServer,
    ) -> (
        SocketAddr,
        Framed<TcpStream, BytesCodec>,
        hbb_common::futures_util::stream::SplitStream<Framed<WsStream, BytesCodec>>,
    ) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let client = TcpStream::connect(addr).await.unwrap();
        let (stream, _) = listener.accept().await.unwrap();
        let (sink, read_half) = Framed::new(WsStream::Tcp(stream), BytesCodec::new()).split();
        server.tcp_punch.lock().await.insert(
            try_into_v4(addr),
            Arc::new(Mutex::new(Sink::Tss(SafeTcpStreamSink {
                sink,
                encrypt: None,
            }))),
        );
        (addr, Framed::new(client, BytesCodec::new()), read_half)
    }

    fn relay_response_bytes(addr_b: SocketAddr) -> Vec<u8> {
        let mut rr = RelayResponse::new();
        rr.socket_addr = AddrMangle::encode(addr_b).into();
        rr.set_id("123456789".to_owned());
        rr.relay_server = "relay.example:21117".to_owned();
        rr.version = "test".to_owned();
        let mut msg = RendezvousMessage::new();
        msg.set_relay_response(rr);
        msg.write_to_bytes().unwrap()
    }

    async fn recv_relay_response(receiver: &mut Framed<TcpStream, BytesCodec>) -> RelayResponse {
        let bytes = timeout(1000, receiver.next())
            .await
            .expect("timed out waiting for a relay response")
            .expect("relay connection closed")
            .expect("relay connection error");
        match RendezvousMessage::parse_from_bytes(&bytes).unwrap().union {
            Some(rendezvous_message::Union::RelayResponse(rr)) => rr,
            other => panic!("unexpected relay response: {other:?}"),
        }
    }

    #[tokio::test]
    async fn relay_response_forwards_unsigned_when_no_signature_is_available() {
        let path = temp_db_path("relay-response-unsigned");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (addr_b, mut receiver, _read_half) = tcp_sink_pair(&server).await;
        server
            .pm
            .db
            .insert_peer("123456789", b"uuid", b"pk", "{\"ip\":\"127.0.0.1\"}")
            .await
            .unwrap();
        let peer = server.pm.get_or("123456789").await.unwrap();
        peer.write().await.last_reg_time = Instant::now();
        let target_guid = peer.read().await.guid.clone();
        // The response is only forwarded for an authorized relay attempt;
        // record one as the controller's relay request would.
        server.attempts.lock().await.record(
            Attempt {
                controller: addr_b,
                target_id: "123456789".to_owned(),
                target_guid: target_guid,
                target_addr: "127.0.0.1:9999".parse().unwrap(),
                route: AdmissionRoute::Relay,
                relay_uuid: String::new(),
                relay_server: "relay.example:21117".to_owned(),
                operator: 0,
                token: String::new(),
                switch_code: String::new(),
                relay_replied: false,
                expires: Instant::now() + ATTEMPT_TTL,
            },
            Instant::now(),
        );

        let bytes = relay_response_bytes(addr_b);
        let mut kx = KxState::default();
        assert!(
            !server
                .handle_tcp(
                    &bytes,
                    &mut None,
                    &mut kx,
                    "127.0.0.1:9999".parse().unwrap(),
                    "",
                    None
                )
                .await
        );

        // No server key: the response is forwarded unsigned, not refused.
        let rr = recv_relay_response(&mut receiver).await;
        assert!(rr.refuse_reason.is_empty());
        assert!(rr.has_pk());
        assert!(rr.pk().is_empty());
        assert_eq!(rr.relay_server, "relay.example:21117");
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn relay_response_reports_signing_failure_to_the_initiator() {
        let path = temp_db_path("relay-response-error");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (_, sk) = sign::keypair_from_seed(&[7u8; sign::SEEDBYTES])
            .unwrap()
            .into_tuple();
        server.inner = Arc::new(Inner {
            sk: Some(sk),
            ..(*server.inner).clone()
        });
        let (addr_b, mut receiver, _read_half) = tcp_sink_pair(&server).await;
        // The response is only forwarded for an authorized relay attempt;
        // record one as the controller's relay request would.
        server.attempts.lock().await.record(
            Attempt {
                controller: addr_b,
                target_id: "123456789".to_owned(),
                target_guid: Vec::new(),
                target_addr: "127.0.0.1:9999".parse().unwrap(),
                route: AdmissionRoute::Relay,
                relay_uuid: String::new(),
                relay_server: "relay.example:21117".to_owned(),
                operator: 0,
                token: String::new(),
                switch_code: String::new(),
                relay_replied: false,
                expires: Instant::now() + ATTEMPT_TTL,
            },
            Instant::now(),
        );

        let bytes = relay_response_bytes(addr_b);
        // The peer is uncached and the database is gone: the registration
        // behind the attempt cannot be verified.
        server.pm.db.pool.close().await;
        let mut kx = KxState::default();
        assert!(
            !server
                .handle_tcp(
                    &bytes,
                    &mut None,
                    &mut kx,
                    "127.0.0.1:9999".parse().unwrap(),
                    "",
                    None
                )
                .await
        );

        // The initiator gets a refusal instead of a silently closed
        // connection (which the client would only see as a timeout), and the
        // refusal never carries a pk.
        let rr = recv_relay_response(&mut receiver).await;
        assert!(!rr.refuse_reason.is_empty());
        assert!(!rr.has_pk());
        assert!(rr.pk().is_empty());
        assert_eq!(rr.relay_server, "relay.example:21117");
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn request_relay_does_not_forward_client_control_fields() {
        let mut ts = test_server_policy().await;
        let target: SocketAddr = "127.0.0.70:21116".parse().unwrap();
        let controller: SocketAddr = "127.0.0.71:9999".parse().unwrap();
        let guid = online_peer(&mut ts, "target-peer", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        use_fake_hbbr_port(&mut ts.server, &relay);
        ts.server.relay_servers = Arc::new(vec![relay.clone()]);

        let mut rf = RequestRelay::new();
        rf.id = "target-peer".to_owned();
        rf.uuid = "uuid".to_owned();
        rf.relay_server = "relay.example:21117".to_owned();
        rf.secure = true;
        rf.licence_key = "licence-key".to_owned();
        rf.conn_type = ConnType::FILE_TRANSFER.into();
        rf.switch_code = "switch-code".to_owned();
        // A client token cannot be exercised end to end here: any presented
        // token must verify against the JWT key, which tests do not set. The
        // helper's unit test covers stripping a non-empty token.
        rf.control_permissions = MessageField::from_option(Some(ControlPermissions {
            permissions: 1,
            ..Default::default()
        }));
        rf.controlled_context = MessageField::from_option(Some(ControlledContext {
            conn_audit_ref: "audit-ref".to_owned(),
            ..Default::default()
        }));
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(rf);
        let mut kx = KxState::default();
        assert!(
            ts.server
                .handle_tcp(
                    &msg.write_to_bytes().unwrap(),
                    &mut None,
                    &mut kx,
                    controller,
                    "",
                    None,
                )
                .await
        );
        // The grant reaches the local HBBR before anything is forwarded.
        let command = timeout(1000, commands.recv()).await.unwrap().unwrap();
        assert_eq!(command, format!("relay-grant uuid {} 0", bin2hex(&guid)));

        let Ok(Data::Msg(forwarded, to)) = ts.rx.try_recv() else {
            panic!("relay request not forwarded");
        };
        assert_eq!(to, target);
        match forwarded.union {
            Some(rendezvous_message::Union::RequestRelay(rf)) => {
                assert!(
                    rf.control_permissions.is_none(),
                    "control permissions must not reach the peer"
                );
                assert!(
                    rf.token.is_empty(),
                    "the client token must not reach the peer"
                );
                assert!(
                    rf.controlled_context.is_none(),
                    "the controlled context must not reach the peer"
                );
                assert_eq!(rf.id, "target-peer");
                assert_eq!(rf.uuid, "uuid");
                // HBBS owns the relay choice: the controller's advertised
                // value is replaced with the server-selected entry.
                assert_eq!(rf.relay_server, relay);
                assert!(rf.secure);
                assert_eq!(rf.licence_key, "licence-key");
                assert_eq!(rf.conn_type, ConnType::FILE_TRANSFER.into());
                assert_eq!(rf.switch_code, "switch-code");
                // The address is time-obfuscated on the wire; decode it.
                assert_eq!(AddrMangle::decode(&rf.socket_addr), controller);
            }
            other => panic!("unexpected forwarded message: {other:?}"),
        }
    }

    /// A queued message for a unix WebSocket peer must never become a UDP
    /// datagram: its synthetic address is unspecified, which the kernel would
    /// deliver to loopback.
    #[tokio::test]
    async fn io_loop_never_sends_a_queued_message_to_an_unspecified_address() {
        use hbb_common::tokio::net::UdpSocket;

        let path = temp_db_path("io-loop-unspecified");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, _) = test_server(db).await;
        let (tx, mut rx) = mpsc::channel(16);
        let socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        let mut listener = listen_ws("", 0).await.unwrap();
        let mut loop_server = server.clone();
        let task = tokio::spawn(async move {
            let mut socket = socket;
            loop_server
                .io_loop(&mut rx, None, None, &mut listener, Some(&mut socket), "")
                .await
        });

        // The witness proves both directions: 0.0.0.0:<port> would land on
        // 127.0.0.1:<port>, and the control shows the witness observes a real
        // delivery.
        let witness = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let witness_addr = witness.local_addr().unwrap();
        let unspecified = SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), witness_addr.port());
        let mut buf = [0u8; 1024];

        let mut must_not_arrive = RendezvousMessage::new();
        must_not_arrive.set_punch_hole_response(PunchHoleResponse {
            other_failure: "must-not-arrive".to_owned(),
            ..Default::default()
        });
        tx.send(Data::Msg(must_not_arrive.into(), unspecified))
            .await
            .unwrap();
        assert!(
            timeout(300, witness.recv_from(&mut buf)).await.is_err(),
            "a queued message was sent to an unspecified address"
        );

        let mut control = RendezvousMessage::new();
        control.set_punch_hole_response(PunchHoleResponse {
            other_failure: "control".to_owned(),
            ..Default::default()
        });
        let expected = control.write_to_bytes().unwrap();
        tx.send(Data::Msg(control.into(), witness_addr))
            .await
            .unwrap();
        let (n, _) = timeout(5000, witness.recv_from(&mut buf))
            .await
            .expect("the control message must be delivered")
            .unwrap();
        assert_eq!(&buf[..n], &expected);

        task.abort();
        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    struct EnvGuard {
        values: Vec<(&'static str, Option<std::ffi::OsString>)>,
    }

    impl EnvGuard {
        fn set(values: &[(&'static str, std::ffi::OsString)]) -> Self {
            let previous = values
                .iter()
                .map(|(name, value)| {
                    let previous = std::env::var_os(name);
                    std::env::set_var(name, value);
                    (*name, previous)
                })
                .collect();
            Self { values: previous }
        }
    }

    impl Drop for EnvGuard {
        fn drop(&mut self) {
            for (name, previous) in &self.values {
                match previous {
                    Some(value) => std::env::set_var(name, value),
                    None => std::env::remove_var(name),
                }
            }
        }
    }

    #[test]
    fn start_rejects_snapshot_before_state_or_listeners() {
        let dir = std::env::temp_dir().join(format!(
            "deskforge-rendezvous-startup-{}",
            uuid::Uuid::new_v4()
        ));
        std::fs::create_dir_all(&dir).unwrap();
        let state_path = dir.join("state.json");
        let db_path = dir.join("db.sqlite3");
        {
            let _guard = EnvGuard::set(&[
                (
                    "DESKFORGE_NATIVE_STATE_FILE",
                    state_path.clone().into_os_string(),
                ),
                ("DB_URL", db_path.clone().into_os_string()),
            ]);
            let err = RendezvousServer::start(-1, 0, "test-key", 0).unwrap_err();
            assert!(!err.to_string().is_empty());
            assert!(
                !db_path.exists(),
                "missing snapshot did not fail before opening database state"
            );

            std::fs::write(&state_path, r#"["ml maybe"]"#).unwrap();
            let err = RendezvousServer::start(-1, 0, "test-key", 0).unwrap_err();
            assert!(!err.to_string().is_empty());
            assert!(
                !db_path.exists(),
                "invalid snapshot did not fail before opening database state"
            );
        }
        std::fs::remove_dir_all(&dir).unwrap();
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

    #[test]
    fn saved_relay_servers_override_baseline() {
        let baseline = "127.0.0.1:21117";
        assert_eq!(
            resolve_startup_relay_servers(baseline, &[]).unwrap().1,
            vec!["127.0.0.1:21117".to_owned()]
        );
        for command in ["rs 127.0.0.1:21118", "relay-servers 127.0.0.1:21118"] {
            let commands = vec![command.to_owned()];
            assert_eq!(
                resolve_startup_relay_servers(baseline, &commands)
                    .unwrap()
                    .1,
                vec!["127.0.0.1:21118".to_owned()],
                "saved policy did not override baseline for {command}"
            );
        }
        let commands = vec![
            "rs 127.0.0.1:21119".to_owned(),
            "ml Y".to_owned(),
            "relay-servers 127.0.0.1:21118".to_owned(),
        ];
        assert_eq!(
            resolve_startup_relay_servers(baseline, &commands)
                .unwrap()
                .1,
            vec!["127.0.0.1:21118".to_owned()]
        );
        for command in ["rs", "rs ", "ml maybe"] {
            let commands = vec![command.to_owned()];
            assert!(
                resolve_startup_relay_servers(baseline, &commands).is_err(),
                "accepted malformed startup policy {command}"
            );
        }
        // An unresolvable name must not erase the configured list exposed to
        // the editor or the parsed list: validation is syntactic, not DNS.
        let commands = vec!["rs 127.0.0.1:21117,unresolved.invalid".to_owned()];
        let (configured, servers) = resolve_startup_relay_servers(baseline, &commands).unwrap();
        assert_eq!(configured, "127.0.0.1:21117,unresolved.invalid");
        assert_eq!(servers, vec!["127.0.0.1:21117", "unresolved.invalid"]);
        for command in ["rs relay.example.org", "relay-servers relay.example.org"] {
            assert!(
                crate::startup::validate_id_command(command).is_ok(),
                "rejected nonempty relay host {command}"
            );
        }
    }

    #[test]
    fn same_intranet_is_skipped_when_relay_is_forced() {
        let a: SocketAddr = "203.0.113.7:1111".parse().unwrap();
        let b: SocketAddr = "203.0.113.7:2222".parse().unwrap();
        let other: SocketAddr = "198.51.100.1:1".parse().unwrap();
        // Peers behind the same public IP normally take the LAN path.
        assert!(is_same_intranet(false, false, false, a, b));
        // A forced relay must never take it, whatever the LAN relation.
        assert!(!is_same_intranet(false, true, false, a, b));
        assert!(!is_same_intranet(false, true, true, a, b));
        // Both on the configured LAN mask: the LAN path.
        assert!(is_same_intranet(false, false, true, a, other));
        // WebSocket requests keep their existing exclusion.
        assert!(!is_same_intranet(true, false, true, a, b));
        // Different address families are not the same intranet.
        assert!(!is_same_intranet(
            false,
            false,
            false,
            a,
            "[2001:db8::1]:1".parse().unwrap()
        ));
    }

    /// Serializes guarded tests: overlapping guards could otherwise restore
    /// `ALWAYS_USE_RELAY` to a stale `true`.
    static RELAY_POLICY_TEST_LOCK: Mutex<()> = Mutex::const_new(());

    /// Restores `ALWAYS_USE_RELAY` on drop, so a panic cannot leak the
    /// process-global flag into other tests. The lock guard is held until drop
    /// too, so guarded tests cannot overlap; tests that read the flag without
    /// the guard can still observe it transiently, which is the pre-existing
    /// residual risk.
    struct AlwaysUseRelayGuard {
        previous: bool,
        _lock: tokio::sync::MutexGuard<'static, ()>,
    }

    impl AlwaysUseRelayGuard {
        async fn set(value: bool) -> Self {
            let lock = RELAY_POLICY_TEST_LOCK.lock().await;
            Self {
                previous: ALWAYS_USE_RELAY.swap(value, Ordering::SeqCst),
                _lock: lock,
            }
        }
    }

    impl Drop for AlwaysUseRelayGuard {
        fn drop(&mut self) {
            ALWAYS_USE_RELAY.store(self.previous, Ordering::SeqCst);
        }
    }

    #[tokio::test]
    async fn punch_hole_request_honors_forced_relay() {
        let path = temp_db_path("forced-relay");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let peer_addr: SocketAddr = "203.0.113.7:21116".parse().unwrap();
        {
            let peer = server.pm.get_or("target-peer").await.unwrap();
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
            // A request is only served for an online registration.
            peer.guid = vec![1; 16];
            peer.pk = Bytes::from_static(b"pk");
            peer.last_reg_time = Instant::now();
        }
        server.set_relay_servers(vec!["relay.example:21117".to_owned()]);
        let addr: SocketAddr = "203.0.113.7:40000".parse().unwrap();
        let request = |force_relay| PunchHoleRequest {
            id: "target-peer".to_owned(),
            force_relay,
            ..Default::default()
        };

        // Same public IP without a forced relay: the LAN path, as before.
        let (msg, to) = server
            .handle_punch_hole_request(addr, request(false), "", false, false)
            .await
            .unwrap();
        assert_eq!(to, Some(peer_addr));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::FetchLocalAddr(_))
        ));

        // The client's force_relay selects the relay path instead.
        let (msg, to) = server
            .handle_punch_hole_request(addr, request(true), "", false, false)
            .await
            .unwrap();
        assert_eq!(to, Some(peer_addr));
        match msg.union {
            Some(rendezvous_message::Union::PunchHole(punch)) => {
                assert_eq!(punch.relay_server, "relay.example:21117");
                assert_eq!(punch.nat_type.enum_value(), Ok(NatType::SYMMETRIC));
            }
            other => panic!("force_relay did not select the relay path: {other:?}"),
        }

        // ALWAYS_USE_RELAY takes the same path.
        let result = {
            let _guard = AlwaysUseRelayGuard::set(true).await;
            server
                .handle_punch_hole_request(addr, request(false), "", false, false)
                .await
        };
        let (msg, _) = result.unwrap();
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[test]
    fn ip_blocker_limits_parse_from_config() {
        assert_eq!(
            parse_ip_blocker_limits("", "").unwrap(),
            (
                DEFAULT_MAX_REGISTER_BURST_PER_IP,
                DEFAULT_MAX_NEW_IDS_PER_IP
            )
        );
        assert_eq!(parse_ip_blocker_limits(" 30 ", "300").unwrap(), (30, 300));
        assert_eq!(parse_ip_blocker_limits("5", "7").unwrap(), (5, 7));
        for (burst, ids) in [
            ("0", ""),
            ("", "0"),
            ("-1", ""),
            ("", "abc"),
            ("1.5", ""),
            ("", "999999999999999999999999"),
        ] {
            assert!(
                parse_ip_blocker_limits(burst, ids).is_err(),
                "accepted burst={burst:?} ids={ids:?}"
            );
        }
    }

    #[tokio::test]
    async fn ip_blocker_applies_configured_limits() {
        let path = temp_db_path("ip-blocker-configured");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) =
            test_server_with_limits(db, DEFAULT_MAX_CONCURRENT_REGISTRATIONS, 2, 2).await;

        // Two consecutive registrations are allowed; the third is refused.
        let ip = "10.123.0.1";
        assert!(server.check_ip_blocker(ip, "burst-a").await);
        assert!(server.check_ip_blocker(ip, "burst-b").await);
        assert!(!server.check_ip_blocker(ip, "burst-c").await);

        // Distinct IDs: a separate IP keeps its own counters. With the burst
        // bound out of the way, two new IDs fill the limit, the third is
        // refused, and a known ID still passes.
        server.ip_block_max_burst = u32::MAX;
        let ip = "10.123.0.2";
        assert!(server.check_ip_blocker(ip, "id-a").await);
        assert!(server.check_ip_blocker(ip, "id-b").await);
        assert!(!server.check_ip_blocker(ip, "id-c").await);
        assert!(server.check_ip_blocker(ip, "id-a").await);

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn ip_blocker_defaults_keep_the_documented_limits() {
        let path = temp_db_path("ip-blocker-defaults");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;

        // 30 consecutive registrations from one IP; the 31st is refused.
        let ip = "10.123.1.1";
        for i in 0..DEFAULT_MAX_REGISTER_BURST_PER_IP {
            assert!(
                server.check_ip_blocker(ip, &format!("burst-{i}")).await,
                "registration {i} was refused below the default burst limit"
            );
        }
        assert!(!server.check_ip_blocker(ip, "burst-over").await);

        // 300 distinct IDs from one IP; the 301st new ID is refused while a
        // known ID keeps working.
        server.ip_block_max_burst = u32::MAX;
        let ip = "10.123.1.2";
        for i in 0..DEFAULT_MAX_NEW_IDS_PER_IP {
            assert!(
                server.check_ip_blocker(ip, &format!("id-{i}")).await,
                "ID {i} was refused below the default ID limit"
            );
        }
        assert!(!server.check_ip_blocker(ip, "id-over").await);
        assert!(server.check_ip_blocker(ip, "id-0").await);

        server.pm.db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn punch_gate_caps_concurrent_lookup_tasks() {
        let gate = PunchGate::new(2);
        let first = gate.try_enter().unwrap();
        let second = gate.try_enter().unwrap();
        assert!(gate.try_enter().is_none(), "the gate must cap its tasks");
        assert_eq!(gate.available(), 0);
        drop(first);
        assert_eq!(gate.available(), 1);
        assert!(gate.try_enter().is_some());
        drop(second);
    }

    #[tokio::test]
    async fn invalid_registration_is_rejected_without_a_db_write() {
        let mut ts = test_server_policy().await;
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
            // An empty pk is only the explicit rename flow, with a valid,
            // different old id.
            register_pk_msg(
                "123456",
                "123456",
                &Bytes::from_static(b"uuid"),
                &Bytes::new(),
            ),
            register_pk_msg(
                "123456",
                "bad\nold",
                &Bytes::from_static(b"uuid"),
                &Bytes::new(),
            ),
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
        let mut ts = test_server_policy().await;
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

    /// The metrics command is one JSON line of aggregates (no id, IP or uuid)
    /// and limits is readable text over the same bounded state.
    #[tokio::test]
    async fn metrics_and_limits_commands_report_aggregates() {
        let mut ts = test_server_policy().await;
        let addr: SocketAddr = "127.0.0.10:5000".parse().unwrap();
        assert_eq!(
            register(
                &mut ts.server,
                addr,
                register_pk_msg(
                    "123456789",
                    "",
                    &Bytes::from_static(b"uuid-metrics"),
                    &Bytes::from_static(b"pk")
                )
            )
            .await,
            register_pk_response::Result::OK
        );

        assert!(
            ts.server.check_cmd(b"h").await.contains("metrics"),
            "help must list metrics"
        );
        // The Go API sends the command and its (empty) argument
        // space-separated; the first token selects the command.
        let raw = ts.server.check_cmd(b"metrics ").await;
        assert_eq!(raw.trim_end().lines().count(), 1, "one JSON line: {raw}");
        let value: serde_json::Value = serde_json::from_str(raw.trim()).unwrap();
        for key in [
            "punch_tasks_limit",
            "punch_tasks_available",
            "punch_drops",
            "invalid_registrations",
            "ip_blocker_entries",
            "ip_changes_entries",
            "ip_tracked_limit",
            "ip_block_max_burst",
            "ip_block_max_ids",
            "peers_in_memory",
            "online_peers",
            "registered_peers",
            "registration_slots_limit",
            "registration_slots_in_flight",
            "attempt_entries",
            "webrtc_routes",
            "webrtc_routes_limit",
            "ws_routes",
            "tcp_punch_entries",
            "must_login",
            "always_use_relay",
        ] {
            assert!(value.get(key).is_some(), "missing {key}: {value}");
        }
        assert_eq!(value["registered_peers"], 1);
        assert_eq!(value["online_peers"], 1);
        // Aggregates only: the registration id and source IP stay out.
        let text = value.to_string();
        assert!(!text.contains("123456789"), "peer id leaked: {text}");
        assert!(!text.contains("127.0.0.10"), "source IP leaked: {text}");
        assert!(!text.contains("uuid-metrics"), "uuid leaked: {text}");

        let limits = ts.server.check_cmd(b"limits").await;
        for expected in [
            "registrations: ",
            "punch tasks: ",
            "attempts: ",
            "webrtc routes: ",
            "peers in memory: ",
            "ip tracked: ",
            "ip per source: ",
        ] {
            assert!(limits.contains(expected), "missing {expected:?}: {limits}");
        }
        // The per-source list is aggregate state, not a registration record.
        assert!(limits.contains("127.0.0.10: burst "), "{limits}");
    }

    #[tokio::test]
    async fn peer_list_lean_page_matches_the_regular_page_without_a_full_scan() {
        use register_pk_response::Result::OK;

        let mut ts = test_server_policy().await;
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

    #[tokio::test]
    async fn sweeper_task_evicts_idle_entries_and_stops_on_abort() {
        let ts = test_server_policy().await;
        let pm = ts.server.pm.clone();
        let placeholder = pm.get_or("987654321").await.unwrap();
        placeholder.stamp.last_access.store(
            ((hbb_common::get_time() / 1000) as u64)
                .saturating_sub(PEER_PLACEHOLDER_TTL.as_secs() + 1),
            Ordering::Relaxed,
        );
        // A short period keeps the test fast; production uses
        // PEER_SWEEP_INTERVAL.
        let task = spawn_peer_sweeper_with_interval(pm.clone(), Duration::from_millis(10));
        let mut evicted = false;
        for _ in 0..200 {
            if pm.get_in_memory("987654321").await.is_none() {
                evicted = true;
                break;
            }
            hbb_common::tokio::time::sleep(Duration::from_millis(10)).await;
        }
        task.abort();
        let _ = task.await;
        assert!(evicted, "the sweeper task never ran a sweep");
        // The aborted task performs no further sweeps.
        let placeholder = pm.get_or("987654322").await.unwrap();
        placeholder.stamp.last_access.store(
            ((hbb_common::get_time() / 1000) as u64)
                .saturating_sub(PEER_PLACEHOLDER_TTL.as_secs() + 1),
            Ordering::Relaxed,
        );
        hbb_common::tokio::time::sleep(Duration::from_millis(50)).await;
        assert!(pm.get_in_memory("987654322").await.is_some());
    }

    // ---- Admission, bounded control queue and sink bounds ----

    fn admission_ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    fn admission_limits(connections: usize, per_ip: usize) -> AdmissionLimits {
        AdmissionLimits {
            max_connections: connections,
            max_connections_per_ip: per_ip,
        }
    }

    #[test]
    fn admission_limit_never_turns_an_explicit_value_into_the_default() {
        assert_eq!(admission_limit("X", None, 7).unwrap(), 7);
        assert_eq!(admission_limit("X", Some("".into()), 7).unwrap(), 7);
        assert_eq!(admission_limit("X", Some(" 3 ".into()), 7).unwrap(), 3);
        for raw in ["0", "-1", "abc", "1.5"] {
            assert!(
                admission_limit("X", Some(raw.into()), 7).is_err(),
                "{raw} must abort startup"
            );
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
        let a = admission_ip("198.51.100.1");
        let b = admission_ip("198.51.100.2");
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
        let socket_ip = admission_ip("127.0.0.1");
        let client_ip = admission_ip("203.0.113.30");
        let guard = admission.try_ip(socket_ip).unwrap();
        let guard = transfer_ip_reservation(&admission, guard, client_ip).unwrap();
        // The socket-IP reservation is gone, not merely added to.
        assert_eq!(admission.snapshot().per_ip, vec![(client_ip, 1)]);

        // A failed transfer has already released the old reservation, so the
        // caller rejects the connection instead of leaving it mischarged.
        let other_ip = admission_ip("198.51.100.30");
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
            let _ip = task_admission.try_ip(admission_ip("198.51.100.4")).unwrap();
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

    #[tokio::test]
    async fn bounded_control_queue_drops_instead_of_growing() {
        let (tx, mut rx) = mpsc::channel::<Data>(1);
        let msg = || Data::RelayServers0("relay".to_owned());
        tx.try_send(msg()).unwrap();
        assert!(matches!(
            tx.try_send(msg()),
            Err(mpsc::error::TrySendError::Full(_))
        ));
        // Draining one slot admits exactly one more; the queue never exceeds
        // its bound.
        assert!(rx.recv().await.is_some());
        tx.try_send(msg()).unwrap();
    }

    #[tokio::test]
    async fn consumer_send_path_counts_drops_at_the_bound() {
        let path = temp_db_path("admission-drop");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, mut rx) = test_server(db).await;
        let before = DATA_DROPS.total();
        // Fill the bounded queue.
        let capacity = server.tx.max_capacity();
        for _ in 0..capacity {
            server
                .tx
                .try_send(Data::RelayServers0("relay".to_owned()))
                .unwrap();
        }
        server.try_send_data(Data::RelayServers0("dropped".to_owned()));
        assert_eq!(DATA_DROPS.total(), before + 1);
        while rx.try_recv().is_ok() {}
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn connection_task_send_applies_backpressure_instead_of_dropping() {
        let path = temp_db_path("admission-backpressure");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (server, mut rx) = test_server(db).await;
        let capacity = server.tx.max_capacity();
        for _ in 0..capacity {
            server
                .tx
                .try_send(Data::RelayServers0("relay".to_owned()))
                .unwrap();
        }
        let sender_server = server.clone();
        let sender = tokio::spawn(async move {
            sender_server
                .send_data(Data::RelayServers0("late".to_owned()))
                .await
        });
        // The send is waiting on the full queue, not dropped.
        tokio::time::sleep(Duration::from_millis(50)).await;
        assert!(!sender.is_finished());
        assert!(rx.recv().await.is_some());
        sender.await.unwrap();
        assert!(rx.recv().await.is_some());
        let _ = std::fs::remove_file(path);
    }
}
