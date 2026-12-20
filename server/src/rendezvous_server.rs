use crate::common::*;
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
        io::AsyncReadExt,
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

const REG_TIMEOUT: i32 = 30_000;
// Match the upstream HBBS default and ceiling. The limit covers wire payload,
// including encryption overhead, not the TCP or WebSocket frame header.
const DEFAULT_MAX_MESSAGE_KB: usize = 64;
const MAX_MESSAGE_KB_CAP: usize = 64 << 10;
// Per-IP registration limits: consecutive registrations without an
// IP_BLOCK_DUR pause, and distinct IDs within DAY_SECONDS. The defaults are
// the values upstream hard-coded; many machines behind one NAT may need more.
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
type TcpStreamSink = SplitSink<Framed<TcpStream, BytesCodec>, Bytes>;
type WsSink = SplitSink<tokio_tungstenite::WebSocketStream<TcpStream>, tungstenite::Message>;
type WsRoute = mpsc::Sender<RendezvousMessage>;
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
        allow_err!(self.send_checked(msg).await);
    }

    async fn send_checked(&mut self, msg: &RendezvousMessage) -> ResultType<()> {
        let mut bytes = msg.write_to_bytes()?;
        match self {
            Sink::Wss(s) => {
                if let Some(key) = s.encrypt.as_mut() {
                    bytes = key.enc(&bytes);
                }
                s.sink
                    .send(tungstenite::Message::Binary(bytes.into()))
                    .await?;
            }
            Sink::Tss(s) => {
                if let Some(key) = s.encrypt.as_mut() {
                    bytes = key.enc(&bytes);
                }
                s.sink.send(Bytes::from(bytes)).await?;
            }
        }
        Ok(())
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
    tcp_punch: Arc<Mutex<HashMap<SocketAddr, Sink>>>,
    pm: PeerMap,
    tx: Sender,
    relay_servers: Arc<RelayServers>,
    relay_servers0: Arc<RelayServers>,
    relay_servers_configured: String,
    rendezvous_servers: Arc<Vec<String>>,
    inner: Arc<Inner>,
    ws_map: Arc<Mutex<HashMap<SocketAddr, WsRoute>>>,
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
        let mut rs = Self {
            tcp_punch: Arc::new(Mutex::new(HashMap::new())),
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
                        rs.check_cmd(&format!("{cmd} {arg}")).await;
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
        if let Some(config) = metrics_config {
            metrics::start(Service::Hbbs, config).await?;
        }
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
                Some(rendezvous_message::Union::PunchHoleRequest(ph)) => {
                    // there maybe several attempt, so sink can be none
                    // A WebSocket connection keeps its writer: tcp_punch holds
                    // native TCP sinks only. Index its reply route first.
                    if let Some(tx) = ws_tx {
                        self.publish_ws_route(addr, tx).await;
                    } else if let Some(sink) = sink.take() {
                        self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
                    }
                    allow_err!(self.handle_tcp_punch_hole_request(addr, ph, key, ws).await);
                    return true;
                }
                Some(rendezvous_message::Union::RequestRelay(mut rf)) => {
                    // there maybe several attempt, so sink can be none
                    // The peer's answer is addressed back here: index the route.
                    if let Some(tx) = ws_tx {
                        self.publish_ws_route(addr, tx).await;
                    } else if let Some(sink) = sink.take() {
                        self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
                    }
                    if let Some(peer) = self.pm.get_in_memory(&rf.id).await {
                        let mut msg_out = RendezvousMessage::new();
                        rf.socket_addr = AddrMangle::encode(addr).into();
                        // Permissions are granted by the server, never forwarded
                        // from whatever a client put in its relay request.
                        rf.control_permissions = MessageField::none();
                        msg_out.set_request_relay(rf);
                        let peer_addr = peer.read().await.socket_addr;
                        self.tx.send(Data::Msg(msg_out.into(), peer_addr)).ok();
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
                                let Some(writer) = sink.as_mut() else {
                                    return false;
                                };
                                self.ws_map
                                    .lock()
                                    .await
                                    .insert(try_into_v4(addr), tx.clone());
                                return matches!(
                                    timeout(
                                        WS_RENDEZVOUS_SEND_TIMEOUT_MS,
                                        writer.send_checked(&msg_out)
                                    )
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
                                if let Some(sink) = sink.as_mut() {
                                    match sink {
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
                        return Err(UUID_MISMATCH);
                    }
                } else {
                    log::warn!(
                        "Peer {} uuid mismatch: {:?} vs {:?}",
                        id,
                        rk.uuid,
                        peer.uuid
                    );
                    return Err(UUID_MISMATCH);
                }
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
                .update_pk(id, &peer, addr, rk.uuid, rk.pk, ip, prev_socket_addr)
                .await
            {
                register_pk_response::Result::OK => Ok(register_pk_response::Result::OK),
                err => Err(err),
            }
        } else {
            Ok(register_pk_response::Result::OK)
        }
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
            // A client can ask for a relay (force_relay) exactly like the
            // server-wide policy; both must also rule out the LAN path below.
            let force_relay = ALWAYS_USE_RELAY.load(Ordering::SeqCst) || ph.force_relay;
            if force_relay || (peer_is_lan ^ is_lan) {
                if peer_is_lan {
                    // https://github.com/rustdesk/rustdesk-server/issues/24
                    relay_server = self.inner.local_ip.clone()
                }
                ph.nat_type = NatType::SYMMETRIC.into(); // will force relay
            }
            let same_intranet =
                is_same_intranet(ws, force_relay, peer_is_lan && is_lan, peer_addr, addr);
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
        let route = self.ws_map.lock().await.get(&try_into_v4(addr)).cloned();
        if let Some(tx) = route {
            allow_err!(Self::queue_to_ws(tx, msg, addr));
            return;
        }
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
        let route = self.ws_map.lock().await.get(&try_into_v4(addr)).cloned();
        if let Some(tx) = route {
            return Self::queue_to_ws(tx, msg, addr);
        }
        let mut sink = self.tcp_punch.lock().await.remove(&try_into_v4(addr));
        Self::send_to_sink(&mut sink, msg).await;
        Ok(())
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
        self.tx.send(Data::Msg(msg.into(), addr))?;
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
            self.send_to_registered_peer(addr, msg).await?;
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
        let old = lock
            .entry(ip.to_owned())
            .or_insert_with(|| ((0, now), (Default::default(), now)));
        let counter = &mut old.0;
        if counter.1.elapsed().as_secs() > IP_BLOCK_DUR {
            counter.0 = 0;
        }
        // The limit is the number of registrations allowed, so the check
        // runs against the count already made.
        if counter.0 >= self.ip_block_max_burst {
            return false;
        }
        counter.0 += 1;
        counter.1 = now;

        let counter = &mut old.1;
        let is_new = counter.0.get(id).is_none();
        if counter.1.elapsed().as_secs() > DAY_SECONDS {
            counter.0.clear();
        }
        // Known IDs keep working at the limit; only new ones are refused.
        if counter.0.len() >= self.ip_block_max_ids {
            return !is_new;
        }
        if is_new {
            counter.0.insert(id.to_owned());
        }
        counter.1 = now;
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

    async fn check_cmd(&self, cmd: &str) -> String {
        use std::fmt::Write as _;

        let mut res = "".to_owned();
        let mut fds = cmd.trim().split(' ');
        match fds.next() {
            Some("h") => {
                res = format!(
                    "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
                    "relay-servers(rs) <separated by ,>",
                    "reload-geo(rg)",
                    "ip-blocker(ib) [<ip>|<number>] [-]",
                    "ip-changes(ic) [<id>|<number>] [-]",
                    "always-use-relay(aur) [Y|N]",
                    "test-geo(tg) <ip1> <ip2>",
                    "must-login(ml) [Y|N]",
                    "peer-counts",
                )
            }
            Some("relay-config" | "rsc") => {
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
            Some("relay-servers" | "rs") => {
                if let Some(rs) = fds.next() {
                    if std::env::var("DESKFORGE_DOMAIN")
                        .unwrap_or_default()
                        .is_empty()
                    {
                        self.tx.send(Data::RelayServers0(rs.to_owned())).ok();
                    } else {
                        res = "Relay configuration is managed by standalone deployment".to_owned();
                    }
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
            tokio::spawn(async move {
                let mut stream = stream;
                let mut buffer = [0; 1024];
                if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                    if let Ok(data) = std::str::from_utf8(&buffer[..n]) {
                        let res = rs.check_cmd(data).await;
                        if let Err(e) = write_console_reply(stream, res.as_bytes()).await {
                            log::warn!("Failed to write ID server command response: {}", e);
                        }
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
        metrics::METRICS.hbbs.connections_total.inc();
        let active = metrics::METRICS.hbbs.active_connections.guard();
        let mut rs = self.clone();
        let key = key.to_owned();
        tokio::spawn(async move {
            let _active = active;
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
            let (a, mut b) = ws_stream.split();
            sink = Some(Sink::Wss(SafeWsSink {
                sink: a,
                encrypt: None,
            }));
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
                        let Some(writer) = sink.as_mut() else {
                            break;
                        };
                        if !matches!(
                            timeout(WS_RENDEZVOUS_SEND_TIMEOUT_MS, writer.send_checked(&msg)).await,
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
            let (a, mut b) = Framed::new(stream, control_codec(self.max_message)).split();
            sink = Some(Sink::Tss(SafeTcpStreamSink {
                sink: a,
                encrypt: None,
            }));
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
                if let Some(Sink::Tss(s)) = sink.as_mut() {
                    if let Some(key) = s.encrypt.as_mut() {
                        if let Err(err) = key.dec(&mut bytes) {
                            log::error!("dec tcp data from {:?} err: {:?}", addr, err);
                            break;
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
        let Some(peer) = self.pm.get(&id).await? else {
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

    /// Offer key exchange v1 on a freshly accepted control connection.
    ///
    /// Returns the offer state to keep for the client's reply, or `None` when
    /// no private signing key can sign it (startup already refuses the gated
    /// mode without one).
    async fn key_exchange_phase1_v1(
        &mut self,
        addr: SocketAddr,
        sink: &mut Option<Sink>,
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
    use crate::database::Database;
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
            task_server
                .handle_listener_inner(socket, addr, "", true)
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
            task_server
                .handle_listener_inner(socket, addr, "", true)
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
            task_server
                .handle_listener_inner(socket, addr, "", true)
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
        let (server, _rx) = test_server(db).await;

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
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(socket, addr, "server-key", false)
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
        let path = temp_db_path(name);
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let (sign_pk, sign_sk) = sign::KeyPair::generate().unwrap().into_tuple();
        let inner = Arc::make_mut(&mut server.inner);
        inner.sk = Some(sign_sk);
        inner.require_kx_v1 = require_kx_v1;
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let client = TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let (socket, addr) = listener.accept().await.unwrap();
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(socket, addr, "server-key", false)
                .await
                .unwrap();
        });
        KxTestConn {
            client: FramedStream::from(client, addr),
            server_addr: addr,
            server_pk: sign_pk,
            task,
            path,
        }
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

    #[tokio::test]
    async fn require_kx_v1_accepts_split_handshake() {
        let mut conn = start_kx_server("require-kx-v1-accept", true).await;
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
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(socket, addr, "server-key", true)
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
        let task = tokio::spawn(async move {
            server
                .handle_listener_inner(socket, addr, "server-key", true)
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
            server.handle_listener2(socket, addr).await;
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
        let (tx, rx) = mpsc::unbounded_channel();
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
            trusted_proxies: Default::default(),
            registration_slots: Arc::new(Semaphore::new(limit)),
            max_message: DEFAULT_MAX_MESSAGE_KB << 10,
            ip_block_max_burst,
            ip_block_max_ids,
        };
        (server, rx)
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
        let mut listener3 = TcpListener::bind("127.0.0.1:0").await.unwrap();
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
                    &mut listener,
                    &mut listener2,
                    &mut listener3,
                    &mut socket,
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
            Request::Hole(phs) => server.handle_hole_sent(phs, sender, Some(socket)).await,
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
        let _ = server.pm.get_or("123456789").await.unwrap();
        // A cached peer that never registered a pk.
        let _ = server.pm.get_or("111111111").await.unwrap();

        let mut socket = FramedSocket::new("127.0.0.1:0".parse::<SocketAddr>().unwrap())
            .await
            .unwrap();
        let my_addr = socket.local_addr().unwrap();
        let sender: SocketAddr = "127.0.0.1:23456".parse().unwrap();
        let local: SocketAddr = "192.168.1.2:1234".parse().unwrap();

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
            Case { punch: Punch::Hole, id: "404", version: "test", server_sk: true, addr: Some(sender), signed: false },
            Case { punch: Punch::Local, id: "404", version: "test", server_sk: true, addr: Some(local), signed: false },
            Case { punch: Punch::Hole, id: "111111111", version: "test", server_sk: true, addr: Some(sender), signed: false },
            Case { punch: Punch::Local, id: "111111111", version: "test", server_sk: true, addr: Some(local), signed: false },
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
            let p = send_punch(&mut server, &mut socket, request, sender).await;
            match case.addr {
                Some(addr) => {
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
                    assert!(p.socket_addr.is_empty());
                    assert!(p.pk.is_empty());
                    assert!(!p.other_failure.is_empty());
                }
            }
        }

        let _ = std::fs::remove_file(path);
    }

    /// A connected TCP pair whose server end is installed in `tcp_punch` under
    /// the returned address, so RelayResponse forwarding to it is observable.
    /// The read half must stay alive while the sink is used.
    async fn tcp_sink_pair(
        server: &RendezvousServer,
    ) -> (
        SocketAddr,
        Framed<TcpStream, BytesCodec>,
        hbb_common::futures_util::stream::SplitStream<Framed<TcpStream, BytesCodec>>,
    ) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let client = TcpStream::connect(addr).await.unwrap();
        let (stream, _) = listener.accept().await.unwrap();
        let (sink, read_half) = Framed::new(stream, BytesCodec::new()).split();
        server.tcp_punch.lock().await.insert(
            try_into_v4(addr),
            Sink::Tss(SafeTcpStreamSink {
                sink,
                encrypt: None,
            }),
        );
        (addr, Framed::new(client, BytesCodec::new()), read_half)
    }

    fn relay_response_msg(addr_b: SocketAddr) -> Vec<u8> {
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

        let bytes = relay_response_msg(addr_b);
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

        let bytes = relay_response_msg(addr_b);
        // The peer is uncached and the database is gone: signing fails.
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
    async fn request_relay_does_not_forward_control_permissions() {
        let path = temp_db_path("relay-control-permissions");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, mut rx) = test_server(db).await;
        let peer_addr: SocketAddr = "192.0.2.10:21116".parse().unwrap();
        {
            let peer = server.pm.get_or("target-peer").await.unwrap();
            peer.write().await.socket_addr = peer_addr;
        }

        let addr: SocketAddr = "127.0.0.1:9999".parse().unwrap();
        let mut rf = RequestRelay::new();
        rf.id = "target-peer".to_owned();
        rf.uuid = "uuid".to_owned();
        rf.relay_server = "relay.example:21117".to_owned();
        rf.control_permissions = MessageField::from_option(Some(ControlPermissions {
            permissions: 1,
            ..Default::default()
        }));
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(rf);
        let mut kx = KxState::default();
        server
            .handle_tcp(
                &msg.write_to_bytes().unwrap(),
                &mut None,
                &mut kx,
                addr,
                "",
                None,
            )
            .await;

        match rx.recv().await {
            Some(Data::Msg(forwarded, to)) => {
                assert_eq!(to, peer_addr);
                match forwarded.union {
                    Some(rendezvous_message::Union::RequestRelay(rf)) => {
                        assert!(
                            rf.control_permissions.is_none(),
                            "control permissions must not reach the peer"
                        );
                        assert_eq!(rf.id, "target-peer");
                        assert_eq!(rf.uuid, "uuid");
                        assert_eq!(rf.relay_server, "relay.example:21117");
                        // The address is time-obfuscated on the wire; decode it.
                        assert_eq!(AddrMangle::decode(&rf.socket_addr), addr);
                    }
                    other => panic!("unexpected forwarded message: {other:?}"),
                }
            }
            other => panic!("unexpected forwarded data: {other:?}"),
        }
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
    async fn punch_hole_request_honors_forced_relay() {
        let path = temp_db_path("forced-relay");
        let db = Database::new(path.to_str().unwrap()).await.unwrap();
        let (mut server, _rx) = test_server(db).await;
        let peer_addr: SocketAddr = "203.0.113.7:21116".parse().unwrap();
        {
            let peer = server.pm.get_or("target-peer").await.unwrap();
            let mut peer = peer.write().await;
            peer.socket_addr = peer_addr;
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
            .handle_punch_hole_request(addr, request(false), "", false)
            .await
            .unwrap();
        assert_eq!(to, Some(peer_addr));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::FetchLocalAddr(_))
        ));

        // The client's force_relay selects the relay path instead.
        let (msg, to) = server
            .handle_punch_hole_request(addr, request(true), "", false)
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
            let _guard = AlwaysUseRelayGuard::set(true);
            server
                .handle_punch_hole_request(addr, request(false), "", false)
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
}
