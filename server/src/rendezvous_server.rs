use crate::api_policy::{AdmissionRoute, RegistrationPolicy, TcpRegistrationPolicy};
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
        time::{interval, Duration},
    },
    tokio_util::codec::Framed,
    try_into_v4,
    udp::FramedSocket,
    AddrMangle, ResultType,
};
use ipnetwork::Ipv4Network;
use libsodium_rs::{
    crypto_box::{self as box_, PublicKey, SecretKey},
    crypto_sign as sign,
    utils::bin2hex,
};

use crate::jwt;
use std::{
    collections::HashMap,
    net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr},
    sync::atomic::{AtomicBool, AtomicUsize, Ordering},
    sync::Arc,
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

fn parse_max_message_kb(value: &str) -> ResultType<usize> {
    match value.parse::<usize>() {
        Ok(kb) if (1..=MAX_MESSAGE_KB_CAP).contains(&kb) => Ok(kb << 10),
        _ => bail!("MAX_MESSAGE_KB must be an integer in 1..={MAX_MESSAGE_KB_CAP}"),
    }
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

// Upper bound on UDP RegisterPk registrations in flight at once. Registrations
// are short and mostly wait on SQLite, whose pool defaults to one connection
// (MAX_DATABASE_CONNECTIONS), so a larger in-flight set only queues: 64 leaves
// headroom for bursts while the IP limiter (30 registrations/min per IP) and
// the database stay the real throughput limits. Over the bound the client is
// answered immediately with TOO_FREQUENT instead of another queued task.
const DEFAULT_MAX_CONCURRENT_REGISTRATIONS: usize = 64;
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
                    allow_err!(
                        s.sink
                            .send(tungstenite::Message::Binary(bytes.into()))
                            .await
                    )
                }
                Sink::Tss(s) => {
                    if let Some(key) = s.encrypt.as_mut() {
                        bytes = key.enc(&bytes);
                    }
                    allow_err!(s.sink.send(Bytes::from(bytes)).await)
                }
            }
        }
    }
}
type Sender = mpsc::UnboundedSender<Data>;
type Receiver = mpsc::UnboundedReceiver<Data>;
static ROTATION_RELAY_SERVER: AtomicUsize = AtomicUsize::new(0);
type RelayServers = Vec<String>;
const CHECK_RELAY_TIMEOUT: u64 = 3_000;
static ALWAYS_USE_RELAY: AtomicBool = AtomicBool::new(false);
static MUST_LOGIN: AtomicBool = AtomicBool::new(false);

// A saved relay-servers policy overrides the env/CLI baseline; malformed
// command arguments fail closed instead of silently falling back. Host
// formatting and resolution stay delegated to get_servers, matching the Go
// validator and preserving legacy hostname behavior.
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
    attempts: Arc<Mutex<AdmissionAttempts>>,
    pm: PeerMap,
    tx: Sender,
    relay_servers: Arc<RelayServers>,
    relay_servers0: Arc<RelayServers>,
    relay_servers_configured: String,
    rendezvous_servers: Arc<Vec<String>>,
    inner: Arc<Inner>,
    ws_map: Arc<Mutex<HashMap<SocketAddr, Sink>>>,
    // Registration work allowed at once, across UDP, TCP and WS; see
    // handle_register_pk.
    registration_slots: Arc<Semaphore>,
    max_message: usize,
    policy: Arc<dyn RegistrationPolicy>,
    /// Local HBBR command port for relay grants, resolved once at startup
    /// from `HBBR_PORT` (the single owner). `None` when that value is
    /// unusable: grants then fail closed instead of using another port.
    relay_command_port: Option<u16>,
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
        let (configured_relay_servers, startup_relay_servers) = resolve_startup_relay_servers(
            &get_arg("relay-servers"),
            startup_commands.as_deref().unwrap_or(&[]),
        )?;
        let (key, sk) = Self::get_server_sk(key)?;
        let nat_port = port - 1;
        let ws_port = port + 2;
        let pm = PeerMap::new().await?;
        log::info!("serial={}", serial);
        let rendezvous_servers = get_servers(&get_arg("rendezvous-servers"), "rendezvous-servers");
        log::info!("Listening on tcp/udp :{}", port);
        log::info!("Listening on tcp :{}, extra port for NAT test", nat_port);
        log::info!("Listening on websocket :{}", ws_port);
        let (tx, mut rx) = mpsc::unbounded_channel::<Data>();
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
                mask,
                local_ip,
                secure_tcp_pk_b,
                secure_tcp_sk_b,
            }),
            ws_map: Arc::new(Mutex::new(HashMap::new())),
            registration_slots: Arc::new(Semaphore::new(DEFAULT_MAX_CONCURRENT_REGISTRATIONS)),
            max_message,
            policy: Arc::new(TcpRegistrationPolicy::from_env()),
            relay_command_port,
        };
        log::info!("mask: {:?}", rs.inner.mask);
        log::info!("local-ip: {:?}", rs.inner.local_ip);
        std::env::set_var("PORT_FOR_API", port.to_string());
        rs.relay_servers_configured = configured_relay_servers;
        rs.set_relay_servers(startup_relay_servers);
        let test_addr = std::env::var("TEST_HBBS").unwrap_or_default();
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
        let mut socket = create_udp_listener(port, rmem).await?;
        let mut listener = create_tcp_listener(port).await?;
        let mut listener2 = create_tcp_listener(nat_port).await?;
        let mut listener3 = create_tcp_listener(ws_port).await?;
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
                        Data::RelayServers(configured, rs) => {
                            if Arc::ptr_eq(&configured, &self.relay_servers0) {
                                self.relay_servers = Arc::new(rs);
                            }
                        }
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
                    } else {
                        // not in memory, fetch from db with spawn in case blocking me
                        let mut me = self.clone();
                        let key = key.to_owned();
                        tokio::spawn(async move {
                            allow_err!(me.handle_udp_punch_hole_request(addr, ph, &key).await);
                        });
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
                        // an unavailable policy are the same refusal.
                        if self
                            .policy
                            .admission(
                                &guid,
                                operator_id,
                                AdmissionRoute::Relay,
                                token,
                                switch_code,
                            )
                            .await
                            != Some(true)
                        {
                            log::debug!("Relay request for {} not permitted", rf.id);
                            self.refuse_relay(sink, addr).await;
                            return true;
                        }
                        // HBBS, not either peer, chooses the relay server for
                        // this session: the controller's reply is rewritten to
                        // it and the target is told the same value.
                        let relay_server = if self.is_lan(addr) {
                            self.inner.local_ip.clone()
                        } else {
                            self.get_relay_server(addr.ip(), peer_addr.ip())
                        };
                        // HBBR pairs only legs whose uuid it was granted.
                        // Deliver the grant before forwarding anything, with
                        // every needed field copied out: no attempt or peer
                        // lock is held across this exchange. A failure refuses
                        // the attempt instead of leaving an unpairable relay
                        // behind. An empty uuid cannot pair at HBBR and is
                        // forwarded as before, without a grant.
                        if !rf.uuid.is_empty()
                            && Self::push_relay_grant(
                                &relay_server,
                                self.relay_command_port,
                                &rf.uuid,
                                &guid,
                                operator_id,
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
                        if let Some(sink) = sink.take() {
                            self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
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
                        rf.relay_server = relay_server;
                        msg_out.set_request_relay(relay_request_for_peer(rf, addr));
                        self.tx.send(Data::Msg(msg_out.into(), peer_addr)).ok();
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
                        match self.get_pk(&rr.version, id).await {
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
            Self::send_register_pk_response_udp(socket, addr, TOO_FREQUENT).await?;
            return Ok(());
        }
        let permit = match self.registration_slots.clone().try_acquire_owned() {
            Ok(permit) => permit,
            Err(_) => {
                // Overload is transient like the IP rate limit above, so it
                // reports TOO_FREQUENT: SERVER_ERROR is reserved for database
                // failures, where the persisted state may be uncertain.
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
            Self::send_register_pk_response(&tx, addr, response);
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

    fn send_register_pk_response(
        tx: &Sender,
        addr: SocketAddr,
        result: register_pk_response::Result,
    ) {
        tx.send(Data::Msg(
            Self::register_pk_response_msg(result).into(),
            addr,
        ))
        .ok();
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
                    return Err(TOO_FREQUENT);
                }
                match self.registration_slots.clone().try_acquire_owned() {
                    Ok(permit) => permit,
                    Err(_) => {
                        // Overload is transient like the IP rate limit, so it
                        // reports TOO_FREQUENT: SERVER_ERROR is reserved for
                        // database failures, where the persisted state may be
                        // uncertain.
                        return Err(TOO_FREQUENT);
                    }
                }
            }
        };
        self.register_pk(rk, addr, ws).await
    }

    /// The registration body, after the IP rate limit has been applied by the
    /// caller (the UDP loop, or `handle_register_pk` for TCP/WS and tests).
    async fn register_pk(
        &mut self,
        rk: RegisterPk,
        addr: SocketAddr,
        ws: bool,
    ) -> Result<register_pk_response::Result, register_pk_response::Result> {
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
        let ip = addr.ip().to_string();
        if id.len() < 6 {
            return Err(UUID_MISMATCH);
        }
        // Registration is one operation per id: serialize it on a per-id guard
        // held across the identity check, persistence and publication. Different
        // ids use different guards and stay independent. The guard is not the
        // peer state lock: that one is only held for short in-memory sections
        // below, never across the database write.
        let _registration = self.pm.lock_registration(&id).await;
        let peer = match self.pm.get_or(&id).await {
            Ok(peer) => peer,
            Err(err) => {
                log::error!("Failed to load peer {} from database: {}", id, err);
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
                // An ip+key change is decided in `update_pk`: the managed
                // policy answer is checked before the stock UUID_MISMATCH
                // rule, so a managed registration is refused without making
                // the client rotate its identity.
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
            let mut lock = IP_CHANGES.lock().await;
            if let Some((tm, ips)) = lock.get_mut(&id) {
                if tm.elapsed().as_secs() > IP_CHANGE_DUR {
                    *tm = Instant::now();
                    ips.clear();
                    ips.insert(ip.clone(), 1);
                } else if let Some(v) = ips.get_mut(&ip) {
                    *v += 1;
                } else {
                    ips.insert(ip.clone(), 1);
                }
            } else {
                lock.insert(
                    id.clone(),
                    (Instant::now(), HashMap::from([(ip.clone(), 1)])),
                );
            }
        }
        if changed || ws {
            // Update peer info, fix online time not updating during TCP process.
            // The registration guard keeps the identity decision above valid
            // until the confirmed state is published.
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
            // A persisted Disable/Enable must reach the cached registration
            // within the bound, without a query per registration packet.
            self.pm.refresh_status_locked(&id, &mut old).await;
            // A RegisterPeer is evidence the device is alive even when it is
            // disabled: presence is the registration contact, not admission.
            self.pm.touch_last_seen(&id, &mut old).await;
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
        log::debug!(
            "{} punch hole response to {:?} from {:?}",
            if socket.is_none() { "TCP" } else { "UDP" },
            &addr_a,
            &addr
        );
        let mut msg_out = RendezvousMessage::new();
        let mut p = PunchHoleResponse::default();
        match self.get_pk(&phs.version, phs.id).await {
            Ok(pk) => {
                p.socket_addr = AddrMangle::encode(addr).into();
                p.relay_server = phs.relay_server.clone();
                p.pk = pk;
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
        let id = ph.id;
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
            if self
                .policy
                .admission(
                    &guid,
                    operator_id,
                    AdmissionRoute::Punch,
                    token,
                    switch_code,
                )
                .await
                != Some(true)
            {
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

    /// Refuse one relay request on the controller's sink. The response carries
    /// only a generic reason: no uuid, socket address or key is disclosed
    /// before an allow.
    async fn refuse_relay(&mut self, sink: &mut Option<Sink>, addr: SocketAddr) {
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
                self.tx.send(Data::Msg(msg.into(), addr))?;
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
        self.tx.send(Data::Msg(
            msg.into(),
            match to_addr {
                Some(addr) => addr,
                None => addr,
            },
        ))?;
        Ok(())
    }

    async fn check_ip_blocker(&self, ip: &str, id: &str) -> bool {
        let mut lock = IP_BLOCKER.lock().await;
        let now = Instant::now();
        if let Some(old) = lock.get_mut(ip) {
            let counter = &mut old.0;
            if counter.1.elapsed().as_secs() > IP_BLOCK_DUR {
                counter.0 = 0;
            } else if counter.0 > 30 {
                return false;
            }
            counter.0 += 1;
            counter.1 = now;

            let counter = &mut old.1;
            let is_new = counter.0.get(id).is_none();
            if counter.1.elapsed().as_secs() > DAY_SECONDS {
                counter.0.clear();
            } else if counter.0.len() > 300 {
                return !is_new;
            }
            if is_new {
                counter.0.insert(id.to_owned());
            }
            counter.1 = now;
        } else {
            lock.insert(ip.to_owned(), ((0, now), (Default::default(), now)));
        }
        true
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
        let command = format!(
            "relay-grant {} {} {}\n",
            uuid,
            bin2hex(target_guid),
            subject_id
        );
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
                    "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
                    "relay-servers(rs) <separated by ,>",
                    "reload-geo(rg)",
                    "ip-blocker(ib) [<ip>|<number>] [-]",
                    "ip-changes(ic) [<id>|<number>] [-]",
                    "always-use-relay(aur) [Y|N]",
                    "test-geo(tg) <ip1> <ip2>",
                    "must-login(ml) [Y|N]",
                    "peer-counts",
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
                    self.tx.send(Data::RelayServers0(rs.to_owned())).ok();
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
            let peer = self.pm.get_or(&id).await;
            let mut w = peer.write().await;
            // Re-read inside the lock: the row may have been deleted or moved
            // while this command waited for the registration critical section.
            match self.pm.db.get_peer_record_by_guid(guid).await {
                Ok(Some(record)) => {
                    if record.id != id {
                        drop(w);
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
                    if w.guid == guid {
                        w.status = Some(status);
                        w.status_checked = Instant::now();
                    }
                    drop(w);
                    // Refresh any other cached key for the same GUID; the
                    // locked registration is already current.
                    self.pm
                        .apply_cached_status_except(guid, Some(status), &peer)
                        .await;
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
            let peer = self.pm.get_or(&id).await;
            let w = peer.write().await;
            // Re-read inside the lock: the row may have been deleted or moved
            // while this command waited for the registration critical section.
            match self.pm.db.get_peer_record_by_guid(guid).await {
                Ok(Some(record)) => {
                    if record.id != id {
                        drop(w);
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
            drop(w);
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

    async fn handle_listener2(&self, stream: TcpStream, addr: SocketAddr) {
        let mut rs = self.clone();
        let ip = try_into_v4(addr).ip();
        if ip.is_loopback() {
            tokio::spawn(async move {
                let mut stream = stream;
                let mut buffer = [0; 1024];
                if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                    let res = rs.check_cmd(&buffer[..n]).await;
                    if let Err(e) = stream.write_all(res.as_bytes()).await {
                        log::warn!("Failed to write ID server command response: {}", e);
                    }
                }
            });
            return;
        }
        let mut stream = FramedStream::from(stream, addr);
        stream.codec_mut().set_max_packet_length(self.max_message);
        tokio::spawn(async move {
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
        let mut rs = self.clone();
        let key = key.to_owned();
        tokio::spawn(async move {
            allow_err!(rs.handle_listener_inner(stream, addr, &key, ws).await);
        });
    }

    #[inline]
    async fn handle_listener_inner(
        &mut self,
        stream: TcpStream,
        mut addr: SocketAddr,
        key: &str,
        ws: bool,
    ) -> ResultType<()> {
        let mut sink;
        if ws {
            use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
            let callback = |req: &Request, response: Response| {
                let headers = req.headers();
                let real_ip = headers
                    .get("X-Real-IP")
                    .or_else(|| headers.get("X-Forwarded-For"))
                    .and_then(|header_value| header_value.to_str().ok());
                if let Some(ip) = real_ip.and_then(|ip| ip.parse().ok()) {
                    addr.set_ip(ip);
                }
                Ok(response)
            };
            let ws_stream = crate::common::accept_websocket(
                stream,
                callback,
                control_websocket_config(self.max_message),
                crate::common::WS_HANDSHAKE_TIMEOUT_MS,
            )
            .await?;
            let (a, mut b) = ws_stream.split();
            sink = Some(Sink::Wss(SafeWsSink {
                sink: a,
                encrypt: None,
            }));
            while let Ok(Some(Ok(msg))) = timeout(30_000, b.next()).await {
                if let tungstenite::Message::Binary(bytes) = msg {
                    if !self.handle_tcp(&bytes, &mut sink, addr, key, ws).await {
                        break;
                    }
                }
            }
        } else {
            let (a, mut b) = Framed::new(stream, control_codec(self.max_message)).split();
            sink = Some(Sink::Tss(SafeTcpStreamSink {
                sink: a,
                encrypt: None,
            }));
            // Avoid key exchange if answering on nat helper port
            if !key.is_empty() {
                self.key_exchange_phase1(addr, &mut sink).await?;
            }
            while let Ok(Some(Ok(mut bytes))) = timeout(30_000, b.next()).await {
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
        }
        if sink.is_none() {
            self.tcp_punch.lock().await.remove(&try_into_v4(addr));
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
        tx.send(Data::RelayServers(rs0, rs)).ok();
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

#[cfg(test)]
mod tests {
    use super::*;
    use crate::api_policy::test_support::{AdmissionCall, FakePolicy, GuidPolicy};
    use crate::database::Database;
    use hbb_common::futures::{join, poll};
    use hbb_common::tokio;
    use once_cell::sync::Lazy;
    use sqlx::Connection as _;
    use std::path::PathBuf;
    use std::task::Poll;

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
        rx: mpsc::UnboundedReceiver<Data>,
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
        let (tx, rx) = mpsc::unbounded_channel();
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
                relay_servers_configured: Default::default(),
                registration_slots: Arc::new(Semaphore::new(DEFAULT_MAX_CONCURRENT_REGISTRATIONS)),
                max_message: Default::default(),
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
                    secure_tcp_pk_b,
                    secure_tcp_sk_b,
                }),
                ws_map: Arc::new(Mutex::new(HashMap::new())),
                policy,
                relay_command_port: None,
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
        assert!(ts.server.pm.get("123456789").await.unwrap().is_none());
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
        // A database failure must not cache a placeholder for the id.
        assert!(ts.server.pm.get_in_memory("123456789").await.is_none());
    }

    /// A failed public-key write for an existing registration is answered as
    /// SERVER_ERROR on the wire, never OK.
    #[tokio::test]
    async fn register_pk_update_failure_is_answered_as_an_error() {
        use register_pk_response::Result::{OK, SERVER_ERROR};

        let mut ts = test_server().await;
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
                .handle_tcp(&bytes, &mut sink, addr, "", false)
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

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.26:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        // The API denies while no deployment record matches the identity.
        ts.policy.set_deploy(Some(false));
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
        ts.policy.set_deploy(Some(true));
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
        ts.policy.set_deploy(Some(false));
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

        let mut ts = test_server().await;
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
        ts.policy.set_deploy(Some(false));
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

        let ts = test_server().await;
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
        rx: &mut mpsc::UnboundedReceiver<Data>,
        id: &str,
        addr: SocketAddr,
    ) -> bool {
        relay_request_with(server, rx, id, "", addr, &mut None).await
    }

    /// Send a RequestRelay over TCP with an explicit relay uuid and the
    /// controller's sink; report whether it was forwarded to the target.
    async fn relay_request_with(
        server: &mut RendezvousServer,
        rx: &mut mpsc::UnboundedReceiver<Data>,
        id: &str,
        uuid: &str,
        addr: SocketAddr,
        sink: &mut Option<Sink>,
    ) -> bool {
        relay_request_with_switch(server, rx, id, uuid, addr, sink, "").await
    }

    async fn relay_request_with_switch(
        server: &mut RendezvousServer,
        rx: &mut mpsc::UnboundedReceiver<Data>,
        id: &str,
        uuid: &str,
        addr: SocketAddr,
        sink: &mut Option<Sink>,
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
        assert!(server.handle_tcp(&bytes, sink, addr, "", false).await);
        matches!(rx.try_recv(), Ok(Data::Msg(..)))
    }

    /// A controller's TCP sink plus the controller end that receives what
    /// HBBS sends through it.
    async fn tcp_sink() -> (Sink, Framed<TcpStream, BytesCodec>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let client = TcpStream::connect(("127.0.0.1", port)).await.unwrap();
        let (stream, _) = listener.accept().await.unwrap();
        let (sink, _) = Framed::new(stream, BytesCodec::new()).split();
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
        assert!(server.handle_tcp(&bytes, sink, controller, "", false).await);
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
            p.status_checked = get_expired_time();
            p.last_seen_written = get_expired_time();
        }

        ts.server.update_addr("123456789".to_owned(), addr).await;

        // Presence records contact with a disabled registration; admission
        // still refuses it.
        assert!(peer.read().await.is_disabled());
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
            .handle_punch_hole_request(punch_controller, ph.clone(), "", false)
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
            .handle_punch_hole_request(punch_controller, ph, "", false)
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

    /// A delete that interleaves with a registration between its persisted
    /// pre-read and its insert must not remove the row under that critical
    /// section: the registration would then insert a replacement without
    /// asking the deployment policy, resurrecting a device whose deployment
    /// was already consumed.
    #[tokio::test]
    async fn peer_delete_serializes_with_a_registration_pre_read() {
        use crate::database::InsertPeerOutcome;
        use register_pk_response::Result::{NOT_DEPLOYED, OK};

        let mut ts = test_server().await;
        let addr: SocketAddr = "127.0.0.33:5000".parse().unwrap();
        let uuid = Bytes::from_static(b"uuid-a");
        let pk = Bytes::from(vec![0xab; 32]);
        // A placeholder cached before the row exists, then an already
        // deployed persisted registration: the next registration pre-reads
        // the row and takes the insert path.
        ts.server.pm.get_or("123456789").await;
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
        };
        // The deployment was already consumed; a resurrection must not get a
        // second consult.
        ts.policy.set_deploy(Some(false));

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
            let peer = pm.get_or("123456789").await;
            pm.update_pk(
                "123456789".to_owned(),
                peer,
                "127.0.0.1:1000".parse().unwrap(),
                registration_uuid,
                registration_pk,
                "127.0.0.1".to_owned(),
                policy.as_ref(),
            )
            .await
        });
        // The registration holds the peer write lock between its pre-read and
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
                .handle_tcp(&bytes, &mut sink, client, "", false)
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
            && call.token.is_none()
            && call.switch_code.is_none()));
    }

    #[tokio::test]
    async fn admission_carries_the_presented_switch_code_for_punch_and_relay() {
        let mut ts = test_server().await;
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
        let mut ts = test_server().await;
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
                .handle_tcp(&bytes, &mut None, target, "", false)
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
                .handle_tcp(&bytes, &mut None, target, "", false)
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
                .handle_tcp(&bytes, &mut None, target, "", false)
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
                .handle_tcp(&bytes, &mut None, target, "", false)
                .await
        );
        assert!(next_tcp_message(&mut controller_end).await.is_none());
    }

    #[tokio::test]
    async fn relay_response_binds_the_sender_target_session_and_is_forced_and_consumed() {
        let mut ts = test_server().await;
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
                    .handle_tcp(&bytes, &mut None, sender, "", false)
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
                .handle_tcp(&bytes, &mut None, target, "", false)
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
                .handle_tcp(&bytes, &mut None, target, "", false)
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
                .handle_tcp(&bytes, &mut None, target, "", false)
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
    async fn the_grant_lands_on_the_single_local_command_port() {
        let mut ts = test_server().await;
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
                .handle_tcp(&bytes, &mut None, controller, "", false)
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
        let mut ts = test_server().await;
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
                .handle_tcp(&bytes, &mut None, controller, "", false)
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
        let mut ts = test_server().await;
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
        let mut ts = test_server().await;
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
        let mut ts = test_server().await;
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
            RendezvousServer::push_relay_grant(&relay, Some(port), "lock-uuid", &[0xab; 16], 3),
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
                0
            )
            .await,
            Err(GrantPushError::InvalidUuid)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("relay.example", Some(1), "uuid", &[0xab; 15], 0)
                .await,
            Err(GrantPushError::InvalidTargetGuid)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("", Some(1), "uuid", &[0xab; 16], 0).await,
            Err(GrantPushError::NoRelayServer)
        );
        assert_eq!(
            RendezvousServer::push_relay_grant("relay.example", None, "uuid", &[0xab; 16], 0).await,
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
    async fn a_punch_attempt_cannot_be_consumed_by_a_relay_response() {
        let mut ts = test_server().await;
        let target: SocketAddr = "127.0.0.62:5000".parse().unwrap();
        let controller: SocketAddr = "127.0.0.63:5000".parse().unwrap();
        online_peer(&mut ts, "123456789", target).await;
        let (relay, mut commands) = fake_hbbr_command_port("OK").await;
        ts.server.relay_servers = Arc::new(vec![relay]);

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
                .handle_tcp(&bytes, &mut None, target, "", false)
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
}
