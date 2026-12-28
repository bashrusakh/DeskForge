//! Load/capacity harness for DeskForge's protective admission limits.
//!
//! Opt-in: ignored by default and additionally gated on `DESKFORGE_LOAD_TEST=1`,
//! so the ordinary `cargo test` stays fast. Run it with:
//!
//! ```text
//! DESKFORGE_LOAD_TEST=1 cargo test --test load_limits -- --ignored --nocapture
//! ```
//!
//! It spawns the real `hbbs` and `hbbr` binaries in temporary working
//! directories (each server gets its own directory: hbbs writes its SQLite
//! database there), drives them over real sockets, and samples
//! `/proc/<pid>/status` (VmRSS and the VmHWM high-water mark),
//! `/proc/<pid>/fd`, `/proc/<pid>/stat` and the database file while the limits
//! are reached. Child environments are cleared and rebuilt, so a caller's
//! `DB_URL`, bandwidth or limit variables cannot skew a run. Results are
//! machine-specific; the criteria below are safety bounds, not hardware
//! promises.
//!
//! Both servers run with an empty key (`-k ""`): no key exchange and no relay
//! licence-key check, so the numbers exclude cryptographic cost and a
//! synthetic client can speak plain framed protobuf. HBBS additionally runs
//! with `REQUIRE_KX_V1=N` for the same reason.
//!
//! Observability follows the v2 control plane: the `metrics` command's JSON
//! (aggregate counters), the `limits` command's text (live admission gauges
//! and per-IP entries) and, where only the Prometheus exporter carries a
//! value, its HTTP `/metrics` endpoint. Relay pairs require the HBBS-issued
//! grant, so the harness pushes one over the loopback relay command port
//! exactly like HBBS does. Registration and relay admission ask the Go API
//! over its internal command channel; the scenarios that need one run a small
//! policy double instead of the real API.
//!
//! These are debug builds, the ones `cargo test` produced: CPU time and p95
//! latency are pessimistic compared with a release deployment. A release run
//! is a follow-up; the memory and descriptor figures are far less
//! build-sensitive.
//!
//! Linux only: all measurements come from `/proc` and clock ticks.

// The file uses Linux-only libc items and /proc, so gate the whole test crate
// rather than checking at runtime: on another target it compiles to nothing.
#![cfg(target_os = "linux")]

use hbb_common::{
    bytes::Bytes,
    bytes_codec::BytesCodec,
    futures_util::{SinkExt, StreamExt},
    protobuf::Message as _,
    rendezvous_proto::{
        register_pk_response, rendezvous_message::Union, RegisterPeer, RegisterPk,
        RendezvousMessage, RequestRelay,
    },
    serde_json::{self, Value},
    tokio::{
        self,
        io::{AsyncReadExt, AsyncWriteExt},
        net::{TcpSocket, TcpStream},
        sync::mpsc,
        task::JoinHandle,
        time::{sleep, timeout, Duration},
    },
    tokio_util::codec::Framed,
};
use std::{
    fs,
    net::{IpAddr, Ipv4Addr, SocketAddr},
    path::{Path, PathBuf},
    process::{Child, Command, Stdio},
    sync::atomic::{AtomicU64, Ordering},
    time::{Duration as StdDuration, Instant as StdInstant},
};
use tokio_tungstenite::{connect_async, tungstenite::Message, MaybeTlsStream, WebSocketStream};

type Ws = WebSocketStream<MaybeTlsStream<TcpStream>>;
type FramedTcp = Framed<TcpStream, BytesCodec>;

// ---------------------------------------------------------------------------
// Criteria, pinned before the first measurement.
//
// These are safety bounds for this class of machine. They are deliberately
// generous: they are meant to catch leaks and gross regressions, not to
// promise exact hardware numbers. Every threshold below has a stated reason,
// and the per-scenario checks only use these constants.
// ---------------------------------------------------------------------------

/// Permanent descriptors of a server process: listeners, UDP socket, epoll /
/// eventfd, log file, SQLite pool and stdio. 8 covers those plus a transient
/// accept backlog entry. A leaked descriptor per held connection would exceed
/// it by the cap size used by every scenario (8 or more).
const FD_SLACK: isize = 8;

/// Peak RSS may rise this much while a scenario holds its load. A few hundred
/// sockets plus task stacks and relay buffers are a few MiB; 64 MiB is far
/// above that and still bounds a runaway buffer.
const RSS_PEAK_SLACK_KIB: u64 = 64 * 1024;

/// Additional peak allowance per held connection: read/write buffers, codec
/// state and task stack. A 2048-connection relay run measured about 45 MiB
/// above baseline (~22 KiB per connection); 64 KiB is headroom, not a target.
const RSS_PEAK_PER_CONNECTION_KIB: u64 = 64;

/// After the load is closed, RSS may stay this much above baseline. glibc
/// arenas do not return every freed page to the OS, and the SQLite page cache
/// is retained. The per-cycle bound below is what actually catches a leak
/// that this one-off slack could mask.
const RSS_RETURN_SLACK_KIB: u64 = 16 * 1024;

/// Additional retained allowance per closed connection: allocator arenas keep
/// freed buffers. At the shipped caps the servers retained about 14 KiB per
/// closed connection; 32 KiB is roughly 2x headroom.
const RSS_RETURN_PER_CONNECTION_KIB: u64 = 32;

/// Post-close RSS may not grow this much between repeated identical cycles
/// after the first (warm-up) one. A real per-cycle leak accumulates past it.
const RSS_CYCLE_GROWTH_KIB: u64 = 8 * 1024;

/// Additional between-cycle allowance per connection: allocator arenas and
/// fragmentation retain freed per-connection buffers, and that scales with the
/// volume a cycle allocates. At the shipped caps post-cycle RSS grew about
/// 7 KiB per connection between cycles with default glibc arenas (about 2 KiB
/// with a single arena), so 16 KiB leaves headroom while a live per-connection
/// leak of tens of KiB still accumulates past it. This is a retention-aware
/// bound, not proof of leak-freedom.
const RSS_CYCLE_GROWTH_PER_CONNECTION_KIB: u64 = 16;

/// A registered peer deliberately stays in the in-memory peer cache (bounded
/// by HBBS_MAX_PEERS_IN_MEMORY), so RSS after a registration flood is not
/// expected to return to baseline. 64 KiB per accepted peer is far above a
/// real entry (id, uuid, pk, map and RwLock overhead); the return slack above
/// covers the SQLite page cache.
const RSS_PER_ACCEPTED_PEER_KIB: u64 = 64;

/// CPU time one scenario's load phase may consume in the server process.
/// Hundreds of sockets and a few MiB of payload cost well under a second;
/// 10 s is a generous ceiling that still catches a spin or a busy retry loop.
const CPU_LOAD_MAX_MS: u64 = 10_000;

/// p95 of a clean connect+register round trip while the load holds. On
/// loopback this is sub-millisecond to a few milliseconds; 500 ms tolerates a
/// heavily loaded shared machine while still failing on an unbounded wait or a
/// lock convoy.
const P95_LATENCY_MS: f64 = 500.0;

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

#[derive(Clone)]
struct Config {
    pending_cap: usize,
    active_cap: usize,
    hbbs_conn_cap: usize,
    reg_ips: usize,
    reg_attempts_per_ip: usize,
    latency_samples: usize,
    cycles: usize,
    keep: bool,
}

impl Config {
    fn from_env() -> Self {
        Self {
            pending_cap: env_usize("DESKFORGE_LOAD_PENDING_CAP", 8),
            active_cap: env_usize("DESKFORGE_LOAD_ACTIVE_CAP", 8),
            hbbs_conn_cap: env_usize("DESKFORGE_LOAD_HBBS_CONN_CAP", 16),
            reg_ips: env_usize("DESKFORGE_LOAD_REG_IPS", 8),
            reg_attempts_per_ip: env_usize("DESKFORGE_LOAD_REG_ATTEMPTS_PER_IP", 40),
            latency_samples: env_usize("DESKFORGE_LOAD_LATENCY_SAMPLES", 100),
            cycles: env_usize("DESKFORGE_LOAD_CYCLES", 3),
            keep: std::env::var("DESKFORGE_LOAD_KEEP").as_deref() == Ok("1"),
        }
    }
}

fn env_usize(name: &str, default: usize) -> usize {
    std::env::var(name)
        .ok()
        .and_then(|raw| raw.trim().parse().ok())
        .filter(|value| *value > 0)
        .unwrap_or(default)
}

fn run_tag() -> String {
    static SEQ: AtomicU64 = AtomicU64::new(0);
    format!(
        "{}-{}",
        std::process::id(),
        SEQ.fetch_add(1, Ordering::Relaxed)
    )
}

// ---------------------------------------------------------------------------
// /proc sampling
// ---------------------------------------------------------------------------

#[derive(Clone, Copy, Debug)]
struct ProcSample {
    rss_kib: u64,
    /// Kernel-maintained RSS high-water mark (VmHWM): the true peak since the
    /// process started, not a maximum of point samples.
    hwm_kib: u64,
    fds: usize,
    cpu_ticks: u64,
}

impl ProcSample {
    fn peak(self, other: ProcSample) -> ProcSample {
        ProcSample {
            rss_kib: self.rss_kib.max(other.rss_kib),
            hwm_kib: self.hwm_kib.max(other.hwm_kib),
            fds: self.fds.max(other.fds),
            cpu_ticks: self.cpu_ticks.max(other.cpu_ticks),
        }
    }
}

fn clock_ticks() -> u64 {
    // SAFETY: sysconf has no memory-safety preconditions.
    let hz = unsafe { hbb_common::libc::sysconf(hbb_common::libc::_SC_CLK_TCK) };
    if hz > 0 {
        hz as u64
    } else {
        100
    }
}

fn cpu_ms(before: ProcSample, after: ProcSample) -> u64 {
    after
        .cpu_ticks
        .saturating_sub(before.cpu_ticks)
        .saturating_mul(1000)
        / clock_ticks()
}

fn status_kib(status: &str, field: &str) -> u64 {
    status
        .lines()
        .find_map(|line| {
            line.strip_prefix(field)
                .and_then(|value| value.trim().trim_end_matches("kB").trim().parse().ok())
        })
        .unwrap_or(0)
}

fn proc_sample(pid: u32) -> ProcSample {
    let status = fs::read_to_string(format!("/proc/{pid}/status")).unwrap_or_default();
    let rss_kib = status_kib(&status, "VmRSS:");
    let hwm_kib = status_kib(&status, "VmHWM:");
    let fds = fs::read_dir(format!("/proc/{pid}/fd"))
        .map(|entries| entries.count())
        .unwrap_or(0);
    let cpu_ticks = fs::read_to_string(format!("/proc/{pid}/stat"))
        .ok()
        .and_then(|stat| {
            let rest = stat.rsplit_once(')').map(|(_, rest)| rest).unwrap_or("");
            let fields: Vec<&str> = rest.split_whitespace().collect();
            // Fields after the comm: state is field 3, so utime (14) is index
            // 11 and stime (15) is index 12.
            let utime: u64 = fields.get(11).and_then(|v| v.parse().ok()).unwrap_or(0);
            let stime: u64 = fields.get(12).and_then(|v| v.parse().ok()).unwrap_or(0);
            Some(utime + stime)
        })
        .unwrap_or(0);
    ProcSample {
        rss_kib,
        hwm_kib,
        fds,
        cpu_ticks,
    }
}

const DB_FILES: &[&str] = &["db_v2.sqlite3", "db_v2.sqlite3-wal", "db_v2.sqlite3-shm"];

fn db_size(dir: &Path) -> u64 {
    DB_FILES
        .iter()
        .filter_map(|name| fs::metadata(dir.join(name)).ok())
        .map(|meta| meta.len())
        .sum()
}

// ---------------------------------------------------------------------------
// Child servers
// ---------------------------------------------------------------------------

#[derive(Clone, Copy, PartialEq, Eq)]
enum Role {
    Relay,
    Rendezvous,
}

impl Role {
    fn name(self) -> &'static str {
        match self {
            Role::Relay => "hbbr",
            Role::Rendezvous => "hbbs",
        }
    }

    fn exe(self) -> &'static str {
        match self {
            Role::Relay => env!("CARGO_BIN_EXE_hbbr"),
            Role::Rendezvous => env!("CARGO_BIN_EXE_hbbs"),
        }
    }

    /// TCP ports the process binds, relative to the base port. hbbs also
    /// owns the NAT/admin port (base - 1) and the WebSocket port (base + 2).
    fn offsets(self) -> &'static [i32] {
        match self {
            Role::Relay => &[0, 2],
            Role::Rendezvous => &[-1, 0, 2],
        }
    }
}

struct Server {
    role: Role,
    child: Child,
    log_path: PathBuf,
    port: u16,
}

impl Server {
    async fn start(role: Role, dir: PathBuf, envs: &[(&str, String)]) -> Server {
        Self::start_with(role, dir, envs, &[]).await
    }

    /// [`Server::start`] with extra command-line arguments after the common
    /// `-p`/`-k` ones.
    async fn start_with(
        role: Role,
        dir: PathBuf,
        envs: &[(&str, String)],
        args: &[&str],
    ) -> Server {
        fs::create_dir_all(&dir).expect("create server directory");
        let port = pick_port(role.offsets(), role == Role::Rendezvous)
            .expect("a free port range for the server");
        let log_path = dir.join("server.log");
        let log = fs::File::create(&log_path).expect("create server log");
        let log_err = log.try_clone().expect("clone log handle");
        let mut command = Command::new(role.exe());
        command
            // A fresh environment: the caller's DB_URL, bandwidth settings or
            // admission-limit variables must not skew a run.
            .env_clear()
            .env("HOME", &dir)
            .env("PATH", std::env::var_os("PATH").unwrap_or_default())
            .arg("-p")
            .arg(port.to_string())
            // Empty key: no secure handshake, so synthetic clients can speak
            // plain framed protobuf, and hbbr skips the licence key check.
            .arg("-k")
            .arg("")
            .current_dir(&dir)
            .stdin(Stdio::null())
            .stdout(Stdio::from(log))
            .stderr(Stdio::from(log_err));
        for arg in args {
            command.arg(arg);
        }
        if role == Role::Rendezvous {
            // Do not run hbbs's internal self-test loop.
            command.env("TEST_HBBS", "no");
            // The harness speaks plain framed protobuf, which key exchange v1
            // would wrap; it also runs without a signing key, which v1
            // requires at startup.
            command.env("REQUIRE_KX_V1", "N");
        }
        for (name, value) in envs {
            command.env(name, value);
        }
        let child = command.spawn().expect("spawn server binary");
        let mut server = Server {
            role,
            child,
            log_path,
            port,
        };
        server.wait_ready().await;
        server
    }

    async fn wait_ready(&mut self) {
        let deadline = StdInstant::now() + StdDuration::from_secs(30);
        loop {
            if TcpStream::connect(("127.0.0.1", self.port)).await.is_ok() {
                return;
            }
            if let Ok(Some(status)) = self.child.try_wait() {
                panic!(
                    "{} exited during startup ({status}); log: {}",
                    self.role.name(),
                    self.log_path.display()
                );
            }
            if StdInstant::now() > deadline {
                panic!(
                    "{} did not listen on 127.0.0.1:{} within 30s; log: {}",
                    self.role.name(),
                    self.port,
                    self.log_path.display()
                );
            }
            sleep(Duration::from_millis(50)).await;
        }
    }

    fn pid(&self) -> u32 {
        self.child.id()
    }

    fn ws_port(&self) -> u16 {
        self.port + 2
    }

    fn admin_port(&self) -> u16 {
        match self.role {
            Role::Relay => self.port,
            Role::Rendezvous => self.port - 1,
        }
    }
}

impl Drop for Server {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// The kernel's ephemeral port range, where client sockets are assigned.
fn ephemeral_port_range() -> (u16, u16) {
    fs::read_to_string("/proc/sys/net/ipv4/ip_local_port_range")
        .ok()
        .and_then(|raw| {
            let mut parts = raw.split_whitespace();
            Some((parts.next()?.parse().ok()?, parts.next()?.parse().ok()?))
        })
        .unwrap_or((32768, 60999))
}

/// Find a base port whose whole offset range is free. Candidates stay below
/// the kernel's ephemeral range: a server port inside it can be stolen by a
/// client socket between this check and the server's own bind. All candidate
/// sockets are bound at the same time before being released, so the range is
/// checked as a unit; a concurrent process can still steal it, which the
/// readiness check then reports.
fn pick_port(offsets: &[i32], need_udp: bool) -> Option<u16> {
    let (ephemeral_low, _) = ephemeral_port_range();
    let max_base = ephemeral_low as i32 - 8;
    let min_base = 1024 + 8;
    let seed = (std::process::id() as i32).wrapping_mul(2_654_435_761u32 as i32);
    for attempt in 0..100 {
        let base = if max_base > min_base {
            let span = max_base - min_base;
            min_base + seed.wrapping_add(attempt as i32 * 7919).rem_euclid(span)
        } else {
            min_base + attempt as i32
        };
        if offsets.iter().any(|offset| base + offset < 1024) {
            continue;
        }
        let mut guards = Vec::new();
        let mut ok = true;
        for offset in offsets {
            match std::net::TcpListener::bind(("127.0.0.1", (base + offset) as u16)) {
                Ok(listener) => guards.push(listener),
                Err(_) => {
                    ok = false;
                    break;
                }
            }
        }
        if ok && need_udp {
            ok = std::net::UdpSocket::bind(("127.0.0.1", base as u16)).is_ok();
        }
        if ok {
            drop(guards);
            return Some(base as u16);
        }
    }
    None
}

// ---------------------------------------------------------------------------
// Admin CLI (loopback only, exempt from admission)
// ---------------------------------------------------------------------------

async fn admin_cmd(port: u16, command: &str) -> String {
    let mut stream = TcpStream::connect(("127.0.0.1", port))
        .await
        .unwrap_or_else(|err| panic!("admin connect to 127.0.0.1:{port}: {err}"));
    stream
        .write_all(command.as_bytes())
        .await
        .expect("admin write");
    let mut out = Vec::new();
    let _ = timeout(Duration::from_secs(5), stream.read_to_end(&mut out)).await;
    String::from_utf8_lossy(&out).into_owned()
}

/// Park a relay leg: HBBR pairs only with a live HBBS-issued grant, and the
/// harness plays HBBS by pushing one over the loopback command port.
async fn push_relay_grant(port: u16, uuid: &str) {
    let response = admin_cmd(
        port,
        &format!("relay-grant {uuid} 00000000000000000000000000000000 1"),
    )
    .await;
    assert_eq!(response.trim(), "OK", "relay-grant {uuid}: {response:?}");
}

async fn metrics(port: u16) -> Value {
    let raw = admin_cmd(port, "metrics").await;
    let line = raw.trim().lines().next().unwrap_or("");
    serde_json::from_str(line)
        .unwrap_or_else(|err| panic!("admin metrics is not one JSON line ({err}): {raw:?}"))
}

async fn wait_metric(
    port: u16,
    what: &str,
    within: StdDuration,
    pred: impl Fn(&Value) -> bool,
) -> Value {
    let deadline = StdInstant::now() + within;
    loop {
        let value = metrics(port).await;
        if pred(&value) {
            return value;
        }
        if StdInstant::now() > deadline {
            panic!("timed out waiting for {what}; last metrics: {value}");
        }
        sleep(Duration::from_millis(25)).await;
    }
}

async fn wait_metric_or_false(
    port: u16,
    within: StdDuration,
    pred: impl Fn(&Value) -> bool,
) -> bool {
    let deadline = StdInstant::now() + within;
    loop {
        if pred(&metrics(port).await) {
            return true;
        }
        if StdInstant::now() > deadline {
            return false;
        }
        sleep(Duration::from_millis(25)).await;
    }
}

fn counter(value: &Value, field: &str) -> u64 {
    value[field]
        .as_u64()
        .unwrap_or_else(|| panic!("metrics field {field} missing or not a number: {value}"))
}

/// One `current/limit` gauge from the `limits` text, e.g. `pending pairs`.
fn gauge(text: &str, name: &str) -> Option<(u64, u64)> {
    let prefix = format!("{name}: ");
    text.lines().find_map(|line| {
        let rest = line.strip_prefix(&prefix)?;
        let (current, limit) = rest.split_once('/')?;
        Some((current.trim().parse().ok()?, limit.trim().parse().ok()?))
    })
}

/// The admission per-IP entries printed by `limits` after `per-ip limit:`.
/// Each is `  <ip>: <count>`; the following sections are not indented the same
/// way (or are not bare numbers), so the block ends at the first such line.
fn admission_per_ip(text: &str) -> Vec<(String, u64)> {
    let mut entries = Vec::new();
    let mut in_block = false;
    for line in text.lines() {
        if line.starts_with("per-ip limit:") {
            in_block = true;
            continue;
        }
        if !in_block {
            continue;
        }
        let Some(rest) = line.strip_prefix("  ") else {
            break;
        };
        if let Some((ip, count)) = rest.split_once(": ") {
            if let Ok(count) = count.parse::<u64>() {
                entries.push((ip.to_owned(), count));
            }
        }
    }
    entries
}

fn per_ip_connections(text: &str) -> u64 {
    admission_per_ip(text).iter().map(|(_, count)| count).sum()
}

async fn wait_limits(
    port: u16,
    what: &str,
    within: StdDuration,
    pred: impl Fn(&str) -> bool,
) -> String {
    wait_limits_every(port, what, within, Duration::from_millis(25), pred).await
}

async fn wait_limits_or_false(port: u16, within: StdDuration, pred: impl Fn(&str) -> bool) -> bool {
    let deadline = StdInstant::now() + within;
    loop {
        if pred(&admin_cmd(port, "limits").await) {
            return true;
        }
        if StdInstant::now() > deadline {
            return false;
        }
        sleep(Duration::from_millis(25)).await;
    }
}

async fn wait_limits_every(
    port: u16,
    what: &str,
    within: StdDuration,
    every: Duration,
    pred: impl Fn(&str) -> bool,
) -> String {
    let deadline = StdInstant::now() + within;
    loop {
        let text = admin_cmd(port, "limits").await;
        if pred(&text) {
            return text;
        }
        if StdInstant::now() > deadline {
            panic!("timed out waiting for {what}; last limits: {text}");
        }
        sleep(every).await;
    }
}

/// One free loopback port for the Prometheus exporter. The listener is
/// released immediately; the server binds it when it starts.
fn free_tcp_port() -> u16 {
    let listener = std::net::TcpListener::bind(("127.0.0.1", 0)).expect("bind ephemeral port");
    listener.local_addr().expect("ephemeral address").port()
}

/// GET `/metrics` from a native server's Prometheus exporter.
async fn http_metrics(port: u16) -> Option<String> {
    let mut stream = TcpStream::connect(("127.0.0.1", port)).await.ok()?;
    stream
        .write_all(b"GET /metrics HTTP/1.1\r\nHost: localhost\r\n\r\n")
        .await
        .ok()?;
    let mut response = Vec::new();
    timeout(Duration::from_secs(5), stream.read_to_end(&mut response))
        .await
        .ok()?
        .ok()?;
    String::from_utf8(response).ok()
}

fn metric_value(text: &str, name: &str) -> Option<u64> {
    text.lines().find_map(|line| {
        let (candidate, value) = line.split_once(' ')?;
        if candidate == name {
            value.trim().parse().ok()
        } else {
            None
        }
    })
}

/// Read one exported metric, retrying while the exporter finishes binding.
async fn http_metric(port: u16, name: &str) -> u64 {
    let deadline = StdInstant::now() + StdDuration::from_secs(10);
    loop {
        if let Some(text) = http_metrics(port).await {
            if let Some(value) = metric_value(&text, name) {
                return value;
            }
        }
        assert!(
            StdInstant::now() < deadline,
            "metric {name} not served on 127.0.0.1:{port} within 10s"
        );
        sleep(Duration::from_millis(25)).await;
    }
}

// ---------------------------------------------------------------------------
// Protocol clients
// ---------------------------------------------------------------------------

fn request_relay_bytes(uuid: &str) -> Vec<u8> {
    let mut relay = RequestRelay::new();
    relay.uuid = uuid.to_owned();
    let mut message = RendezvousMessage::new();
    message.set_request_relay(relay);
    message.write_to_bytes().expect("encode RequestRelay")
}

async fn ws_connect(port: u16) -> Ws {
    let (ws, _) = timeout(
        Duration::from_secs(10),
        connect_async(format!("ws://127.0.0.1:{port}")),
    )
    .await
    .expect("WebSocket handshake timed out")
    .expect("WebSocket handshake");
    ws
}

async fn ws_send(ws: &mut Ws, bytes: Vec<u8>) {
    ws.send(Message::Binary(bytes.into()))
        .await
        .expect("ws send");
}

async fn ws_recv_binary(ws: &mut Ws, within: StdDuration) -> Option<Vec<u8>> {
    match timeout(within, ws.next()).await {
        Ok(Some(Ok(Message::Binary(bytes)))) => Some(bytes.to_vec()),
        _ => None,
    }
}

/// Send `messages` payloads from `sender` while receiving them on `receiver`,
/// and report the elapsed receive time and the bytes actually delivered.
/// Sending and receiving run concurrently, so neither socket's buffer can
/// deadlock the measurement.
async fn measure_relay(
    mut sender: Ws,
    mut receiver: Ws,
    payload: Vec<u8>,
    messages: usize,
) -> (StdDuration, u64) {
    let start = StdInstant::now();
    let mut sending = tokio::spawn(async move {
        for _ in 0..messages {
            ws_send(&mut sender, payload.clone()).await;
        }
    });
    let mut received = 0u64;
    for _ in 0..messages {
        match ws_recv_binary(&mut receiver, StdDuration::from_secs(30)).await {
            Some(data) => received += data.len() as u64,
            None => break,
        }
    }
    let elapsed = start.elapsed();
    // A peer that stops reading fills the socket buffer and blocks the
    // sender: bound the join (same window as one receive) so the harness
    // cannot hang, and abort the task instead of leaving it parked.
    match timeout(StdDuration::from_secs(30), &mut sending).await {
        Ok(_) => {}
        Err(_) => sending.abort(),
    }
    (elapsed, received)
}

/// Received bit/s of one [`measure_relay`] result.
fn relay_rate((elapsed, received): (StdDuration, u64)) -> f64 {
    received as f64 * 8.0 / elapsed.as_secs_f64().max(f64::MIN_POSITIVE)
}

/// True when the peer closed (cleanly, by a Close frame, or by reset) within
/// the window. A timeout or an unexpected data message is false.
async fn ws_wait_closed(ws: &mut Ws, within: StdDuration) -> bool {
    match timeout(within, ws.next()).await {
        Ok(None) => true,
        Ok(Some(Err(_))) => true,
        Ok(Some(Ok(Message::Close(_)))) => true,
        Ok(Some(Ok(_))) => false,
        Err(_) => false,
    }
}

/// Count half-pairs the server closed, probing every half until the count is
/// stable and at least `expected`, or the deadline passes. A half that is
/// still open simply times out its short probe; no data flows on half-pairs,
/// so cancelling the read is safe.
async fn wait_closed_count(halves: &mut [Ws], expected: usize, within: StdDuration) -> usize {
    let deadline = StdInstant::now() + within;
    let mut closed = vec![false; halves.len()];
    loop {
        let before = closed.iter().filter(|closed| **closed).count();
        for (index, ws) in halves.iter_mut().enumerate() {
            if !closed[index] && ws_wait_closed(ws, StdDuration::from_millis(50)).await {
                closed[index] = true;
            }
        }
        let count = closed.iter().filter(|closed| **closed).count();
        // A full pass with no new closure after reaching the expected count
        // means no further half is about to close.
        if count >= expected && count == before {
            return count;
        }
        if StdInstant::now() > deadline {
            return count;
        }
        sleep(Duration::from_millis(25)).await;
    }
}

fn framed_tcp(stream: TcpStream) -> FramedTcp {
    Framed::new(stream, BytesCodec::new())
}

/// Register one id on an open connection. `None` means the connection was
/// closed or refused before a RegisterPkResponse arrived.
async fn register_pk(framed: &mut FramedTcp, id: &str) -> Option<register_pk_response::Result> {
    let mut registration = RegisterPk::new();
    registration.id = id.to_owned();
    registration.uuid = Bytes::from(format!("uuid-{}-{}", std::process::id(), id).into_bytes());
    registration.pk = Bytes::from(vec![7u8; 32]);
    let mut message = RendezvousMessage::new();
    message.set_register_pk(registration);
    framed
        .send(Bytes::from(
            message.write_to_bytes().expect("encode RegisterPk"),
        ))
        .await
        .ok()?;
    let frame = match timeout(Duration::from_secs(5), framed.next()).await {
        Ok(Some(Ok(frame))) => frame,
        _ => return None,
    };
    let response = RendezvousMessage::parse_from_bytes(&frame).ok()?;
    match response.union {
        Some(Union::RegisterPkResponse(response)) => response.result.enum_value().ok(),
        _ => None,
    }
}

/// One registration over its own short-lived connection from `source`, the
/// way a real client registers. Returns the server's result, or `None` when
/// the connection was refused or closed before a response.
async fn register_once(
    source: SocketAddr,
    port: u16,
    id: &str,
) -> Option<register_pk_response::Result> {
    let socket = TcpSocket::new_v4().ok()?;
    socket.bind(source).ok()?;
    let stream = socket
        .connect(SocketAddr::from(([127, 0, 0, 1], port)))
        .await
        .ok()?;
    let mut framed = framed_tcp(stream);
    register_pk(&mut framed, id).await
}

/// One clean connect + RegisterPeer round trip. Returns the round-trip time
/// when hbbs answered with a RegisterPeerResponse.
async fn probe_register_peer(port: u16, id: &str) -> Option<StdDuration> {
    let start = StdInstant::now();
    let stream = TcpStream::connect(("127.0.0.1", port)).await.ok()?;
    let mut framed = framed_tcp(stream);
    let mut registration = RegisterPeer::new();
    registration.id = id.to_owned();
    let mut message = RendezvousMessage::new();
    message.set_register_peer(registration);
    framed
        .send(Bytes::from(message.write_to_bytes().ok()?))
        .await
        .ok()?;
    let frame = match timeout(Duration::from_secs(5), framed.next()).await {
        Ok(Some(Ok(frame))) => frame,
        _ => return None,
    };
    let response = RendezvousMessage::parse_from_bytes(&frame).ok()?;
    match response.union {
        Some(Union::RegisterPeerResponse(_)) => Some(start.elapsed()),
        _ => None,
    }
}

/// A loopback HBBR command port that records grant lines and answers `OK`.
///
/// Each connection is read on its own task: HBBS also probes reachability with
/// bare connections that send nothing and close immediately.
async fn record_hbbr_command_port() -> (u16, mpsc::UnboundedReceiver<String>) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind command port");
    let port = listener.local_addr().unwrap().port();
    let (tx, rx) = mpsc::unbounded_channel();
    tokio::spawn(async move {
        loop {
            let Ok((mut stream, _)) = listener.accept().await else {
                break;
            };
            let tx = tx.clone();
            tokio::spawn(async move {
                let mut buf = [0u8; 1024];
                let Ok(n) = stream.read(&mut buf).await else {
                    return;
                };
                if n == 0 {
                    return;
                }
                let _ = tx.send(String::from_utf8_lossy(&buf[..n]).trim_end().to_owned());
                let _ = stream.write_all(b"OK").await;
            });
        }
    });
    (port, rx)
}

/// A local API internal-command double for the loopback policy channel:
/// answers admission with a Pro relay context of `channels`, any peer-policy
/// query as unmanaged and any deployment as allowed. HBBS fails closed when
/// the channel is unavailable, so scenarios that register peers or admit a
/// relay need it even though they are not testing the Go API.
async fn fake_policy_api(channels: Option<u32>) -> (u16, JoinHandle<()>) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .expect("bind policy api");
    let port = listener.local_addr().unwrap().port();
    let admission = channels
        .map(|channels| {
            format!(
                "{{\"allow\":true,\"reason\":\"unassigned_any\",\"class\":\"pro\",\"scope\":\"license:load\",\"channels\":{channels}}}"
            )
        })
        .unwrap_or_else(|| "{\"allow\":false}".to_owned());
    let handle = tokio::spawn(async move {
        loop {
            let Ok((mut stream, _)) = listener.accept().await else {
                break;
            };
            let admission = admission.clone();
            tokio::spawn(async move {
                let mut request = Vec::new();
                let mut buf = [0u8; 512];
                loop {
                    match stream.read(&mut buf).await {
                        Ok(0) | Err(_) => break,
                        Ok(n) => request.extend_from_slice(&buf[..n]),
                    }
                }
                let request = String::from_utf8_lossy(&request);
                let reply = if request.starts_with("peer-policy") {
                    "{\"managed\":false}"
                } else if request.starts_with("admission") {
                    admission.as_str()
                } else if request.starts_with("deploy-consume") {
                    "{\"v\":1,\"allow\":true}"
                } else {
                    "ERROR"
                };
                let _ = stream.write_all(reply.as_bytes()).await;
            });
        }
    });
    (port, handle)
}

// ---------------------------------------------------------------------------
// Report
// ---------------------------------------------------------------------------

struct Row {
    scenario: &'static str,
    load: String,
    rss: (u64, u64, u64),
    fd: (usize, usize, usize),
    cpu_ms: u64,
    db_kib: Option<u64>,
    latency: Option<(f64, f64)>,
    relayed_bytes: u64,
}

fn mib(kib: u64) -> String {
    format!("{:.1}", kib as f64 / 1024.0)
}

fn print_criteria() {
    println!("Criteria (pinned before measurement; machine-specific safety bounds, not hardware promises):");
    println!();
    println!("| criterion | value | justification |");
    println!("| --- | --- | --- |");
    println!("| FD after a load cycle | baseline + {FD_SLACK} | Permanent server descriptors plus transient backlog; a per-connection leak exceeds it by the cap size. |");
    println!("| RSS peak while loaded | baseline + {} MiB + {RSS_PEAK_PER_CONNECTION_KIB} KiB per held connection | Live buffers per socket; 2048 relay connections measured ~45 MiB.", RSS_PEAK_SLACK_KIB / 1024);
    println!("| RSS after a load cycle | baseline + {} MiB + {RSS_RETURN_PER_CONNECTION_KIB} KiB per closed connection | Allocator retention; the per-cycle bound catches accumulating leaks.", RSS_RETURN_SLACK_KIB / 1024);
    println!("| RSS growth between identical cycles | {} MiB + {RSS_CYCLE_GROWTH_PER_CONNECTION_KIB} KiB per connection, from the second cycle | The first cycle is allocator warm-up; arena retention scales with allocated volume while a live leak keeps accumulating. |", RSS_CYCLE_GROWTH_KIB / 1024);
    println!("| RSS after registration flood | baseline + 16 MiB + {RSS_PER_ACCEPTED_PEER_KIB} KiB per accepted peer | Registered peers stay cached by design; each entry is far below 64 KiB. |");
    println!("| Server CPU, admission-bound scenarios (1, 3, 4) and the hbbs probe path | {CPU_LOAD_MAX_MS} ms | Well under a second expected; catches spins and busy retries. Relay-traffic CPU is reported, not asserted: it is proportional to the payload the harness asks the relay to carry. |");
    println!("| p95 clean round trip under load | {P95_LATENCY_MS} ms | Loopback is sub-ms to a few ms; tolerates a loaded shared machine. |");
    println!();
}

fn print_report(rows: &[Row], failures: &[String]) {
    println!();
    println!("## Load harness results");
    println!();
    println!("| # | scenario | load | RSS MiB base/peak/after | FD base/peak/after | CPU ms | DB KiB | p50/p95 ms | relayed bytes |");
    println!("| --- | --- | --- | --- | --- | --- | --- | --- | --- |");
    for (index, row) in rows.iter().enumerate() {
        println!(
            "| {} | {} | {} | {}/{}/{} | {}/{}/{} | {} | {} | {} | {} |",
            index + 1,
            row.scenario,
            row.load,
            mib(row.rss.0),
            mib(row.rss.1),
            mib(row.rss.2),
            row.fd.0,
            row.fd.1,
            row.fd.2,
            row.cpu_ms,
            row.db_kib
                .map(|kib| kib.to_string())
                .unwrap_or_else(|| "-".to_owned()),
            row.latency
                .map(|(p50, p95)| format!("{p50:.2}/{p95:.2}"))
                .unwrap_or_else(|| "-".to_owned()),
            row.relayed_bytes,
        );
    }
    println!();
    if failures.is_empty() {
        println!("All pinned criteria passed.");
    } else {
        println!("Failed criteria ({}):", failures.len());
        for failure in failures {
            println!("- {failure}");
        }
    }
}

fn check_fd_return(failures: &mut Vec<String>, label: &str, base: ProcSample, sample: ProcSample) {
    if sample.fds as isize > base.fds as isize + FD_SLACK {
        failures.push(format!(
            "{label}: FD did not return to baseline: base {}, after {} (slack {FD_SLACK})",
            base.fds, sample.fds
        ));
    }
}

fn check_rss_return(
    failures: &mut Vec<String>,
    label: &str,
    base: ProcSample,
    sample: ProcSample,
    closed_connections: usize,
) {
    let allowed = RSS_RETURN_SLACK_KIB + closed_connections as u64 * RSS_RETURN_PER_CONNECTION_KIB;
    if sample.rss_kib > base.rss_kib + allowed {
        failures.push(format!(
            "{label}: RSS did not return to baseline: base {} KiB, after {} KiB (allowed +{allowed} KiB for {closed_connections} closed connections)",
            base.rss_kib, sample.rss_kib
        ));
    }
}

fn check_rss_peak(
    failures: &mut Vec<String>,
    label: &str,
    base: ProcSample,
    peak: ProcSample,
    held_connections: usize,
) {
    let allowed = RSS_PEAK_SLACK_KIB + held_connections as u64 * RSS_PEAK_PER_CONNECTION_KIB;
    if peak.hwm_kib > base.rss_kib + allowed {
        failures.push(format!(
            "{label}: peak RSS (VmHWM) {} KiB exceeds baseline {} KiB + {allowed} KiB for {held_connections} held connections",
            peak.hwm_kib, base.rss_kib
        ));
    }
}

fn check_rss_cycle_growth(
    failures: &mut Vec<String>,
    label: &str,
    previous: ProcSample,
    sample: ProcSample,
    connections: usize,
) {
    let allowed = RSS_CYCLE_GROWTH_KIB + connections as u64 * RSS_CYCLE_GROWTH_PER_CONNECTION_KIB;
    if sample.rss_kib > previous.rss_kib + allowed {
        failures.push(format!(
            "{label}: RSS grew {} KiB between cycles (bound {allowed} KiB for {connections} connections)",
            sample.rss_kib.saturating_sub(previous.rss_kib)
        ));
    }
}

/// Wait for a server's descriptors to return to their baseline after a load.
/// The last connection tasks release their sinks after the admission gauges
/// reach zero, so an immediate sample can measure that bounded unwind instead
/// of a leak. A process that never returns still fails the pinned criterion.
async fn settled(pid: u32, base: ProcSample, within: StdDuration) -> ProcSample {
    let deadline = StdInstant::now() + within;
    loop {
        let sample = proc_sample(pid);
        if sample.fds as isize <= base.fds as isize + FD_SLACK || StdInstant::now() > deadline {
            return sample;
        }
        sleep(Duration::from_millis(100)).await;
    }
}

fn check_cpu(failures: &mut Vec<String>, label: &str, base: ProcSample, after: ProcSample) {
    let used = cpu_ms(base, after);
    if used > CPU_LOAD_MAX_MS {
        failures.push(format!(
            "{label}: server CPU {used} ms exceeds {CPU_LOAD_MAX_MS} ms"
        ));
    }
}

// ---------------------------------------------------------------------------
// Scenarios
// ---------------------------------------------------------------------------

const PENDING_EXCESS: usize = 4;
const CONNECTION_EXCESS: usize = 8;

/// Scenario 1: hbbr pending-pair cap.
///
/// Fill the pending cap with distinct half-pairs, prove the excess halves are
/// closed, then close everything and require the counters, FDs and RSS to
/// return to baseline - three times, so a per-cycle leak cannot hide.
async fn scenario_pending_cap(cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "hbbr pending cap";
    let cap = cfg.pending_cap;
    let dir = root.join("hbbr-pending");
    let server = Server::start(
        Role::Relay,
        dir,
        &[
            ("RELAY_MAX_PENDING_PAIRS", cap.to_string()),
            (
                // A waiting half reserves both session slots of its future
                // pair, so the connection cap must cover two per half.
                "MAX_RELAY_CONNECTIONS",
                ((cap + PENDING_EXCESS) * 2 + FD_SLACK as usize).to_string(),
            ),
            (
                "RELAY_MAX_CONNECTIONS_PER_IP",
                (cap + PENDING_EXCESS + FD_SLACK as usize).to_string(),
            ),
            ("RELAY_MAX_ACTIVE_PAIRS", "16".to_owned()),
        ],
    )
    .await;
    let pid = server.pid();
    let admin = server.admin_port();
    let base = proc_sample(pid);
    let mut failures = Vec::new();
    let mut peak = base;
    let mut after = base;

    for cycle in 0..cfg.cycles {
        let mut halves = Vec::new();
        for index in 0..cap + PENDING_EXCESS {
            let mut ws = ws_connect(server.ws_port()).await;
            let uuid = format!("load-pending-{}-{}-{}", run_tag(), cycle, index);
            push_relay_grant(admin, &uuid).await;
            ws_send(&mut ws, request_relay_bytes(&uuid)).await;
            halves.push(ws);
        }
        // Wait for the cap to settle: an excess half is admitted as a
        // connection first and only then fails the pending reservation, so a
        // snapshot may legitimately show one more held connection for a
        // moment. The v2 `metrics` command carries aggregate counters only;
        // the live admission gauges are in `limits`, and per-IP entries are
        // held connections.
        wait_limits(
            admin,
            "pending halves settled at the cap",
            StdDuration::from_secs(10),
            |text| {
                gauge(text, "pending pairs") == Some((cap as u64, cap as u64))
                    && per_ip_connections(text) == cap as u64
            },
        )
        .await;
        // Which half lost the pending race is not ordered by the send loop
        // (each connection is handled in its own task), so count closures
        // across all halves instead of assuming the last ones were rejected.
        let closed =
            wait_closed_count(&mut halves, PENDING_EXCESS, StdDuration::from_secs(10)).await;
        if closed != PENDING_EXCESS {
            failures.push(format!(
                "{label}: expected exactly {PENDING_EXCESS} closed half-pairs, counted {closed}"
            ));
        }
        let limits = admin_cmd(admin, "limits").await;
        if !limits.contains(&format!("pending pairs: {cap}/{cap}")) {
            failures.push(format!(
                "{label}: admin `limits` does not report pending at the cap: {limits:?}"
            ));
        }
        peak = peak.peak(proc_sample(pid));

        drop(halves);
        // A parked half outlives its grant (GRANT_TTL, 30 s) at most; poll
        // for that expiry rather than assuming a timing.
        wait_limits_every(
            admin,
            "pending halves reclaimed after close",
            StdDuration::from_secs(50),
            Duration::from_millis(500),
            |text| {
                gauge(text, "pending pairs").map(|(current, _)| current) == Some(0)
                    && per_ip_connections(text) == 0
            },
        )
        .await;
        let sample = settled(pid, base, StdDuration::from_secs(10)).await;
        check_fd_return(&mut failures, label, base, sample);
        check_rss_return(&mut failures, label, base, sample, cap);
        println!(
            "{label}: cycle {}/{} closed: RSS {} KiB (VmHWM {} KiB), FD {}",
            cycle + 1,
            cfg.cycles,
            sample.rss_kib,
            sample.hwm_kib,
            sample.fds
        );
        if cycle > 0 {
            check_rss_cycle_growth(&mut failures, label, after, sample, cap);
        }
        after = sample;
    }

    // The v2 HBBR does not export its admission-rejection counter (its
    // Prometheus `rejections_total` does not count pending-cap rejections),
    // so the exact closed-half count above is the rejection evidence.
    if peak.fds as isize > base.fds as isize + cap as isize + FD_SLACK {
        failures.push(format!(
            "{label}: peak FD {} exceeds baseline {} + cap {cap} + slack {FD_SLACK}",
            peak.fds, base.fds
        ));
    }
    check_rss_peak(&mut failures, label, base, peak, cap);
    check_cpu(&mut failures, label, base, after);

    (
        Row {
            scenario: "1. hbbr pending cap",
            load: format!(
                "{cap} pending halves + {PENDING_EXCESS} excess, {} cycles",
                cfg.cycles
            ),
            rss: (base.rss_kib, peak.hwm_kib, after.rss_kib),
            fd: (base.fds, peak.fds, after.fds),
            cpu_ms: cpu_ms(base, after),
            db_kib: None,
            latency: None,
            relayed_bytes: 0,
        },
        failures,
    )
}

/// Scenario 2: hbbr active pairs.
///
/// Hold the active cap, relay payloads in both directions, check the aggregate
/// session/byte counters, then close and require everything back to baseline.
async fn scenario_active_pairs(cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "hbbr active pairs";
    let cap = cfg.active_cap;
    let payload: Vec<u8> = (0..16 * 1024).map(|i| (i % 251) as u8).collect();
    let messages = 4;
    let dir = root.join("hbbr-active");
    let metrics_port = free_tcp_port();
    let server = Server::start(
        Role::Relay,
        dir,
        &[
            ("RELAY_MAX_ACTIVE_PAIRS", cap.to_string()),
            ("RELAY_MAX_PENDING_PAIRS", (cap * 2 + 8).to_string()),
            ("MAX_RELAY_CONNECTIONS", (cap * 4 + 16).to_string()),
            ("RELAY_MAX_CONNECTIONS_PER_IP", (cap * 4 + 16).to_string()),
            ("HBBR_METRICS_PORT", metrics_port.to_string()),
            ("METRICS_ADDR", "127.0.0.1".to_owned()),
        ],
    )
    .await;
    let pid = server.pid();
    let admin = server.admin_port();
    let base = proc_sample(pid);
    let sessions_base = http_metric(metrics_port, "deskforge_hbbr_relay_sessions_total").await;
    let mut failures = Vec::new();
    let mut peak = base;
    let mut after = base;
    let mut sent_total = 0u64;

    for cycle in 0..cfg.cycles {
        let mut pairs = Vec::new();
        for index in 0..cap {
            let uuid = format!("load-active-{}-{}-{}", run_tag(), cycle, index);
            push_relay_grant(admin, &uuid).await;
            let mut a = ws_connect(server.ws_port()).await;
            ws_send(&mut a, request_relay_bytes(&uuid)).await;
            let mut b = ws_connect(server.ws_port()).await;
            ws_send(&mut b, request_relay_bytes(&uuid)).await;
            pairs.push((a, b));
        }
        let limits = wait_limits(
            admin,
            "all pairs active",
            StdDuration::from_secs(10),
            |text| {
                gauge(text, "active pairs") == Some((cap as u64, cap as u64))
                    && gauge(text, "pending pairs").map(|(current, _)| current) == Some(0)
            },
        )
        .await;
        if per_ip_connections(&limits) != (cap * 2) as u64 {
            failures.push(format!(
                "{label}: expected {} held connections for {cap} pairs, limits report {}",
                cap * 2,
                per_ip_connections(&limits)
            ));
        }
        if !limits.contains(&format!("active pairs: {cap}/{cap}")) {
            failures.push(format!(
                "{label}: admin `limits` does not report active at the cap: {limits:?}"
            ));
        }

        for (index, (a, b)) in pairs.iter_mut().enumerate() {
            for message in 0..messages {
                ws_send(a, payload.clone()).await;
                match ws_recv_binary(b, StdDuration::from_secs(5)).await {
                    Some(received) if received == payload => {}
                    _ => {
                        failures.push(format!(
                            "{label}: pair {index} message {message} A->B was not relayed intact"
                        ));
                        break;
                    }
                }
                ws_send(b, payload.clone()).await;
                match ws_recv_binary(a, StdDuration::from_secs(5)).await {
                    Some(received) if received == payload => {}
                    _ => {
                        failures.push(format!(
                            "{label}: pair {index} message {message} B->A was not relayed intact"
                        ));
                        break;
                    }
                }
                sent_total += 2 * payload.len() as u64;
            }
        }
        // Session counting lives in the Prometheus exporter in v2; the JSON
        // `metrics` command carries aggregate commercial counters only.
        let expected_sessions = sessions_base + (cap * (cycle + 1)) as u64;
        let sessions = http_metric(metrics_port, "deskforge_hbbr_relay_sessions_total").await;
        if sessions != expected_sessions {
            failures.push(format!(
                "{label}: relay_sessions_total {sessions} != expected {expected_sessions}"
            ));
        }
        // The v2 HBBR keeps no relay byte counter; every payload was checked
        // intact above, so the harness's own sent_total is the relayed total.
        peak = peak.peak(proc_sample(pid));

        drop(pairs);
        wait_limits(admin, "pairs closed", StdDuration::from_secs(10), |text| {
            gauge(text, "active pairs").map(|(current, _)| current) == Some(0)
                && gauge(text, "pending pairs").map(|(current, _)| current) == Some(0)
                && per_ip_connections(text) == 0
        })
        .await;
        wait_metric(admin, "usage reclaimed", StdDuration::from_secs(10), |v| {
            v["usage_entries"].as_u64() == Some(0)
        })
        .await;
        let sample = settled(pid, base, StdDuration::from_secs(10)).await;
        check_fd_return(&mut failures, label, base, sample);
        check_rss_return(&mut failures, label, base, sample, cap * 2);
        println!(
            "{label}: cycle {}/{} closed: RSS {} KiB (VmHWM {} KiB), FD {}",
            cycle + 1,
            cfg.cycles,
            sample.rss_kib,
            sample.hwm_kib,
            sample.fds
        );
        if cycle > 0 {
            check_rss_cycle_growth(&mut failures, label, after, sample, cap * 2);
        }
        after = sample;
    }

    check_rss_peak(&mut failures, label, base, peak, cap * 2);
    // CPU is reported in the table but not asserted here: it is proportional
    // to the payload the harness asks the relay to carry.

    (
        Row {
            scenario: "2. hbbr active pairs",
            load: format!(
                "{cap} pairs x {messages} x 2 x {} KiB",
                payload.len() / 1024
            ),
            rss: (base.rss_kib, peak.hwm_kib, after.rss_kib),
            fd: (base.fds, peak.fds, after.fds),
            cpu_ms: cpu_ms(base, after),
            db_kib: None,
            latency: None,
            relayed_bytes: sent_total,
        },
        failures,
    )
}

/// Scenario 6: fair share of the relay bandwidth between classes.
///
/// Four Free pairs and one Pro pair saturate a deliberately small total cap
/// while the per-pair cap is far above it, so only the pools bind. Half the
/// total is reserved for the single Pro pair, so the Free class as a whole must
/// stay at the other half even though its demand is far above it: plain equal
/// sharing among five pairs would give Free about four fifths of the total.
/// The metric assertions are exact (the applied pool values); the throughput
/// bounds are deliberately loose because rates are machine-specific: they
/// prove that Free stays within its pool (plus a tolerance) instead of taking
/// the whole total, and that Pro still receives its reservation.
async fn scenario_fair_share(_cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "hbbr fair share";
    // 1 Mbit/s total, 2 Mbit/s per pair. Reserved = min(total/2, 1 pair x 2
    // Mbit/s) = total/2, so the Free pool is the other half.
    let total: u64 = 1024 * 1024;
    let pool: u64 = total / 2;
    let free_pairs = 4;
    let server = Server::start(
        Role::Relay,
        root.join("hbbr-fair-share"),
        &[
            ("TOTAL_BANDWIDTH", "1".to_owned()),
            ("SINGLE_BANDWIDTH", "2".to_owned()),
            ("RELAY_PRO_RESERVED_SHARE", "0.5".to_owned()),
            ("RELAY_MAX_ACTIVE_PAIRS", "8".to_owned()),
            ("RELAY_MAX_PENDING_PAIRS", "16".to_owned()),
            ("MAX_RELAY_CONNECTIONS", "32".to_owned()),
            ("RELAY_MAX_CONNECTIONS_PER_IP", "32".to_owned()),
        ],
    )
    .await;
    let pid = server.pid();
    let admin = server.admin_port();
    let base = proc_sample(pid);
    let mut failures = Vec::new();

    let guid = "00000000000000000000000000000000";
    let free_uuids: Vec<String> = (0..free_pairs)
        .map(|index| format!("load-fair-free-{}-{}", run_tag(), index))
        .collect();
    let pro_uuid = format!("load-fair-pro-{}", run_tag());
    let mut lines: Vec<String> = free_uuids
        .iter()
        .map(|uuid| format!("relay-grant {uuid} {guid} 1 free user:load - -"))
        .collect();
    lines.push(format!(
        "relay-grant {pro_uuid} {guid} 1 pro license:load - -"
    ));
    for line in lines {
        let answer = admin_cmd(admin, &line).await;
        assert_eq!(answer.trim(), "OK", "{line}: {answer:?}");
    }

    // Two legs per pair: the first parks, the second completes it.
    let mut free_legs = Vec::new();
    for uuid in &free_uuids {
        let mut a = ws_connect(server.ws_port()).await;
        ws_send(&mut a, request_relay_bytes(uuid)).await;
        let mut b = ws_connect(server.ws_port()).await;
        ws_send(&mut b, request_relay_bytes(uuid)).await;
        free_legs.push((a, b));
    }
    let mut pro_a = ws_connect(server.ws_port()).await;
    ws_send(&mut pro_a, request_relay_bytes(&pro_uuid)).await;
    let mut pro_b = ws_connect(server.ws_port()).await;
    ws_send(&mut pro_b, request_relay_bytes(&pro_uuid)).await;

    // The reservation change is rate-limited, so wait for the applied value
    // instead of sleeping blindly.
    let value = wait_metric(
        admin,
        "fair share applied",
        StdDuration::from_secs(20),
        move |v| {
            v["fair_share_pairs_pro"].as_u64() == Some(1)
                && v["fair_share_pairs_free"].as_u64() == Some(free_pairs as u64)
                && v["pro_reserved_bandwidth"].as_u64() == Some(pool)
                && v["free_pool_bandwidth_limit"].as_u64() == Some(pool)
        },
    )
    .await;
    if value["total_bandwidth_limit"].as_u64() != Some(total) {
        failures.push(format!(
            "{label}: total bandwidth limit {} != {total}",
            value["total_bandwidth_limit"]
        ));
    }

    // Saturate every class at the same time. 32 KiB per pair is about 2 s for
    // one Free pair at a quarter of the pool, so the Free pairs really compete
    // for their shared pool while Pro keeps demanding its reservation.
    let payload = vec![0x5au8; 8 * 1024];
    let messages = 4;
    let expected_bytes = (messages * payload.len()) as u64;
    let mut tasks = Vec::new();
    for (a, b) in free_legs {
        tasks.push(tokio::spawn(measure_relay(a, b, payload.clone(), messages)));
    }
    tasks.push(tokio::spawn(measure_relay(
        pro_a,
        pro_b,
        payload.clone(),
        messages,
    )));
    let mut results = Vec::new();
    for task in tasks {
        results.push(task.await.expect("relay measurement task"));
    }
    let pro = results.remove(free_pairs);
    let free_bytes: u64 = results.iter().map(|result| result.1).sum();
    // Aggregate over the longest Free window: summing per-pair rates would
    // over-count pairs that finish early with a larger share.
    let free_elapsed = results
        .iter()
        .map(|result| result.0)
        .max()
        .expect("free measurements");
    let free_rate = free_bytes as f64 * 8.0 / free_elapsed.as_secs_f64().max(f64::MIN_POSITIVE);
    let pro_rate = relay_rate(pro);
    println!(
        "{label}: free aggregate {:.0} bit/s ({} B over {} pairs), pro {:.0} bit/s ({} B), pool {pool} bit/s",
        free_rate, free_bytes, free_pairs, pro_rate, pro.1
    );

    for (index, (_, received)) in results.iter().enumerate() {
        if *received < expected_bytes {
            failures.push(format!(
                "{label}: free pair {index} was starved: {received} of {expected_bytes} bytes relayed"
            ));
        }
    }
    if pro.1 < expected_bytes {
        failures.push(format!(
            "{label}: pro pair was starved: {} of {expected_bytes} bytes relayed",
            pro.1
        ));
    }
    // At least a quarter of the pool for Free in aggregate (a loaded machine
    // slows everyone), and never the whole total: with plain equal sharing
    // four of five pairs would take about 1.6x the pool, beyond the tolerance.
    let free_tolerance = 1.25;
    if free_rate < pool as f64 * 0.25 {
        failures.push(format!(
            "{label}: free aggregate throughput {free_rate:.0} bit/s is below a quarter of the {pool} bit/s pool"
        ));
    }
    if free_rate > pool as f64 * free_tolerance {
        failures.push(format!(
            "{label}: free aggregate throughput {free_rate:.0} bit/s exceeds its {pool} bit/s pool by more than {:.0}%",
            (free_tolerance - 1.0) * 100.0
        ));
    }
    // Pro must receive its reservation while Free saturates the pool: under
    // plain equal sharing it would get about a fifth of the total.
    if pro_rate < pool as f64 * 0.5 {
        failures.push(format!(
            "{label}: pro throughput {pro_rate:.0} bit/s did not receive its {pool} bit/s reservation (at least half expected)"
        ));
    }

    let after = proc_sample(pid);
    (
        Row {
            scenario: "6. hbbr fair share",
            load: format!(
                "{} pairs ({free_pairs} free+1 pro) x {messages} x {} KiB, pool {} kbit/s",
                free_pairs + 1,
                payload.len() / 1024,
                pool / 1024
            ),
            rss: (base.rss_kib, after.hwm_kib, after.rss_kib),
            fd: (base.fds, after.fds, after.fds),
            cpu_ms: cpu_ms(base, after),
            db_kib: None,
            latency: None,
            relayed_bytes: free_bytes + pro.1,
        },
        failures,
    )
}

/// Scenario 7: multi-node relay channel distribution.
///
/// Two HBBR nodes on one host - the supported topology, since grant delivery
/// is loopback-only - receive the two shares of one scope's channel cap
/// (`5 = 3 + 2`). Each node must enforce only its own share: one pair past it
/// is refused, and the aggregate accepted pairs never exceed the quota.
async fn scenario_multinode_share(_cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "hbbr multi-node share";
    let quota: u32 = 5;
    // relay_channel_share(5, i, 2): 2 + 1 for i=0, 2 for i=1.
    let shares = [3u32, 2u32];
    let guid = "00000000000000000000000000000000";
    let payload = vec![0x6bu8; 4 * 1024];
    let mut failures = Vec::new();
    let mut servers = Vec::new();
    for node in 0..shares.len() {
        servers.push(
            Server::start(
                Role::Relay,
                root.join(format!("hbbr-multinode-{node}")),
                &[
                    ("RELAY_MAX_ACTIVE_PAIRS", "8".to_owned()),
                    ("RELAY_MAX_PENDING_PAIRS", "16".to_owned()),
                    ("MAX_RELAY_CONNECTIONS", "64".to_owned()),
                    ("RELAY_MAX_CONNECTIONS_PER_IP", "64".to_owned()),
                ],
            )
            .await,
        );
    }
    let admin: Vec<u16> = servers.iter().map(Server::admin_port).collect();
    let ws_port: Vec<u16> = servers.iter().map(Server::ws_port).collect();
    let pid: Vec<u32> = servers.iter().map(Server::pid).collect();
    let base: Vec<ProcSample> = pid.iter().map(|pid| proc_sample(*pid)).collect();
    let mut pairs = Vec::new();
    let mut relayed = 0u64;
    let mut accepted = 0u64;

    for (node, share) in shares.iter().enumerate() {
        for index in 0..*share {
            let uuid = format!("load-multinode-{}-{node}-{index}", run_tag());
            let line = format!("relay-grant {uuid} {guid} 1 pro license:load {share} -");
            let answer = admin_cmd(admin[node], &line).await;
            assert_eq!(answer.trim(), "OK", "{line}: {answer:?}");
            let mut a = ws_connect(ws_port[node]).await;
            ws_send(&mut a, request_relay_bytes(&uuid)).await;
            let mut b = ws_connect(ws_port[node]).await;
            ws_send(&mut b, request_relay_bytes(&uuid)).await;
            ws_send(&mut a, payload.clone()).await;
            match ws_recv_binary(&mut b, StdDuration::from_secs(5)).await {
                Some(received) if received == payload => relayed += received.len() as u64,
                _ => failures.push(format!(
                    "{label}: node {node} pair {index} did not relay its payload"
                )),
            }
            pairs.push((a, b));
        }
        wait_limits(
            admin[node],
            "node share active",
            StdDuration::from_secs(10),
            |text| {
                gauge(text, "active pairs").map(|(current, _)| current) == Some(*share as u64)
                    && gauge(text, "pending pairs").map(|(current, _)| current) == Some(0)
            },
        )
        .await;

        // One more pair for the same scope: the node is at its share, so its
        // second leg is refused and counted. The first leg waits for its grant
        // to expire (bounded by the harness' final reclaim wait).
        let uuid = format!("load-multinode-{}-{node}-over", run_tag());
        let line = format!("relay-grant {uuid} {guid} 1 pro license:load {share} -");
        assert_eq!(admin_cmd(admin[node], &line).await.trim(), "OK");
        let mut a = ws_connect(ws_port[node]).await;
        ws_send(&mut a, request_relay_bytes(&uuid)).await;
        wait_limits(
            admin[node],
            "over-share first leg parked",
            StdDuration::from_secs(10),
            |text| gauge(text, "pending pairs").map(|(current, _)| current) == Some(1),
        )
        .await;
        let mut b = ws_connect(ws_port[node]).await;
        ws_send(&mut b, request_relay_bytes(&uuid)).await;
        if !ws_wait_closed(&mut b, StdDuration::from_secs(5)).await {
            failures.push(format!(
                "{label}: node {node} admitted a pair past its share {share}"
            ));
        }
        let value = wait_metric(
            admin[node],
            "share rejection counted",
            StdDuration::from_secs(10),
            |v| v["relay_quota_rejections"].as_u64() == Some(1),
        )
        .await;
        if value["relay_pairs_pro"].as_u64() != Some(*share as u64) {
            failures.push(format!(
                "{label}: node {node} reports {} active Pro pairs, expected its share {share}",
                value["relay_pairs_pro"]
            ));
        }
        accepted += value["relay_pairs_pro"].as_u64().unwrap_or(0);
        drop(a);
    }
    if accepted > quota as u64 {
        failures.push(format!(
            "{label}: aggregate accepted pairs {accepted} exceed the quota {quota}"
        ));
    }

    let peak: Vec<ProcSample> = pid
        .iter()
        .zip(base.iter())
        .map(|(pid, base)| base.peak(proc_sample(*pid)))
        .collect();
    drop(pairs);
    let idle = |text: &str| {
        gauge(text, "active pairs").map(|(current, _)| current) == Some(0)
            && gauge(text, "pending pairs").map(|(current, _)| current) == Some(0)
            && per_ip_connections(text) == 0
    };
    let (reclaimed_a, reclaimed_b) = tokio::join!(
        wait_limits_or_false(admin[0], StdDuration::from_secs(50), idle),
        wait_limits_or_false(admin[1], StdDuration::from_secs(50), idle),
    );
    if !reclaimed_a || !reclaimed_b {
        failures.push(format!(
            "{label}: node state did not return to idle (a: {reclaimed_a}, b: {reclaimed_b})"
        ));
    }
    let mut after: Vec<ProcSample> = Vec::with_capacity(pid.len());
    for (node, pid) in pid.iter().enumerate() {
        after.push(settled(*pid, base[node], StdDuration::from_secs(10)).await);
    }
    for (node, (base, after)) in base.iter().zip(after.iter()).enumerate() {
        check_fd_return(&mut failures, label, *base, *after);
        check_rss_return(
            &mut failures,
            label,
            *base,
            *after,
            shares[node] as usize * 2 + 2,
        );
    }

    (
        Row {
            scenario: "7. hbbr multi-node share",
            load: format!(
                "2 hbbr nodes, quota {quota} split {}/{} channels",
                shares[0], shares[1]
            ),
            rss: (
                base.iter().map(|sample| sample.rss_kib).max().unwrap_or(0),
                peak.iter().map(|sample| sample.hwm_kib).max().unwrap_or(0),
                after.iter().map(|sample| sample.rss_kib).max().unwrap_or(0),
            ),
            fd: (
                base.iter().map(|sample| sample.fds).max().unwrap_or(0),
                peak.iter().map(|sample| sample.fds).max().unwrap_or(0),
                after.iter().map(|sample| sample.fds).max().unwrap_or(0),
            ),
            cpu_ms: base
                .iter()
                .zip(after.iter())
                .map(|(base, after)| cpu_ms(*base, *after))
                .sum(),
            db_kib: None,
            latency: None,
            relayed_bytes: relayed,
        },
        failures,
    )
}

/// Scenario 8: HBBS splits the channel cap across the configured relay
/// entries.
///
/// One HBBS has two relay entries configured and a local API admission double
/// answering a Pro context with five channels. HBBR's command port is a
/// recorder here (HBBR enforcement is scenario 7); every grant is pushed to
/// that one local port, while the node identity in the grant comes from the
/// entry the selection picked. Two RequestRelay attempts rotate over both
/// entries, so the two pushed shares must be the two halves of the quota.
async fn scenario_hbbs_multinode_share(_cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "hbbs multi-node share";
    let quota: u32 = 5;
    let mut failures = Vec::new();

    // The local command port receives every grant; the relay list still has
    // two distinct nodes, and the selection's index is taken from that list.
    let (command_port, mut commands) = record_hbbr_command_port().await;
    let (second_port, _second_commands) = record_hbbr_command_port().await;
    let relays = [
        format!("127.0.0.1:{command_port}"),
        format!("127.0.0.1:{second_port}"),
    ];

    let (api_port, api) = fake_policy_api(Some(quota)).await;
    let dir = root.join("hbbs-multinode-share");
    let relay_list = relays.join(",");
    let hbbs = Server::start_with(
        Role::Rendezvous,
        dir.clone(),
        &[
            ("RUSTDESK_API_ADMIN_INTERNAL_PORT", api_port.to_string()),
            ("HBBR_PORT", command_port.to_string()),
        ],
        &["-r", &relay_list],
    )
    .await;
    let pid = hbbs.pid();
    let base = proc_sample(pid);

    // One fresh target registration, then two relay requests: the rotation
    // visits each reachable entry once while the list is stable.
    let stream = TcpStream::connect(("127.0.0.1", hbbs.port))
        .await
        .expect("connect hbbs");
    let mut client = framed_tcp(stream);
    let registered = register_pk(&mut client, "123456789").await;
    if registered != Some(register_pk_response::Result::OK) {
        failures.push(format!(
            "{label}: target registration failed: {registered:?}"
        ));
    }
    let mut sent = Vec::new();
    for attempt in 0..2 {
        let uuid = format!("load-hbbs-multinode-{attempt}-{}", run_tag());
        let mut relay = RequestRelay::new();
        relay.id = "123456789".to_owned();
        relay.uuid = uuid.clone();
        let mut message = RendezvousMessage::new();
        message.set_request_relay(relay);
        client
            .send(Bytes::from(
                message.write_to_bytes().expect("encode RequestRelay"),
            ))
            .await
            .expect("send RequestRelay");
        sent.push(uuid);
    }

    let mut granted = Vec::new();
    for _ in 0..sent.len() {
        match timeout(StdDuration::from_secs(10), commands.recv()).await {
            Ok(Some(line)) => granted.push(line),
            _ => failures.push(format!("{label}: no grant pushed to the command port")),
        }
    }
    if commands.try_recv().is_ok() {
        failures.push(format!("{label}: more grants than relay requests"));
    }
    let mut shares = Vec::new();
    let mut granted_uuids = Vec::new();
    for line in &granted {
        let fields: Vec<&str> = line.split_whitespace().collect();
        if fields.len() != 8 || fields[0] != "relay-grant" {
            failures.push(format!("{label}: unexpected grant line {line:?}"));
            continue;
        }
        let channels = fields[6].parse::<u32>().ok();
        if fields[4] != "pro" || fields[5] != "license:load" || fields[7] != "-" {
            failures.push(format!(
                "{label}: pushed {line:?}, expected a Pro license:load share"
            ));
            continue;
        }
        match channels {
            Some(channels) => shares.push(channels),
            None => failures.push(format!("{label}: pushed grant without a share: {line:?}")),
        }
        if !sent.iter().any(|uuid| uuid == fields[1]) {
            failures.push(format!("{label}: pushed an unknown uuid: {line:?}"));
        }
        granted_uuids.push(fields[1]);
    }
    shares.sort_unstable();
    // share_i = channels / nodes + (i < channels % nodes ? 1 : 0)
    let expected = [quota / 2, quota / 2 + quota % 2];
    if shares != expected {
        failures.push(format!(
            "{label}: pushed channel shares {shares:?}, expected {expected:?} for quota {quota} over 2 nodes"
        ));
    }
    if granted_uuids.len() == 2 && granted_uuids[0] == granted_uuids[1] {
        failures.push(format!("{label}: both entries were pushed the same grant"));
    }

    let after = proc_sample(pid);
    api.abort();
    (
        Row {
            scenario: "8. hbbs multi-node share",
            load: format!("1 hbbs, 2 relay entries, quota {quota} split 3/2"),
            rss: (base.rss_kib, after.hwm_kib, after.rss_kib),
            fd: (base.fds, after.fds, after.fds),
            cpu_ms: cpu_ms(base, after),
            db_kib: Some(db_size(&dir) / 1024),
            latency: None,
            relayed_bytes: 0,
        },
        failures,
    )
}

/// Scenario 3: hbbs connection cap.
///
/// Hold idle TCP connections up to the cap plus an excess; the excess must be
/// refused and the held set must stay exactly at the cap with bounded FDs/RSS.
async fn scenario_hbbs_connections(cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "hbbs connection cap";
    let cap = cfg.hbbs_conn_cap;
    let dir = root.join("hbbs-connections");
    let server = Server::start(
        Role::Rendezvous,
        dir.clone(),
        &[
            ("HBBS_MAX_CONNECTIONS", cap.to_string()),
            ("HBBS_MAX_CONNECTIONS_PER_IP", (cap * 10).to_string()),
        ],
    )
    .await;
    let pid = server.pid();
    let admin = server.admin_port();
    let base = proc_sample(pid);
    let mut failures = Vec::new();

    let mut held = Vec::new();
    for _ in 0..cap + CONNECTION_EXCESS {
        match TcpStream::connect(("127.0.0.1", server.port)).await {
            Ok(stream) => held.push(stream),
            Err(err) => {
                failures.push(format!("{label}: connect failed: {err}"));
            }
        }
    }
    wait_limits(
        admin,
        "connections at the cap",
        StdDuration::from_secs(10),
        |text| gauge(text, "connections") == Some((cap as u64, cap as u64)),
    )
    .await;
    let limits = admin_cmd(admin, "limits").await;
    if !limits.contains(&format!("connections: {cap}/{cap}")) {
        failures.push(format!(
            "{label}: admin `limits` does not report connections at the cap: {limits:?}"
        ));
    }
    for (index, stream) in held.iter_mut().enumerate().skip(cap) {
        let mut buffer = [0u8; 1];
        match timeout(Duration::from_secs(5), stream.read(&mut buffer)).await {
            Ok(Ok(0)) | Ok(Err(_)) => {}
            _ => failures.push(format!(
                "{label}: excess connection {index} was not closed by the server"
            )),
        }
    }
    // A rejection is counted by the connection task after the socket is
    // closed, so one snapshot can race the last in-flight rejections: poll
    // until the counter settles instead of asserting on a single read.
    if !wait_metric_or_false(admin, StdDuration::from_secs(10), |v| {
        v["admission_rejections"].as_u64().unwrap_or(0) >= CONNECTION_EXCESS as u64
    })
    .await
    {
        let value = metrics(admin).await;
        failures.push(format!(
            "{label}: expected at least {CONNECTION_EXCESS} rejections, metrics report {}",
            value["admission_rejections"]
        ));
    }
    let peak = proc_sample(pid);
    if peak.fds as isize > base.fds as isize + cap as isize + FD_SLACK {
        failures.push(format!(
            "{label}: peak FD {} exceeds baseline {} + cap {cap} + slack {FD_SLACK}",
            peak.fds, base.fds
        ));
    }
    check_rss_peak(&mut failures, label, base, peak, cap);

    drop(held);
    wait_limits(
        admin,
        "connections reclaimed",
        StdDuration::from_secs(10),
        |text| {
            gauge(text, "connections").map(|(current, _)| current) == Some(0)
                && admission_per_ip(text).is_empty()
        },
    )
    .await;
    let after = settled(pid, base, StdDuration::from_secs(10)).await;
    check_fd_return(&mut failures, label, base, after);
    check_rss_return(&mut failures, label, base, after, cap);
    check_cpu(&mut failures, label, base, after);

    (
        Row {
            scenario: "3. hbbs connection cap",
            load: format!("{cap} idle connections + {CONNECTION_EXCESS} excess"),
            rss: (base.rss_kib, peak.hwm_kib, after.rss_kib),
            fd: (base.fds, peak.fds, after.fds),
            cpu_ms: cpu_ms(base, after),
            db_kib: Some(db_size(&dir) / 1024),
            latency: None,
            relayed_bytes: 0,
        },
        failures,
    )
}

/// One flood batch: every attempt uses its own short-lived connection from a
/// loopback source address, like a real client. Returns per-IP (octet,
/// accepted, refused, closed), any unexpected server results, and the peak
/// /proc sample observed while the batch ran.
async fn registration_batch(
    port: u16,
    pid: u32,
    ips: usize,
    attempts: usize,
    prefix: &'static str,
) -> (Vec<(u8, u64, u64, u64)>, Vec<String>, ProcSample) {
    let mut tasks = Vec::new();
    for ip_offset in 0..ips {
        tasks.push(tokio::spawn(async move {
            let octet = 2 + ip_offset as u8;
            let source = SocketAddr::new(IpAddr::V4(Ipv4Addr::new(127, 0, 0, octet)), 0);
            let mut accepted = 0u64;
            let mut refused = 0u64;
            let mut closed = 0u64;
            let mut unexpected = Vec::new();
            let mut peak = proc_sample(pid);
            for seq in 0..attempts {
                let id = format!("{prefix}{octet:02x}{seq:04}");
                match register_once(source, port, &id).await {
                    Some(register_pk_response::Result::OK) => accepted += 1,
                    Some(register_pk_response::Result::TOO_FREQUENT) => refused += 1,
                    Some(other) => unexpected.push(format!("{id}: {other:?}")),
                    None => closed += 1,
                }
                if seq % 8 == 0 {
                    peak = peak.peak(proc_sample(pid));
                }
            }
            (octet, accepted, refused, closed, unexpected, peak)
        }));
    }
    let mut per_ip = Vec::new();
    let mut unexpected = Vec::new();
    let mut peak = proc_sample(pid);
    for task in tasks {
        let (octet, accepted, refused, closed, mut errors, task_peak) =
            task.await.expect("registration flood task");
        per_ip.push((octet, accepted, refused, closed));
        unexpected.append(&mut errors);
        peak = peak.peak(task_peak);
    }
    per_ip.sort();
    (per_ip, unexpected, peak)
}

/// Scenario 4: hbbs registration flood.
///
/// Register many ids from several loopback source addresses. The per-source-IP
/// limiter must refuse attempts past its window, the peer table must grow by
/// exactly the accepted registrations, and a second flood in the same window
/// must write nothing.
async fn scenario_registration_flood(cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "hbbs registration flood";
    let dir = root.join("hbbs-registration");
    // A new registration is gated by the API deployment policy, which fails
    // closed when the channel is unavailable: answer it with a double.
    let (api_port, api) = fake_policy_api(None).await;
    let server = Server::start(
        Role::Rendezvous,
        dir.clone(),
        &[
            ("HBBS_MAX_CONNECTIONS", "256".to_owned()),
            ("HBBS_MAX_CONNECTIONS_PER_IP", "1024".to_owned()),
            ("RUSTDESK_API_ADMIN_INTERNAL_PORT", api_port.to_string()),
        ],
    )
    .await;
    let pid = server.pid();
    let admin = server.admin_port();
    let base = proc_sample(pid);
    let db_before = db_size(&dir);
    let before = metrics(admin).await;
    let registered_before = counter(&before, "registered_peers");
    let mut failures = Vec::new();

    let (first, unexpected, peak) = registration_batch(
        server.port,
        pid,
        cfg.reg_ips,
        cfg.reg_attempts_per_ip,
        "load",
    )
    .await;
    for result in unexpected {
        failures.push(format!("{label}: unexpected registration result {result}"));
    }
    let accepted: u64 = first.iter().map(|(_, accepted, _, _)| accepted).sum();
    let refused: u64 = first.iter().map(|(_, _, refused, _)| refused).sum();
    let closed: u64 = first.iter().map(|(_, _, _, closed)| closed).sum();
    let per_ip_accepted: Vec<u64> = first.iter().map(|(_, accepted, _, _)| *accepted).collect();
    if refused == 0 {
        failures.push(format!(
            "{label}: the per-IP limiter never refused an attempt ({accepted} accepted)"
        ));
    }
    if closed > 0 {
        failures.push(format!(
            "{label}: {closed} registration connections were refused before a response"
        ));
    }
    if per_ip_accepted
        .iter()
        .any(|count| *count != per_ip_accepted[0])
    {
        failures.push(format!(
            "{label}: accepted registrations differ between source IPs: {per_ip_accepted:?}"
        ));
    }

    let value = metrics(admin).await;
    let registered_after = counter(&value, "registered_peers");
    if registered_after != registered_before + accepted {
        failures.push(format!(
            "{label}: peer table has {} rows, expected {} (accepted {accepted})",
            registered_after,
            registered_before + accepted
        ));
    }
    // The lean admin list is the bounded view of the same table: page it and
    // check its item count against the metrics total.
    let mut lean_count = 0usize;
    let mut offset = 0u32;
    loop {
        let raw = admin_cmd(admin, &format!("peer-list-lean {offset} 500")).await;
        let page: Value = serde_json::from_str(raw.trim())
            .unwrap_or_else(|err| panic!("peer-list-lean is not JSON ({err}): {raw:?}"));
        let items = page["items"].as_array().cloned().unwrap_or_default();
        lean_count += items.len();
        if items.len() < 500 {
            break;
        }
        offset += items.len() as u32;
    }
    if lean_count != registered_after as usize {
        failures.push(format!(
            "{label}: peer-list-lean lists {lean_count} rows, metrics report {registered_after}"
        ));
    }
    let db_after = db_size(&dir);
    if accepted > 0 && db_after <= db_before {
        failures.push(format!(
            "{label}: database did not grow after {accepted} accepted registrations ({db_before} -> {db_after} bytes)"
        ));
    }

    // Second flood from the same sources inside the same window: the limiter
    // must refuse it and neither the table nor the file may grow.
    let (second, unexpected, _) = registration_batch(
        server.port,
        pid,
        cfg.reg_ips,
        cfg.reg_attempts_per_ip,
        "more",
    )
    .await;
    for result in unexpected {
        failures.push(format!(
            "{label}: unexpected registration result in the second flood {result}"
        ));
    }
    let second_accepted: u64 = second.iter().map(|(_, accepted, _, _)| accepted).sum();
    let second_refused: u64 = second.iter().map(|(_, _, refused, _)| refused).sum();
    let second_closed: u64 = second.iter().map(|(_, _, _, closed)| closed).sum();
    if second_accepted != 0 || second_refused == 0 || second_closed > 0 {
        failures.push(format!(
            "{label}: second flood in the same window accepted {second_accepted}, refused {second_refused}, closed {second_closed}"
        ));
    }
    let value = metrics(admin).await;
    if counter(&value, "registered_peers") != registered_after {
        failures.push(format!(
            "{label}: refused registrations changed the peer table: {} -> {}",
            registered_after, value["registered_peers"]
        ));
    }
    let db_after_second = db_size(&dir);
    if db_after_second > db_after + 4096 {
        failures.push(format!(
            "{label}: refused registrations grew the database: {db_after} -> {db_after_second} bytes"
        ));
    }

    let loaded = proc_sample(pid);
    check_cpu(&mut failures, label, base, loaded);
    if peak.hwm_kib > base.rss_kib + RSS_RETURN_SLACK_KIB + accepted * RSS_PER_ACCEPTED_PEER_KIB {
        failures.push(format!(
            "{label}: peak RSS (VmHWM) {} KiB exceeds baseline {} KiB + return slack + {accepted} peers x {RSS_PER_ACCEPTED_PEER_KIB} KiB",
            peak.hwm_kib, base.rss_kib
        ));
    }

    wait_limits(
        admin,
        "registration connections reclaimed",
        StdDuration::from_secs(10),
        |text| {
            gauge(text, "connections").map(|(current, _)| current) == Some(0)
                && admission_per_ip(text).is_empty()
        },
    )
    .await;
    let after = settled(pid, base, StdDuration::from_secs(10)).await;
    check_fd_return(&mut failures, label, base, after);
    api.abort();

    println!(
        "registration flood: {accepted} accepted, {refused} refused, per-IP accepted {per_ip_accepted:?}, \
         second flood {second_accepted} accepted / {second_refused} refused, \
         peer table {registered_before} -> {registered_after}, db {db_before} -> {db_after_second} bytes"
    );

    (
        Row {
            scenario: "4. hbbs registration flood",
            load: format!(
                "{} source IPs x {} RegisterPk, 2 batches",
                cfg.reg_ips, cfg.reg_attempts_per_ip
            ),
            rss: (base.rss_kib, peak.hwm_kib, after.rss_kib),
            fd: (base.fds, peak.fds, after.fds),
            cpu_ms: cpu_ms(base, after),
            db_kib: Some(db_after_second / 1024),
            latency: None,
            relayed_bytes: 0,
        },
        failures,
    )
}

/// Spawn continuous relay traffic over one paired WebSocket connection:
/// each direction sends a payload periodically while the other side drains.
fn spawn_traffic(a: Ws, b: Ws) -> Vec<JoinHandle<()>> {
    let payload: Vec<u8> = vec![5u8; 4 * 1024];
    let (mut a_sink, mut a_stream) = a.split();
    let (mut b_sink, mut b_stream) = b.split();
    let mut handles = Vec::new();
    let payload_a = payload.clone();
    handles.push(tokio::spawn(async move {
        loop {
            if a_sink
                .send(Message::Binary(payload_a.clone().into()))
                .await
                .is_err()
            {
                break;
            }
            sleep(Duration::from_millis(2)).await;
        }
    }));
    handles.push(tokio::spawn(async move {
        while let Some(Ok(_)) = a_stream.next().await {}
    }));
    let payload_b = payload;
    handles.push(tokio::spawn(async move {
        loop {
            if b_sink
                .send(Message::Binary(payload_b.clone().into()))
                .await
                .is_err()
            {
                break;
            }
            sleep(Duration::from_millis(2)).await;
        }
    }));
    handles.push(tokio::spawn(async move {
        while let Some(Ok(_)) = b_stream.next().await {}
    }));
    handles
}

/// Scenario 5: clean-client latency under peak load.
///
/// hbbs holds the connection cap minus one, hbbr holds the active-pair cap
/// with continuous two-way relay traffic, and a clean client measures the full
/// connect + RegisterPeer round trip. p50/p95 are reported and p95 is checked
/// against the pinned bound.
async fn scenario_latency_under_load(cfg: Config, root: PathBuf) -> (Row, Vec<String>) {
    let label = "latency under load";
    let hbbs = Server::start(
        Role::Rendezvous,
        root.join("hbbs-latency"),
        &[
            ("HBBS_MAX_CONNECTIONS", cfg.hbbs_conn_cap.to_string()),
            // All held connections come from one loopback address, so the
            // per-IP cap must not bind below the global cap being exercised.
            (
                "HBBS_MAX_CONNECTIONS_PER_IP",
                (cfg.hbbs_conn_cap * 2 + 16).to_string(),
            ),
        ],
    )
    .await;
    let hbbr = Server::start(
        Role::Relay,
        root.join("hbbr-latency"),
        &[
            ("RELAY_MAX_ACTIVE_PAIRS", cfg.active_cap.to_string()),
            (
                "RELAY_MAX_PENDING_PAIRS",
                (cfg.active_cap * 2 + 8).to_string(),
            ),
            (
                "MAX_RELAY_CONNECTIONS",
                (cfg.active_cap * 4 + 16).to_string(),
            ),
            (
                "RELAY_MAX_CONNECTIONS_PER_IP",
                (cfg.active_cap * 4 + 16).to_string(),
            ),
        ],
    )
    .await;
    let mut failures = Vec::new();
    let hbbs_admin = hbbs.admin_port();
    let hbbr_admin = hbbr.admin_port();
    let hbbs_pid = hbbs.pid();
    let hbbr_pid = hbbr.pid();
    let hbbs_base = proc_sample(hbbs_pid);
    let hbbr_base = proc_sample(hbbr_pid);

    // Hold the hbbs connection cap minus one so the probe itself is admitted.
    let held_target = cfg.hbbs_conn_cap.saturating_sub(1).max(1);
    let mut held = Vec::new();
    for _ in 0..held_target {
        match TcpStream::connect(("127.0.0.1", hbbs.port)).await {
            Ok(stream) => held.push(stream),
            Err(err) => failures.push(format!("{label}: hold connect failed: {err}")),
        }
    }
    let held_count = held.len();
    wait_limits(
        hbbs_admin,
        "held connections",
        StdDuration::from_secs(10),
        |text| gauge(text, "connections").map(|(current, _)| current) == Some(held_count as u64),
    )
    .await;
    // Hold the hbbr active cap with two-way traffic. Continuous traffic runs
    // on a bounded subset of the pairs: at large caps every pair sending would
    // turn the pinned CPU bound into a function of load volume rather than a
    // check for a spin. Every pair is still held open, so the cap is reached.
    let traffic_pairs = cfg.active_cap.min(16);
    let mut traffic = Vec::new();
    let mut idle_pairs = Vec::new();
    for index in 0..cfg.active_cap {
        let uuid = format!("load-latency-{}-{}", run_tag(), index);
        push_relay_grant(hbbr_admin, &uuid).await;
        let mut a = ws_connect(hbbr.ws_port()).await;
        ws_send(&mut a, request_relay_bytes(&uuid)).await;
        let mut b = ws_connect(hbbr.ws_port()).await;
        ws_send(&mut b, request_relay_bytes(&uuid)).await;
        if index < traffic_pairs {
            traffic.extend(spawn_traffic(a, b));
        } else {
            idle_pairs.push((a, b));
        }
    }
    // Wait for the pending counter to drain as well: the last pairing holds its
    // pending permit for a scheduling step after the active count reaches the
    // cap, so one snapshot may legitimately still show a pending pair.
    wait_limits(
        hbbr_admin,
        "active pairs under latency load",
        StdDuration::from_secs(10),
        |text| {
            gauge(text, "active pairs").map(|(current, _)| current) == Some(cfg.active_cap as u64)
                && gauge(text, "pending pairs").map(|(current, _)| current) == Some(0)
        },
    )
    .await;

    let mut samples = Vec::new();
    let mut probe_failures = 0usize;
    for index in 0..cfg.latency_samples {
        // Let the previous probe's admission slot return before the next one:
        // the load sits one below the cap.
        if !wait_limits_or_false(hbbs_admin, StdDuration::from_secs(2), |text| {
            gauge(text, "connections")
                .map(|(current, _)| current)
                .unwrap_or(u64::MAX)
                <= held_count as u64
        })
        .await
        {
            failures.push(format!(
                "{label}: previous probe connection was not reclaimed before sample {index}"
            ));
            break;
        }
        let id = format!("probe{:06}", index);
        match probe_register_peer(hbbs.port, &id).await {
            Some(elapsed) => samples.push(elapsed),
            None => {
                probe_failures += 1;
                failures.push(format!(
                    "{label}: probe {index} did not get a registration response"
                ));
            }
        }
    }
    // Re-check the load after sampling: idle connections can hit the
    // product's 30 s read timeout and decay while the probes run.
    let _ = wait_limits_or_false(hbbs_admin, StdDuration::from_secs(2), |text| {
        gauge(text, "connections")
            .map(|(current, _)| current)
            .unwrap_or(u64::MAX)
            <= held_count as u64
    })
    .await;
    let hbbs_loaded = admin_cmd(hbbs_admin, "limits").await;
    if gauge(&hbbs_loaded, "connections").map(|(current, _)| current) != Some(held_count as u64) {
        failures.push(format!(
            "{label}: hbbs load decayed during sampling: {}",
            gauge(&hbbs_loaded, "connections")
                .map(|(current, limit)| format!(
                    "{current} connections held of {limit}, expected {held_count}"
                ))
                .unwrap_or_else(|| "no connection gauge".to_owned())
        ));
    }
    let hbbr_loaded = admin_cmd(hbbr_admin, "limits").await;
    if gauge(&hbbr_loaded, "active pairs").map(|(current, _)| current)
        != Some(cfg.active_cap as u64)
    {
        failures.push(format!(
            "{label}: hbbr load decayed during sampling: {:?} active pairs of {}",
            gauge(&hbbr_loaded, "active pairs"),
            cfg.active_cap
        ));
    }
    if samples.is_empty() {
        failures.push(format!("{label}: no latency samples were collected"));
    }
    samples.sort();
    let quantile = |q: f64| -> f64 {
        if samples.is_empty() {
            return f64::NAN;
        }
        let index =
            (((q * samples.len() as f64).ceil() as usize).max(1) - 1).min(samples.len() - 1);
        samples[index].as_secs_f64() * 1000.0
    };
    let p50 = quantile(0.50);
    let p95 = quantile(0.95);
    if p95 > P95_LATENCY_MS {
        failures.push(format!(
            "{label}: p95 {p95:.2} ms exceeds the pinned {P95_LATENCY_MS} ms bound"
        ));
    }

    let hbbs_after = proc_sample(hbbs_pid);
    let hbbr_after = proc_sample(hbbr_pid);
    let hbbs_cpu_ms = cpu_ms(hbbs_base, hbbs_after);
    let hbbr_cpu_ms = cpu_ms(hbbr_base, hbbr_after);
    check_cpu(&mut failures, label, hbbs_base, hbbs_after);
    // hbbr's CPU is reported, not asserted: it is dominated by the relay
    // traffic the harness generates.

    for handle in traffic.drain(..) {
        handle.abort();
    }
    drop(idle_pairs);
    drop(held);
    wait_limits(
        hbbr_admin,
        "traffic pairs closed",
        StdDuration::from_secs(10),
        |text| {
            gauge(text, "active pairs").map(|(current, _)| current) == Some(0)
                && per_ip_connections(text) == 0
        },
    )
    .await;
    wait_limits(
        hbbs_admin,
        "held connections closed",
        StdDuration::from_secs(10),
        |text| gauge(text, "connections").map(|(current, _)| current) == Some(0),
    )
    .await;
    let hbbs_end = settled(hbbs_pid, hbbs_base, StdDuration::from_secs(10)).await;
    let hbbr_end = settled(hbbr_pid, hbbr_base, StdDuration::from_secs(10)).await;
    check_fd_return(&mut failures, label, hbbs_base, hbbs_end);
    check_fd_return(&mut failures, label, hbbr_base, hbbr_end);
    check_rss_return(&mut failures, label, hbbs_base, hbbs_end, held_count);
    check_rss_return(
        &mut failures,
        label,
        hbbr_base,
        hbbr_end,
        cfg.active_cap * 2,
    );

    println!(
        "latency: {} samples, {} probe failures, p50 {p50:.2} ms, p95 {p95:.2} ms, \
         hbbs CPU {hbbs_cpu_ms} ms, hbbr CPU {hbbr_cpu_ms} ms",
        samples.len(),
        probe_failures,
    );

    (
        Row {
            scenario: "5. clean-client latency under load",
            load: format!(
                "{held_count} held hbbs connections (cap {}), {} active hbbr pairs with traffic",
                cfg.hbbs_conn_cap, cfg.active_cap
            ),
            rss: (
                hbbs_base.rss_kib.max(hbbr_base.rss_kib),
                hbbs_after.hwm_kib.max(hbbr_after.hwm_kib),
                hbbs_end.rss_kib.max(hbbr_end.rss_kib),
            ),
            fd: (
                hbbs_base.fds.max(hbbr_base.fds),
                hbbs_after.fds.max(hbbr_after.fds),
                hbbs_end.fds.max(hbbr_end.fds),
            ),
            cpu_ms: cpu_ms(hbbs_base, hbbs_after) + cpu_ms(hbbr_base, hbbr_after),
            db_kib: Some(db_size(&root.join("hbbs-latency")) / 1024),
            latency: Some((p50, p95)),
            // v2 HBBR keeps no relay byte counter; the phase's traffic is
            // covered by the pair integrity checks.
            relayed_bytes: 0,
        },
        failures,
    )
}

// ---------------------------------------------------------------------------
// Entry point
// ---------------------------------------------------------------------------

fn harness_root() -> PathBuf {
    let base = if Path::new("/tmp/opencode").is_dir() {
        PathBuf::from("/tmp/opencode")
    } else {
        std::env::temp_dir()
    };
    let nanos = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|duration| duration.subsec_nanos())
        .unwrap_or(0);
    base.join(format!("deskforge-load-{}-{nanos}", std::process::id()))
}

async fn run_harness() {
    print_criteria();
    let cfg = Config::from_env();
    let root = harness_root();
    fs::create_dir_all(&root).expect("create harness workspace");
    println!("harness workspace: {}", root.display());
    println!(
        "sizes: pending cap {}, active cap {}, hbbs connection cap {}, {} cycles",
        cfg.pending_cap, cfg.active_cap, cfg.hbbs_conn_cap, cfg.cycles
    );
    println!();

    let mut rows = Vec::new();
    let mut failures = Vec::new();
    // Each scenario runs in its own task: a panic in one is recorded and the
    // remaining scenarios still run, so the final table is always printed.
    macro_rules! run_scenario {
        ($label:expr, $future:expr) => {{
            println!("running {} ...", $label);
            match tokio::spawn($future).await {
                Ok((row, fails)) => {
                    rows.push(row);
                    failures.extend(fails);
                }
                Err(err) => failures.push(format!("{} panicked: {err}", $label)),
            }
        }};
    }
    run_scenario!(
        "1/8 hbbr pending cap",
        scenario_pending_cap(cfg.clone(), root.clone())
    );
    run_scenario!(
        "2/8 hbbr active pairs",
        scenario_active_pairs(cfg.clone(), root.clone())
    );
    run_scenario!(
        "3/8 hbbs connection cap",
        scenario_hbbs_connections(cfg.clone(), root.clone())
    );
    run_scenario!(
        "4/8 hbbs registration flood",
        scenario_registration_flood(cfg.clone(), root.clone())
    );
    run_scenario!(
        "5/8 clean-client latency under load",
        scenario_latency_under_load(cfg.clone(), root.clone())
    );
    run_scenario!(
        "6/8 hbbr fair share",
        scenario_fair_share(cfg.clone(), root.clone())
    );
    run_scenario!(
        "7/8 hbbr multi-node share",
        scenario_multinode_share(cfg.clone(), root.clone())
    );
    run_scenario!(
        "8/8 hbbs multi-node share",
        scenario_hbbs_multinode_share(cfg.clone(), root.clone())
    );

    print_report(&rows, &failures);
    if cfg.keep || !failures.is_empty() {
        println!("kept harness workspace: {}", root.display());
    } else {
        let _ = fs::remove_dir_all(&root);
    }
    assert!(
        failures.is_empty(),
        "load harness criteria failed:\n{}",
        failures.join("\n")
    );
}

#[test]
#[ignore = "load harness: run with DESKFORGE_LOAD_TEST=1 cargo test --test load_limits -- --ignored --nocapture"]
fn protective_limits_load_harness() {
    if std::env::var("DESKFORGE_LOAD_TEST").as_deref() != Ok("1") {
        eprintln!(
            "skipping: set DESKFORGE_LOAD_TEST=1 to run the load harness \
             (cargo test --test load_limits -- --ignored --nocapture)"
        );
        return;
    }
    let runtime = hbb_common::tokio::runtime::Builder::new_multi_thread()
        .worker_threads(4)
        .enable_all()
        .build()
        .expect("build tokio runtime");
    runtime.block_on(run_harness());
}
