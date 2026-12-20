//! Optional Prometheus text-format metrics and an HTTP health endpoint.
//!
//! HBBS and HBBR are separate processes, so every value is a process-local
//! atomic and each process exports only its own service families. Each
//! exporter is disabled unless its service port (`HBBS_METRICS_PORT` or
//! `HBBR_METRICS_PORT`) is set. Rendering reads atomics only: the HTTP handler
//! never waits on the async locks used by the server hot paths.

use hbb_common::{
    anyhow::{anyhow, Context, Result},
    bail, log,
    tokio::{
        self,
        io::{AsyncReadExt, AsyncWriteExt},
        net::{TcpListener, TcpStream},
        time::{timeout, Duration},
    },
};
use std::{
    fmt::Write as _,
    net::{IpAddr, Ipv4Addr, SocketAddr},
    sync::{
        atomic::{AtomicU64, Ordering},
        OnceLock,
    },
    time::Instant,
};

/// Prometheus text exposition content type.
const METRICS_CONTENT_TYPE: &str = "text/plain; version=0.0.4; charset=utf-8";
const PLAIN_CONTENT_TYPE: &str = "text/plain; charset=utf-8";
/// A request head is a few hundred bytes; never buffer more than this.
const MAX_REQUEST_LEN: usize = 1024;
/// Bound a client that opens a connection and never finishes its request.
const REQUEST_TIMEOUT: Duration = Duration::from_secs(5);

/// Monotonic counter rendered as a Prometheus counter family.
pub struct Counter(AtomicU64);

impl Counter {
    pub const fn new() -> Self {
        Self(AtomicU64::new(0))
    }

    pub fn inc(&self) {
        self.0.fetch_add(1, Ordering::Relaxed);
    }

    pub fn get(&self) -> u64 {
        self.0.load(Ordering::Relaxed)
    }
}

impl Default for Counter {
    fn default() -> Self {
        Self::new()
    }
}

/// Up-down value rendered as a Prometheus gauge family.
pub struct Gauge(AtomicU64);

impl Gauge {
    pub const fn new() -> Self {
        Self(AtomicU64::new(0))
    }

    pub fn set(&self, value: u64) {
        self.0.store(value, Ordering::Relaxed);
    }

    pub fn get(&self) -> u64 {
        self.0.load(Ordering::Relaxed)
    }

    /// Count one more active item.
    pub fn inc(&self) {
        self.0.fetch_add(1, Ordering::Relaxed);
    }

    /// Count one less active item, saturating at zero.
    pub fn dec(&self) {
        let _ = self
            .0
            .fetch_update(Ordering::Relaxed, Ordering::Relaxed, |value| {
                Some(value.saturating_sub(1))
            });
    }

    /// Count one more active item until the returned guard is dropped.
    #[must_use = "the guard decrements the gauge on drop"]
    pub fn guard(&self) -> GaugeGuard<'_> {
        self.0.fetch_add(1, Ordering::Relaxed);
        GaugeGuard(self)
    }
}

impl Default for Gauge {
    fn default() -> Self {
        Self::new()
    }
}

/// Decrements its gauge on drop, including when a task ends early.
pub struct GaugeGuard<'a>(&'a Gauge);

impl Drop for GaugeGuard<'_> {
    fn drop(&mut self) {
        self.0.dec();
    }
}

pub struct HbbsMetrics {
    pub connections_total: Counter,
    pub active_connections: Gauge,
    pub registrations_total: Counter,
    pub rejections_total: Counter,
    pub queue_depth: Gauge,
    pub registration_slots_available: Gauge,
}

impl HbbsMetrics {
    const fn new() -> Self {
        Self {
            connections_total: Counter::new(),
            active_connections: Gauge::new(),
            registrations_total: Counter::new(),
            rejections_total: Counter::new(),
            queue_depth: Gauge::new(),
            registration_slots_available: Gauge::new(),
        }
    }
}

pub struct HbbrMetrics {
    pub connections_total: Counter,
    pub active_sessions: Gauge,
    pub relay_sessions_total: Counter,
    pub waiting_peers: Gauge,
    pub rejections_total: Counter,
    pub handshake_slots_available: Gauge,
}

impl HbbrMetrics {
    const fn new() -> Self {
        Self {
            connections_total: Counter::new(),
            active_sessions: Gauge::new(),
            relay_sessions_total: Counter::new(),
            waiting_peers: Gauge::new(),
            rejections_total: Counter::new(),
            handshake_slots_available: Gauge::new(),
        }
    }
}

/// One set of process-local metrics; production uses the [`METRICS`] static.
pub struct Metrics {
    started: OnceLock<Instant>,
    pub hbbs: HbbsMetrics,
    pub hbbr: HbbrMetrics,
}

impl Metrics {
    pub const fn new() -> Self {
        Self {
            started: OnceLock::new(),
            hbbs: HbbsMetrics::new(),
            hbbr: HbbrMetrics::new(),
        }
    }

    pub fn uptime_seconds(&self) -> u64 {
        self.started.get_or_init(Instant::now).elapsed().as_secs()
    }

    /// Render one service's families in Prometheus text exposition format.
    pub fn render(&self, service: Service) -> String {
        let mut out = String::new();
        match service {
            Service::Hbbs => {
                let m = &self.hbbs;
                write_family(
                    &mut out,
                    "deskforge_hbbs_uptime_seconds",
                    "Seconds since the ID/rendezvous server started.",
                    Kind::Gauge,
                    self.uptime_seconds(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbs_connections_total",
                    "Control TCP and WebSocket connections accepted.",
                    Kind::Counter,
                    m.connections_total.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbs_active_connections",
                    "Control connections currently open.",
                    Kind::Gauge,
                    m.active_connections.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbs_registrations_total",
                    "Peer registrations answered successfully.",
                    Kind::Counter,
                    m.registrations_total.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbs_rejections_total",
                    "Peer registration requests rejected.",
                    Kind::Counter,
                    m.rejections_total.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbs_queue_depth",
                    "Messages waiting in the server response queue.",
                    Kind::Gauge,
                    m.queue_depth.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbs_registration_slots_available",
                    "Registration workers that can start without queueing.",
                    Kind::Gauge,
                    m.registration_slots_available.get(),
                );
            }
            Service::Hbbr => {
                let m = &self.hbbr;
                write_family(
                    &mut out,
                    "deskforge_hbbr_uptime_seconds",
                    "Seconds since the relay server started.",
                    Kind::Gauge,
                    self.uptime_seconds(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbr_connections_total",
                    "Relay TCP and WebSocket connections accepted.",
                    Kind::Counter,
                    m.connections_total.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbr_active_sessions",
                    "Relay sessions currently forwarding data.",
                    Kind::Gauge,
                    m.active_sessions.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbr_relay_sessions_total",
                    "Relay sessions established.",
                    Kind::Counter,
                    m.relay_sessions_total.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbr_waiting_peers",
                    "Relay peers waiting for a partner.",
                    Kind::Gauge,
                    m.waiting_peers.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbr_rejections_total",
                    "Relay connections or session requests refused.",
                    Kind::Counter,
                    m.rejections_total.get(),
                );
                write_family(
                    &mut out,
                    "deskforge_hbbr_handshake_slots_available",
                    "Relay handshakes that can start without queueing.",
                    Kind::Gauge,
                    m.handshake_slots_available.get(),
                );
            }
        }
        out
    }
}

impl Default for Metrics {
    fn default() -> Self {
        Self::new()
    }
}

pub static METRICS: Metrics = Metrics::new();

/// Native service whose families a metrics endpoint exports.
// Each binary constructs only its own variant; the other is compiled in for
// the shared HTTP and rendering code.
#[allow(dead_code)]
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Service {
    Hbbs,
    Hbbr,
}

#[derive(Clone, Copy)]
enum Kind {
    Counter,
    Gauge,
}

impl Kind {
    fn as_str(self) -> &'static str {
        match self {
            Kind::Counter => "counter",
            Kind::Gauge => "gauge",
        }
    }
}

fn write_family(out: &mut String, name: &str, help: &str, kind: Kind, value: u64) {
    let _ = writeln!(out, "# HELP {name} {help}");
    let _ = writeln!(out, "# TYPE {name} {}", kind.as_str());
    let _ = writeln!(out, "{name} {value}");
}

/// Resolved metrics listener settings.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct MetricsConfig {
    pub port: u16,
    pub addr: IpAddr,
}

impl MetricsConfig {
    /// Resolve one native service's metrics port and the shared bind address.
    ///
    /// `port_setting` is the documented name of that service's port setting
    /// (`HBBS_METRICS_PORT` or `HBBR_METRICS_PORT`) and is used in errors. An
    /// empty port disables the exporter; any other value must be valid or
    /// startup fails instead of silently falling back to a default.
    pub fn parse(port_setting: &str, port: &str, addr: &str) -> Result<Option<Self>> {
        let port = port.trim();
        if port.is_empty() {
            return Ok(None);
        }
        let port: u16 = port
            .parse()
            .map_err(|_| anyhow!("{port_setting} must be an integer in 1..=65535, got {port:?}"))?;
        if port == 0 {
            bail!("{port_setting} must be in 1..=65535, got 0");
        }
        let addr = addr.trim();
        let addr = if addr.is_empty() {
            IpAddr::V4(Ipv4Addr::UNSPECIFIED)
        } else {
            addr.parse()
                .map_err(|_| anyhow!("METRICS_ADDR must be an IP address, got {addr:?}"))?
        };
        Ok(Some(Self { port, addr }))
    }
}

/// Bind the metrics endpoint and serve it in the background.
///
/// The listener is bound before this returns, so an occupied port or invalid
/// address aborts native startup instead of leaving a half-serving process.
pub async fn start(service: Service, config: MetricsConfig) -> Result<()> {
    METRICS.started.get_or_init(Instant::now);
    let addr = SocketAddr::new(config.addr, config.port);
    let listener = TcpListener::bind(addr)
        .await
        .with_context(|| format!("cannot bind the metrics endpoint on {addr}"))?;
    log::info!(
        "Metrics listening on http://{}/metrics",
        listener.local_addr()?
    );
    tokio::spawn(accept_loop(listener, service));
    Ok(())
}

async fn accept_loop(listener: TcpListener, service: Service) {
    loop {
        match listener.accept().await {
            Ok((stream, _addr)) => {
                tokio::spawn(handle_http(stream, service));
            }
            Err(err) => {
                log::warn!("Metrics accept failed: {}", err);
                tokio::time::sleep(Duration::from_millis(100)).await;
            }
        }
    }
}

async fn handle_http(mut stream: TcpStream, service: Service) {
    let mut request = [0u8; MAX_REQUEST_LEN];
    let Ok(Ok(len)) = timeout(REQUEST_TIMEOUT, read_request(&mut stream, &mut request)).await
    else {
        return;
    };
    let response = respond(&request[..len], service);
    let _ = stream.write_all(response.as_bytes()).await;
    let _ = stream.shutdown().await;
}

/// Read until the end of the request head, the buffer is full, or the peer
/// stops sending.
async fn read_request(stream: &mut TcpStream, buffer: &mut [u8]) -> std::io::Result<usize> {
    let mut len = 0;
    loop {
        if len == buffer.len() {
            return Ok(len);
        }
        let n = stream.read(&mut buffer[len..]).await?;
        if n == 0 {
            return Ok(len);
        }
        len += n;
        if buffer[..len].windows(4).any(|window| window == b"\r\n\r\n") {
            return Ok(len);
        }
    }
}

fn respond(request: &[u8], service: Service) -> String {
    let request = String::from_utf8_lossy(request);
    let line = request.lines().next().unwrap_or_default();
    let mut parts = line.split_whitespace();
    let method = parts.next().unwrap_or_default();
    let target = parts.next().unwrap_or_default();
    let path = target.split('?').next().unwrap_or_default();
    if method != "GET" {
        return http_response(
            "405 Method Not Allowed",
            PLAIN_CONTENT_TYPE,
            "method not allowed\n",
            Some("GET"),
        );
    }
    match path {
        "/health" => http_response("200 OK", PLAIN_CONTENT_TYPE, "ok\n", None),
        "/metrics" => http_response(
            "200 OK",
            METRICS_CONTENT_TYPE,
            &METRICS.render(service),
            None,
        ),
        _ => http_response("404 Not Found", PLAIN_CONTENT_TYPE, "not found\n", None),
    }
}

fn http_response(status: &str, content_type: &str, body: &str, allow: Option<&str>) -> String {
    let mut out = format!(
        "HTTP/1.1 {status}\r\nContent-Type: {content_type}\r\nContent-Length: {}\r\nConnection: close\r\n",
        body.len()
    );
    if let Some(allow) = allow {
        let _ = write!(out, "Allow: {allow}\r\n");
    }
    out.push_str("\r\n");
    out.push_str(body);
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    struct Family {
        name: String,
        help: String,
        kind: String,
        values: Vec<f64>,
    }

    fn is_metric_name(name: &str) -> bool {
        !name.is_empty()
            && name
                .chars()
                .next()
                .is_some_and(|c| c.is_ascii_alphabetic() || c == '_' || c == ':')
            && name
                .chars()
                .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == ':')
    }

    /// Minimal Prometheus text-format parser: enforces one HELP, one TYPE and
    /// one numeric sample per family, in that order, with no other comments.
    fn parse_exposition(text: &str) -> Vec<Family> {
        let mut families: Vec<Family> = Vec::new();
        for line in text.lines() {
            if line.is_empty() {
                continue;
            }
            if let Some(rest) = line.strip_prefix("# HELP ") {
                let (name, help) = rest.split_once(' ').expect("HELP needs a name and text");
                assert!(is_metric_name(name), "invalid metric name {name}");
                assert!(!help.contains('\\'), "HELP text must be escaped: {help}");
                assert!(
                    !families.iter().any(|family| family.name == name),
                    "duplicate family {name}"
                );
                families.push(Family {
                    name: name.to_owned(),
                    help: help.to_owned(),
                    kind: String::new(),
                    values: Vec::new(),
                });
            } else if let Some(rest) = line.strip_prefix("# TYPE ") {
                let (name, kind) = rest.split_once(' ').expect("TYPE needs a name and kind");
                let family = families.last_mut().expect("TYPE must follow its HELP");
                assert_eq!(family.name, name, "TYPE must directly follow its HELP");
                assert!(matches!(kind, "counter" | "gauge"), "unknown type {kind}");
                family.kind = kind.to_owned();
            } else if line.starts_with('#') {
                panic!("unexpected comment line: {line}");
            } else {
                let (name, value) = line.split_once(' ').expect("sample needs a value");
                assert!(is_metric_name(name), "invalid metric name {name}");
                let value: f64 = value.parse().expect("sample value must be numeric");
                assert!(value.is_finite() && value >= 0.0, "invalid value {value}");
                let family = families.last_mut().expect("sample must follow its family");
                assert_eq!(
                    family.name, name,
                    "sample must belong to the current family"
                );
                assert!(!family.kind.is_empty(), "sample must follow its TYPE");
                family.values.push(value);
            }
        }
        for family in &families {
            assert!(!family.help.is_empty(), "{} has no HELP text", family.name);
            assert_eq!(
                family.values.len(),
                1,
                "{} must have exactly one sample",
                family.name
            );
            if family.kind == "counter" {
                assert!(
                    family.name.ends_with("_total"),
                    "counter {} must end with _total",
                    family.name
                );
            } else {
                assert!(
                    !family.name.ends_with("_total"),
                    "gauge {} must not end with _total",
                    family.name
                );
            }
        }
        families
    }

    fn names(families: Vec<Family>) -> Vec<String> {
        families.into_iter().map(|family| family.name).collect()
    }

    fn value(families: &[Family], name: &str) -> f64 {
        families
            .iter()
            .find(|family| family.name == name)
            .unwrap_or_else(|| panic!("missing family {name}"))
            .values[0]
    }

    #[test]
    fn exposition_is_well_formed_and_complete() {
        let metrics = Metrics::new();
        assert_eq!(
            names(parse_exposition(&metrics.render(Service::Hbbs))),
            [
                "deskforge_hbbs_uptime_seconds",
                "deskforge_hbbs_connections_total",
                "deskforge_hbbs_active_connections",
                "deskforge_hbbs_registrations_total",
                "deskforge_hbbs_rejections_total",
                "deskforge_hbbs_queue_depth",
                "deskforge_hbbs_registration_slots_available",
            ]
        );
        assert_eq!(
            names(parse_exposition(&metrics.render(Service::Hbbr))),
            [
                "deskforge_hbbr_uptime_seconds",
                "deskforge_hbbr_connections_total",
                "deskforge_hbbr_active_sessions",
                "deskforge_hbbr_relay_sessions_total",
                "deskforge_hbbr_waiting_peers",
                "deskforge_hbbr_rejections_total",
                "deskforge_hbbr_handshake_slots_available",
            ]
        );
    }

    #[test]
    fn counters_and_gauges_follow_instrumentation() {
        let metrics = Metrics::new();
        metrics.hbbs.connections_total.inc();
        metrics.hbbs.connections_total.inc();
        let first = metrics.hbbs.active_connections.guard();
        {
            let second = metrics.hbbs.active_connections.guard();
            assert_eq!(metrics.hbbs.active_connections.get(), 2);
            drop(second);
        }
        assert_eq!(metrics.hbbs.active_connections.get(), 1);
        drop(first);
        assert_eq!(metrics.hbbs.active_connections.get(), 0);
        metrics.hbbs.queue_depth.set(7);
        metrics.hbbr.waiting_peers.set(3);
        // A gauge never underflows, even when a report is unbalanced.
        metrics.hbbr.active_sessions.dec();
        assert_eq!(metrics.hbbr.active_sessions.get(), 0);

        let hbbs = parse_exposition(&metrics.render(Service::Hbbs));
        assert_eq!(value(&hbbs, "deskforge_hbbs_connections_total"), 2.0);
        assert_eq!(value(&hbbs, "deskforge_hbbs_active_connections"), 0.0);
        assert_eq!(value(&hbbs, "deskforge_hbbs_queue_depth"), 7.0);
        let hbbr = parse_exposition(&metrics.render(Service::Hbbr));
        assert_eq!(value(&hbbr, "deskforge_hbbr_waiting_peers"), 3.0);
    }

    #[test]
    fn metrics_config_is_off_unless_a_port_is_set() {
        assert_eq!(
            MetricsConfig::parse("HBBS_METRICS_PORT", "", "").unwrap(),
            None
        );
        assert_eq!(
            MetricsConfig::parse("HBBR_METRICS_PORT", "  ", "127.0.0.1").unwrap(),
            None
        );
    }

    #[test]
    fn metrics_config_parses_valid_values() {
        assert_eq!(
            MetricsConfig::parse("HBBS_METRICS_PORT", "9100", "").unwrap(),
            Some(MetricsConfig {
                port: 9100,
                addr: IpAddr::V4(Ipv4Addr::UNSPECIFIED),
            })
        );
        assert_eq!(
            MetricsConfig::parse("HBBR_METRICS_PORT", " 9100 ", " 127.0.0.1 ").unwrap(),
            Some(MetricsConfig {
                port: 9100,
                addr: "127.0.0.1".parse().unwrap(),
            })
        );
        assert_eq!(
            MetricsConfig::parse("HBBR_METRICS_PORT", "65535", "::1").unwrap(),
            Some(MetricsConfig {
                port: 65535,
                addr: "::1".parse().unwrap(),
            })
        );
    }

    #[test]
    fn metrics_config_rejects_invalid_explicit_values() {
        for (setting, port, addr, expected) in [
            ("HBBS_METRICS_PORT", "0", "", "HBBS_METRICS_PORT"),
            ("HBBS_METRICS_PORT", "65536", "", "HBBS_METRICS_PORT"),
            ("HBBS_METRICS_PORT", "-1", "", "HBBS_METRICS_PORT"),
            ("HBBR_METRICS_PORT", "abc", "", "HBBR_METRICS_PORT"),
            ("HBBR_METRICS_PORT", "9100", "not-an-ip", "METRICS_ADDR"),
            ("HBBS_METRICS_PORT", "9100", "300.1.1.1", "METRICS_ADDR"),
        ] {
            let err = MetricsConfig::parse(setting, port, addr)
                .unwrap_err()
                .to_string();
            assert!(
                err.contains(expected),
                "unclear error for {setting}/{port:?}/{addr:?}: {err}"
            );
            for other in ["HBBS_METRICS_PORT", "HBBR_METRICS_PORT"] {
                if other != expected {
                    assert!(
                        !err.contains(other),
                        "error for {setting} names {other}: {err}"
                    );
                }
            }
        }
    }

    async fn send(addr: SocketAddr, request: &str) -> String {
        let mut stream = TcpStream::connect(addr).await.unwrap();
        stream.write_all(request.as_bytes()).await.unwrap();
        let mut response = Vec::new();
        timeout(Duration::from_secs(5), stream.read_to_end(&mut response))
            .await
            .unwrap()
            .unwrap();
        String::from_utf8(response).unwrap()
    }

    fn split_response(response: &str) -> (&str, Vec<(&str, &str)>, &str) {
        let (head, body) = response
            .split_once("\r\n\r\n")
            .unwrap_or_else(|| panic!("complete response: {response:?}"));
        let mut lines = head.split("\r\n");
        let status = lines.next().unwrap();
        let headers = lines
            .map(|line| line.split_once(": ").expect("header line"))
            .collect();
        (status, headers, body)
    }

    fn header<'a>(headers: &[(&'a str, &'a str)], name: &str) -> Option<&'a str> {
        headers
            .iter()
            .find(|(key, _)| *key == name)
            .map(|(_, value)| *value)
    }

    #[tokio::test]
    async fn http_endpoints_serve_health_metrics_and_errors() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        tokio::spawn(accept_loop(listener, Service::Hbbs));
        for (request, status, content_type, body_prefix) in [
            (
                "GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n",
                "HTTP/1.1 200 OK",
                PLAIN_CONTENT_TYPE,
                "ok\n",
            ),
            (
                "GET /metrics HTTP/1.1\r\nHost: localhost\r\n\r\n",
                "HTTP/1.1 200 OK",
                METRICS_CONTENT_TYPE,
                "# HELP deskforge_hbbs_uptime_seconds",
            ),
            (
                "GET /metrics?window=1 HTTP/1.1\r\nHost: localhost\r\n\r\n",
                "HTTP/1.1 200 OK",
                METRICS_CONTENT_TYPE,
                "# HELP ",
            ),
            (
                "GET /nope HTTP/1.1\r\nHost: localhost\r\n\r\n",
                "HTTP/1.1 404 Not Found",
                PLAIN_CONTENT_TYPE,
                "not found\n",
            ),
            (
                "POST /metrics HTTP/1.1\r\nHost: localhost\r\n\r\n",
                "HTTP/1.1 405 Method Not Allowed",
                PLAIN_CONTENT_TYPE,
                "method not allowed\n",
            ),
        ] {
            let response = send(addr, request).await;
            let (status_line, headers, body) = split_response(&response);
            assert_eq!(status_line, status, "request {request:?}");
            assert_eq!(
                header(&headers, "Content-Type"),
                Some(content_type),
                "request {request:?}"
            );
            assert_eq!(header(&headers, "Connection"), Some("close"));
            let content_length: usize =
                header(&headers, "Content-Length").unwrap().parse().unwrap();
            assert_eq!(content_length, body.len(), "exact Content-Length");
            assert!(
                body.starts_with(body_prefix),
                "body {body:?} must start with {body_prefix:?}"
            );
        }
    }
}
