use base64::{
    alphabet,
    engine::{
        general_purpose::{GeneralPurpose, GeneralPurposeConfig, STANDARD},
        DecodePaddingMode,
    },
    Engine as _,
};
use clap::{parser::ValueSource, Arg, ArgMatches, Command};
#[cfg(unix)]
use hbb_common::tokio::net::{UnixListener, UnixStream};
use hbb_common::{
    anyhow::{bail, Context, Result},
    log,
    tcp::listen_any,
    tokio::{
        io::{AsyncRead, AsyncWrite, AsyncWriteExt, ReadBuf},
        net::{TcpListener, TcpStream},
    },
    ResultType,
};
use ini::Ini;
use ipnetwork::IpNetwork;
use libsodium_rs::crypto_sign as sign;
#[cfg(unix)]
use std::sync::atomic::{AtomicU32, Ordering};
use std::{
    io::prelude::*,
    io::Read,
    net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr},
    pin::Pin,
    task::{Context as TaskContext, Poll},
    time::{Duration, Instant, SystemTime},
};
use tokio_io_timeout::TimeoutWriter;
use tokio_tungstenite::tungstenite::http::HeaderMap;

/// Deadline for a loopback console reply. It matches the console read deadline:
/// a local client that stops reading must not pin the handler task or its socket.
pub(crate) const CONSOLE_WRITE_STALL_TIMEOUT: Duration = Duration::from_secs(1);

/// Bound a write by inactivity, not by total duration: a slow but progressing
/// transfer is allowed to finish, while a stalled peer is dropped.
pub(crate) fn with_write_stall_timeout<S: AsyncWrite>(
    stream: S,
    duration: Duration,
) -> Pin<Box<TimeoutWriter<S>>> {
    let mut stream = TimeoutWriter::new(stream);
    stream.set_timeout(Some(duration));
    Box::pin(stream)
}

/// Write a loopback console reply under the console stall deadline.
///
/// Both native servers use this for their management console, so the deadline
/// exists once.
pub(crate) async fn write_console_reply<S: AsyncWrite>(
    stream: S,
    reply: &[u8],
) -> std::io::Result<()> {
    let mut stream = with_write_stall_timeout(stream, CONSOLE_WRITE_STALL_TIMEOUT);
    stream.write_all(reply).await
}

#[allow(dead_code)]
pub(crate) fn get_expired_time() -> Instant {
    let now = Instant::now();
    now.checked_sub(std::time::Duration::from_secs(3600))
        .unwrap_or(now)
}

fn parse_server_port(port: &str) -> ResultType<u16> {
    // Reject empty, signed, non-numeric and leading-zero (including "0") ports.
    if port.starts_with('0') || !port.bytes().all(|b| b.is_ascii_digit()) {
        bail!("invalid port");
    }
    port.parse().context("invalid port")
}

fn is_valid_hostname(host: &str) -> bool {
    let host = host.strip_suffix('.').unwrap_or(host);
    if host.is_empty() || host.len() > 253 {
        return false;
    }
    let mut last_label = "";
    for label in host.split('.') {
        let bytes = label.as_bytes();
        if label.is_empty()
            || label.len() > 63
            || !bytes[0].is_ascii_alphanumeric()
            || !bytes[bytes.len() - 1].is_ascii_alphanumeric()
            || !bytes
                .iter()
                .all(|b| b.is_ascii_alphanumeric() || *b == b'-')
        {
            return false;
        }
        last_label = label;
    }
    // An all-numeric last label is a malformed IP or a bare port-like value.
    !last_label.bytes().all(|b| b.is_ascii_digit())
}

fn validate_server_addr(host: &str) -> ResultType<()> {
    if host.is_empty() {
        bail!("empty server address");
    }
    if let Some(rest) = host.strip_prefix('[') {
        let (addr, port) = rest
            .split_once("]:")
            .context("invalid bracketed IPv6 address")?;
        addr.parse::<Ipv6Addr>().context("invalid IPv6 address")?;
        parse_server_port(port)?;
        return Ok(());
    }
    if host.parse::<Ipv6Addr>().is_ok() {
        return Ok(());
    }
    let host = match host.split_once(':') {
        Some((host, port)) => {
            parse_server_port(port)?;
            host
        }
        None => host,
    };
    if host.parse::<Ipv4Addr>().is_ok() || is_valid_hostname(host) {
        Ok(())
    } else {
        bail!("invalid host")
    }
}

#[allow(dead_code)]
pub(crate) fn test_if_valid_server(host: &str, name: &str) -> ResultType<()> {
    let res = validate_server_addr(host);
    if let Err(err) = &res {
        log::error!("Invalid {} {}: {}", name, host, err);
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

#[cfg(test)]
mod server_addr_tests {
    use super::*;

    #[test]
    fn accepts_syntactic_server_addresses_without_dns() {
        // `.invalid` is reserved (RFC 2606) and can never resolve, so accepting
        // these entries proves validation performs no DNS lookup.
        for host in [
            "relay.example.invalid",
            "relay.example.invalid:21117",
            "relay.example.invalid.",
            "relay.example.invalid.:21117",
            "localhost",
            "localhost:21117",
            "192.0.2.1",
            "192.0.2.1:21117",
            "2001:db8::1",
            "[2001:db8::1]:21117",
            "xn--bcher-kva.example",
            "xn--bcher-kva.example:21117",
        ] {
            assert!(
                test_if_valid_server(host, "test").is_ok(),
                "rejected valid server address {host:?}"
            );
        }
    }

    #[test]
    fn hostname_length_boundaries_are_enforced() {
        let label63 = "a".repeat(63);
        let max = format!("{label63}.{label63}.{label63}.{}", "a".repeat(61));
        assert_eq!(max.len(), 253);
        assert!(test_if_valid_server(&max, "test").is_ok());
        assert!(test_if_valid_server(&format!("{max}a"), "test").is_err());
        assert!(test_if_valid_server(&"a".repeat(64), "test").is_err());
    }

    #[test]
    fn rejects_malformed_server_addresses() {
        for host in [
            "",
            " ",
            "   ",
            "256.0.0.1",
            "192.0.2.1:0",
            "relay.example.invalid:080",
            "relay.example.invalid:65536",
            "relay.example.invalid:abc",
            "relay.example.invalid:",
            "relay.example.invalid:+21117",
            "http://relay.example.com:21117",
            "relay.example.com/path",
            "relay example.com",
            " relay.example.com",
            "relay.example.com ",
            "-relay.example.com",
            "relay-.example.com",
            "relay..example.com",
            ".relay.example.com",
            "[::1",
            "[not-an-ip]:21117",
            "[2001:db8::1]",
            "12345",
            ":21117",
        ] {
            assert!(
                test_if_valid_server(host, "test").is_err(),
                "accepted invalid server address {host:?}"
            );
        }
    }

    #[test]
    fn get_servers_filters_a_mixed_list() {
        let servers = get_servers(
            "relay.example.invalid:21117,192.0.2.1:21117,[2001:db8::1]:21117,bad:0,,",
            "relay-servers",
        );
        assert_eq!(
            servers,
            vec![
                "relay.example.invalid:21117",
                "192.0.2.1:21117",
                "[2001:db8::1]:21117",
            ]
        );
    }

    #[test]
    fn get_servers_keeps_surrounding_whitespace_rejected() {
        // The Go validator rejects surrounding whitespace; do not trim here.
        assert!(get_servers(" relay.example.invalid:21117", "relay-servers").is_empty());
        assert!(get_servers("relay.example.invalid:21117 ", "relay-servers").is_empty());
    }
}

#[allow(dead_code)]
#[inline]
fn arg_name(name: &str) -> String {
    name.to_uppercase().replace('_', "-")
}

/// Environment entries contributed by command-line options, keyed by their
/// canonical argument name.
///
/// Applying these after `.env`/INI keeps the command line authoritative no
/// matter which spelling the file used, because canonical names win in
/// [`resolve_arg`].
pub(crate) fn cli_env_overrides(matches: &ArgMatches) -> Vec<(String, String)> {
    matches
        .ids()
        .filter(|id| matches.value_source(id.as_str()) == Some(ValueSource::CommandLine))
        .filter_map(|id| {
            matches
                .get_one::<String>(id.as_str())
                .map(|value| (arg_name(id.as_str()), value.clone()))
        })
        .collect()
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
    for (name, value) in cli_env_overrides(&matches) {
        std::env::set_var(name, value);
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
pub(crate) fn resolve_arg(
    name: &str,
    default: String,
    lookup: impl Fn(&str) -> Option<String>,
) -> String {
    let canonical = arg_name(name);
    let alias = match canonical.as_str() {
        "RELAY-SERVERS" => Some("RELAY_SERVERS"),
        "RENDEZVOUS-SERVERS" => Some("RENDEZVOUS_SERVERS"),
        "SOFTWARE-URL" => Some("SOFTWARE_URL"),
        "MAX-MESSAGE-KB" => Some("MAX_MESSAGE_KB"),
        "MAX-NEW-IDS-PER-IP" => Some("MAX_NEW_IDS_PER_IP"),
        "MAX-REGISTER-BURST-PER-IP" => Some("MAX_REGISTER_BURST_PER_IP"),
        "REQUIRE-KX-V1" => Some("REQUIRE_KX_V1"),
        "HBBS-METRICS-PORT" => Some("HBBS_METRICS_PORT"),
        "HBBR-METRICS-PORT" => Some("HBBR_METRICS_PORT"),
        "METRICS-ADDR" => Some("METRICS_ADDR"),
        "TRUSTED-PROXIES" => Some("TRUSTED_PROXIES"),
        "WS-SOCKET" => Some("WS_SOCKET"),
        "WS-ONLY" => Some("WS_ONLY"),
        _ => None,
    };
    lookup(&canonical)
        .or_else(|| alias.and_then(lookup))
        .unwrap_or(default)
}

/// Parse the WS_ONLY switch: N (default) keeps the native listeners, Y serves
/// only the WebSocket endpoint.
pub(crate) fn parse_ws_only(value: &str) -> ResultType<bool> {
    match value.trim().to_ascii_uppercase().as_str() {
        "" | "N" => Ok(false),
        "Y" => Ok(true),
        other => bail!("WS_ONLY must be Y/N, got {other:?}"),
    }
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
            (
                "max-new-ids-per-ip",
                "MAX-NEW-IDS-PER-IP",
                "MAX_NEW_IDS_PER_IP",
            ),
            (
                "max-register-burst-per-ip",
                "MAX-REGISTER-BURST-PER-IP",
                "MAX_REGISTER_BURST_PER_IP",
            ),
            ("require-kx-v1", "REQUIRE-KX-V1", "REQUIRE_KX_V1"),
            (
                "hbbs-metrics-port",
                "HBBS-METRICS-PORT",
                "HBBS_METRICS_PORT",
            ),
            (
                "hbbr-metrics-port",
                "HBBR-METRICS-PORT",
                "HBBR_METRICS_PORT",
            ),
            ("metrics-addr", "METRICS-ADDR", "METRICS_ADDR"),
            ("trusted-proxies", "TRUSTED-PROXIES", "TRUSTED_PROXIES"),
            ("ws-socket", "WS-SOCKET", "WS_SOCKET"),
            ("ws-only", "WS-ONLY", "WS_ONLY"),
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

    #[test]
    fn ws_only_parses_strictly() {
        for value in ["", " ", "N", "n", " N "] {
            assert!(!parse_ws_only(value).unwrap(), "accepted {value:?} as off");
        }
        for value in ["Y", "y", " Y "] {
            assert!(parse_ws_only(value).unwrap(), "accepted {value:?} as on");
        }
        for invalid in ["maybe", "2", "true"] {
            let err = parse_ws_only(invalid).unwrap_err().to_string();
            assert!(
                err.contains("WS_ONLY") && err.contains("Y/N"),
                "unclear error for {invalid:?}: {err}"
            );
        }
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

/// Read a positive integer setting, warning and using `default` for a zero,
/// negative, non-numeric or unset value.
#[allow(dead_code)] // used by hbbs only; common is shared with hbbr
/// Read a setting under its documented underscore name, falling back to the
/// hyphenated spelling the `.env` loader produces: hbbs rewrites `A_B` keys to
/// `A-B` environment names while Docker passes the variables verbatim.
#[allow(dead_code)] // used by hbbs only
pub(crate) fn env_with_dash_alias(name: &str) -> Option<String> {
    std::env::var(name)
        .ok()
        .or_else(|| std::env::var(name.replace('_', "-")).ok())
}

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

/// Log every Nth dropped or rejected item after the first so a flood cannot
/// flood the log.
pub(crate) const DROP_LOG_EVERY: usize = 1000;

pub(crate) fn should_log_drop(total: usize) -> bool {
    total == 1 || total % DROP_LOG_EVERY == 0
}

/// Counts dropped or rejected work items and logs only the first plus every
/// `DROP_LOG_EVERY`th one, so a flood is visible without flooding the log.
#[allow(dead_code)] // some binaries (and tests) use only part of the API
pub(crate) struct DropCounter {
    dropped: std::sync::atomic::AtomicUsize,
    #[allow(dead_code)] // some binaries only use `record_with`
    what: &'static str,
}

#[allow(dead_code)] // some binaries (and tests) use only part of the API
impl DropCounter {
    pub const fn new(what: &'static str) -> Self {
        Self {
            dropped: std::sync::atomic::AtomicUsize::new(0),
            what,
        }
    }

    /// Count one event, returning the running total when it should be logged.
    pub fn tick(&self) -> Option<usize> {
        let total = self
            .dropped
            .fetch_add(1, std::sync::atomic::Ordering::Relaxed)
            + 1;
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
        self.dropped.load(std::sync::atomic::Ordering::Relaxed)
    }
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

/// Parse a comma-separated list of proxy IP addresses or CIDR networks.
///
/// The list decides which direct WebSocket peers may supply a forwarded
/// client address. An empty value trusts no peer, so the headers are ignored.
pub(crate) fn parse_trusted_proxies(value: &str) -> ResultType<Vec<IpNetwork>> {
    let mut proxies = Vec::new();
    for item in value
        .split(',')
        .map(str::trim)
        .filter(|item| !item.is_empty())
    {
        let network = match item.parse::<IpAddr>() {
            Ok(ip) => IpNetwork::from(ip),
            Err(_) => match item.parse::<IpNetwork>() {
                Ok(network) => network,
                Err(_) => {
                    bail!("TRUSTED_PROXIES expects IP addresses or CIDR networks, got {item:?}")
                }
            },
        };
        if network.prefix() == 0 {
            bail!("TRUSTED_PROXIES must not trust every address: {item:?}");
        }
        proxies.push(network);
    }
    Ok(proxies)
}

fn network_contains(network: &IpNetwork, ip: IpAddr) -> bool {
    if network.contains(ip) {
        return true;
    }
    // A dual-stack peer may arrive as an IPv4-mapped IPv6 address, so an IPv4
    // peer must also match a network written in that mapped form.
    match (network, ip) {
        (IpNetwork::V6(network), IpAddr::V4(ip)) => network.contains(ip.to_ipv6_mapped()),
        _ => false,
    }
}

fn is_trusted_proxy(ip: IpAddr, trusted_proxies: &[IpNetwork]) -> bool {
    // Compare canonical forms so an IPv4-mapped peer matches an IPv4 entry.
    let ip = ip.to_canonical();
    trusted_proxies
        .iter()
        .any(|network| network_contains(network, ip))
}

/// Rightmost `X-Forwarded-For` address that is not itself a trusted proxy.
///
/// Proxies append to the chain, so a client-supplied prefix must not win: scan
/// each field right-to-left, skip trusted proxy hops, ignore malformed
/// entries, and take the first remaining address. Later fields are newer, so
/// they override earlier ones; a field without a usable address leaves the
/// previous field's result in place.
fn forwarded_chain_client(headers: &HeaderMap, trusted_proxies: &[IpNetwork]) -> Option<IpAddr> {
    let mut client = None;
    for value in headers.get_all("X-Forwarded-For") {
        let Ok(value) = value.to_str() else {
            continue;
        };
        if let Some(ip) = value
            .rsplit(',')
            .filter_map(|item| item.trim().parse::<IpAddr>().ok())
            .find(|ip| !is_trusted_proxy(*ip, trusted_proxies))
        {
            client = Some(ip);
        }
    }
    client
}

/// Client address of a WebSocket connection.
///
/// `X-Real-IP` (then `X-Forwarded-For`) is honored only when the direct peer
/// is a configured trusted proxy: any client can send those headers, so an
/// unlisted peer keeps its real address. `X-Forwarded-For` is a chain, so its
/// rightmost untrusted address is used. The connection port is retained; only
/// the IP is replaced.
pub(crate) fn forwarded_client_addr(
    peer: SocketAddr,
    headers: &HeaderMap,
    trusted_proxies: &[IpNetwork],
) -> SocketAddr {
    let mut addr = peer;
    if !is_trusted_proxy(peer.ip(), trusted_proxies) {
        return addr;
    }
    match headers.get("X-Real-IP") {
        // X-Real-IP is a single address and wins over X-Forwarded-For; a
        // malformed value keeps the peer instead of falling through.
        Some(value) => {
            if let Some(ip) = value.to_str().ok().and_then(|value| value.parse().ok()) {
                addr.set_ip(ip);
            }
        }
        None => {
            if let Some(ip) = forwarded_chain_client(headers, trusted_proxies) {
                addr.set_ip(ip);
            }
        }
    }
    addr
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

/// Listening end of the WebSocket endpoint: TCP by default, or a unix socket
/// when `WS_SOCKET` is set.
pub(crate) enum WsListener {
    Tcp(TcpListener),
    #[cfg(unix)]
    Unix(UnixListener),
}

impl WsListener {
    pub(crate) async fn accept(&self) -> std::io::Result<(WsStream, SocketAddr)> {
        match self {
            Self::Tcp(listener) => {
                let (stream, addr) = listener.accept().await?;
                Ok((WsStream::Tcp(stream), addr))
            }
            #[cfg(unix)]
            Self::Unix(listener) => {
                let (stream, _) = listener.accept().await?;
                Ok((WsStream::Unix(stream), unix_peer_addr()))
            }
        }
    }
}

/// Accept from an optional listener: a disabled listener never resolves, so
/// the surrounding `select!` keeps its other branches.
pub(crate) async fn accept_or_pending(
    listener: Option<&TcpListener>,
) -> std::io::Result<(TcpStream, SocketAddr)> {
    match listener {
        Some(listener) => listener.accept().await,
        None => std::future::pending().await,
    }
}

/// An accepted WebSocket transport. `Tcp` keeps the native path unchanged;
/// `Unix` serves deployments where the endpoint is a unix socket.
pub(crate) enum WsStream {
    Tcp(TcpStream),
    #[cfg(unix)]
    Unix(UnixStream),
}

impl WsStream {
    pub(crate) fn set_nodelay(&self, nodelay: bool) -> std::io::Result<()> {
        match self {
            Self::Tcp(stream) => stream.set_nodelay(nodelay),
            #[cfg(unix)]
            Self::Unix(_) => Ok(()),
        }
    }
}

impl AsyncRead for WsStream {
    fn poll_read(
        self: Pin<&mut Self>,
        cx: &mut TaskContext<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<std::io::Result<()>> {
        match self.get_mut() {
            Self::Tcp(stream) => Pin::new(stream).poll_read(cx, buf),
            #[cfg(unix)]
            Self::Unix(stream) => Pin::new(stream).poll_read(cx, buf),
        }
    }
}

impl AsyncWrite for WsStream {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut TaskContext<'_>,
        buf: &[u8],
    ) -> Poll<std::io::Result<usize>> {
        match self.get_mut() {
            Self::Tcp(stream) => Pin::new(stream).poll_write(cx, buf),
            #[cfg(unix)]
            Self::Unix(stream) => Pin::new(stream).poll_write(cx, buf),
        }
    }

    fn poll_flush(self: Pin<&mut Self>, cx: &mut TaskContext<'_>) -> Poll<std::io::Result<()>> {
        match self.get_mut() {
            Self::Tcp(stream) => Pin::new(stream).poll_flush(cx),
            #[cfg(unix)]
            Self::Unix(stream) => Pin::new(stream).poll_flush(cx),
        }
    }

    fn poll_shutdown(self: Pin<&mut Self>, cx: &mut TaskContext<'_>) -> Poll<std::io::Result<()>> {
        match self.get_mut() {
            Self::Tcp(stream) => Pin::new(stream).poll_shutdown(cx),
            #[cfg(unix)]
            Self::Unix(stream) => Pin::new(stream).poll_shutdown(cx),
        }
    }

    fn poll_write_vectored(
        self: Pin<&mut Self>,
        cx: &mut TaskContext<'_>,
        bufs: &[std::io::IoSlice<'_>],
    ) -> Poll<std::io::Result<usize>> {
        match self.get_mut() {
            Self::Tcp(stream) => Pin::new(stream).poll_write_vectored(cx, bufs),
            #[cfg(unix)]
            Self::Unix(stream) => Pin::new(stream).poll_write_vectored(cx, bufs),
        }
    }

    fn is_write_vectored(&self) -> bool {
        match self {
            Self::Tcp(stream) => stream.is_write_vectored(),
            #[cfg(unix)]
            Self::Unix(stream) => stream.is_write_vectored(),
        }
    }
}

/// Open the WebSocket endpoint: a unix socket at `ws_socket` when set,
/// otherwise TCP on `port`.
pub(crate) async fn listen_ws(ws_socket: &str, port: u16) -> ResultType<WsListener> {
    if ws_socket.is_empty() {
        return Ok(WsListener::Tcp(listen_any(port).await?));
    }
    #[cfg(unix)]
    {
        Ok(WsListener::Unix(listen_unix(ws_socket).await?))
    }
    #[cfg(not(unix))]
    {
        bail!("ws-socket is only supported on unix")
    }
}

// Process-wide so concurrent unix connections never share a synthetic address.
#[cfg(unix)]
static UNIX_PEER_PORT: AtomicU32 = AtomicU32::new(0);

/// Synthetic peer address for a unix connection.
///
/// A unix peer has no IP, but both servers key per-connection maps by
/// `SocketAddr`; concurrent peers need distinct addresses or they overwrite
/// each other. `0.0.0.0` can never be a real peer source address. The u16 port
/// space bounds uniqueness to 65,535 concurrent unix connections; beyond that
/// the counter wraps and addresses repeat.
#[cfg(unix)]
fn unix_peer_addr() -> SocketAddr {
    // Always 1..=65535, including after the counter wraps.
    let port = (UNIX_PEER_PORT.fetch_add(1, Ordering::Relaxed) % u16::MAX as u32) + 1;
    SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), port as u16)
}

#[cfg(unix)]
async fn listen_unix(path: &str) -> ResultType<UnixListener> {
    use std::os::unix::fs::FileTypeExt;

    match std::fs::symlink_metadata(path) {
        Ok(metadata) => {
            if !metadata.file_type().is_socket() {
                bail!("ws-socket path exists and is not a socket: {path}");
            }
            match UnixStream::connect(path).await {
                // A live listener owns the path: never unlink it.
                Ok(_) => bail!("ws-socket is already in use: {path}"),
                Err(err) if err.kind() == std::io::ErrorKind::ConnectionRefused => {
                    std::fs::remove_file(path)
                        .with_context(|| format!("cannot remove stale ws-socket {path}"))?;
                }
                Err(err) => bail!("cannot probe ws-socket {path}: {err}"),
            }
        }
        Err(err) if err.kind() == std::io::ErrorKind::NotFound => {}
        Err(err) => bail!("cannot inspect ws-socket {path}: {err}"),
    }
    UnixListener::bind(path).with_context(|| format!("cannot bind ws-socket {path}"))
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

    #[tokio::test]
    async fn empty_ws_socket_keeps_the_tcp_listener() {
        assert!(matches!(
            listen_ws("", 0).await.unwrap(),
            WsListener::Tcp(_)
        ));
    }
}

#[cfg(all(test, unix))]
mod unix_ws_tests {
    use super::*;
    use hbb_common::{
        futures_util::{SinkExt, StreamExt},
        tokio::{self, net::UnixStream},
    };
    use tokio_tungstenite::{
        client_async,
        tungstenite::{
            handshake::server::{Request, Response},
            protocol::WebSocketConfig,
            Message,
        },
    };

    fn temp_socket(name: &str) -> std::path::PathBuf {
        std::env::temp_dir().join(format!("deskforge-ws-{name}-{}.sock", uuid::Uuid::new_v4()))
    }

    #[tokio::test]
    async fn listen_ws_unix_handles_live_stale_and_non_socket_paths() {
        let path = temp_socket("lifecycle");
        let path_str = path.to_str().unwrap();

        let first = listen_ws(path_str, 0).await.unwrap();
        assert!(matches!(&first, WsListener::Unix(_)));
        let err = listen_ws(path_str, 0)
            .await
            .err()
            .expect("a live socket must be refused");
        assert!(err.to_string().contains("already in use"), "{err}");
        drop(first);

        // Nothing listens on the leftover file now: it is stale and replaced.
        let second = listen_ws(path_str, 0).await.unwrap();
        assert!(matches!(&second, WsListener::Unix(_)));
        drop(second);
        std::fs::remove_file(&path).unwrap();

        // A non-socket file is refused and must stay untouched.
        std::fs::write(&path, b"keep me").unwrap();
        let err = listen_ws(path_str, 0)
            .await
            .err()
            .expect("a regular file must be refused");
        assert!(err.to_string().contains("not a socket"), "{err}");
        assert_eq!(std::fs::read(&path).unwrap(), b"keep me");
        std::fs::remove_file(&path).unwrap();
    }

    #[tokio::test]
    async fn unix_connections_get_distinct_peer_addresses() {
        let path = temp_socket("peers");
        let path_str = path.to_str().unwrap();
        let listener = listen_ws(path_str, 0).await.unwrap();
        let _clients = tokio::join!(UnixStream::connect(path_str), UnixStream::connect(path_str));
        let (_a, addr_a) = listener.accept().await.unwrap();
        let (_b, addr_b) = listener.accept().await.unwrap();
        for addr in [addr_a, addr_b] {
            assert_eq!(addr.ip(), IpAddr::V4(Ipv4Addr::UNSPECIFIED), "{addr}");
        }
        assert_ne!(addr_a, addr_b);
        drop(listener);
        std::fs::remove_file(&path).unwrap();
    }

    #[tokio::test]
    async fn websocket_round_trip_over_unix_socket() {
        let path = temp_socket("roundtrip");
        let path_str = path.to_str().unwrap();
        let listener = listen_ws(path_str, 0).await.unwrap();
        let client = UnixStream::connect(path_str).await.unwrap();
        let (accepted, connected) = tokio::join!(
            async {
                let (stream, _) = listener.accept().await.unwrap();
                assert!(matches!(&stream, WsStream::Unix(_)));
                accept_websocket(
                    stream,
                    |_: &Request, response: Response| Ok(response),
                    WebSocketConfig::default(),
                    5_000,
                )
                .await
            },
            client_async("ws://localhost/", client)
        );
        let mut server = accepted.unwrap();
        let (mut client, _) = connected.unwrap();
        client
            .send(Message::Binary(vec![1, 2, 3].into()))
            .await
            .unwrap();
        assert!(
            matches!(server.next().await, Some(Ok(Message::Binary(b))) if &b[..] == &[1, 2, 3][..])
        );
        server
            .send(Message::Binary(vec![4, 5].into()))
            .await
            .unwrap();
        assert!(
            matches!(client.next().await, Some(Ok(Message::Binary(b))) if &b[..] == &[4, 5][..])
        );
        drop(listener);
        std::fs::remove_file(&path).unwrap();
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

#[cfg(test)]
mod forwarded_addr_tests {
    use super::*;
    use tokio_tungstenite::tungstenite::http::{HeaderMap, HeaderName, HeaderValue};

    fn headers(pairs: &[(&str, &str)]) -> HeaderMap {
        let mut headers = HeaderMap::new();
        for (name, value) in pairs {
            // Append (not insert) so a test can model repeated header fields.
            headers.append(
                HeaderName::from_bytes(name.as_bytes()).unwrap(),
                HeaderValue::from_str(value).unwrap(),
            );
        }
        headers
    }

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    fn socket(value: &str) -> SocketAddr {
        value.parse().unwrap()
    }

    #[test]
    fn parses_proxy_lists_and_rejects_invalid_entries() {
        assert!(parse_trusted_proxies("").unwrap().is_empty());
        assert!(parse_trusted_proxies(" , ").unwrap().is_empty());
        let proxies = parse_trusted_proxies("127.0.0.1, 10.0.0.0/8,2001:db8::/32").unwrap();
        assert_eq!(proxies.len(), 3);
        assert_eq!(proxies[0], IpNetwork::from(ip("127.0.0.1")));
        assert!(proxies[1].contains(ip("10.1.2.3")));
        assert!(proxies[2].contains(ip("2001:db8::1")));
        for invalid in ["not-an-ip", "10.0.0.0/33", "0.0.0.0/0", "::/0"] {
            assert!(
                parse_trusted_proxies(invalid).is_err(),
                "accepted {invalid:?}"
            );
        }
    }

    #[test]
    fn untrusted_peer_keeps_its_address() {
        let peer = socket("198.51.100.7:4567");
        let headers = headers(&[("X-Real-IP", "203.0.113.9")]);
        assert_eq!(forwarded_client_addr(peer, &headers, &[]), peer);
        let trusted = parse_trusted_proxies("10.0.0.0/8").unwrap();
        assert_eq!(forwarded_client_addr(peer, &headers, &trusted), peer);
    }

    #[test]
    fn trusted_proxy_supplies_the_client_ip_and_keeps_the_port() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1").unwrap();
        for (header, value) in [
            ("X-Real-IP", "203.0.113.9"),
            ("X-Forwarded-For", "203.0.113.10"),
        ] {
            let headers = headers(&[(header, value)]);
            assert_eq!(
                forwarded_client_addr(peer, &headers, &trusted),
                socket(&format!("{value}:4567"))
            );
        }
        // X-Real-IP wins over X-Forwarded-For, as before the trust check.
        let headers = headers(&[
            ("X-Real-IP", "203.0.113.9"),
            ("X-Forwarded-For", "203.0.113.10"),
        ]);
        assert_eq!(
            forwarded_client_addr(peer, &headers, &trusted),
            socket("203.0.113.9:4567")
        );
    }

    #[test]
    fn trusted_proxy_matches_cidr_and_mapped_peer() {
        let trusted = parse_trusted_proxies("192.0.2.0/24").unwrap();
        let headers = headers(&[("X-Real-IP", "203.0.113.9")]);
        let peer = socket("192.0.2.55:1000");
        assert_eq!(
            forwarded_client_addr(peer, &headers, &trusted),
            socket("203.0.113.9:1000")
        );
        // An IPv4-mapped IPv6 peer is the same proxy as its IPv4 form.
        let mapped = socket("[::ffff:192.0.2.55]:1000");
        assert_eq!(
            forwarded_client_addr(mapped, &headers, &trusted),
            socket("203.0.113.9:1000")
        );
        let outside = socket("192.0.3.55:1000");
        assert_eq!(forwarded_client_addr(outside, &headers, &trusted), outside);
    }

    #[test]
    fn mapped_proxy_entries_match_both_peer_forms() {
        let headers = headers(&[("X-Real-IP", "203.0.113.9")]);
        for entry in ["::ffff:192.0.2.55", "::ffff:192.0.2.0/120"] {
            let trusted = parse_trusted_proxies(entry).unwrap();
            for peer in ["192.0.2.55:1000", "[::ffff:192.0.2.55]:1000"] {
                assert_eq!(
                    forwarded_client_addr(socket(peer), &headers, &trusted),
                    socket("203.0.113.9:1000"),
                    "{entry} must trust {peer}"
                );
            }
            let outside = socket("192.0.3.55:1000");
            assert_eq!(
                forwarded_client_addr(outside, &headers, &trusted),
                outside,
                "{entry} must not trust {outside}"
            );
        }
        // The documented plain-IPv4 direction keeps matching mapped peers.
        let trusted = parse_trusted_proxies("192.0.2.55").unwrap();
        assert_eq!(
            forwarded_client_addr(socket("[::ffff:192.0.2.55]:1000"), &headers, &trusted),
            socket("203.0.113.9:1000")
        );
    }

    #[test]
    fn forwarded_chain_ignores_a_client_supplied_prefix() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1").unwrap();
        let headers = headers(&[("X-Forwarded-For", "1.2.3.4, 203.0.113.9")]);
        assert_eq!(
            forwarded_client_addr(peer, &headers, &trusted),
            socket("203.0.113.9:4567")
        );
    }

    #[test]
    fn forwarded_chain_skips_trusted_proxy_hops() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1, 10.0.0.0/8").unwrap();
        // The rightmost entries are the proxies closest to us, including the
        // direct peer itself; the client is the first address left of them.
        let headers = headers(&[(
            "X-Forwarded-For",
            "1.2.3.4, 203.0.113.9, 10.0.0.5, 10.0.0.6, 127.0.0.1",
        )]);
        assert_eq!(
            forwarded_client_addr(peer, &headers, &trusted),
            socket("203.0.113.9:4567")
        );
    }

    #[test]
    fn forwarded_chain_skips_mapped_trusted_proxies() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1, 10.0.0.0/8").unwrap();
        let headers = headers(&[("X-Forwarded-For", "203.0.113.9, ::ffff:10.0.0.5")]);
        assert_eq!(
            forwarded_client_addr(peer, &headers, &trusted),
            socket("203.0.113.9:4567")
        );
    }

    #[test]
    fn forwarded_chain_ignores_malformed_entries() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1").unwrap();
        for value in [
            "1.2.3.4, garbage, 203.0.113.9, not-an-ip",
            ",1.2.3.4,,203.0.113.9,,",
        ] {
            let headers = headers(&[("X-Forwarded-For", value)]);
            assert_eq!(
                forwarded_client_addr(peer, &headers, &trusted),
                socket("203.0.113.9:4567"),
                "{value:?}"
            );
        }
    }

    #[test]
    fn forwarded_chain_without_trusted_proxies_is_ignored() {
        let peer = socket("127.0.0.1:4567");
        let headers = headers(&[("X-Forwarded-For", "1.2.3.4, 203.0.113.9")]);
        assert_eq!(forwarded_client_addr(peer, &headers, &[]), peer);
    }

    #[test]
    fn all_trusted_forwarded_chain_keeps_the_peer() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1, 10.0.0.0/8").unwrap();
        let headers = headers(&[("X-Forwarded-For", "10.0.0.5, 10.0.0.6, 127.0.0.1")]);
        assert_eq!(forwarded_client_addr(peer, &headers, &trusted), peer);
    }

    #[test]
    fn later_forwarded_fields_override_earlier_ones() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1, 10.0.0.0/8").unwrap();
        // Each proxy hop appends its own field; the newest field is rightmost.
        let newest_field = headers(&[
            ("X-Forwarded-For", "198.51.100.1"),
            ("X-Forwarded-For", "198.51.100.2, 203.0.113.9"),
        ]);
        assert_eq!(
            forwarded_client_addr(peer, &newest_field, &trusted),
            socket("203.0.113.9:4567")
        );
        // A later field holding only trusted hops falls back to the earlier one.
        let trusted_only_field = headers(&[
            ("X-Forwarded-For", "198.51.100.1"),
            ("X-Forwarded-For", "10.0.0.9"),
        ]);
        assert_eq!(
            forwarded_client_addr(peer, &trusted_only_field, &trusted),
            socket("198.51.100.1:4567")
        );
    }

    #[test]
    fn malformed_forwarded_values_keep_the_peer_address() {
        let peer = socket("127.0.0.1:4567");
        let trusted = parse_trusted_proxies("127.0.0.1").unwrap();
        for value in ["", "not-an-ip", "203.0.113.9, 10.0.0.1"] {
            let headers = headers(&[("X-Real-IP", value)]);
            assert_eq!(
                forwarded_client_addr(peer, &headers, &trusted),
                peer,
                "{value:?}"
            );
        }
        assert_eq!(
            forwarded_client_addr(peer, &HeaderMap::new(), &trusted),
            peer
        );
        // A malformed X-Real-IP does not fall through to X-Forwarded-For.
        let headers = headers(&[
            ("X-Real-IP", "not-an-ip"),
            ("X-Forwarded-For", "203.0.113.9"),
        ]);
        assert_eq!(forwarded_client_addr(peer, &headers, &trusted), peer);
    }
}

#[cfg(test)]
mod console_reply_tests {
    use super::*;
    use hbb_common::tokio;

    #[tokio::test]
    async fn console_reply_write_times_out_for_stalled_client() {
        // The reader never reads, so the reply fills the duplex buffer and the
        // write stalls until the console deadline drops it.
        let (stream, _reader) = tokio::io::duplex(64);
        let started = tokio::time::Instant::now();
        let err = tokio::time::timeout(
            CONSOLE_WRITE_STALL_TIMEOUT * 3,
            write_console_reply(stream, &vec![0u8; 1 << 20]),
        )
        .await
        .expect("console reply write did not return within three stall timeouts")
        .unwrap_err();
        assert_eq!(err.kind(), std::io::ErrorKind::TimedOut);
        assert!(started.elapsed() >= CONSOLE_WRITE_STALL_TIMEOUT);
    }
}

#[cfg(test)]
mod setting_tests {
    use super::*;

    #[test]
    fn positive_usize_or_default_keeps_only_positive_values() {
        assert_eq!(positive_usize_or_default("X", None, 7), 7);
        assert_eq!(positive_usize_or_default("X", Some(" 3 ".into()), 7), 3);
        for invalid in ["0", "-1", "1.5", "abc", ""] {
            assert_eq!(
                positive_usize_or_default("X", Some(invalid.into()), 7),
                7,
                "{invalid:?}"
            );
        }
    }
}
