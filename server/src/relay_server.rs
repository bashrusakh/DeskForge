use crate::command_line::{parse_relay_command_bytes, RelayCommand};
use async_speed_limit::Limiter;
use async_trait::async_trait;
use hbb_common::{
    allow_err, bail,
    bytes::{Bytes, BytesMut},
    futures_util::{sink::SinkExt, stream::StreamExt},
    log,
    protobuf::Message as _,
    rendezvous_proto::*,
    sleep,
    tcp::{listen_any, FramedStream},
    timeout,
    tokio::{
        self,
        io::{AsyncReadExt, AsyncWriteExt},
        net::{TcpListener, TcpStream},
        sync::{Mutex, RwLock},
        time::{interval, Duration},
    },
    ResultType,
};
use libsodium_rs::crypto_sign as sign;
use std::{
    collections::{HashMap, HashSet},
    io::prelude::*,
    io::Error,
    net::SocketAddr,
    sync::atomic::{AtomicU64, AtomicUsize, Ordering},
    time::Instant,
};

type Usage = (usize, usize, usize, usize);

/// How long an HBBS-issued relay grant stays usable, and the longest a first
/// relay leg is parked waiting for its peer. HBBS records the authorized
/// attempt for the same 30 seconds and HBBR parks a leg for at most the
/// grant's remaining lifetime, so pairing cannot outlive the authorization it
/// came from.
const GRANT_TTL: Duration = Duration::from_secs(30);

/// Upper bound of stored grants. Each entry is a uuid and a few small fields;
/// the cap keeps a flood of pushes from growing the map without limit.
/// Expired entries are purged on every access, and at the cap the entry
/// closest to expiry is evicted.
const MAX_GRANTS: usize = 4096;

/// One relay authorization pushed by HBBS: which target registration and
/// subject the session was admitted for, and when it stops being valid. The
/// target and subject are audit context: the stock relay wire carries no
/// verifiable identifier to check them against the legs.
struct RelayGrant {
    target_guid: [u8; 16],
    subject_id: u32,
    expires: Instant,
}

/// Outcome of one grant push. Grants are create-once: an existing live grant
/// is never overwritten, so a repeated push can neither extend its TTL nor
/// swap its target.
#[derive(Debug, PartialEq, Eq)]
enum GrantInsert {
    Created,
    /// Same uuid and target: no-op, the original expiry stands.
    Duplicate,
    /// Same uuid, different target: refused.
    Conflict {
        existing_subject: u32,
    },
}

/// Bounded, expiring relay grants keyed by the client-supplied relay uuid.
/// The uuid alone decides which two legs pair (as before); the grant decides
/// whether they may pair at all. No id, GUID or key is trusted from the legs
/// themselves.
#[derive(Default)]
struct RelayGrants {
    entries: HashMap<String, RelayGrant>,
}

impl RelayGrants {
    fn purge(&mut self, now: Instant) {
        self.entries.retain(|_, grant| grant.expires > now);
    }

    fn insert(
        &mut self,
        uuid: &str,
        target_guid: [u8; 16],
        subject_id: u32,
        now: Instant,
    ) -> GrantInsert {
        self.purge(now);
        if let Some(existing) = self.entries.get(uuid) {
            return if existing.target_guid == target_guid {
                GrantInsert::Duplicate
            } else {
                GrantInsert::Conflict {
                    existing_subject: existing.subject_id,
                }
            };
        }
        if self.entries.len() >= MAX_GRANTS {
            if let Some(key) = self
                .entries
                .iter()
                .min_by_key(|(_, grant)| grant.expires)
                .map(|(key, _)| key.clone())
            {
                self.entries.remove(&key);
            }
        }
        self.entries.insert(
            uuid.to_owned(),
            RelayGrant {
                target_guid,
                subject_id,
                expires: now + GRANT_TTL,
            },
        );
        GrantInsert::Created
    }

    /// Time left on the grant for `uuid`, or `None` when it is absent or
    /// expired. A first leg is parked for at most this long.
    fn remaining(&mut self, uuid: &str, now: Instant) -> Option<Duration> {
        self.purge(now);
        self.entries
            .get(uuid)
            .map(|grant| grant.expires.saturating_duration_since(now))
    }

    /// Take the live grant for `uuid`. The caller holds the grants lock, so
    /// two legs cannot both consume it.
    fn consume(&mut self, uuid: &str, now: Instant) -> Option<RelayGrant> {
        self.purge(now);
        self.entries.remove(uuid)
    }
}

/// A first relay leg parked waiting for its peer. The generation names this
/// exact park so its expiry sleeper removes only its own leg, never a newer
/// leg that took the same uuid after the grant was re-issued.
struct ParkedLeg {
    stream: Box<dyn StreamTrait>,
    generation: u64,
}

lazy_static::lazy_static! {
    static ref PEERS: Mutex<HashMap<String, ParkedLeg>> = Default::default();
    static ref USAGE: RwLock<HashMap<String, Usage>> = Default::default();
    static ref BLACKLIST: RwLock<HashSet<String>> = Default::default();
    static ref BLOCKLIST: RwLock<HashSet<String>> = Default::default();
    static ref GRANTS: Mutex<RelayGrants> = Default::default();
}

/// Source of each parked leg's generation: every park takes a fresh value, so
/// a stale sleeper can tell its own leg from a newer one under the same uuid.
static PARK_GENERATION: AtomicU64 = AtomicU64::new(0);

static DOWNGRADE_THRESHOLD_100: AtomicUsize = AtomicUsize::new(66); // 0.66
static DOWNGRADE_START_CHECK: AtomicUsize = AtomicUsize::new(1_800_000); // in ms
static LIMIT_SPEED: AtomicUsize = AtomicUsize::new(24 * 1024 * 1024); // in bit/s
static TOTAL_BANDWIDTH: AtomicUsize = AtomicUsize::new(1024 * 1024 * 1024); // in bit/s
static SINGLE_BANDWIDTH: AtomicUsize = AtomicUsize::new(32 * 1024 * 1024); // in bit/s
const BLACKLIST_FILE: &str = "blacklist.txt";
const BLOCKLIST_FILE: &str = "blocklist.txt";

// Serializes blacklist/blocklist disk writes so a slow write cannot be overwritten
// by a newer concurrent snapshot. Cheap: only held across the brief spawn_blocking
// rename call, and admin commands are rare.
static DISK_WRITE_LOCK: Mutex<()> = Mutex::const_new(());

async fn write_set_to_file(file: &str, lock: &RwLock<HashSet<String>>) {
    // Lock BEFORE reading the snapshot so two concurrent writers serialize
    // completely: writer A reads {A,B,C}, writes, releases; writer B reads
    // {A,B,C,D}, writes. Without this, A could read {A,B,C}, B reads
    // {A,B,C,D}, B wins the disk lock and writes first, then A overwrites
    // with the older snapshot losing D.
    let _guard = DISK_WRITE_LOCK.lock().await;
    let ips: Vec<String> = lock.read().await.iter().cloned().collect();
    let file_owned = file.to_owned();
    match tokio::task::spawn_blocking(move || -> std::io::Result<()> {
        let tmp = format!("{}.tmp", file_owned);
        let mut f = std::fs::File::create(&tmp)?;
        for ip in &ips {
            writeln!(f, "{ip}")?;
        }
        f.sync_all()?;
        drop(f);
        std::fs::rename(&tmp, &file_owned)?;
        Ok(())
    })
    .await
    {
        Ok(Ok(())) => {}
        Ok(Err(e)) => log::error!("Failed to write {}: {}", file, e),
        Err(e) => log::error!("spawn_blocking failed for {}: {}", file, e),
    }
}

// Insert IP(s) ('|'-separated) into `set`, then persist atomically. Co-locating the
// mutation with the disk write means a new call site cannot forget to persist.
async fn set_insert(file: &str, set: &RwLock<HashSet<String>>, ips: &str) {
    {
        let mut w = set.write().await;
        for ip in ips.split('|') {
            w.insert(ip.to_owned());
        }
    } // drop write guard before write_set_to_file re-locks for reading
    write_set_to_file(file, set).await;
}

// Remove IP(s) ('|'-separated), or clear the whole set when `ips == "all"`, then
// persist atomically.
async fn set_remove(file: &str, set: &RwLock<HashSet<String>>, ips: &str) {
    {
        let mut w = set.write().await;
        if ips == "all" {
            w.clear();
        } else {
            for ip in ips.split('|') {
                w.remove(ip);
            }
        }
    } // drop write guard before write_set_to_file re-locks for reading
    write_set_to_file(file, set).await;
}

#[tokio::main(flavor = "multi_thread")]
pub async fn start(port: &str, key: &str) -> ResultType<()> {
    let key = get_server_sk(key)?;
    if let Ok(mut file) = std::fs::File::open(BLACKLIST_FILE) {
        let mut contents = String::new();
        if file.read_to_string(&mut contents).is_ok() {
            for x in contents.split('\n') {
                if let Some(ip) = x.trim().split(' ').next() {
                    BLACKLIST.write().await.insert(ip.to_owned());
                }
            }
        }
    }
    log::info!(
        "#blacklist({}): {}",
        BLACKLIST_FILE,
        BLACKLIST.read().await.len()
    );
    if let Ok(mut file) = std::fs::File::open(BLOCKLIST_FILE) {
        let mut contents = String::new();
        if file.read_to_string(&mut contents).is_ok() {
            for x in contents.split('\n') {
                if let Some(ip) = x.trim().split(' ').next() {
                    BLOCKLIST.write().await.insert(ip.to_owned());
                }
            }
        }
    }
    log::info!(
        "#blocklist({}): {}",
        BLOCKLIST_FILE,
        BLOCKLIST.read().await.len()
    );
    let port: u16 = port.parse()?;
    log::info!("Listening on tcp :{}", port);
    let port2 = port + 2;
    log::info!("Listening on websocket :{}", port2);
    let main_task = async move {
        loop {
            log::info!("Start");
            io_loop(listen_any(port).await?, listen_any(port2).await?, &key).await;
        }
    };
    let listen_signal = crate::common::listen_signal();
    tokio::select!(
        res = main_task => res,
        res = listen_signal => res,
    )
}

fn check_params() {
    let tmp = std::env::var("DOWNGRADE_THRESHOLD")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        DOWNGRADE_THRESHOLD_100.store((tmp * 100.) as _, Ordering::SeqCst);
    }
    log::info!(
        "DOWNGRADE_THRESHOLD: {}",
        DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.
    );
    let tmp = std::env::var("DOWNGRADE_START_CHECK")
        .map(|x| x.parse::<usize>().unwrap_or(0))
        .unwrap_or(0);
    if tmp > 0 {
        DOWNGRADE_START_CHECK.store(tmp * 1000, Ordering::SeqCst);
    }
    log::info!(
        "DOWNGRADE_START_CHECK: {}s",
        DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000
    );
    let tmp = std::env::var("LIMIT_SPEED")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        LIMIT_SPEED.store((tmp * 1024. * 1024.) as usize, Ordering::SeqCst);
    }
    log::info!(
        "LIMIT_SPEED: {}Mb/s",
        LIMIT_SPEED.load(Ordering::SeqCst) as f64 / 1024. / 1024.
    );
    let tmp = std::env::var("TOTAL_BANDWIDTH")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        TOTAL_BANDWIDTH.store((tmp * 1024. * 1024.) as usize, Ordering::SeqCst);
    }

    log::info!(
        "TOTAL_BANDWIDTH: {}Mb/s",
        TOTAL_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
    );
    let tmp = std::env::var("SINGLE_BANDWIDTH")
        .map(|x| x.parse::<f64>().unwrap_or(0.))
        .unwrap_or(0.);
    if tmp > 0. {
        SINGLE_BANDWIDTH.store((tmp * 1024. * 1024.) as usize, Ordering::SeqCst);
    }
    log::info!(
        "SINGLE_BANDWIDTH: {}Mb/s",
        SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
    )
}

async fn check_cmd(cmd: &[u8], limiter: Limiter) -> String {
    use std::fmt::Write;

    let command = match parse_relay_command_bytes(cmd) {
        Ok(command) => command,
        Err(_) => {
            // A malformed relay-grant is answered explicitly so HBBS can tell
            // a rejected push from an unknown command. Everything else keeps
            // the historical empty answer.
            return if is_relay_grant_command(cmd) {
                "ERROR".to_owned()
            } else {
                String::new()
            };
        }
    };
    let mut res = String::new();
    match command {
        RelayCommand::Help => {
            res = format!(
                "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
                "blacklist-add(ba) <ip>",
                "blacklist-remove(br) <ip>",
                "blacklist(b) <ip>",
                "blocklist-add(Ba) <ip>",
                "blocklist-remove(Br) <ip>",
                "blocklist(B) <ip>",
                "downgrade-threshold(dt) [value]",
                "downgrade-start-check(t) [value(second)]",
                "limit-speed(ls) [value(Mb/s)]",
                "total-bandwidth(tb) [value(Mb/s)]",
                "single-bandwidth(sb) [value(Mb/s)]",
                "usage(u)",
                "relay-grant <uuid> <guid> <subject-id>"
            )
        }
        RelayCommand::BlacklistAdd(arg) => {
            if let Some(ips) = arg {
                set_insert(BLACKLIST_FILE, &BLACKLIST, ips).await;
            }
        }
        RelayCommand::BlacklistRemove(arg) => {
            if let Some(ips) = arg {
                set_remove(BLACKLIST_FILE, &BLACKLIST, ips).await;
            }
        }
        RelayCommand::Blacklist(arg) => match arg {
            Some(ip) => res = format!("{}\n", BLACKLIST.read().await.get(ip).is_some()),
            None => {
                for ip in BLACKLIST.read().await.clone().into_iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
        },
        RelayCommand::BlocklistAdd(arg) => {
            if let Some(ips) = arg {
                set_insert(BLOCKLIST_FILE, &BLOCKLIST, ips).await;
            }
        }
        RelayCommand::BlocklistRemove(arg) => {
            if let Some(ips) = arg {
                set_remove(BLOCKLIST_FILE, &BLOCKLIST, ips).await;
            }
        }
        RelayCommand::Blocklist(arg) => match arg {
            Some(ip) => res = format!("{}\n", BLOCKLIST.read().await.get(ip).is_some()),
            None => {
                for ip in BLOCKLIST.read().await.clone().into_iter() {
                    let _ = writeln!(res, "{ip}");
                }
            }
        },
        RelayCommand::DowngradeThreshold(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    DOWNGRADE_THRESHOLD_100.store((v * 100.) as _, Ordering::SeqCst);
                }
            }
            None => {
                res = format!(
                    "{}\n",
                    DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.
                );
            }
        },
        RelayCommand::DowngradeStartCheck(arg) => match arg {
            Some(v) => {
                if v > 0 {
                    DOWNGRADE_START_CHECK.store(v as usize * 1000, Ordering::SeqCst);
                }
            }
            None => {
                res = format!("{}s\n", DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000);
            }
        },
        RelayCommand::LimitSpeed(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    LIMIT_SPEED.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                }
            }
            None => {
                res = format!(
                    "{}Mb/s\n",
                    LIMIT_SPEED.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        },
        RelayCommand::TotalBandwidth(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    TOTAL_BANDWIDTH.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                    limiter.set_speed_limit(TOTAL_BANDWIDTH.load(Ordering::SeqCst) as _);
                }
            }
            None => {
                res = format!(
                    "{}Mb/s\n",
                    TOTAL_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        },
        RelayCommand::SingleBandwidth(arg) => match arg {
            Some(v) => {
                if v > 0. {
                    SINGLE_BANDWIDTH.store((v * 1024. * 1024.) as _, Ordering::SeqCst);
                }
            }
            None => {
                res = format!(
                    "{}Mb/s\n",
                    SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64 / 1024. / 1024.
                );
            }
        },
        RelayCommand::Usage => {
            let mut tmp: Vec<(String, Usage)> = USAGE
                .read()
                .await
                .iter()
                .map(|x| (x.0.clone(), *x.1))
                .collect();
            tmp.sort_by(|a, b| ((b.1).1).partial_cmp(&(a.1).1).unwrap());
            for (ip, (elapsed, total, highest, speed)) in tmp {
                if elapsed == 0 {
                    continue;
                }
                let _ = writeln!(
                    res,
                    "{}: {}s {:.2}MB {}kb/s {}kb/s {}kb/s",
                    ip,
                    elapsed / 1000,
                    total as f64 / 1024. / 1024. / 8.,
                    highest,
                    total / elapsed,
                    speed
                );
            }
        }
        RelayCommand::RelayGrant {
            uuid,
            target_guid,
            subject_id,
        } => {
            // Local control message: the loopback command interface already
            // trusts local processes (it can reconfigure limits and
            // blacklists), so the grant is an unauthenticated local push, not
            // a remote API. Create-once keeps a repeated push from extending
            // the TTL or swapping the target.
            match GRANTS
                .lock()
                .await
                .insert(uuid, target_guid, subject_id, Instant::now())
            {
                GrantInsert::Created | GrantInsert::Duplicate => res = "OK".to_owned(),
                GrantInsert::Conflict { existing_subject } => {
                    log::warn!(
                        "relay grant for {} refused: already granted for another target (subject {}; requested {})",
                        uuid,
                        existing_subject,
                        subject_id
                    );
                    res = "ERROR".to_owned();
                }
            }
        }
    }
    res
}

/// Whether `cmd` is the relay-grant command even when its arguments are
/// malformed. Byte-level so invalid UTF-8 cannot hide the command name; used
/// only to answer `ERROR` instead of silence. The name ends at any ASCII
/// whitespace the typed parser can lex (it trims ASCII whitespace and rejects
/// other separators), so a tab-separated malformed line is still recognized.
fn is_relay_grant_command(cmd: &[u8]) -> bool {
    let start = cmd
        .iter()
        .position(|b| !b.is_ascii_whitespace())
        .unwrap_or(cmd.len());
    let rest = &cmd[start..];
    let end = rest
        .iter()
        .position(|b| b.is_ascii_whitespace())
        .unwrap_or(rest.len());
    &rest[..end] == b"relay-grant"
}

async fn io_loop(listener: TcpListener, listener2: TcpListener, key: &str) {
    check_params();
    let limiter = <Limiter>::new(TOTAL_BANDWIDTH.load(Ordering::SeqCst) as _);
    loop {
        tokio::select! {
            res = listener.accept() => {
                match res {
                    Ok((stream, addr))  => {
                        stream.set_nodelay(true).ok();
                        handle_connection(stream, addr, &limiter, key, false).await;
                    }
                    Err(err) => {
                       log::error!("listener.accept failed: {}", err);
                       break;
                    }
                }
            }
            res = listener2.accept() => {
                match res {
                    Ok((stream, addr))  => {
                        stream.set_nodelay(true).ok();
                        handle_connection(stream, addr, &limiter, key, true).await;
                    }
                    Err(err) => {
                       log::error!("listener2.accept failed: {}", err);
                       break;
                    }
                }
            }
        }
    }
}

async fn handle_connection(
    stream: TcpStream,
    addr: SocketAddr,
    limiter: &Limiter,
    key: &str,
    ws: bool,
) {
    let ip = hbb_common::try_into_v4(addr).ip();
    if !ws && ip.is_loopback() {
        let limiter = limiter.clone();
        tokio::spawn(async move {
            let mut stream = stream;
            let mut buffer = [0; 1024];
            if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                let res = check_cmd(&buffer[..n], limiter).await;
                if let Err(e) = stream.write_all(res.as_bytes()).await {
                    log::warn!("Failed to write relay command response: {}", e);
                }
            }
        });
        return;
    }
    let ip = ip.to_string();
    if BLOCKLIST.read().await.get(&ip).is_some() {
        log::info!("{} blocked", ip);
        return;
    }
    let key = key.to_owned();
    let limiter = limiter.clone();
    tokio::spawn(async move {
        allow_err!(make_pair(stream, addr, &key, limiter, ws).await);
    });
}

async fn make_pair(
    stream: TcpStream,
    mut addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    ws: bool,
) -> ResultType<()> {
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
        let ws_stream = tokio_tungstenite::accept_hdr_async(stream, callback).await?;
        // The proxy socket is local; apply the blocklist to the resolved client too.
        let ip = hbb_common::try_into_v4(addr).ip().to_string();
        if BLOCKLIST.read().await.contains(&ip) {
            log::info!("{} blocked", ip);
            return Ok(());
        }
        make_pair_(ws_stream, addr, key, limiter).await;
    } else {
        make_pair_(FramedStream::from(stream, addr), addr, key, limiter).await;
    }
    Ok(())
}

async fn make_pair_(stream: impl StreamTrait, addr: SocketAddr, key: &str, limiter: Limiter) {
    let mut stream = stream;
    if let Ok(Some(Ok(bytes))) = timeout(30_000, stream.recv()).await {
        if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(&bytes) {
            if let Some(rendezvous_message::Union::RequestRelay(rf)) = msg_in.union {
                if !key.is_empty() && rf.licence_key != key {
                    return;
                }
                if !rf.uuid.is_empty() {
                    // Both legs need a live HBBS grant for this uuid. The
                    // grants lock is taken before the peer map (the only
                    // order used here), and the second leg consumes the grant
                    // in the same critical section as the peer lookup, so two
                    // legs cannot pair on one grant.
                    let mut grants = GRANTS.lock().await;
                    let now = Instant::now();
                    let mut peer = PEERS.lock().await.remove(&rf.uuid).map(|leg| leg.stream);
                    if let Some(peer) = peer.as_mut() {
                        if grants.consume(&rf.uuid, now).is_none() {
                            // The grant expired between the legs: close both
                            // instead of relaying unauthorized.
                            log::info!(
                                "Relay request {} from {} denied: no live grant",
                                rf.uuid,
                                addr
                            );
                            return;
                        }
                        drop(grants);
                        log::info!("Relayrequest {} from {} got paired", rf.uuid, addr);
                        let id = format!("{}:{}", addr.ip(), addr.port());
                        USAGE.write().await.insert(id.clone(), Default::default());
                        if !stream.is_ws() && !peer.is_ws() {
                            peer.set_raw();
                            stream.set_raw();
                            log::info!("Both are raw");
                        }
                        if let Err(err) = relay(addr, &mut stream, peer, limiter, id.clone()).await
                        {
                            log::info!("Relay of {} closed: {}", addr, err);
                        } else {
                            log::info!("Relay of {} closed", addr);
                        }
                        USAGE.write().await.remove(&id);
                    } else if let Some(remaining) = grants.remaining(&rf.uuid, now) {
                        let generation = PARK_GENERATION.fetch_add(1, Ordering::Relaxed);
                        PEERS.lock().await.insert(
                            rf.uuid.clone(),
                            ParkedLeg {
                                stream: Box::new(stream),
                                generation,
                            },
                        );
                        drop(grants);
                        log::info!("New relay request {} from {}", rf.uuid, addr);
                        // Park for at most the grant's remaining lifetime: a
                        // parked leg cannot outlive the authorization that
                        // admitted it and leave a controller parked with no
                        // peer.
                        sleep(remaining.as_secs_f32()).await;
                        // Remove only this park. A retry after the grant
                        // expired may have parked a newer leg under the same
                        // uuid while this sleeper was waiting; that leg still
                        // has its own live grant and must not be dropped here.
                        let mut peers = PEERS.lock().await;
                        if peers.get(&rf.uuid).map(|leg| leg.generation) == Some(generation) {
                            peers.remove(&rf.uuid);
                        }
                    } else {
                        drop(grants);
                        log::info!(
                            "Relay request {} from {} denied: no live grant",
                            rf.uuid,
                            addr
                        );
                    }
                }
            }
        }
    }
}

async fn relay(
    addr: SocketAddr,
    stream: &mut impl StreamTrait,
    peer: &mut Box<dyn StreamTrait>,
    total_limiter: Limiter,
    id: String,
) -> ResultType<()> {
    let ip = addr.ip().to_string();
    let mut tm = std::time::Instant::now();
    let mut elapsed = 0;
    let mut total = 0;
    let mut total_s = 0;
    let mut highest_s = 0;
    let mut downgrade: bool = false;
    let mut blacked: bool = false;
    let sb = SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64;
    let limiter = <Limiter>::new(sb);
    let blacklist_limiter = <Limiter>::new(LIMIT_SPEED.load(Ordering::SeqCst) as _);
    let downgrade_threshold =
        (sb * DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100. / 1000.) as usize; // in bit/ms
    let mut timer = interval(Duration::from_secs(3));
    let mut last_recv_time = std::time::Instant::now();
    loop {
        tokio::select! {
            res = peer.recv() => {
                if let Some(Ok(bytes)) = res {
                    last_recv_time = std::time::Instant::now();
                    let nb = bytes.len() * 8;
                    if blacked || downgrade {
                        blacklist_limiter.consume(nb).await;
                    } else {
                        limiter.consume(nb).await;
                    }
                    total_limiter.consume(nb).await;
                    total += nb;
                    total_s += nb;
                    if !bytes.is_empty() {
                        stream.send_raw(bytes.into()).await?;
                    }
                } else {
                    break;
                }
            },
            res = stream.recv() => {
                if let Some(Ok(bytes)) = res {
                    last_recv_time = std::time::Instant::now();
                    let nb = bytes.len() * 8;
                    if blacked || downgrade {
                        blacklist_limiter.consume(nb).await;
                    } else {
                        limiter.consume(nb).await;
                    }
                    total_limiter.consume(nb).await;
                    total += nb;
                    total_s += nb;
                    if !bytes.is_empty() {
                        peer.send_raw(bytes.into()).await?;
                    }
                } else {
                    break;
                }
            },
            _ = timer.tick() => {
                if last_recv_time.elapsed().as_secs() > 30 {
                    bail!("Timeout");
                }
            }
        }

        let n = tm.elapsed().as_millis() as usize;
        if n >= 1_000 {
            if BLOCKLIST.read().await.get(&ip).is_some() {
                log::info!("{} blocked", ip);
                break;
            }
            blacked = BLACKLIST.read().await.get(&ip).is_some();
            tm = std::time::Instant::now();
            let speed = total_s / n;
            if speed > highest_s {
                highest_s = speed;
            }
            elapsed += n;
            USAGE.write().await.insert(
                id.clone(),
                (elapsed as _, total as _, highest_s as _, speed as _),
            );
            total_s = 0;
            if elapsed > DOWNGRADE_START_CHECK.load(Ordering::SeqCst)
                && !downgrade
                && total > elapsed * downgrade_threshold
            {
                downgrade = true;
                log::info!(
                    "Downgrade {}, exceed downgrade threshold {}bit/ms in {}ms",
                    id,
                    downgrade_threshold,
                    elapsed
                );
            }
        }
    }
    Ok(())
}

fn get_server_sk(key: &str) -> ResultType<String> {
    let mut key = key.to_owned();
    if let Ok(sk) = base64::decode(&key) {
        if sk.len() == sign::SECRETKEYBYTES {
            log::info!("The key is a crypto private key");
            key = base64::encode(&sk[(sign::SECRETKEYBYTES / 2)..]);
        }
    }

    if key == "-" || key == "_" {
        let (pk, _) = crate::common::gen_sk(300)?;
        key = pk;
    }

    if !key.is_empty() {
        log::info!("Key: {}", key);
    }

    Ok(key)
}

#[async_trait]
trait StreamTrait: Send + Sync + 'static {
    async fn recv(&mut self) -> Option<Result<BytesMut, Error>>;
    async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()>;
    fn is_ws(&self) -> bool;
    fn set_raw(&mut self);
}

#[async_trait]
impl StreamTrait for FramedStream {
    async fn recv(&mut self) -> Option<Result<BytesMut, Error>> {
        self.next().await
    }

    async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()> {
        self.send_bytes(bytes).await
    }

    fn is_ws(&self) -> bool {
        false
    }

    fn set_raw(&mut self) {
        self.set_raw();
    }
}

#[async_trait]
impl StreamTrait for tokio_tungstenite::WebSocketStream<TcpStream> {
    async fn recv(&mut self) -> Option<Result<BytesMut, Error>> {
        if let Some(msg) = self.next().await {
            match msg {
                Ok(msg) => {
                    match msg {
                        tungstenite::Message::Binary(bytes) => {
                            Some(Ok(bytes[..].into())) // to-do: poor performance
                        }
                        _ => Some(Ok(BytesMut::new())),
                    }
                }
                Err(err) => Some(Err(Error::new(std::io::ErrorKind::Other, err.to_string()))),
            }
        } else {
            None
        }
    }

    async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()> {
        Ok(self
            .send(tungstenite::Message::Binary(bytes.to_vec()))
            .await?) // to-do: poor performance
    }

    fn is_ws(&self) -> bool {
        true
    }

    fn set_raw(&mut self) {}
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::tokio::sync::mpsc;
    use std::{sync::atomic::AtomicBool, sync::Arc};

    const GUID: [u8; 16] = [0xab; 16];

    /// In-memory relay leg: messages sent on `request` arrive at `recv`,
    /// everything the relay writes is collected on `relayed`, and `closed` is
    /// set when the leg is dropped.
    struct TestStream {
        incoming: mpsc::UnboundedReceiver<BytesMut>,
        outgoing: mpsc::UnboundedSender<Bytes>,
        closed: Arc<AtomicBool>,
    }

    impl Drop for TestStream {
        fn drop(&mut self) {
            self.closed.store(true, Ordering::SeqCst);
        }
    }

    #[async_trait]
    impl StreamTrait for TestStream {
        async fn recv(&mut self) -> Option<Result<BytesMut, Error>> {
            self.incoming.recv().await.map(Ok)
        }

        async fn send_raw(&mut self, bytes: Bytes) -> ResultType<()> {
            let _ = self.outgoing.send(bytes);
            Ok(())
        }

        fn is_ws(&self) -> bool {
            false
        }

        fn set_raw(&mut self) {}
    }

    struct Leg {
        stream: TestStream,
        request: mpsc::UnboundedSender<BytesMut>,
        relayed: mpsc::UnboundedReceiver<Bytes>,
        closed: Arc<AtomicBool>,
    }

    fn new_leg() -> Leg {
        let (request, incoming) = mpsc::unbounded_channel();
        let (outgoing, relayed) = mpsc::unbounded_channel();
        let closed = Arc::new(AtomicBool::new(false));
        Leg {
            stream: TestStream {
                incoming,
                outgoing,
                closed: closed.clone(),
            },
            request,
            relayed,
            closed,
        }
    }

    fn request_relay(uuid: &str, licence_key: &str) -> BytesMut {
        let mut msg = RendezvousMessage::new();
        msg.set_request_relay(RequestRelay {
            uuid: uuid.to_owned(),
            licence_key: licence_key.to_owned(),
            ..Default::default()
        });
        BytesMut::from(&msg.write_to_bytes().unwrap()[..])
    }

    fn addr(port: u16) -> SocketAddr {
        format!("127.0.0.1:{port}").parse().unwrap()
    }

    fn limiter() -> Limiter {
        <Limiter>::new(1_000_000_000 as _)
    }

    async fn wait_parked(uuid: &str) {
        for _ in 0..1000 {
            if PEERS.lock().await.contains_key(uuid) {
                return;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("leg was not parked");
    }

    async fn wait_paired(uuid: &str) {
        for _ in 0..1000 {
            if !PEERS.lock().await.contains_key(uuid) {
                return;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("legs did not pair");
    }

    /// Generation of the leg currently parked under `uuid`.
    async fn parked_generation(uuid: &str) -> u64 {
        for _ in 0..1000 {
            if let Some(leg) = PEERS.lock().await.get(uuid) {
                return leg.generation;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("leg was not parked");
    }

    /// Push one grant through the same command path HBBR serves.
    async fn grant(uuid: &str, target: [u8; 16], subject: u32) -> String {
        let line = format!(
            "relay-grant {uuid} {} {subject}",
            libsodium_rs::utils::bin2hex(&target)
        );
        check_cmd(line.as_bytes(), limiter()).await
    }

    /// Pair two granted legs and return both legs' request senders plus the
    /// second leg's relayed output. The first leg parks; only the second leg
    /// owns the relayed pair, so the parked sleeper is left to the runtime.
    async fn paired(
        uuid: &str,
    ) -> (
        mpsc::UnboundedSender<BytesMut>,
        mpsc::UnboundedSender<BytesMut>,
        mpsc::UnboundedReceiver<Bytes>,
    ) {
        assert_eq!(grant(uuid, GUID, 7).await, "OK");
        let first = new_leg();
        let second = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        second.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(make_pair_(first.stream, addr(1), "", limiter()));
        wait_parked(uuid).await;
        tokio::spawn(make_pair_(second.stream, addr(2), "", limiter()));
        wait_paired(uuid).await;
        (first.request, second.request, second.relayed)
    }

    #[tokio::test]
    async fn a_granted_pair_relays_and_consumes_the_grant() {
        let uuid = "test-pair-uuid";
        let (first_request, _second_request, mut second_relayed) = paired(uuid).await;

        first_request.send(BytesMut::from(&b"payload"[..])).unwrap();
        let got = timeout(1000, second_relayed.recv()).await.unwrap().unwrap();
        assert_eq!(&got[..], b"payload");
        assert!(GRANTS
            .lock()
            .await
            .remaining(uuid, Instant::now())
            .is_none());

        // Consumed: a new pair with the same uuid is closed on its first leg.
        let third = new_leg();
        third.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, make_pair_(third.stream, addr(3), "", limiter()))
            .await
            .unwrap();
        assert!(third.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[tokio::test]
    async fn an_ungranted_first_leg_is_closed_and_never_parked() {
        let uuid = "test-no-grant";
        let leg = new_leg();
        leg.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, make_pair_(leg.stream, addr(4), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[tokio::test]
    async fn a_wrong_or_expired_grant_is_closed() {
        let wrong = "test-wrong-uuid";
        assert_eq!(grant(wrong, GUID, 1).await, "OK");
        let leg = new_leg();
        leg.request
            .send(request_relay("test-other-uuid", ""))
            .unwrap();
        timeout(1000, make_pair_(leg.stream, addr(5), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(wrong));

        // Force the clock past the grant's expiry (the TTL itself is 30 s).
        let expired = "test-expired-uuid";
        assert_eq!(grant(expired, GUID, 1).await, "OK");
        GRANTS
            .lock()
            .await
            .entries
            .get_mut(expired)
            .unwrap()
            .expires = Instant::now() - Duration::from_secs(1);
        let leg = new_leg();
        leg.request.send(request_relay(expired, "")).unwrap();
        timeout(1000, make_pair_(leg.stream, addr(6), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(expired));
    }

    #[tokio::test]
    async fn a_grant_expiring_between_the_legs_closes_both() {
        let uuid = "test-expire-between";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(make_pair_(first.stream, addr(7), "", limiter()));
        wait_parked(uuid).await;

        // Expire the parked grant, then arrive as the second leg.
        GRANTS.lock().await.entries.get_mut(uuid).unwrap().expires =
            Instant::now() - Duration::from_secs(1);
        let second = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, make_pair_(second.stream, addr(8), "", limiter()))
            .await
            .unwrap();
        assert!(second.closed.load(Ordering::SeqCst));
        assert!(first.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    /// A stale park sleeper must not remove a newer leg for the same uuid: a
    /// retry after the first grant expired parks its own leg, and the old
    /// sleeper waking later leaves that leg parked and pairable.
    #[tokio::test]
    async fn a_stale_park_sleeper_does_not_remove_a_newer_leg() {
        let uuid = "test-stale-park";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        // Shorten the grant so the real sleeper wakes during the test (the
        // TTL itself is 30 s). No test hook: the sleeper is the one the relay
        // actually runs.
        GRANTS.lock().await.entries.get_mut(uuid).unwrap().expires =
            Instant::now() + Duration::from_secs(2);

        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(make_pair_(first.stream, addr(30), "", limiter()));
        let first_generation = parked_generation(uuid).await;

        // The first leg pairs with its peer and leaves the map, but its
        // sleeper keeps waiting for the original grant lifetime.
        let peer = new_leg();
        peer.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(make_pair_(peer.stream, addr(31), "", limiter()));
        wait_paired(uuid).await;

        // A retry takes the same uuid: new grant, new parked leg, new sleeper.
        assert_eq!(grant(uuid, GUID, 2).await, "OK");
        let mut retry = new_leg();
        retry.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(make_pair_(retry.stream, addr(32), "", limiter()));
        let retry_generation = parked_generation(uuid).await;
        assert_ne!(retry_generation, first_generation);

        // The stale sleeper is still waiting, so it is exactly the one that
        // meets the retry's leg when it wakes.
        assert!(!first_task.is_finished());
        timeout(10_000, first_task).await.unwrap().unwrap();

        // The retry's leg survived and still pairs and relays.
        assert!(!retry.closed.load(Ordering::SeqCst));
        assert!(PEERS.lock().await.contains_key(uuid));
        let mut second = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(make_pair_(second.stream, addr(33), "", limiter()));
        wait_paired(uuid).await;
        retry.request.send(BytesMut::from(&b"payload"[..])).unwrap();
        let got = timeout(1000, second.relayed.recv()).await.unwrap().unwrap();
        assert_eq!(&got[..], b"payload");
    }

    #[tokio::test]
    async fn a_direct_entry_is_closed() {
        let leg = new_leg();
        leg.request.send(request_relay("", "")).unwrap();
        timeout(1000, make_pair_(leg.stream, addr(9), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(""));
    }

    #[tokio::test]
    async fn the_licence_key_check_still_precedes_the_grant() {
        let uuid = "test-licence-uuid";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let leg = new_leg();
        leg.request.send(request_relay(uuid, "wrong")).unwrap();
        timeout(1000, make_pair_(leg.stream, addr(10), "right", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    /// Two second legs arriving together cannot both take the same parked
    /// first leg: the grants lock serializes them and only the winner can
    /// consume the grant.
    #[tokio::test]
    async fn two_concurrent_second_legs_cannot_both_pair() {
        let uuid = "test-concurrent-pair";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(make_pair_(first.stream, addr(20), "", limiter()));
        wait_parked(uuid).await;

        // Hold the grants lock so both second legs are queued on it, then
        // release it: one consumes the grant, the other finds neither a peer
        // nor a grant.
        let guard = GRANTS.lock().await;
        let mut second = new_leg();
        let mut third = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        third.request.send(request_relay(uuid, "")).unwrap();
        let second_task = tokio::spawn(make_pair_(second.stream, addr(21), "", limiter()));
        let third_task = tokio::spawn(make_pair_(third.stream, addr(22), "", limiter()));
        drop(guard);

        for _ in 0..1000 {
            if second.closed.load(Ordering::SeqCst) || third.closed.load(Ordering::SeqCst) {
                break;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        let closed = [
            second.closed.load(Ordering::SeqCst),
            third.closed.load(Ordering::SeqCst),
        ];
        assert_eq!(closed.iter().filter(|closed| **closed).count(), 1);

        // Exactly the surviving leg receives the relayed payload.
        first.request.send(BytesMut::from(&b"payload"[..])).unwrap();
        let mut received = 0;
        if matches!(timeout(500, second.relayed.recv()).await, Ok(Some(_))) {
            received += 1;
        }
        if matches!(timeout(500, third.relayed.recv()).await, Ok(Some(_))) {
            received += 1;
        }
        assert_eq!(received, 1);

        drop(first.request);
        timeout(1000, second_task).await.unwrap().unwrap();
        timeout(1000, third_task).await.unwrap().unwrap();
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[test]
    fn grants_are_create_once_expire_and_stay_capped() {
        let now = Instant::now();
        let mut grants = RelayGrants::default();
        assert_eq!(
            grants.insert("expiring", GUID, 1, now),
            GrantInsert::Created
        );
        assert_eq!(grants.remaining("expiring", now), Some(GRANT_TTL));
        // A repeated push is a no-op: same expiry, no TTL extension.
        assert_eq!(
            grants.insert("expiring", GUID, 1, now + Duration::from_secs(10)),
            GrantInsert::Duplicate
        );
        assert_eq!(
            grants.remaining("expiring", now + Duration::from_secs(10)),
            Some(Duration::from_secs(20))
        );
        // A different target for the same uuid is refused and leaves the
        // original grant untouched.
        assert_eq!(
            grants.insert("expiring", [0xcd; 16], 2, now),
            GrantInsert::Conflict {
                existing_subject: 1
            }
        );
        assert_eq!(grants.entries.get("expiring").unwrap().target_guid, GUID);
        // Expired at the boundary.
        assert_eq!(grants.remaining("expiring", now + GRANT_TTL), None);
        assert!(grants.entries.is_empty());

        for i in 0..MAX_GRANTS {
            grants.insert(
                &format!("u{i}"),
                GUID,
                i as u32,
                now + Duration::from_millis(i as u64),
            );
        }
        assert_eq!(grants.entries.len(), MAX_GRANTS);
        grants.insert("new", GUID, 2, now + Duration::from_secs(10));
        assert_eq!(grants.entries.len(), MAX_GRANTS);
        assert!(!grants.entries.contains_key("u0"));
        assert!(grants.entries.contains_key("new"));
    }

    #[tokio::test]
    async fn the_grant_command_stores_a_grant_and_answers_ok_or_error() {
        let uuid = "test-command-uuid";
        let line = format!("relay-grant {uuid} 0123456789abcdef0123456789abcdef 42");
        assert_eq!(check_cmd(line.as_bytes(), limiter()).await, "OK");
        let stored = GRANTS
            .lock()
            .await
            .entries
            .get(uuid)
            .map(|grant| (grant.target_guid, grant.subject_id));
        assert_eq!(
            stored,
            Some((
                [
                    0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89,
                    0xab, 0xcd, 0xef,
                ],
                42
            ))
        );

        for line in [
            "relay-grant",
            "relay-grant uuid not-a-guid 1",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 2",
            "relay-grant uuid 0123456789abcdef0123456789abcdef -1",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 4294967296",
            // Any ASCII whitespace still names the command, so a malformed
            // grant is answered instead of silently ignored.
            "relay-grant\tuuid 0123456789abcdef0123456789abcdef 1",
            "\trelay-grant",
        ] {
            assert_eq!(
                check_cmd(line.as_bytes(), limiter()).await,
                "ERROR",
                "{line:?} accepted"
            );
        }

        // Injection: a second command after a control byte is rejected as a
        // whole, and no grant or blacklist entry is created.
        let injected = "relay-grant evil 0123456789abcdef0123456789abcdef 1\nblacklist-add all";
        assert_eq!(check_cmd(injected.as_bytes(), limiter()).await, "ERROR");
        assert!(!GRANTS.lock().await.entries.contains_key("evil"));
        assert!(!BLACKLIST.read().await.contains("all"));

        // A uuid with a space cannot be one token: the line is rejected.
        assert_eq!(
            check_cmd(
                b"relay-grant a b 0123456789abcdef0123456789abcdef 1",
                limiter()
            )
            .await,
            "ERROR"
        );
    }

    #[tokio::test]
    async fn a_repeated_push_does_not_extend_the_grant_and_a_cross_target_push_is_refused() {
        let uuid = "test-push-once-uuid";
        assert_eq!(grant(uuid, GUID, 7).await, "OK");
        let expires = GRANTS.lock().await.entries.get(uuid).unwrap().expires;

        // Same uuid and target: answered OK as a no-op, expiry unchanged.
        tokio::time::sleep(Duration::from_millis(5)).await;
        assert_eq!(grant(uuid, GUID, 7).await, "OK");
        assert_eq!(
            GRANTS.lock().await.entries.get(uuid).unwrap().expires,
            expires
        );

        // Same uuid, different target: refused, original grant untouched.
        assert_eq!(grant(uuid, [0xcd; 16], 8).await, "ERROR");
        let grants = GRANTS.lock().await;
        assert_eq!(grants.entries.get(uuid).unwrap().target_guid, GUID);
        assert_eq!(grants.entries.get(uuid).unwrap().expires, expires);
    }
}
