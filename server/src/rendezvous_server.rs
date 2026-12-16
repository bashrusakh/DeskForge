use crate::api_policy::{RegistrationPolicy, TcpRegistrationPolicy};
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
    relay_servers_configured: String,
    rendezvous_servers: Arc<Vec<String>>,
    inner: Arc<Inner>,
    ws_map: Arc<Mutex<HashMap<SocketAddr, Sink>>>,
    // Registration work allowed at once, across UDP, TCP and WS; see
    // handle_register_pk.
    registration_slots: Arc<Semaphore>,
    max_message: usize,
    policy: Arc<dyn RegistrationPolicy>,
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
                mask,
                local_ip,
                secure_tcp_pk_b,
                secure_tcp_sk_b,
            }),
            ws_map: Arc::new(Mutex::new(HashMap::new())),
            registration_slots: Arc::new(Semaphore::new(DEFAULT_MAX_CONCURRENT_REGISTRATIONS)),
            max_message,
            policy: Arc::new(TcpRegistrationPolicy::from_env()),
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
                    // Silent drop for a target that is not a fresh, enabled
                    // registration: RequestRelay has no failure field.
                    if let Some(peer) = self.admitted_peer(&rf.id, true).await {
                        if let Some(sink) = sink.take() {
                            self.tcp_punch.lock().await.insert(try_into_v4(addr), sink);
                        }
                        let mut msg_out = RendezvousMessage::new();
                        rf.socket_addr = AddrMangle::encode(addr).into();
                        msg_out.set_request_relay(rf);
                        let peer_addr = peer.read().await.socket_addr;
                        self.tx.send(Data::Msg(msg_out.into(), peer_addr)).ok();
                    } else {
                        log::debug!("Drop relay request for unadmitted peer {}", rf.id);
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
        if self.admitted_peer(&phs.id, false).await.is_none() {
            // No stock failure field on this request: drop silently.
            log::debug!("Drop punch hole sent for unadmitted peer {}", phs.id);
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
        if self.admitted_peer(&la.id, false).await.is_none() {
            // No stock failure field on this request: drop silently.
            log::debug!("Drop local addr for unadmitted peer {}", la.id);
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
            // A persisted Disable/Enable must reach this cached registration
            // within the bound before deciding to punch or relay.
            self.pm.refresh_status(&id, &peer).await;
            let (online, disabled, peer_addr) = {
                let r = peer.read().await;
                (
                    is_online(&r, REG_TIMEOUT as u128),
                    r.is_disabled(),
                    r.socket_addr,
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
    use crate::api_policy::test_support::{FakePolicy, GuidPolicy};
    use crate::database::Database;
    use hbb_common::futures::{join, poll};
    use hbb_common::tokio;
    use sqlx::Connection as _;
    use std::path::PathBuf;
    use std::task::Poll;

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

    struct TestServer {
        server: RendezvousServer,
        rx: mpsc::UnboundedReceiver<Data>,
        db_path: PathBuf,
        policy: Arc<FakePolicy>,
    }

    impl Drop for TestServer {
        fn drop(&mut self) {
            self.server.pm.db.close_for_test();
            let _ = std::fs::remove_file(&self.db_path);
        }
    }

    async fn test_server() -> TestServer {
        let db_path = std::env::temp_dir().join(format!(
            "deskforge-rendezvous-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = Database::new(db_path.to_str().unwrap()).await.unwrap();
        let (tx, rx) = mpsc::unbounded_channel();
        let (secure_tcp_pk_b, secure_tcp_sk_b) = box_::KeyPair::generate().into_tuple();
        let (_, sk) = sign::KeyPair::generate().unwrap().into_tuple();
        let policy = Arc::new(FakePolicy::unmanaged());
        TestServer {
            db_path,
            rx,
            policy: policy.clone(),
            server: RendezvousServer {
                tcp_punch: Arc::new(Mutex::new(HashMap::new())),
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
            },
        }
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
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            id: id.to_owned(),
            ..Default::default()
        });
        let bytes = msg.write_to_bytes().unwrap();
        assert!(server.handle_tcp(&bytes, &mut None, addr, "", false).await);
        matches!(rx.try_recv(), Ok(Data::Msg(..)))
    }

    /// Send a PunchHoleSent and return the response datagram, if any.
    async fn punch_hole_sent_response(
        server: &mut RendezvousServer,
        id: &str,
    ) -> Option<RendezvousMessage> {
        let mut server_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        let mut client_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        let client_addr = client_socket.local_addr().unwrap();
        server
            .handle_hole_sent(
                PunchHoleSent {
                    socket_addr: AddrMangle::encode(client_addr).into(),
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

    /// Send a LocalAddr and return the response datagram, if any.
    async fn local_addr_response(
        server: &mut RendezvousServer,
        id: &str,
    ) -> Option<RendezvousMessage> {
        let mut server_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        let mut client_socket = FramedSocket::new("127.0.0.1:0").await.unwrap();
        let client_addr = client_socket.local_addr().unwrap();
        server
            .handle_local_addr(
                LocalAddr {
                    socket_addr: AddrMangle::encode(client_addr).into(),
                    local_addr: AddrMangle::encode(client_addr).into(),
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
        let (msg, to) = ts
            .server
            .handle_punch_hole_request(client, ph.clone(), "", false)
            .await
            .unwrap();
        assert_eq!(to, Some(addr));
        assert!(matches!(
            msg.union,
            Some(rendezvous_message::Union::PunchHole(_))
        ));
        assert!(relay_request(&mut ts.server, &mut ts.rx, "123456789", client).await);
        assert!(punch_hole_sent_response(&mut ts.server, "123456789")
            .await
            .is_some());
        assert!(local_addr_response(&mut ts.server, "123456789")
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
            .handle_punch_hole_request(client, ph, "", false)
            .await
            .unwrap();
        assert!(to.is_none());
        let Some(rendezvous_message::Union::PunchHoleResponse(res)) = msg.union else {
            panic!("unexpected punch response");
        };
        assert_eq!(res.other_failure, "Peer is disabled.");
        assert!(res.socket_addr.is_empty());

        assert!(!relay_request(&mut ts.server, &mut ts.rx, "123456789", client).await);
        assert!(punch_hole_sent_response(&mut ts.server, "123456789")
            .await
            .is_none());
        assert!(local_addr_response(&mut ts.server, "123456789")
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
}
