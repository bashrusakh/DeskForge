use base64::{
    alphabet,
    engine::{
        general_purpose::{GeneralPurpose, GeneralPurposeConfig, STANDARD},
        DecodePaddingMode,
    },
    Engine as _,
};
use clap::{parser::ValueSource, Arg, Command};
use hbb_common::{
    anyhow::{Context, Result},
    log, ResultType,
};
use ini::Ini;
use ipnetwork::IpNetwork;
use libsodium_rs::crypto_sign as sign;
use std::{
    io::prelude::*,
    io::Read,
    net::{IpAddr, SocketAddr},
    sync::{
        atomic::{AtomicUsize, Ordering},
        OnceLock,
    },
    time::{Instant, SystemTime},
};
use tokio_tungstenite::tungstenite::http::HeaderMap;

#[allow(dead_code)]
pub(crate) fn get_expired_time() -> Instant {
    let now = Instant::now();
    now.checked_sub(std::time::Duration::from_secs(3600))
        .unwrap_or(now)
}

#[allow(dead_code)]
pub(crate) fn test_if_valid_server(host: &str, name: &str) -> ResultType<SocketAddr> {
    use std::net::ToSocketAddrs;
    let res = if host.contains(':') {
        host.to_socket_addrs()?.next().context("")
    } else {
        format!("{}:{}", host, 0)
            .to_socket_addrs()?
            .next()
            .context("")
    };
    if res.is_err() {
        log::error!("Invalid {} {}: {:?}", name, host, res);
    }
    res
}

#[allow(dead_code)]
pub(crate) fn get_servers(s: &str, tag: &str) -> Vec<String> {
    let servers: Vec<String> = s
        .split(',')
        .filter(|x| !x.is_empty() && test_if_valid_server(x, tag).is_ok())
        .map(|x| x.to_owned())
        .collect();
    log::info!("{}={:?}", tag, servers);
    servers
}

#[allow(dead_code)]
#[inline]
fn arg_name(name: &str) -> String {
    name.to_uppercase().replace('_', "-")
}

#[allow(dead_code)]
pub fn init_args(args: impl IntoIterator<Item = Arg>, name: &'static str, about: &'static str) {
    let matches = Command::new(name)
        .version(crate::version::VERSION)
        .author("Purslane Ltd. <info@rustdesk.com>")
        .about(about)
        .args(args)
        .get_matches();
    if let Ok(v) = Ini::load_from_file(".env") {
        if let Some(section) = v.section(None::<String>) {
            section
                .iter()
                .for_each(|(k, v)| std::env::set_var(arg_name(k), v));
        }
    }
    if let Some(config) = matches.get_one::<String>("config") {
        if let Ok(v) = Ini::load_from_file(config) {
            if let Some(section) = v.section(None::<String>) {
                section
                    .iter()
                    .for_each(|(k, v)| std::env::set_var(arg_name(k), v));
            }
        }
    }
    for id in matches.ids() {
        let name = id.as_str();
        if matches.value_source(name) == Some(ValueSource::CommandLine) {
            if let Some(value) = matches.get_one::<String>(name) {
                std::env::set_var(arg_name(name), value);
            }
        }
    }
}

#[allow(dead_code)]
#[inline]
pub fn get_arg(name: &str) -> String {
    get_arg_or(name, "".to_owned())
}

#[allow(dead_code)]
#[inline]
pub fn get_arg_or(name: &str, default: String) -> String {
    resolve_arg(name, default, |key| std::env::var(key).ok())
}

// Preserve CLI/INI and existing hyphenated environment names. The portable
// underscore spellings are fallbacks for the documented deployment options.
fn resolve_arg(name: &str, default: String, lookup: impl Fn(&str) -> Option<String>) -> String {
    let canonical = arg_name(name);
    let alias = match canonical.as_str() {
        "RELAY-SERVERS" => Some("RELAY_SERVERS"),
        "RENDEZVOUS-SERVERS" => Some("RENDEZVOUS_SERVERS"),
        "SOFTWARE-URL" => Some("SOFTWARE_URL"),
        "MAX-MESSAGE-KB" => Some("MAX_MESSAGE_KB"),
        _ => None,
    };
    lookup(&canonical)
        .or_else(|| alias.and_then(lookup))
        .unwrap_or(default)
}

#[cfg(test)]
mod arg_env_tests {
    use super::*;

    #[test]
    fn portable_env_aliases_preserve_canonical_precedence() {
        for (name, canonical, alias) in [
            ("relay-servers", "RELAY-SERVERS", "RELAY_SERVERS"),
            (
                "rendezvous-servers",
                "RENDEZVOUS-SERVERS",
                "RENDEZVOUS_SERVERS",
            ),
            ("software-url", "SOFTWARE-URL", "SOFTWARE_URL"),
            ("max-message-kb", "MAX-MESSAGE-KB", "MAX_MESSAGE_KB"),
        ] {
            let from_alias = resolve_arg(name, "default".into(), |key| {
                (key == alias).then(|| "alias".into())
            });
            assert_eq!(from_alias, "alias");
            let from_canonical = resolve_arg(name, "default".into(), |key| match key {
                k if k == canonical => Some(String::new()),
                k if k == alias => Some("alias".into()),
                _ => None,
            });
            assert_eq!(from_canonical, "");
            assert_eq!(resolve_arg(name, "default".into(), |_| None), "default");
        }
    }
}

/// Parse a positive integer from `raw`, warning and using `default` for a
/// zero, negative, non-numeric or absent value.
#[allow(dead_code)] // used by hbbs only
pub(crate) fn positive_usize_or_default(name: &str, raw: Option<String>, default: usize) -> usize {
    match raw {
        Some(raw) => match raw.trim().parse::<usize>() {
            Ok(value) if value > 0 => value,
            _ => {
                log::warn!("Invalid {}={:?}, using default {}", name, raw, default);
                default
            }
        },
        None => default,
    }
}

/// Read a positive integer environment variable, warning and using `default`
/// for a zero, negative, non-numeric or unset value.
#[allow(dead_code)] // used by hbbr only
pub(crate) fn env_positive_usize(name: &str, default: usize) -> usize {
    positive_usize_or_default(name, std::env::var(name).ok(), default)
}

/// Parse a non-negative integer from `raw`, warning and using `default` for a
/// negative, non-numeric or absent value. Zero is a valid value.
#[allow(dead_code)] // used by hbbs only
pub(crate) fn usize_or_default(name: &str, raw: Option<String>, default: usize) -> usize {
    match raw {
        Some(raw) => match raw.trim().parse::<usize>() {
            Ok(value) => value,
            _ => {
                log::warn!("Invalid {}={:?}, using default {}", name, raw, default);
                default
            }
        },
        None => default,
    }
}

/// hbbs's `.env` loader rewrites `A_B` keys to `A-B` environment names while
/// Docker passes the variables verbatim; accept both spellings.
#[allow(dead_code)] // used by hbbs only
pub(crate) fn env_with_dash_alias(name: &str) -> Option<String> {
    std::env::var(name)
        .ok()
        .or_else(|| std::env::var(name.replace('_', "-")).ok())
}

/// Parse a comma-separated list of trusted reverse-proxy IPs or CIDRs.
///
/// Invalid entries are ignored with a warning so a typo never silently trusts
/// a remote peer. An empty value trusts no proxy.
pub(crate) fn parse_trusted_proxies(name: &str, raw: &str) -> Vec<IpNetwork> {
    let mut proxies = Vec::new();
    for item in raw.split(',') {
        let item = item.trim();
        if item.is_empty() {
            continue;
        }
        let parsed = item
            .parse::<IpAddr>()
            .ok()
            .and_then(|ip| IpNetwork::new(ip, if ip.is_ipv4() { 32 } else { 128 }).ok())
            .or_else(|| item.parse::<IpNetwork>().ok());
        match parsed {
            Some(network) => proxies.push(network),
            None => log::warn!("Invalid {} entry {:?}, ignoring", name, item),
        }
    }
    proxies
}

/// Trusted proxies when the variable is unset: loopback only, so an existing
/// local reverse proxy keeps working and a remote peer is never trusted.
pub(crate) fn default_trusted_proxies() -> Vec<IpNetwork> {
    parse_trusted_proxies("trusted proxies", "127.0.0.1,::1")
}

/// Resolve a forwarded client IP from proxy headers, honoring the headers only
/// when the TCP peer is a configured trusted proxy.
///
/// `X-Real-IP` keeps precedence. `X-Forwarded-For` is read right-to-left,
/// skipping trusted proxies, and the first untrusted address is the client:
/// each proxy appends the address it saw, so anything left of that may have
/// been supplied by the client itself and is ignored.
///
/// IPv4-mapped IPv6 addresses are normalized to IPv4 first: on a dual-stack
/// socket the peer and the header entries can arrive as `::ffff:a.b.c.d`,
/// which `ipnetwork::contains` would not match against an IPv4 trusted range.
pub(crate) fn forwarded_client_ip(
    peer_ip: IpAddr,
    headers: &HeaderMap,
    trusted_proxies: &[IpNetwork],
) -> Option<IpAddr> {
    let peer_ip = normalize_mapped(peer_ip);
    if !trusted_proxies
        .iter()
        .any(|network| network.contains(peer_ip))
    {
        return None;
    }
    match headers.get("X-Real-IP") {
        Some(value) => value
            .to_str()
            .ok()
            .and_then(|value| value.trim().parse().ok())
            .map(normalize_mapped),
        None => {
            let value = headers.get("X-Forwarded-For")?.to_str().ok()?;
            client_from_forwarded_for(value, trusted_proxies)
        }
    }
}

/// Address as IPv4 when it is an IPv4-mapped IPv6 address, unchanged otherwise.
fn normalize_mapped(ip: IpAddr) -> IpAddr {
    match ip {
        IpAddr::V6(v6) => match v6.to_ipv4_mapped() {
            Some(v4) => IpAddr::V4(v4),
            None => IpAddr::V6(v6),
        },
        v4 => v4,
    }
}

/// The rightmost untrusted address of an `X-Forwarded-For` value, or `None`
/// when every entry is a trusted proxy or unparsable.
fn client_from_forwarded_for(value: &str, trusted_proxies: &[IpNetwork]) -> Option<IpAddr> {
    value
        .split(',')
        .map(str::trim)
        .filter_map(|entry| entry.parse::<IpAddr>().ok().map(normalize_mapped))
        .rev()
        .find(|ip| !trusted_proxies.iter().any(|network| network.contains(*ip)))
}

/// Log every Nth dropped or rejected item after the first so a flood cannot
/// flood the log.
pub(crate) const DROP_LOG_EVERY: usize = 1000;

pub(crate) fn should_log_drop(total: usize) -> bool {
    total == 1 || total % DROP_LOG_EVERY == 0
}

static PROCESS_START: OnceLock<Instant> = OnceLock::new();

/// Record the process start time. Called once at server startup; unit tests
/// that exercise metrics without running the server call it explicitly.
pub(crate) fn init_start_time() {
    PROCESS_START.get_or_init(Instant::now);
}

/// Seconds since the process started, or `None` when the start time was never
/// recorded, so a metrics field can be omitted instead of reported as zero.
pub(crate) fn uptime_secs() -> Option<u64> {
    PROCESS_START.get().map(|start| start.elapsed().as_secs())
}

/// Counts dropped or rejected work items and logs only the first plus every
/// `DROP_LOG_EVERY`th one, so a flood is visible without flooding the log.
pub(crate) struct DropCounter {
    dropped: AtomicUsize,
    #[allow(dead_code)] // some binaries only use `record_with`
    what: &'static str,
}

impl DropCounter {
    pub const fn new(what: &'static str) -> Self {
        Self {
            dropped: AtomicUsize::new(0),
            what,
        }
    }

    /// Count one event, returning the running total when it should be logged.
    pub fn tick(&self) -> Option<usize> {
        let total = self.dropped.fetch_add(1, Ordering::Relaxed) + 1;
        if should_log_drop(total) {
            Some(total)
        } else {
            None
        }
    }

    /// Count one event and log a generic message when the rate limit allows.
    #[allow(dead_code)] // some binaries only use `record_with`
    pub fn record(&self) {
        if let Some(total) = self.tick() {
            log::warn!("{} dropped ({} so far)", self.what, total);
        }
    }

    /// Count one event and, when the rate limit allows, log the detail built
    /// from the running total. The closure runs only for logged events.
    pub fn record_with(&self, detail: impl FnOnce(usize) -> String) {
        if let Some(total) = self.tick() {
            log::warn!("{}", detail(total));
        }
    }

    /// The running total, exposed by the `metrics` admin command.
    pub fn total(&self) -> usize {
        self.dropped.load(Ordering::Relaxed)
    }
}

#[allow(dead_code)]
#[inline]
pub fn now() -> u64 {
    SystemTime::now()
        .duration_since(SystemTime::UNIX_EPOCH)
        .map(|x| x.as_secs())
        .unwrap_or_default()
}

/// Decoder for operator-supplied base64 keys.
///
/// Older releases used base64 0.13, which accepted unpadded input, while
/// 0.22's `STANDARD` engine requires canonical padding. Encoding stays padded
/// `STANDARD` (public keys are printed and stored that way); only decoding is
/// lenient.
const KEY_B64: GeneralPurpose = GeneralPurpose::new(
    &alphabet::STANDARD,
    GeneralPurposeConfig::new()
        .with_encode_padding(true)
        .with_decode_padding_mode(DecodePaddingMode::Indifferent),
);

pub fn decode_key_b64(input: &str) -> Result<Vec<u8>, base64::DecodeError> {
    KEY_B64.decode(input)
}

fn read_signing_key(mut reader: impl Read) -> std::io::Result<Option<(String, sign::SecretKey)>> {
    let mut contents = String::new();
    reader.read_to_string(&mut contents)?;
    let Ok(bytes) = decode_key_b64(contents.trim()) else {
        return Ok(None);
    };
    let Ok(sk) = sign::SecretKey::from_bytes(&bytes) else {
        return Ok(None);
    };
    let pk = STANDARD.encode(&sk.as_bytes()[sign::SECRETKEYBYTES / 2..]);
    Ok(Some((pk, sk)))
}

pub fn gen_sk(wait: u64) -> ResultType<(String, Option<sign::SecretKey>)> {
    let sk_file = "id_ed25519";
    if wait > 0 && !std::path::Path::new(sk_file).exists() {
        std::thread::sleep(std::time::Duration::from_millis(wait));
    }
    if let Ok(file) = std::fs::File::open(sk_file) {
        if let Ok(key) = read_signing_key(file) {
            if let Some((pk, sk)) = key {
                log::info!("Private key comes from {}", sk_file);
                return Ok((pk, Some(sk)));
            } else {
                // don't use log here, since it is async
                println!("Fatal error: malformed private key in {sk_file}.");
                std::process::exit(1);
            }
        }
    } else {
        let gen_func = || -> ResultType<(String, sign::SecretKey)> {
            let (tmp, sk) = sign::KeyPair::generate()?.into_tuple();
            Ok((STANDARD.encode(tmp.as_bytes()), sk))
        };
        let (mut pk, mut sk) = gen_func()?;
        for _ in 0..300 {
            if !pk.contains('/') && !pk.contains(':') {
                break;
            }
            (pk, sk) = gen_func()?;
        }
        let pub_file = format!("{sk_file}.pub");
        if let Ok(mut f) = std::fs::File::create(&pub_file) {
            f.write_all(pk.as_bytes()).ok();
            if let Ok(mut f) = std::fs::File::create(sk_file) {
                let s = STANDARD.encode(sk.as_bytes());
                if f.write_all(s.as_bytes()).is_ok() {
                    log::info!("Private/public key written to {}/{}", sk_file, pub_file);
                    log::debug!("Public key: {}", pk);
                    return Ok((pk, Some(sk)));
                }
            }
        }
    }
    Ok(("".to_owned(), None))
}

#[cfg(unix)]
pub async fn listen_signal() -> Result<()> {
    use hbb_common::tokio;
    use hbb_common::tokio::signal::unix::{signal, SignalKind};

    tokio::spawn(async {
        let mut s = signal(SignalKind::terminate())?;
        let terminate = s.recv();
        let mut s = signal(SignalKind::interrupt())?;
        let interrupt = s.recv();
        let mut s = signal(SignalKind::quit())?;
        let quit = s.recv();

        tokio::select! {
            _ = terminate => {
                log::info!("signal terminate");
            }
            _ = interrupt => {
                log::info!("signal interrupt");
            }
            _ = quit => {
                log::info!("signal quit");
            }
        }
        Ok(())
    })
    .await?
}

#[cfg(not(unix))]
pub async fn listen_signal() -> Result<()> {
    let () = std::future::pending().await;
    unreachable!();
}

// Shared WebSocket handshake deadline; message limits belong to each server.
pub(crate) const WS_HANDSHAKE_TIMEOUT_MS: u64 = 30_000;

pub(crate) async fn accept_websocket<S, C>(
    stream: S,
    callback: C,
    config: tokio_tungstenite::tungstenite::protocol::WebSocketConfig,
    timeout_ms: u64,
) -> ResultType<tokio_tungstenite::WebSocketStream<S>>
where
    S: hbb_common::tokio::io::AsyncRead + hbb_common::tokio::io::AsyncWrite + Unpin,
    C: tokio_tungstenite::tungstenite::handshake::server::Callback + Unpin,
{
    Ok(hbb_common::timeout(
        timeout_ms,
        tokio_tungstenite::accept_hdr_async_with_config(stream, callback, Some(config)),
    )
    .await??)
}

#[cfg(test)]
mod websocket_tests {
    use super::*;
    use hbb_common::futures_util::{SinkExt, StreamExt};
    use hbb_common::tokio::{
        self,
        io::AsyncWriteExt,
        net::{TcpListener, TcpStream},
        time::error::Elapsed,
    };
    use tokio_tungstenite::{
        client_async,
        tungstenite::{
            handshake::server::{Request, Response},
            http::HeaderValue,
            protocol::{
                frame::{
                    coding::{Data, OpCode},
                    Frame,
                },
                WebSocketConfig,
            },
            Message,
        },
    };

    async fn pair() -> (TcpStream, TcpStream) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let client = TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let (server, _) = listener.accept().await.unwrap();
        (server, client)
    }

    #[tokio::test]
    async fn websocket_upgrade_preserves_callback_and_limits() {
        for (buffer, message, frame) in [(8192, 64 << 10, 64 << 10), (65536, 64 << 20, 16 << 20)] {
            let config = WebSocketConfig::default()
                .read_buffer_size(buffer)
                .write_buffer_size(buffer)
                .max_message_size(Some(message))
                .max_frame_size(Some(frame));
            let (server, client) = pair().await;
            let callback = |_: &Request, mut response: Response| {
                response
                    .headers_mut()
                    .insert("x-test-callback", HeaderValue::from_static("ok"));
                Ok(response)
            };
            let (accepted, connected) = tokio::join!(
                accept_websocket(server, callback, config, 5_000),
                client_async("ws://localhost/", client)
            );
            let ws = accepted.unwrap();
            let (_, response) = connected.unwrap();
            assert_eq!(response.headers()["x-test-callback"], "ok");
            let config = ws.get_config();
            assert_eq!(config.read_buffer_size, buffer);
            assert_eq!(config.write_buffer_size, buffer);
            assert_eq!(config.max_message_size, Some(message));
            assert_eq!(config.max_frame_size, Some(frame));
        }
    }

    #[tokio::test]
    async fn websocket_rejects_oversized_messages_and_fragments() {
        let limit = 1024;
        for fragmented in [false, true] {
            let (server, client) = pair().await;
            let config = WebSocketConfig::default()
                .max_message_size(Some(limit))
                .max_frame_size(Some(limit));
            let (accepted, connected) = tokio::join!(
                accept_websocket(
                    server,
                    |_: &Request, response: Response| Ok(response),
                    config,
                    5_000,
                ),
                client_async("ws://localhost/", client)
            );
            let mut server = accepted.unwrap();
            let (mut client, _) = connected.unwrap();
            client
                .send(Message::Binary(vec![0; limit].into()))
                .await
                .unwrap();
            assert!(
                matches!(server.next().await, Some(Ok(Message::Binary(b))) if b.len() == limit)
            );
            if fragmented {
                client
                    .send(Message::Frame(Frame::message(
                        vec![0u8; limit],
                        OpCode::Data(Data::Binary),
                        false,
                    )))
                    .await
                    .unwrap();
                client
                    .send(Message::Frame(Frame::message(
                        vec![0u8; 1],
                        OpCode::Data(Data::Continue),
                        true,
                    )))
                    .await
                    .unwrap();
            } else {
                client
                    .send(Message::Binary(vec![0; limit + 1].into()))
                    .await
                    .unwrap();
            }
            assert!(matches!(
                server.next().await,
                Some(Err(tokio_tungstenite::tungstenite::Error::Capacity(_)))
            ));
        }
    }

    #[tokio::test]
    async fn incomplete_websocket_upgrade_times_out() {
        let (server, _client) = pair().await;
        let err = accept_websocket(
            server,
            |_: &Request, response: Response| Ok(response),
            WebSocketConfig::default(),
            20,
        )
        .await
        .err()
        .expect("incomplete upgrade must fail");
        assert!(err.downcast_ref::<Elapsed>().is_some());
    }

    #[tokio::test]
    async fn malformed_websocket_upgrade_is_rejected() {
        let (server, mut client) = pair().await;
        client
            .write_all(b"GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
            .await
            .unwrap();
        let err = accept_websocket(
            server,
            |_: &Request, response: Response| Ok(response),
            WebSocketConfig::default(),
            5_000,
        )
        .await
        .err()
        .expect("invalid upgrade must fail");
        assert!(err
            .downcast_ref::<tokio_tungstenite::tungstenite::Error>()
            .is_some());
    }
}

#[cfg(test)]
mod proxy_tests {
    use super::*;
    use tokio_tungstenite::tungstenite::http::{HeaderMap, HeaderValue};

    fn trusted(raw: &str) -> Vec<IpNetwork> {
        parse_trusted_proxies("TEST_TRUSTED_PROXIES", raw)
    }

    fn headers(pairs: &[(&'static str, &str)]) -> HeaderMap {
        let mut headers = HeaderMap::new();
        for (name, value) in pairs {
            headers.insert(*name, HeaderValue::from_bytes(value.as_bytes()).unwrap());
        }
        headers
    }

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    #[test]
    fn invalid_trusted_entries_are_ignored() {
        assert_eq!(trusted("127.0.0.1, nonsense, 10.0.0.0/8, ::1").len(), 3);
        assert!(trusted("").is_empty());
    }

    #[test]
    fn forwarded_headers_require_a_trusted_peer() {
        let proxies = trusted("127.0.0.1");
        let headers = headers(&[("X-Forwarded-For", "203.0.113.9")]);
        // The same header is ignored from a remote peer and honored from a proxy.
        assert_eq!(
            forwarded_client_ip(ip("198.51.100.7"), &headers, &proxies),
            None
        );
        assert_eq!(
            forwarded_client_ip(ip("127.0.0.1"), &headers, &proxies),
            Some(ip("203.0.113.9"))
        );
    }

    #[test]
    fn empty_trusted_list_trusts_nobody() {
        let headers = headers(&[("X-Real-IP", "203.0.113.9")]);
        assert_eq!(forwarded_client_ip(ip("127.0.0.1"), &headers, &[]), None);
    }

    #[test]
    fn x_real_ip_takes_precedence() {
        let proxies = trusted("127.0.0.1");
        let headers = headers(&[
            ("X-Real-IP", "198.51.100.5"),
            ("X-Forwarded-For", "203.0.113.9"),
        ]);
        assert_eq!(
            forwarded_client_ip(ip("127.0.0.1"), &headers, &proxies),
            Some(ip("198.51.100.5"))
        );
    }

    #[test]
    fn forwarded_for_skips_trusted_proxies_right_to_left() {
        let proxies = trusted("10.0.0.0/8");
        let headers = headers(&[("X-Forwarded-For", "203.0.113.9, 10.1.2.3, 10.9.9.9")]);
        assert_eq!(
            forwarded_client_ip(ip("10.1.2.3"), &headers, &proxies),
            Some(ip("203.0.113.9"))
        );
    }

    #[test]
    fn client_supplied_forwarded_for_prefix_cannot_spoof() {
        let proxies = trusted("10.0.0.0/8");
        // The client sent "192.0.2.66"; the proxy appended what it actually saw.
        let headers = headers(&[("X-Forwarded-For", "192.0.2.66, 203.0.113.9, 10.1.2.3")]);
        assert_eq!(
            forwarded_client_ip(ip("10.1.2.3"), &headers, &proxies),
            Some(ip("203.0.113.9"))
        );
    }

    #[test]
    fn all_trusted_forwarded_for_falls_back_to_the_socket() {
        let proxies = trusted("10.0.0.0/8");
        let headers = headers(&[("X-Forwarded-For", "10.0.0.1, 10.0.0.2")]);
        assert_eq!(
            forwarded_client_ip(ip("10.0.0.2"), &headers, &proxies),
            None
        );
    }

    #[test]
    fn unparsable_forwarded_entries_are_skipped() {
        let proxies = trusted("10.0.0.0/8");
        let headers = headers(&[("X-Forwarded-For", "203.0.113.9, unknown, 10.1.2.3")]);
        assert_eq!(
            forwarded_client_ip(ip("10.1.2.3"), &headers, &proxies),
            Some(ip("203.0.113.9"))
        );
    }

    #[test]
    fn ipv4_mapped_addresses_are_normalized_before_matching_and_returning() {
        let proxies = trusted("10.0.0.0/8");
        // A dual-stack proxy connects and appends mapped addresses. The mapped
        // proxy hop must match the IPv4 trusted range, and the client is
        // returned as plain IPv4.
        let xff_headers = headers(&[("X-Forwarded-For", "::ffff:203.0.113.9, ::ffff:10.1.2.3")]);
        assert_eq!(
            forwarded_client_ip(ip("::ffff:10.1.2.3"), &xff_headers, &proxies),
            Some(ip("203.0.113.9"))
        );
        // X-Real-IP is normalized on the way out too.
        let real_ip_headers = headers(&[("X-Real-IP", "::ffff:198.51.100.5")]);
        assert_eq!(
            forwarded_client_ip(ip("10.1.2.3"), &real_ip_headers, &proxies),
            Some(ip("198.51.100.5"))
        );
    }

    #[test]
    fn positive_limit_parsing_falls_back_for_invalid_values() {
        assert_eq!(positive_usize_or_default("X", Some("7".into()), 5), 7);
        assert_eq!(positive_usize_or_default("X", Some(" 7 ".into()), 5), 7);
        assert_eq!(positive_usize_or_default("X", Some("0".into()), 5), 5);
        assert_eq!(positive_usize_or_default("X", Some("-1".into()), 5), 5);
        assert_eq!(positive_usize_or_default("X", Some("abc".into()), 5), 5);
        assert_eq!(positive_usize_or_default("X", None, 5), 5);
    }

    #[test]
    fn non_negative_limit_parsing_accepts_zero() {
        assert_eq!(usize_or_default("X", Some("0".into()), 5), 0);
        assert_eq!(usize_or_default("X", Some(" 9 ".into()), 5), 9);
        assert_eq!(usize_or_default("X", Some("-1".into()), 5), 5);
        assert_eq!(usize_or_default("X", Some("abc".into()), 5), 5);
        assert_eq!(usize_or_default("X", None, 5), 5);
    }

    #[test]
    fn env_aliases_accept_both_spellings() {
        std::env::set_var("TEST-ENV-ALIAS", "dashed");
        assert_eq!(
            env_with_dash_alias("TEST_ENV_ALIAS"),
            Some("dashed".to_owned())
        );
        std::env::remove_var("TEST-ENV-ALIAS");
        std::env::set_var("TEST_ENV_ALIAS", "plain");
        assert_eq!(
            env_with_dash_alias("TEST_ENV_ALIAS"),
            Some("plain".to_owned())
        );
        std::env::remove_var("TEST_ENV_ALIAS");
        assert_eq!(env_with_dash_alias("TEST_ENV_ALIAS"), None);
    }
}

#[cfg(test)]
mod signing_key_tests {
    use super::*;

    #[test]
    fn reads_legacy_key_file() {
        let file = std::fs::File::open(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/tests/fixtures/legacy-id-ed25519.txt"
        ))
        .unwrap();
        let (pk, sk) = read_signing_key(file).unwrap().unwrap();
        assert_eq!(pk, "A6EHv/POEL4dcN0Y50vAmWfk1jCbpQ1fHdyGZBJVMbg=");
        let signed = sign::sign(b"DeskForge compatibility", &sk).unwrap();
        let public_key = sign::PublicKey::from_bytes(&STANDARD.decode(pk).unwrap()).unwrap();
        assert_eq!(
            sign::verify(&signed, &public_key).as_deref(),
            Some(b"DeskForge compatibility".as_slice())
        );
        assert!(read_signing_key(b"not a key".as_slice()).unwrap().is_none());
    }

    #[test]
    fn decodes_padded_and_unpadded_keys() {
        let (_, sk) = sign::KeyPair::generate().unwrap().into_tuple();
        let padded = STANDARD.encode(sk.as_bytes());
        let unpadded = padded.trim_end_matches('=');
        assert!(unpadded.len() < padded.len());
        assert_eq!(decode_key_b64(&padded).unwrap(), sk.as_bytes().to_vec());
        assert_eq!(decode_key_b64(unpadded).unwrap(), sk.as_bytes().to_vec());
        assert!(decode_key_b64("not a valid key!").is_err());
    }
}
