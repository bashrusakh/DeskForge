use crate::command_line::{
    parse_relay_command_bytes, RelayCommand, RelayGrantClass, RelayGrantContext,
};
use crate::common::{
    accept_or_pending, forwarded_client_addr, get_arg, get_arg_or, listen_ws,
    parse_trusted_proxies, parse_ws_only, with_write_stall_timeout, write_console_reply,
    WsListener, WsStream,
};
use async_speed_limit::Limiter;
use async_trait::async_trait;
use base64::{engine::general_purpose::STANDARD, Engine as _};
use hbb_common::{
    allow_err, bail,
    bytes::Bytes,
    futures_util::{future, sink::SinkExt, stream::StreamExt, Sink, Stream},
    log,
    protobuf::Message as _,
    rendezvous_proto::*,
    sleep,
    tcp::{listen_any, FramedStream},
    timeout,
    tokio::{
        self,
        io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt},
        net::{TcpListener, TcpStream},
        sync::{Mutex, Notify, OwnedSemaphorePermit, RwLock, Semaphore},
        time::{interval, Duration},
    },
    ResultType,
};
use ipnetwork::IpNetwork;
use libsodium_rs::crypto_sign as sign;
use std::{
    collections::{hash_map::Entry, HashMap, HashSet},
    io::prelude::*,
    io::Error,
    net::{IpAddr, SocketAddr},
    pin::Pin,
    sync::{
        atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering},
        Arc, Mutex as StdMutex,
    },
    time::Instant,
};
use tokio_tungstenite::tungstenite;

use crate::metrics;

type Usage = (usize, usize, usize, usize);

/// One active pair's usage counters. The relay task updates them through its
/// own `Arc` and the admin `usage` command only reads them, so pairs never
/// serialize on the usage map: the map is locked only when a pair starts or
/// ends, not once per second per pair.
#[derive(Default)]
struct UsageEntry {
    elapsed_ms: AtomicUsize,
    total_bits: AtomicUsize,
    highest_kbps: AtomicUsize,
    speed_kbps: AtomicUsize,
}

impl UsageEntry {
    fn store(&self, (elapsed, total, highest, speed): Usage) {
        self.elapsed_ms.store(elapsed, Ordering::Relaxed);
        self.total_bits.store(total, Ordering::Relaxed);
        self.highest_kbps.store(highest, Ordering::Relaxed);
        self.speed_kbps.store(speed, Ordering::Relaxed);
    }

    /// Point-in-time values; the fields are written one by one, so a reader
    /// may see two adjacent samples mixed. They are diagnostics, not a
    /// transactional snapshot (the metrics document says the same).
    fn snapshot(&self) -> Usage {
        (
            self.elapsed_ms.load(Ordering::Relaxed),
            self.total_bits.load(Ordering::Relaxed),
            self.highest_kbps.load(Ordering::Relaxed),
            self.speed_kbps.load(Ordering::Relaxed),
        )
    }
}

/// A handshake slot that maintains the exported gauge atomically.
///
/// The slot is dropped once the relay request is registered, long before a
/// session ends, so the gauge cannot be updated only when the task finishes.
/// Increments and decrements avoid a read-then-store race between concurrent
/// tasks; the gauge is initialized to the full permit count at startup.
struct HandshakePermit {
    permit: Option<OwnedSemaphorePermit>,
}

impl HandshakePermit {
    fn new(permit: OwnedSemaphorePermit) -> Self {
        metrics::METRICS.hbbr.handshake_slots_available.dec();
        Self {
            permit: Some(permit),
        }
    }
}

impl Drop for HandshakePermit {
    fn drop(&mut self) {
        drop(self.permit.take());
        metrics::METRICS.hbbr.handshake_slots_available.inc();
    }
}

const DEFAULT_MAX_RELAY_CONNECTIONS: usize = 4096;
// Match the native listener backlog. Handshakes must have independent capacity
// to finish pairs whose session slots have already been reserved.
const MAX_RELAY_HANDSHAKES: usize = 128;

/// How long an HBBS-issued relay grant stays usable, and the longest a first
/// relay leg is parked waiting for its peer. HBBS records the authorized
/// attempt for the same 30 seconds and HBBR parks a leg for at most the
/// grant's remaining lifetime, so pairing cannot outlive the authorization it
/// came from.
const GRANT_TTL: Duration = Duration::from_secs(30);

/// Upper bound of stored grants. Each entry is a uuid and a few small fields;
/// the cap keeps a flood of pushes from growing the map without limit.
/// Expired entries are purged on every access, and at the cap the entry
/// closest to expiry is evicted. With the 30 s TTL this also means one
/// admitted client can evict other in-flight parked legs' grants by pushing
/// enough of its own.
const MAX_GRANTS: usize = 4096;

/// Protective floor of the distinct relay scope counter bound. The effective
/// bound is `max(this, RELAY_MAX_ACTIVE_PAIRS)`: entries exist only while a
/// commercial pair is active and every active commercial pair owns at least
/// one entry, so raising the pair cap must raise the map bound with it instead
/// of silently rejecting new scopes at the old value.
const DEFAULT_MAX_SCOPE_ENTRIES: usize = 4096;
static MAX_SCOPE_ENTRIES: AtomicUsize = AtomicUsize::new(DEFAULT_MAX_SCOPE_ENTRIES);

/// Shared scope key of anonymous Free pairs: their grant carries no scope and
/// they all share one global pool.
const ANONYMOUS_SCOPE: &str = "anonymous";

/// Protective starting default of the shared anonymous pool cap. It is a
/// deployment knob (`RELAY_ANON_FREE_CHANNELS`), not a final tariff.
const DEFAULT_ANON_FREE_CHANNELS: usize = 8;

/// Resolve the shared anonymous pool cap.
///
/// Unlike the identified per-user relay caps, `0` here is not "no cap": the
/// anonymous pool has no identity to charge, so removing its cap would let
/// unauthenticated clients consume the whole relay, and reading `0` as "zero
/// channels" would deny every anonymous relay. An empty, explicit `0` or an
/// invalid value therefore keeps the protective default and is logged; only a
/// positive value changes the pool.
fn anon_free_channels(raw: Option<String>) -> usize {
    match raw {
        None => DEFAULT_ANON_FREE_CHANNELS,
        Some(raw) if raw.trim().is_empty() => DEFAULT_ANON_FREE_CHANNELS,
        Some(raw) => match raw.trim().parse::<usize>() {
            Ok(value) if value > 0 => value,
            _ => {
                log::warn!(
                    "Invalid RELAY_ANON_FREE_CHANNELS={raw:?}: 0 is not \"no cap\" for the anonymous pool; using protective default {DEFAULT_ANON_FREE_CHANNELS}"
                );
                DEFAULT_ANON_FREE_CHANNELS
            }
        },
    }
}

/// One relay authorization pushed by HBBS: which target registration and
/// subject the session was admitted for, when it stops being valid and the
/// bounded commercial context of the admission. The target and subject are
/// audit context: the stock relay wire carries no verifiable identifier to
/// check them against the legs. The commercial context is advisory caps; it
/// never authorizes a pair by itself.
struct RelayGrant {
    target_guid: [u8; 16],
    subject_id: u32,
    expires: Instant,
    /// `None` is the legacy grant: no commercial context, no caps.
    commercial: Option<RelayGrantContext>,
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
    /// Last full expiry sweep, so per-leg lookups do not each scan the map.
    /// Expiry is still checked on every use: the sweep only bounds memory.
    last_purge: Option<Instant>,
}

/// Minimum interval between two full expiry sweeps of a bounded map. Lookups
/// check their own entry's expiry, so a delayed sweep can only retain an
/// expired entry's memory, never make it usable.
const GRANT_PURGE_INTERVAL: Duration = Duration::from_secs(1);

impl RelayGrants {
    fn purge(&mut self, now: Instant) {
        self.last_purge = Some(now);
        self.entries.retain(|_, grant| grant.expires > now);
    }

    fn purge_if_due(&mut self, now: Instant) {
        if self
            .last_purge
            .is_some_and(|last| now.duration_since(last) < GRANT_PURGE_INTERVAL)
        {
            return;
        }
        self.purge(now);
    }

    fn insert(
        &mut self,
        uuid: &str,
        target_guid: [u8; 16],
        subject_id: u32,
        commercial: Option<RelayGrantContext>,
        now: Instant,
    ) -> GrantInsert {
        // The growth point sweeps unconditionally; lookups are time-gated.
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
                commercial,
            },
        );
        GrantInsert::Created
    }

    /// The live grant for `uuid`: an expired entry is absent even when the
    /// gated sweep has not removed it yet.
    fn live(&self, uuid: &str, now: Instant) -> Option<&RelayGrant> {
        self.entries.get(uuid).filter(|grant| grant.expires > now)
    }

    /// Scope request of the live grant for `uuid`, if it carries a commercial
    /// context. It peeks without consuming, so a pair rejected by a scope cap
    /// leaves the parked leg and its grant usable. A repeated push is a
    /// duplicate: the first context wins, exactly like the target.
    fn scope_request(&mut self, uuid: &str, now: Instant) -> Option<RelayScopeRequest> {
        self.purge_if_due(now);
        let commercial = self.live(uuid, now)?.commercial.as_ref()?;
        Some(commercial.scope_request())
    }

    /// Time left on the grant for `uuid`, or `None` when it is absent or
    /// expired. A first leg is parked for at most this long.
    fn remaining(&mut self, uuid: &str, now: Instant) -> Option<Duration> {
        self.purge_if_due(now);
        self.live(uuid, now)
            .map(|grant| grant.expires.saturating_duration_since(now))
    }

    /// Take the live grant for `uuid`. The caller holds the grants lock, so
    /// two legs cannot both consume it.
    fn consume(&mut self, uuid: &str, now: Instant) -> Option<RelayGrant> {
        self.purge_if_due(now);
        match self.entries.remove(uuid) {
            Some(grant) if grant.expires > now => Some(grant),
            // Expired: never usable, and removing it reclaims it now.
            Some(_) => None,
            None => None,
        }
    }
}

/// A first relay leg parked waiting for its peer. The generation names this
/// exact park so its expiry sleeper removes only its own leg, never a newer
/// leg that took the same uuid after the grant was re-issued.
struct ParkedLeg {
    stream: Box<dyn StreamTrait>,
    generation: u64,
    /// The half-pair's capacity reservations. They follow the socket when the
    /// second leg takes it for relaying instead of staying behind in the
    /// waiting task.
    pending: AdmissionGuard,
    admission: ConnectionAdmission,
}

lazy_static::lazy_static! {
    static ref PEERS: Mutex<HashMap<String, ParkedLeg>> = Default::default();
    static ref USAGE: RwLock<HashMap<String, Arc<UsageEntry>>> = Default::default();
    static ref BLACKLIST: RwLock<HashSet<String>> = Default::default();
    static ref BLOCKLIST: RwLock<HashSet<String>> = Default::default();
    static ref GRANTS: Mutex<RelayGrants> = Default::default();
    static ref ADMISSION: Arc<Admission> = Arc::new(Admission::new(AdmissionLimits::default()));
}

/// Source of each parked leg's generation: every park takes a fresh value, so
/// a stale sleeper can tell its own leg from a newer one under the same uuid.
static PARK_GENERATION: AtomicU64 = AtomicU64::new(0);

static DOWNGRADE_THRESHOLD_100: AtomicUsize = AtomicUsize::new(66); // 0.66
static DOWNGRADE_START_CHECK: AtomicUsize = AtomicUsize::new(1_800_000); // in ms
static LIMIT_SPEED: AtomicUsize = AtomicUsize::new(24 * 1024 * 1024); // in bit/s
static TOTAL_BANDWIDTH: AtomicUsize = AtomicUsize::new(1024 * 1024 * 1024); // in bit/s
static SINGLE_BANDWIDTH: AtomicUsize = AtomicUsize::new(32 * 1024 * 1024); // in bit/s
/// Cap of the shared anonymous Free pool when commercial mode is on.
static ANON_FREE_CHANNELS: AtomicUsize = AtomicUsize::new(DEFAULT_ANON_FREE_CHANNELS);
const BLACKLIST_FILE: &str = "blacklist.txt";
const BLOCKLIST_FILE: &str = "blocklist.txt";

// Use the same address conversion for peers and configured list entries.
// This mirrors the existing listener-side try_into_v4 behavior.
fn relay_ip_key(addr: SocketAddr) -> String {
    hbb_common::try_into_v4(addr).ip().to_string()
}

fn normalize_relay_ip(value: &str) -> String {
    value
        .parse::<IpAddr>()
        .map(|ip| relay_ip_key(SocketAddr::new(ip, 0)))
        .unwrap_or_else(|_| value.to_owned())
}

// Admission defaults. These are protective infrastructure bounds, not
// licensing quotas; they are independent of any commercial entitlement.
// 4096 is the released HBBR connection default.
const DEFAULT_MAX_CONNECTIONS: usize = 4096;
const DEFAULT_MAX_PENDING_PAIRS: usize = 512;
const DEFAULT_MAX_ACTIVE_PAIRS: usize = 1024;
const DEFAULT_MAX_CONNECTIONS_PER_IP: usize = 128;

// The first rendezvous message must arrive within this window.
const FIRST_MESSAGE_TIMEOUT_MS: u64 = 30_000;
// The first message of a relay connection is a small RequestRelay control
// message. Match the upstream pre-pair TCP request limit: 128 KiB is far above
// anything legitimate and bounds what a peer can buffer before it is paired.
const FIRST_MESSAGE_MAX_BYTES: usize = 128 << 10;
// A write that makes no progress for this long is a stalled peer: abort the
// session instead of holding its socket and limiter forever.
const RELAY_WRITE_STALL_TIMEOUT: Duration = Duration::from_secs(30);
// Relay payload after pairing, for the framed TCP side. 64 MiB matches
// tungstenite's default WebSocket message bound; raw mode is unaffected.
const RELAY_DATA_MAX_BYTES: usize = 64 * 1024 * 1024;

fn parse_max_relay_connections(name: &str, value: &str) -> ResultType<usize> {
    match value.parse::<usize>() {
        Ok(n) if (2..=Semaphore::MAX_PERMITS).contains(&n) => Ok(n),
        _ => bail!(
            "{name} must be an integer in 2..={}",
            Semaphore::MAX_PERMITS
        ),
    }
}

/// Resolve the shared relay connection budget. `RELAY_MAX_CONNECTIONS` is the
/// canonical name and takes precedence when both names are set;
/// `MAX_RELAY_CONNECTIONS` is the released name kept for existing deployments.
fn relay_max_connections(canonical: Option<String>, released: Option<String>) -> ResultType<usize> {
    if let Some(value) = canonical {
        return parse_max_relay_connections("RELAY_MAX_CONNECTIONS", &value);
    }
    match released {
        Some(value) => parse_max_relay_connections("MAX_RELAY_CONNECTIONS", &value),
        None => Ok(DEFAULT_MAX_CONNECTIONS),
    }
}

static ADMISSION_REJECTIONS: crate::common::DropCounter =
    crate::common::DropCounter::new("admission rejection");

/// Cumulative aggregate counters exported by the `metrics` admin command.
/// Updated with one relaxed add per event or relayed chunk: no locks, no
/// database, no per-packet logging.
static RELAY_SESSIONS_TOTAL: AtomicU64 = AtomicU64::new(0);
static RELAY_BYTES_TOTAL: AtomicU64 = AtomicU64::new(0);
static DOWNGRADED_SESSIONS_TOTAL: AtomicU64 = AtomicU64::new(0);

/// Log an admission rejection at a bounded rate: only the first and every
/// `DROP_LOG_EVERY`th one, so a connection flood cannot flood the log.
fn log_admission_rejection(reason: &str, addr: SocketAddr) {
    ADMISSION_REJECTIONS.record_with(|total| {
        format!(
            "admission rejected: {} from {}, {} so far",
            reason, addr, total
        )
    });
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
struct AdmissionLimits {
    max_connections: usize,
    max_pending_pairs: usize,
    max_active_pairs: usize,
    max_connections_per_ip: usize,
}

impl Default for AdmissionLimits {
    fn default() -> Self {
        Self {
            max_connections: DEFAULT_MAX_CONNECTIONS,
            max_pending_pairs: DEFAULT_MAX_PENDING_PAIRS,
            max_active_pairs: DEFAULT_MAX_ACTIVE_PAIRS,
            max_connections_per_ip: DEFAULT_MAX_CONNECTIONS_PER_IP,
        }
    }
}

#[derive(Default)]
struct AdmissionState {
    limits: AdmissionLimits,
    connections: usize,
    pending: usize,
    active: usize,
    per_ip: HashMap<IpAddr, usize>,
}

/// Bounded relay admission state. Counters are guarded by a short-lived
/// standard mutex; guards release them from `Drop`, so every exit path
/// (pairing, timeout, socket error, task end) returns the capacity.
struct Admission {
    state: StdMutex<AdmissionState>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
struct AdmissionSnapshot {
    connections: usize,
    pending: usize,
    active: usize,
    per_ip: Vec<(IpAddr, usize)>,
    limits: AdmissionLimits,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Slot {
    Connection,
    Ip(IpAddr),
    Pending,
    Active,
}

/// Idempotent capacity reservation. `release` may be called explicitly and
/// is also called from `Drop`; the second release is a no-op.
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
                if let Entry::Occupied(mut entry) = state.per_ip.entry(ip) {
                    let count = entry.get_mut();
                    *count = count.saturating_sub(1);
                    if *count == 0 {
                        entry.remove();
                    }
                }
            }
            Slot::Pending => state.pending = state.pending.saturating_sub(1),
            Slot::Active => state.active = state.active.saturating_sub(1),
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
        let limit = state.limits.max_connections_per_ip;
        if state.per_ip.get(&ip).copied().unwrap_or(0) >= limit {
            return Err("per-ip connection cap");
        }
        *state.per_ip.entry(ip).or_insert(0) += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Ip(ip)))
    }

    fn try_pending(self: &Arc<Self>) -> Result<AdmissionGuard, &'static str> {
        let mut state = lock_admission(&self.state);
        if state.pending >= state.limits.max_pending_pairs {
            return Err("pending cap");
        }
        state.pending += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Pending))
    }

    fn try_active(self: &Arc<Self>) -> Result<AdmissionGuard, &'static str> {
        let mut state = lock_admission(&self.state);
        if state.active >= state.limits.max_active_pairs {
            return Err("active cap");
        }
        state.active += 1;
        Ok(AdmissionGuard::new(self.clone(), Slot::Active))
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
            pending: state.pending,
            active: state.active,
            per_ip,
            limits: state.limits,
        }
    }
}

fn admission() -> Arc<Admission> {
    ADMISSION.clone()
}

// ---- Fair share of the total relay bandwidth ----
//
// The total limiter stays the hard aggregate ceiling. On top of it the Free
// class has one aggregate pool, so a Pro pair is never starved by Free load:
//
//   reserved = min(total * max_reserved_share, pro_pairs * pro_pair_cap)
//              when pro_pairs > 0, else 0
//   free_cap = total - reserved (at least one bit)
//
// Pro pairs consume only the total limiter (plus their per-pair limiter);
// Free pairs consume the Free pool and then the total limiter. Since the Free
// pool never exceeds `total - reserved`, at least `reserved` of the total
// stays available to Pro. With no connected Pro pair the reservation is zero
// and Free may use the whole total. There is no absolute priority and no
// session is ever terminated: the pools only schedule bandwidth, they never
// reject.
//
// This is a protective starting policy, tuned after measurements, not a
// tariff.

/// Default share of the total that may be reserved for Pro pairs. A
/// deployment knob (`RELAY_PRO_RESERVED_SHARE`), not a tariff.
const DEFAULT_PRO_RESERVED_SHARE: f64 = 0.5;
/// Largest configurable reserved share: the Free pool always keeps at least
/// 1% of the total.
const MAX_PRO_RESERVED_SHARE: f64 = 0.99;
/// Hysteresis denominator: a reservation changes only when the target differs
/// from the applied one by more than 1% of the total...
const FAIR_SHARE_HYSTERESIS_DIVISOR: usize = 100;
/// ...and by more than a quarter of one Pro pair cap, so the first Pro pair
/// always reserves even when the total is small.
const FAIR_SHARE_HYSTERESIS_PAIR_DIVISOR: usize = 4;
/// Minimum interval between demand-driven recomputations. A later class
/// change marks the state pending and is applied by the next relay tick.
const FAIR_SHARE_REFRESH: Duration = Duration::from_secs(1);

/// Class of one active relay pair for the bandwidth pools. A grant without a
/// commercial context is Free: never Pro on doubt.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum RelayPairClass {
    Free,
    Pro,
}

impl RelayPairClass {
    fn from_grant_class(class: Option<RelayGrantClass>) -> Self {
        match class {
            Some(RelayGrantClass::Pro) => Self::Pro,
            _ => Self::Free,
        }
    }
}

/// Computed aggregate bandwidth caps in bit/s.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
struct FairShareCaps {
    /// Bandwidth kept for Pro pairs.
    reserved: usize,
    /// Cap of the Free pool: `total - reserved`.
    free: usize,
}

/// One fair-share computation, pure and total.
///
/// `total` is the hard aggregate ceiling, `pro_pairs` the active Pro pairs,
/// `pro_pair_cap` the per-pair Pro ceiling, `max_reserved_share` the configured
/// share (clamped to `0..=MAX_PRO_RESERVED_SHARE`, a non-finite value means the
/// default) and `previous_reserved` the applied reservation for hysteresis.
/// The result is never negative, never reserves more than the total and keeps
/// at least one bit for Free while the total is positive.
fn fair_share_caps(
    total: usize,
    pro_pairs: usize,
    pro_pair_cap: usize,
    max_reserved_share: f64,
    previous_reserved: usize,
) -> FairShareCaps {
    if total == 0 {
        return FairShareCaps::default();
    }
    let share = if max_reserved_share.is_finite() {
        max_reserved_share.clamp(0.0, MAX_PRO_RESERVED_SHARE)
    } else {
        DEFAULT_PRO_RESERVED_SHARE
    };
    // Floor, so a reservation never exceeds the configured share and the Free
    // pool keeps at least one bit whenever the total is positive.
    let share_cap = (total as f64 * share) as usize;
    let target = if pro_pairs == 0 {
        0
    } else {
        pro_pairs
            .saturating_mul(pro_pair_cap)
            .min(share_cap)
            .min(total)
    };
    let hysteresis = (total / FAIR_SHARE_HYSTERESIS_DIVISOR)
        .min(pro_pair_cap / FAIR_SHARE_HYSTERESIS_PAIR_DIVISOR)
        .max(1);
    let reserved = if pro_pairs == 0 {
        // No Pro pair is connected: nothing is reserved. Hysteresis only
        // smooths changes while Pro pairs exist; it must not keep a
        // reservation after the last one left.
        0
    } else if target.abs_diff(previous_reserved) > hysteresis {
        target
    } else {
        // A held value obeys the current bounds too: after a total decrease
        // it must not pin the Free pool below the configured share.
        previous_reserved.min(share_cap).min(total)
    };
    FairShareCaps {
        reserved,
        // Keep at least one bit for Free: the limiter needs a positive speed,
        // and a zero Free pool would only be expressible as "unlimited".
        free: total.saturating_sub(reserved).max(1),
    }
}

/// Mutable fair-share state, guarded by a short-lived standard mutex. No await
/// ever runs while it is held and it is never taken while another relay lock
/// is held, so the lock order stays acyclic.
struct FairShareState {
    max_reserved_share: f64,
    free_pairs: usize,
    pro_pairs: usize,
    reserved: usize,
    free_cap: usize,
    last_update: Instant,
    /// A class-count change was rate-limited and still needs to be applied.
    pending: bool,
}

impl FairShareState {
    /// Recompute and apply the caps. `force` bypasses the refresh interval.
    /// The limiter's own lock is only ever taken after this state lock, never
    /// the other way round.
    fn recompute(&mut self, total: usize, pro_pair_cap: usize, limiter: &Limiter, force: bool) {
        let now = Instant::now();
        if !force && now.duration_since(self.last_update) < FAIR_SHARE_REFRESH {
            self.pending = true;
            return;
        }
        self.pending = false;
        self.last_update = now;
        let caps = fair_share_caps(
            total,
            self.pro_pairs,
            pro_pair_cap,
            self.max_reserved_share,
            self.reserved,
        );
        self.reserved = caps.reserved;
        self.free_cap = caps.free;
        // Always apply the value, even for a zero target: a stale larger Free
        // pool must not survive. The cap is clamped to at least one bit
        // because a limiter needs a positive speed.
        limiter.set_speed_limit(caps.free.max(1) as f64);
    }
}

/// The Free-pool limiter and its policy state. The limiter is shared by every
/// Free pair, exactly like the total limiter is shared by every pair.
struct FairShare {
    state: StdMutex<FairShareState>,
    free_limiter: Limiter,
}

impl FairShare {
    fn new(total: usize) -> Self {
        Self {
            state: StdMutex::new(FairShareState {
                max_reserved_share: DEFAULT_PRO_RESERVED_SHARE,
                free_pairs: 0,
                pro_pairs: 0,
                reserved: 0,
                free_cap: total,
                last_update: Instant::now(),
                pending: false,
            }),
            // A limiter needs a positive speed; the configuration never
            // yields zero (both setters reject it), so this is defensive.
            free_limiter: <Limiter>::new(total.max(1) as f64),
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, FairShareState> {
        self.state
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    /// Recompute from the current settings. They are read under the state
    /// lock, and the admin setters store them under the same lock, so a
    /// recompute never mixes a new total with an old per-pair cap.
    fn recompute_current(&self, force: bool) {
        let mut state = self.lock();
        state.recompute(
            TOTAL_BANDWIDTH.load(Ordering::SeqCst),
            SINGLE_BANDWIDTH.load(Ordering::SeqCst),
            &self.free_limiter,
            force,
        );
    }

    /// Test-only seam: apply an explicit configuration without touching the
    /// process-wide bandwidth settings other tests also read.
    #[cfg(test)]
    fn recompute_with(&self, total: usize, pro_pair_cap: usize, force: bool) {
        self.lock()
            .recompute(total, pro_pair_cap, &self.free_limiter, force);
    }

    /// Apply a new total bandwidth under the state lock.
    fn set_total(&self, total: usize) {
        let mut state = self.lock();
        TOTAL_BANDWIDTH.store(total, Ordering::SeqCst);
        state.recompute(
            total,
            SINGLE_BANDWIDTH.load(Ordering::SeqCst),
            &self.free_limiter,
            true,
        );
    }

    /// Apply a new per-pair bandwidth under the state lock.
    fn set_single(&self, cap: usize) {
        let mut state = self.lock();
        SINGLE_BANDWIDTH.store(cap, Ordering::SeqCst);
        state.recompute(
            TOTAL_BANDWIDTH.load(Ordering::SeqCst),
            cap,
            &self.free_limiter,
            true,
        );
    }

    /// Count one active pair of `class` and apply the resulting caps.
    fn acquire(&self, class: RelayPairClass) -> FairShareGuard {
        let mut state = self.lock();
        let total = TOTAL_BANDWIDTH.load(Ordering::SeqCst);
        let pro_pair_cap = SINGLE_BANDWIDTH.load(Ordering::SeqCst);
        match class {
            RelayPairClass::Free => state.free_pairs += 1,
            RelayPairClass::Pro => state.pro_pairs += 1,
        }
        state.recompute(total, pro_pair_cap, &self.free_limiter, false);
        FairShareGuard { class }
    }

    /// Release one active pair of `class`. The last pair always applies its
    /// change immediately, so an idle relay returns the whole total to Free.
    fn release(&self, class: RelayPairClass) {
        let mut state = self.lock();
        let total = TOTAL_BANDWIDTH.load(Ordering::SeqCst);
        let pro_pair_cap = SINGLE_BANDWIDTH.load(Ordering::SeqCst);
        match class {
            RelayPairClass::Free => state.free_pairs = state.free_pairs.saturating_sub(1),
            RelayPairClass::Pro => state.pro_pairs = state.pro_pairs.saturating_sub(1),
        }
        let idle = state.free_pairs == 0 && state.pro_pairs == 0;
        state.recompute(total, pro_pair_cap, &self.free_limiter, idle);
    }

    fn snapshot(&self) -> FairShareSnapshot {
        let state = self.lock();
        FairShareSnapshot {
            max_reserved_share: state.max_reserved_share,
            free_pairs: state.free_pairs,
            pro_pairs: state.pro_pairs,
            reserved: state.reserved,
            free_cap: state.free_cap,
        }
    }
}

/// Aggregate fair-share view for `metrics` and `limits`: counts and caps only.
#[derive(Clone, Copy, Debug, PartialEq)]
struct FairShareSnapshot {
    max_reserved_share: f64,
    free_pairs: usize,
    pro_pairs: usize,
    reserved: usize,
    free_cap: usize,
}

lazy_static::lazy_static! {
    static ref FAIR_SHARE: FairShare =
        FairShare::new(TOTAL_BANDWIDTH.load(Ordering::SeqCst));
}

fn fair_share() -> &'static FairShare {
    &FAIR_SHARE
}

/// Recompute the caps from the current totals and class counts.
fn fair_share_recompute(force: bool) {
    fair_share().recompute_current(force);
}

/// Apply a change that the refresh interval deferred, if any.
fn fair_share_flush_pending() {
    // Bind first: the state lock is released before recomputing takes it.
    let pending = fair_share().lock().pending;
    if pending {
        fair_share_recompute(false);
    }
}

/// One active pair's class reservation. Released on every relay exit path;
/// the Drop recomputes the pools.
struct FairShareGuard {
    class: RelayPairClass,
}

impl FairShareGuard {
    fn acquire(class: RelayPairClass) -> Self {
        fair_share().acquire(class)
    }
}

impl Drop for FairShareGuard {
    fn drop(&mut self) {
        fair_share().release(self.class);
    }
}

/// One scope reservation request derived from a grant's commercial context.
struct RelayScopeRequest {
    key: String,
    /// `None` means no commercial channel cap; the pair is still tracked for
    /// the aggregate metrics.
    limit: Option<usize>,
    class: RelayGrantClass,
    anonymous: bool,
}

impl RelayGrantContext {
    /// Resolve the counter key and enforced cap of this grant. A grant with a
    /// scope is keyed by that opaque id; an anonymous Free grant shares one
    /// global pool whose cap is HBBR's own configuration.
    fn scope_request(&self) -> RelayScopeRequest {
        match &self.scope {
            Some(scope) => RelayScopeRequest {
                key: scope.clone(),
                limit: self.channels.map(|channels| channels as usize),
                class: self.class,
                anonymous: false,
            },
            None => RelayScopeRequest {
                key: ANONYMOUS_SCOPE.to_owned(),
                limit: Some(ANON_FREE_CHANNELS.load(Ordering::SeqCst)),
                class: RelayGrantClass::Free,
                anonymous: true,
            },
        }
    }
}

/// Per-scope active relay pair counters plus class gauges for the aggregate
/// metrics. Guarded by a short-lived standard mutex; entries exist only while
/// a commercial pair is active and are removed at zero.
#[derive(Default)]
struct RelayScopes {
    entries: HashMap<String, usize>,
    free_pairs: usize,
    pro_pairs: usize,
    anonymous_pairs: usize,
    rejections: usize,
}

/// Aggregate view of [`RelayScopes`]: counts only, no scope id.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
struct RelayScopeSnapshot {
    entries: usize,
    free_pairs: usize,
    pro_pairs: usize,
    anonymous_pairs: usize,
    rejections: usize,
}

lazy_static::lazy_static! {
    static ref RELAY_SCOPES: StdMutex<RelayScopes> = StdMutex::new(RelayScopes::default());
}

fn lock_relay_scopes() -> std::sync::MutexGuard<'static, RelayScopes> {
    RELAY_SCOPES
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner())
}

fn relay_scope_snapshot() -> RelayScopeSnapshot {
    let scopes = lock_relay_scopes();
    RelayScopeSnapshot {
        entries: scopes.entries.len(),
        free_pairs: scopes.free_pairs,
        pro_pairs: scopes.pro_pairs,
        anonymous_pairs: scopes.anonymous_pairs,
        rejections: scopes.rejections,
    }
}

/// Idempotent scope reservation. `release` may be called explicitly and is
/// also called from `Drop`, so every relay exit path returns the slot; the
/// second release is a no-op. The lock is never held across an await.
struct RelayScopeGuard {
    key: String,
    class: RelayGrantClass,
    anonymous: bool,
    released: bool,
}

impl RelayScopeGuard {
    fn acquire(request: RelayScopeRequest) -> Result<Self, &'static str> {
        let mut scopes = lock_relay_scopes();
        if let Some(limit) = request.limit {
            if scopes.entries.get(&request.key).copied().unwrap_or(0) >= limit {
                scopes.rejections += 1;
                return Err("relay channel cap");
            }
        }
        if !scopes.entries.contains_key(&request.key)
            && scopes.entries.len() >= MAX_SCOPE_ENTRIES.load(Ordering::SeqCst)
        {
            scopes.rejections += 1;
            return Err("relay scope cap");
        }
        *scopes.entries.entry(request.key.clone()).or_insert(0) += 1;
        match request.class {
            RelayGrantClass::Pro => scopes.pro_pairs += 1,
            RelayGrantClass::Free if request.anonymous => scopes.anonymous_pairs += 1,
            RelayGrantClass::Free => scopes.free_pairs += 1,
        }
        Ok(Self {
            key: request.key,
            class: request.class,
            anonymous: request.anonymous,
            released: false,
        })
    }

    fn release(&mut self) {
        if self.released {
            return;
        }
        self.released = true;
        let mut scopes = lock_relay_scopes();
        let remove = match scopes.entries.get_mut(&self.key) {
            Some(count) => {
                *count = count.saturating_sub(1);
                *count == 0
            }
            None => false,
        };
        if remove {
            scopes.entries.remove(&self.key);
        }
        match self.class {
            RelayGrantClass::Pro => scopes.pro_pairs = scopes.pro_pairs.saturating_sub(1),
            RelayGrantClass::Free if self.anonymous => {
                scopes.anonymous_pairs = scopes.anonymous_pairs.saturating_sub(1)
            }
            RelayGrantClass::Free => scopes.free_pairs = scopes.free_pairs.saturating_sub(1),
        }
    }
}

impl Drop for RelayScopeGuard {
    fn drop(&mut self) {
        self.release();
    }
}

/// The connection and per-IP reservations of one accepted socket. They are
/// moved (never cloned) between the accepting task, a pending entry and the
/// pairing task that relays the socket, so each connection is counted exactly
/// once for exactly as long as its socket lives.
struct ConnectionAdmission {
    _connection: AdmissionGuard,
    _ip: AdmissionGuard,
}

/// Reserve the connection and per-IP slots for one accepted socket before its
/// handshake or first message is read, so a peer that stalls either is still
/// bounded by the caps.
fn reserve_connection(
    admission: &Arc<Admission>,
    addr: SocketAddr,
) -> Result<ConnectionAdmission, &'static str> {
    let connection = admission.try_connection()?;
    let ip = admission.try_ip(hbb_common::try_into_v4(addr).ip())?;
    Ok(ConnectionAdmission {
        _connection: connection,
        _ip: ip,
    })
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

fn load_list_file(file: &str) -> HashSet<String> {
    let mut set = HashSet::new();
    if let Ok(mut handle) = std::fs::File::open(file) {
        let mut contents = String::new();
        if handle.read_to_string(&mut contents).is_ok() {
            for x in contents.split('\n') {
                let ip = x.trim().split(' ').next().unwrap_or_default();
                if !ip.is_empty() {
                    set.insert(normalize_relay_ip(ip));
                }
            }
        }
    }
    set
}

fn insert_ips(set: &mut HashSet<String>, ips: &str) {
    for ip in ips.split('|').filter(|ip| !ip.is_empty()) {
        set.insert(normalize_relay_ip(ip));
    }
}

fn remove_ips(set: &mut HashSet<String>, ips: &str) {
    if ips == "all" {
        set.clear();
    } else {
        for ip in ips.split('|').filter(|ip| !ip.is_empty()) {
            set.remove(&normalize_relay_ip(ip));
        }
    }
}

// Insert IP(s) ('|'-separated) into `set`, then persist atomically. Co-locating the
// mutation with the disk write means a new call site cannot forget to persist.
async fn set_insert(file: &str, set: &RwLock<HashSet<String>>, ips: &str) {
    insert_ips(&mut *set.write().await, ips); // the guard drops at the end of the statement
    write_set_to_file(file, set).await;
}

// Remove IP(s) ('|'-separated), or clear the whole set when `ips == "all"`, then
// persist atomically.
async fn set_remove(file: &str, set: &RwLock<HashSet<String>>, ips: &str) {
    remove_ips(&mut *set.write().await, ips);
    write_set_to_file(file, set).await;
}

async fn apply_list_command(
    blacklist: &RwLock<HashSet<String>>,
    blocklist: &RwLock<HashSet<String>>,
    cmd: &str,
    arg: &str,
) {
    match cmd {
        "blacklist-add" | "ba" => insert_ips(&mut *blacklist.write().await, arg),
        "blacklist-remove" | "br" => remove_ips(&mut *blacklist.write().await, arg),
        "blocklist-add" | "Ba" => insert_ips(&mut *blocklist.write().await, arg),
        "blocklist-remove" | "Br" => remove_ips(&mut *blocklist.write().await, arg),
        _ => {}
    }
}

// In managed mode the validated snapshot is the complete relay-list policy:
// ignored legacy files must not resurrect entries, and the legacy files are
// rewritten to match the snapshot state. Without a snapshot keep reading the
// legacy files for standalone binary compatibility.
async fn initialize_relay_lists(
    policy: Option<&[(&str, &str)]>,
    blacklist_file: &str,
    blocklist_file: &str,
    blacklist: &RwLock<HashSet<String>>,
    blocklist: &RwLock<HashSet<String>>,
) {
    match policy {
        Some(policy) => {
            blacklist.write().await.clear();
            blocklist.write().await.clear();
            for (cmd, arg) in policy {
                apply_list_command(blacklist, blocklist, cmd, arg).await;
            }
            write_set_to_file(blacklist_file, blacklist).await;
            write_set_to_file(blocklist_file, blocklist).await;
        }
        None => {
            *blacklist.write().await = load_list_file(blacklist_file);
            *blocklist.write().await = load_list_file(blocklist_file);
        }
    }
}

#[tokio::main(flavor = "multi_thread")]
pub async fn start(port: &str, key: &str) -> ResultType<()> {
    crate::common::init_start_time();
    // Load and validate the managed snapshot before opening listeners or
    // mutating policy state: a missing or malformed snapshot must abort with
    // its own diagnostic instead of starting with stale defaults.
    let startup_commands = crate::startup::load_commands()?;
    let startup_policy = match &startup_commands {
        Some(commands) => Some(crate::startup::validate_relay_commands(commands)?),
        None => None,
    };
    // Validate limits before opening listeners or touching key state: an
    // invalid value must abort startup with its own diagnostic.
    check_params()?;
    let max_connections = match std::env::var("MAX_RELAY_CONNECTIONS") {
        Ok(value) => parse_max_relay_connections("MAX_RELAY_CONNECTIONS", &value)?,
        Err(std::env::VarError::NotPresent) => DEFAULT_MAX_RELAY_CONNECTIONS,
        Err(err) => return Err(err.into()),
    };
    let handshakes = Arc::new(Semaphore::new(max_connections.min(MAX_RELAY_HANDSHAKES)));
    metrics::METRICS
        .hbbr
        .handshake_slots_available
        .set(handshakes.available_permits() as u64);
    log::info!("MAX_RELAY_CONNECTIONS={max_connections}");
    let metrics_config = metrics::MetricsConfig::parse(
        "HBBR_METRICS_PORT",
        &get_arg_or("hbbr-metrics-port", String::new()),
        &get_arg_or("metrics-addr", String::new()),
    )?;
    // Fail before opening listeners on an invalid proxy list. Entries are IP
    // addresses or CIDR networks; empty trusts no peer.
    let trusted_proxies = Arc::new(parse_trusted_proxies(&get_arg("trusted-proxies"))?);
    log::info!("TRUSTED_PROXIES: {:?}", trusted_proxies);
    let key = get_server_sk(key)?;
    let limiter = <Limiter>::new(TOTAL_BANDWIDTH.load(Ordering::SeqCst) as _);
    initialize_relay_lists(
        startup_policy.as_deref(),
        BLACKLIST_FILE,
        BLOCKLIST_FILE,
        &BLACKLIST,
        &BLOCKLIST,
    )
    .await;
    log::info!(
        "#blacklist({}): {}",
        BLACKLIST_FILE,
        BLACKLIST.read().await.len()
    );
    log::info!(
        "#blocklist({}): {}",
        BLOCKLIST_FILE,
        BLOCKLIST.read().await.len()
    );
    // Apply the snapshot's limit commands through the same typed command path
    // the admin CLI uses, so a saved value behaves exactly like a live one.
    if let Some(policy) = &startup_policy {
        for (cmd, arg) in policy {
            if matches!(
                *cmd,
                "downgrade-threshold"
                    | "dt"
                    | "downgrade-start-check"
                    | "t"
                    | "limit-speed"
                    | "ls"
                    | "total-bandwidth"
                    | "tb"
                    | "single-bandwidth"
                    | "sb"
            ) {
                check_cmd(format!("{cmd} {arg}").as_bytes(), limiter.clone()).await;
            }
        }
    }
    let port: u16 = port.parse()?;
    let ws_socket = get_arg("ws-socket");
    let ws_only = parse_ws_only(&get_arg("ws-only"))?;
    if ws_only {
        log::info!("WS_ONLY=Y");
    }
    if !ws_only {
        log::info!("Listening on tcp :{}", port);
    }
    let port2 = port + 2;
    if ws_socket.is_empty() {
        log::info!("Listening on websocket :{}", port2);
    } else {
        log::info!("Listening on websocket unix:{}", ws_socket);
    }
    if let Some(config) = metrics_config {
        metrics::start(metrics::Service::Hbbr, config).await?;
    }
    let main_task = async move {
        loop {
            log::info!("Start");
            // Open the WS endpoint first so an invalid ws-socket fails before
            // the relay port opens.
            let listener2 = listen_ws(&ws_socket, port2).await?;
            let listener = if ws_only {
                None
            } else {
                Some(listen_any(port).await?)
            };
            io_loop(
                listener,
                listener2,
                &key,
                &limiter,
                &handshakes,
                &trusted_proxies,
            )
            .await;
        }
    };
    let listen_signal = crate::common::listen_signal();
    tokio::select!(
        res = main_task => res,
        res = listen_signal => res,
    )
}

fn check_params() -> ResultType<()> {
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
    );
    let anon_channels = anon_free_channels(crate::common::env_with_dash_alias(
        "RELAY_ANON_FREE_CHANNELS",
    ));
    ANON_FREE_CHANNELS.store(anon_channels, Ordering::SeqCst);
    log::info!("RELAY_ANON_FREE_CHANNELS: {}", anon_channels);
    let max_connections = relay_max_connections(
        crate::common::env_with_dash_alias("RELAY_MAX_CONNECTIONS"),
        crate::common::env_with_dash_alias("MAX_RELAY_CONNECTIONS"),
    )?;
    log::info!("MAX_RELAY_CONNECTIONS={max_connections}");
    let limits = AdmissionLimits {
        max_connections,
        max_pending_pairs: crate::common::env_positive_usize(
            "RELAY_MAX_PENDING_PAIRS",
            DEFAULT_MAX_PENDING_PAIRS,
        ),
        max_active_pairs: crate::common::env_positive_usize(
            "RELAY_MAX_ACTIVE_PAIRS",
            DEFAULT_MAX_ACTIVE_PAIRS,
        ),
        max_connections_per_ip: crate::common::env_positive_usize(
            "RELAY_MAX_CONNECTIONS_PER_IP",
            DEFAULT_MAX_CONNECTIONS_PER_IP,
        ),
    };
    log::info!(
        "relay admission limits: connections={}, pending={}, active={}, per-ip={}",
        limits.max_connections,
        limits.max_pending_pairs,
        limits.max_active_pairs,
        limits.max_connections_per_ip
    );
    admission().set_limits(limits);
    // Every active commercial pair owns at least one scope entry: the map
    // bound follows the configured pair cap instead of silently constraining
    // it at the fixed floor.
    let scope_entries = limits.max_active_pairs.max(DEFAULT_MAX_SCOPE_ENTRIES);
    MAX_SCOPE_ENTRIES.store(scope_entries, Ordering::SeqCst);
    log::info!("relay scope entries bound: {}", scope_entries);
    let reserved_share = match std::env::var("RELAY_PRO_RESERVED_SHARE") {
        Ok(raw) => match raw.trim().parse::<f64>() {
            Ok(value) if value.is_finite() && (0.0..=MAX_PRO_RESERVED_SHARE).contains(&value) => {
                value
            }
            _ => {
                log::warn!(
                    "Invalid RELAY_PRO_RESERVED_SHARE={:?}, using default {}",
                    raw,
                    DEFAULT_PRO_RESERVED_SHARE
                );
                DEFAULT_PRO_RESERVED_SHARE
            }
        },
        Err(_) => DEFAULT_PRO_RESERVED_SHARE,
    };
    fair_share().lock().max_reserved_share = reserved_share;
    log::info!("RELAY_PRO_RESERVED_SHARE: {}", reserved_share);
    fair_share_recompute(true);
    Ok(())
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
            "{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n{}\n",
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
            "limits(l)",
            "usage(u)",
            "metrics",
            "relay-grant <uuid> <guid> <subject-id> [<class> <scope> <channels> <bandwidth-kbps>]"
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
            Some(ip) => {
                let ip = normalize_relay_ip(ip);
                res = format!("{}\n", BLACKLIST.read().await.contains(&ip));
            }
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
            Some(ip) => {
                let ip = normalize_relay_ip(ip);
                res = format!("{}\n", BLOCKLIST.read().await.contains(&ip));
            }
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
                    let total = (v * 1024. * 1024.) as usize;
                    limiter.set_speed_limit(total as _);
                    // The reservation is relative to the total: apply it now,
                    // under the fair-share lock, instead of waiting for the
                    // next class change.
                    fair_share().set_total(total);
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
                    // The Pro per-pair ceiling bounds the reservation.
                    fair_share().set_single((v * 1024. * 1024.) as usize);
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
            let entries: Vec<(String, Arc<UsageEntry>)> = USAGE
                .read()
                .await
                .iter()
                .map(|(id, entry)| (id.clone(), entry.clone()))
                .collect();
            let mut tmp: Vec<(String, Usage)> = entries
                .into_iter()
                .map(|(id, entry)| (id, entry.snapshot()))
                .collect();
            // Descending by total bits; integer keys, so the comparison is total.
            tmp.sort_by(|a, b| (b.1).1.cmp(&(a.1).1));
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
        RelayCommand::Limits => {
            let snapshot = admission().snapshot();
            let _ = writeln!(
                res,
                "connections: {}/{}",
                snapshot.connections, snapshot.limits.max_connections
            );
            let _ = writeln!(
                res,
                "pending: {}/{}",
                snapshot.pending, snapshot.limits.max_pending_pairs
            );
            let _ = writeln!(
                res,
                "active: {}/{}",
                snapshot.active, snapshot.limits.max_active_pairs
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
            // Commercial configuration and the computed fair share, same
            // aggregate values as metrics (no scope id, no pair label).
            let fair = fair_share().snapshot();
            let _ = writeln!(
                res,
                "anonymous channels limit: {}",
                ANON_FREE_CHANNELS.load(Ordering::SeqCst)
            );
            let _ = writeln!(res, "pro reserved share: {}", fair.max_reserved_share);
            let _ = writeln!(
                res,
                "free pool: {}/{} bit/s (reserved {}; {} free pairs, {} pro pairs)",
                fair.free_cap,
                TOTAL_BANDWIDTH.load(Ordering::SeqCst),
                fair.reserved,
                fair.free_pairs,
                fair.pro_pairs
            );
        }
        RelayCommand::Metrics => {
            // Aggregate counters only: no session id, IP or pair label is
            // exported. Each value is read under a brief lock or a relaxed
            // atomic load; no lock is held across an await.
            let snapshot = admission().snapshot();
            let scopes = relay_scope_snapshot();
            let usage_entries = USAGE.read().await.len();
            let blacklist_entries = BLACKLIST.read().await.len();
            let blocklist_entries = BLOCKLIST.read().await.len();
            let mut metrics = serde_json::Map::new();
            metrics.insert("version".into(), crate::version::VERSION.into());
            if let Some(uptime) = crate::common::uptime_secs() {
                metrics.insert("uptime_secs".into(), uptime.into());
            }
            metrics.insert("connections".into(), (snapshot.connections as u64).into());
            metrics.insert(
                "connections_limit".into(),
                (snapshot.limits.max_connections as u64).into(),
            );
            metrics.insert("pending".into(), (snapshot.pending as u64).into());
            metrics.insert(
                "pending_limit".into(),
                (snapshot.limits.max_pending_pairs as u64).into(),
            );
            metrics.insert("active".into(), (snapshot.active as u64).into());
            metrics.insert(
                "active_limit".into(),
                (snapshot.limits.max_active_pairs as u64).into(),
            );
            metrics.insert(
                "per_ip_entries".into(),
                (snapshot.per_ip.len() as u64).into(),
            );
            metrics.insert(
                "per_ip_limit".into(),
                (snapshot.limits.max_connections_per_ip as u64).into(),
            );
            metrics.insert("usage_entries".into(), (usage_entries as u64).into());
            metrics.insert(
                "relay_sessions_total".into(),
                RELAY_SESSIONS_TOTAL.load(Ordering::Relaxed).into(),
            );
            metrics.insert(
                "relay_bytes_total".into(),
                RELAY_BYTES_TOTAL.load(Ordering::Relaxed).into(),
            );
            metrics.insert(
                "downgraded_sessions_total".into(),
                DOWNGRADED_SESSIONS_TOTAL.load(Ordering::Relaxed).into(),
            );
            metrics.insert(
                "admission_rejections".into(),
                (ADMISSION_REJECTIONS.total() as u64).into(),
            );
            // Commercial aggregates only: class counts and totals, never a
            // scope id or a per-scope label.
            metrics.insert("relay_pairs_free".into(), (scopes.free_pairs as u64).into());
            metrics.insert("relay_pairs_pro".into(), (scopes.pro_pairs as u64).into());
            metrics.insert(
                "relay_pairs_anonymous".into(),
                (scopes.anonymous_pairs as u64).into(),
            );
            metrics.insert("relay_scope_entries".into(), (scopes.entries as u64).into());
            metrics.insert(
                "relay_quota_rejections".into(),
                (scopes.rejections as u64).into(),
            );
            metrics.insert(
                "anonymous_channels_limit".into(),
                (ANON_FREE_CHANNELS.load(Ordering::SeqCst) as u64).into(),
            );
            // Fair share of the total: the applied Free-pool cap, the amount
            // reserved for Pro and the active pairs per class.
            let fair = fair_share().snapshot();
            metrics.insert(
                "free_pool_bandwidth_limit".into(),
                (fair.free_cap as u64).into(),
            );
            metrics.insert(
                "pro_reserved_bandwidth".into(),
                (fair.reserved as u64).into(),
            );
            metrics.insert(
                "fair_share_pairs_free".into(),
                (fair.free_pairs as u64).into(),
            );
            metrics.insert(
                "fair_share_pairs_pro".into(),
                (fair.pro_pairs as u64).into(),
            );
            metrics.insert(
                "blacklist_entries".into(),
                (blacklist_entries as u64).into(),
            );
            metrics.insert(
                "blocklist_entries".into(),
                (blocklist_entries as u64).into(),
            );
            metrics.insert(
                "total_bandwidth_limit".into(),
                (TOTAL_BANDWIDTH.load(Ordering::SeqCst) as u64).into(),
            );
            metrics.insert(
                "single_bandwidth_limit".into(),
                (SINGLE_BANDWIDTH.load(Ordering::SeqCst) as u64).into(),
            );
            metrics.insert(
                "limit_speed".into(),
                (LIMIT_SPEED.load(Ordering::SeqCst) as u64).into(),
            );
            metrics.insert(
                "downgrade_threshold".into(),
                (DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64 / 100.).into(),
            );
            metrics.insert(
                "downgrade_start_check_secs".into(),
                ((DOWNGRADE_START_CHECK.load(Ordering::SeqCst) / 1000) as u64).into(),
            );
            // Exactly one line: the Go command channel is plain text.
            res = format!("{}\n", serde_json::Value::Object(metrics));
        }
        RelayCommand::RelayGrant {
            uuid,
            target_guid,
            subject_id,
            commercial,
        } => {
            // Local control message: the loopback command interface already
            // trusts local processes (it can reconfigure limits and
            // blacklists), so the grant is an unauthenticated local push, not
            // a remote API. Create-once keeps a repeated push from extending
            // the TTL or swapping the target or the commercial context.
            match GRANTS.lock().await.insert(
                uuid,
                target_guid,
                subject_id,
                commercial,
                Instant::now(),
            ) {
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

async fn io_loop(
    listener: Option<TcpListener>,
    listener2: WsListener,
    key: &str,
    limiter: &Limiter,
    handshakes: &Arc<Semaphore>,
    trusted_proxies: &Arc<Vec<IpNetwork>>,
) {
    loop {
        tokio::select! {
            res = accept_or_pending(listener.as_ref()) => {
                match res {
                    Ok((stream, addr))  => {
                        stream.set_nodelay(true).ok();
                        metrics::METRICS.hbbr.connections_total.inc();
                        handle_connection(WsStream::Tcp(stream), addr, limiter, key, false, handshakes, trusted_proxies).await;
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
                        metrics::METRICS.hbbr.connections_total.inc();
                        handle_connection(stream, addr, limiter, key, true, handshakes, trusted_proxies).await;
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
    stream: WsStream,
    addr: SocketAddr,
    limiter: &Limiter,
    key: &str,
    ws: bool,
    handshakes: &Arc<Semaphore>,
    trusted_proxies: &Arc<Vec<IpNetwork>>,
) {
    let peer_addr = hbb_common::try_into_v4(addr);
    if !ws && peer_addr.ip().is_loopback() {
        let limiter = limiter.clone();
        tokio::spawn(async move {
            let mut stream = stream;
            let mut buffer = [0; 1024];
            if let Ok(Ok(n)) = timeout(1000, stream.read(&mut buffer[..])).await {
                let res = check_cmd(&buffer[..n], limiter).await;
                if let Err(e) = write_console_reply(stream, res.as_bytes()).await {
                    log::warn!("Failed to write relay command response: {}", e);
                }
            }
        });
        return;
    }
    let ip = peer_addr.ip().to_string();
    if BLOCKLIST.read().await.contains(&ip) {
        log::info!("{} blocked", ip);
        metrics::METRICS.hbbr.rejections_total.inc();
        return;
    }
    let admission = admission();
    let connection_admission = match reserve_connection(&admission, addr) {
        Ok(admission) => admission,
        Err(reason) => {
            log_admission_rejection(reason, addr);
            return;
        }
    };
    // Reject overload before spawning or allocating WebSocket buffers. Keep
    // loopback management available independently of the relay traffic budget.
    let Ok(handshake) = handshakes.clone().try_acquire_owned() else {
        metrics::METRICS.hbbr.rejections_total.inc();
        return;
    };
    let handshake = HandshakePermit::new(handshake);
    let key = key.to_owned();
    let limiter = limiter.clone();
    let trusted_proxies = trusted_proxies.clone();
    tokio::spawn(async move {
        allow_err!(
            make_pair(
                stream,
                addr,
                &key,
                limiter,
                ws,
                admission,
                connection_admission,
                handshake,
                trusted_proxies,
            )
            .await
        );
    });
}

async fn make_pair(
    stream: WsStream,
    mut addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    ws: bool,
    admission: Arc<Admission>,
    connection_admission: ConnectionAdmission,
    handshake: HandshakePermit,
    trusted_proxies: Arc<Vec<IpNetwork>>,
) -> ResultType<()> {
    // A stalled peer write must not hold the pair, its limiter or its socket
    // forever; the timeout applies to writes only.
    let stream = with_write_stall_timeout(stream, RELAY_WRITE_STALL_TIMEOUT);
    if ws {
        use tokio_tungstenite::tungstenite::handshake::server::{Request, Response};
        let callback = |req: &Request, response: Response| {
            addr = forwarded_client_addr(addr, req.headers(), &trusted_proxies);
            Ok(response)
        };
        let ws_stream = crate::common::accept_websocket(
            stream,
            callback,
            tungstenite::protocol::WebSocketConfig::default()
                .max_message_size(Some(64 << 20))
                .max_frame_size(Some(16 << 20))
                .read_buffer_size(64 * 1024)
                .write_buffer_size(64 * 1024),
            crate::common::WS_HANDSHAKE_TIMEOUT_MS,
        )
        .await?;
        // The proxy socket is local; apply the blocklist to the resolved client too.
        let ip = relay_ip_key(addr);
        if BLOCKLIST.read().await.contains(&ip) {
            log::info!("{} blocked", ip);
            metrics::METRICS.hbbr.rejections_total.inc();
            return Ok(());
        }
        // Hand the socket reservation to the identity the proxy resolved,
        // releasing the socket reservation first so the connection is never
        // counted twice. A failed transfer rejects the connection.
        let ConnectionAdmission {
            _connection: connection,
            _ip: ip_guard,
        } = connection_admission;
        let ip_guard =
            match transfer_ip_reservation(&admission, ip_guard, hbb_common::try_into_v4(addr).ip())
            {
                Ok(guard) => guard,
                Err(reason) => {
                    log_admission_rejection(reason, addr);
                    return Ok(());
                }
            };
        make_pair_(
            ws_stream,
            addr,
            key,
            limiter,
            admission,
            ConnectionAdmission {
                _connection: connection,
                _ip: ip_guard,
            },
            handshake,
        )
        .await;
    } else {
        make_pair_(
            FramedStream::from(stream, addr),
            addr,
            key,
            limiter,
            admission,
            connection_admission,
            handshake,
        )
        .await;
    }
    Ok(())
}

async fn make_pair_(
    stream: impl StreamTrait,
    addr: SocketAddr,
    key: &str,
    limiter: Limiter,
    admission: Arc<Admission>,
    connection_admission: ConnectionAdmission,
    handshake: HandshakePermit,
) {
    let mut stream = stream;
    stream.set_max_packet_length(FIRST_MESSAGE_MAX_BYTES);
    if let Ok(Some(Ok(bytes))) = timeout(FIRST_MESSAGE_TIMEOUT_MS, stream.recv()).await {
        if let Ok(msg_in) = RendezvousMessage::parse_from_bytes(&bytes) {
            if let Some(rendezvous_message::Union::RequestRelay(rf)) = msg_in.union {
                if !key.is_empty() && rf.licence_key != key {
                    metrics::METRICS.hbbr.rejections_total.inc();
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
                    // A second leg takes a parked socket and its reservations,
                    // so the active permit is checked first: a rejection must
                    // leave the parked leg (and its unconsumed grant) usable.
                    let mut peers = PEERS.lock().await;
                    let pairing = peers.contains_key(&rf.uuid);
                    let active = if pairing {
                        match admission.try_active() {
                            Ok(guard) => Some(guard),
                            Err(reason) => {
                                log_admission_rejection(reason, addr);
                                return;
                            }
                        }
                    } else {
                        None
                    };
                    // The commercial channel scope is reserved before the
                    // parked leg is taken, exactly like the active permit: a
                    // rejection must leave the parked leg and its unconsumed
                    // grant usable. The guard is held for the whole relay and
                    // released on every exit path.
                    let scope = if pairing {
                        match grants.scope_request(&rf.uuid, now) {
                            Some(request) => match RelayScopeGuard::acquire(request) {
                                Ok(guard) => Some(guard),
                                Err(reason) => {
                                    log_admission_rejection(reason, addr);
                                    return;
                                }
                            },
                            None => None,
                        }
                    } else {
                        None
                    };
                    let (peer, parked_guards) = match peers.remove(&rf.uuid) {
                        Some(ParkedLeg {
                            stream,
                            pending,
                            admission,
                            ..
                        }) => (Some(stream), Some((pending, admission))),
                        None => (None, None),
                    };
                    drop(peers);
                    if let Some(mut peer) = peer {
                        let active = match active {
                            Some(guard) => guard,
                            None => return,
                        };
                        let grant = match grants.consume(&rf.uuid, now) {
                            Some(grant) => grant,
                            None => {
                                // The grant expired between the legs: close
                                // both instead of relaying unauthorized.
                                log::info!(
                                    "Relay request {} from {} denied: no live grant",
                                    rf.uuid,
                                    addr
                                );
                                return;
                            }
                        };
                        drop(grants);
                        drop(handshake);
                        // A commercial per-pair cap can only lower the
                        // protective single-session cap; a legacy grant keeps
                        // today's behavior exactly.
                        let pair_bandwidth_kbps =
                            grant.commercial.as_ref().and_then(|c| c.bandwidth_kbps);
                        // A grant without a commercial context is Free: never
                        // Pro on doubt.
                        let pair_class = RelayPairClass::from_grant_class(
                            grant.commercial.as_ref().map(|c| c.class),
                        );
                        log::info!("Relayrequest {} from {} got paired", rf.uuid, addr);
                        let id = format!("{}:{}", addr.ip(), addr.port());
                        let usage = Arc::new(UsageEntry::default());
                        USAGE.write().await.insert(id.clone(), usage.clone());
                        let raw = !stream.is_ws() && !peer.is_ws();
                        if raw {
                            log::info!("Both are raw");
                        }
                        // Hold the half-pair's reservations for the whole relay,
                        // exactly as long as its socket is in use.
                        // Waiting ends when the leg pairs; its socket
                        // reservations stay held for the whole relay.
                        let (parked_pending, parked_admission) = match parked_guards {
                            Some((pending, admission)) => (Some(pending), Some(admission)),
                            None => (None, None),
                        };
                        drop(parked_pending);
                        let _parked_admission = parked_admission;
                        let _active = active;
                        // Held until this function returns, i.e. until the
                        // relay ends; the Drop releases the scope slot.
                        let _scope = scope;
                        // Held until this function returns too: the Drop
                        // returns the class count and recomputes the pools.
                        let pair_class_guard = FairShareGuard::acquire(pair_class);
                        let _connection_admission = connection_admission;
                        stream.set_max_packet_length(RELAY_DATA_MAX_BYTES);
                        peer.set_max_packet_length(RELAY_DATA_MAX_BYTES);
                        if let Err(err) = relay(
                            addr,
                            stream,
                            peer,
                            raw,
                            limiter,
                            pair_class_guard,
                            id.clone(),
                            usage,
                            pair_bandwidth_kbps,
                        )
                        .await
                        {
                            log::info!("Relay of {} closed: {}", addr, err);
                        } else {
                            log::info!("Relay of {} closed", addr);
                        }
                        USAGE.write().await.remove(&id);
                    } else if let Some(remaining) = grants.remaining(&rf.uuid, now) {
                        let pending = match admission.try_pending() {
                            Ok(guard) => guard,
                            Err(reason) => {
                                log_admission_rejection(reason, addr);
                                return;
                            }
                        };
                        let generation = PARK_GENERATION.fetch_add(1, Ordering::Relaxed);
                        PEERS.lock().await.insert(
                            rf.uuid.clone(),
                            ParkedLeg {
                                stream: Box::new(stream),
                                generation,
                                pending,
                                admission: connection_admission,
                            },
                        );
                        drop(grants);
                        drop(handshake);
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
                        drop(handshake);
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

/// Effective per-pair speed caps in bit/s: `(pair, downgrade)`. A commercial
/// per-pair cap only lowers the protective caps, never raises them; without a
/// commercial context the current `SINGLE_BANDWIDTH`/`LIMIT_SPEED` values are
/// returned unchanged.
fn pair_speed_limits(commercial_kbps: Option<u32>) -> (f64, f64) {
    let single = SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64;
    let downgrade = LIMIT_SPEED.load(Ordering::SeqCst) as f64;
    match commercial_kbps {
        // kbit/s to bit/s, the unit of the relay limiters (1 kbit = 1024 bit).
        Some(kbps) if kbps > 0 => {
            let commercial = kbps as f64 * 1024.;
            (single.min(commercial), downgrade.min(commercial))
        }
        _ => (single, downgrade),
    }
}

/// Consume `nb` bits through the pair's own limiter, the class pool and the
/// hard total ceiling, in that order. The Free pool is what keeps a Pro pair
/// from being starved; the total limiter is always last and always applied.
async fn consume_relay_bandwidth<'a>(
    class: RelayPairClass,
    pair_limiter: &'a Limiter,
    free_pool: &'a Limiter,
    total_limiter: &'a Limiter,
    nb: usize,
    reservation: &mut LimiterReservation<'a>,
) {
    reservation.consume(pair_limiter, nb).await;
    if class == RelayPairClass::Free {
        reservation.consume(free_pool, nb).await;
    }
    reservation.consume(total_limiter, nb).await;
}

struct RelayActivity {
    started: std::time::Instant,
    last_recv_ms: AtomicU64,
    in_flight: AtomicUsize,
    total_bits: AtomicUsize,
    restricted: AtomicBool,
}

impl RelayActivity {
    fn elapsed_ms(&self) -> u64 {
        self.started.elapsed().as_millis() as u64
    }
}

/// Forward one direction of a relay pair. Both directions run as independent
/// tasks, so a stalled write in one direction never starves the other.
// Tracks the limiter debits of one forwarded chunk. Limiter::consume debits
// synchronously and its future carries no reservation identity, so dropping
// the forward future would otherwise lose the debit with nothing to refund.
struct LimiterReservation<'a> {
    // Pair (or blacklist) limiter, the shared Free pool and the total limiter.
    debits: [Option<(&'a Limiter, usize)>; 3],
    reserved: usize,
}

impl<'a> LimiterReservation<'a> {
    fn new() -> Self {
        Self {
            debits: [None; 3],
            reserved: 0,
        }
    }

    // Record before consuming: the debit happens at call time even if the
    // returned future is dropped before its first poll.
    async fn consume(&mut self, limiter: &'a Limiter, bits: usize) {
        debug_assert!(self.reserved < self.debits.len());
        self.debits[self.reserved] = Some((limiter, bits));
        self.reserved += 1;
        limiter.consume(bits).await;
    }

    // Bytes may now be on the wire; never refund past this point.
    fn commit(&mut self) {
        self.reserved = 0;
    }
}

impl Drop for LimiterReservation<'_> {
    fn drop(&mut self) {
        // unconsume() does not reschedule sleeps already issued: a refund only
        // helps consumers arriving afterwards, never one already waiting.
        for (limiter, bits) in self.debits[..self.reserved].iter().flatten() {
            limiter.unconsume(*bits);
        }
    }
}

async fn forward(
    mut source: RelayRead,
    mut destination: RelayWrite,
    activity: &RelayActivity,
    stop: &Notify,
    class: RelayPairClass,
    pair_limiter: &Limiter,
    blacklist_limiter: &Limiter,
    free_pool: &Limiter,
    total_limiter: &Limiter,
) -> ResultType<()> {
    loop {
        let bytes = tokio::select! {
            biased;
            _ = stop.notified() => return Ok(()),
            item = source.next() => match item {
                Some(Ok(bytes)) => bytes,
                Some(Err(err)) => return Err(err.into()),
                None => return Ok(()),
            },
        };
        activity
            .last_recv_ms
            .store(activity.elapsed_ms(), Ordering::Relaxed);
        activity.in_flight.fetch_add(1, Ordering::Relaxed);
        let nb = bytes.len() * 8;
        let mut reservation = LimiterReservation::new();
        // Both branches debit through the same reservation and refund path.
        let pair_limiter = if activity.restricted.load(Ordering::Relaxed) {
            blacklist_limiter
        } else {
            pair_limiter
        };
        consume_relay_bandwidth(
            class,
            pair_limiter,
            free_pool,
            total_limiter,
            nb,
            &mut reservation,
        )
        .await;
        activity.total_bits.fetch_add(nb, Ordering::Relaxed);
        RELAY_BYTES_TOTAL.fetch_add(bytes.len() as u64, Ordering::Relaxed);
        reservation.commit();
        if !bytes.is_empty() {
            destination.send(bytes).await?;
        }
        activity.in_flight.fetch_sub(1, Ordering::Relaxed);
    }
}

async fn relay(
    addr: SocketAddr,
    stream: impl StreamTrait,
    peer: Box<dyn StreamTrait>,
    raw: bool,
    total_limiter: Limiter,
    pair_class: FairShareGuard,
    id: String,
    usage: Arc<UsageEntry>,
    commercial_kbps: Option<u32>,
) -> ResultType<()> {
    RELAY_SESSIONS_TOTAL.fetch_add(1, Ordering::Relaxed);
    let _active = metrics::METRICS.hbbr.active_sessions.guard();
    let class = pair_class.class;
    // A clone of the shared pool: every Free pair consumes the same limiter,
    // exactly like the total limiter.
    let free_pool = fair_share().free_limiter.clone();
    let ip = relay_ip_key(addr);
    let mut tm = std::time::Instant::now();
    let mut elapsed = 0;
    let mut last_total = 0;
    let mut highest_s = 0;
    let mut downgrade = false;
    let (sb, downgrade_speed) = pair_speed_limits(commercial_kbps);
    let limiter = Limiter::new(sb);
    // The downgrade path is never faster than the pair limit: a commercial cap
    // also bounds it, while the protective values stay the ceiling.
    let blacklist_limiter = Limiter::new(downgrade_speed);
    // The downgrade trigger keeps its protective meaning: it measures against
    // SINGLE_BANDWIDTH, not against a lower commercial cap that already bounds
    // the pair.
    let downgrade_threshold = (SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64
        * DOWNGRADE_THRESHOLD_100.load(Ordering::SeqCst) as f64
        / 100.
        / 1000.) as usize; // in bit/ms
    let activity = RelayActivity {
        started: tm,
        last_recv_ms: AtomicU64::new(0),
        in_flight: AtomicUsize::new(0),
        total_bits: AtomicUsize::new(0),
        restricted: AtomicBool::new(false),
    };
    let (stream_read, stream_write) = Box::new(stream).into_halves(raw);
    let (peer_read, peer_write) = peer.into_halves(raw);
    let stop = Notify::new();
    let a_to_b = forward(
        stream_read,
        peer_write,
        &activity,
        &stop,
        class,
        &limiter,
        &blacklist_limiter,
        &free_pool,
        &total_limiter,
    );
    let b_to_a = forward(
        peer_read,
        stream_write,
        &activity,
        &stop,
        class,
        &limiter,
        &blacklist_limiter,
        &free_pool,
        &total_limiter,
    );
    tokio::pin!(a_to_b, b_to_a);
    let mut a_done = false;
    let mut b_done = false;
    let mut idle_timer = interval(Duration::from_secs(3));
    let mut stats_timer = interval(Duration::from_secs(1));
    loop {
        tokio::select! {
            result = &mut a_to_b, if !a_done => {
                result?;
                a_done = true;
                stop.notify_one();
            }
            result = &mut b_to_a, if !b_done => {
                result?;
                b_done = true;
                stop.notify_one();
            }
            _ = stats_timer.tick() => {}
            _ = idle_timer.tick() => {
                // Preserve the original three-second cadence and whole-second
                // threshold. In-flight limiter waits and writes are not idle.
                if activity.in_flight.load(Ordering::Relaxed) == 0
                    && activity.elapsed_ms().saturating_sub(
                        activity.last_recv_ms.load(Ordering::Relaxed)
                    ) / 1000 > 30
                {
                    bail!("Timeout");
                }
            }
        }

        // A normal EOF stops new reads, not an already accepted payload.
        // Fatal errors and blocklist enforcement still abort both directions.
        if a_done && b_done {
            return Ok(());
        }
        let n = tm.elapsed().as_millis() as usize;
        if n >= 1_000 {
            if BLOCKLIST.read().await.contains(&ip) {
                log::info!("{} blocked", ip);
                break;
            }
            let blacked = BLACKLIST.read().await.contains(&ip);
            tm = std::time::Instant::now();
            let total = activity.total_bits.load(Ordering::Relaxed);
            let speed = total.wrapping_sub(last_total) / n;
            if speed > highest_s {
                highest_s = speed;
            }
            elapsed += n;
            usage.store((elapsed, total, highest_s, speed));
            last_total = total;
            // A class-count change inside the refresh interval was deferred;
            // an active pair's tick is the periodic opportunity to apply it.
            fair_share_flush_pending();
            if elapsed > DOWNGRADE_START_CHECK.load(Ordering::SeqCst)
                && !downgrade
                && total > elapsed * downgrade_threshold
            {
                downgrade = true;
                DOWNGRADED_SESSIONS_TOTAL.fetch_add(1, Ordering::Relaxed);
                log::info!(
                    "Downgrade {}, exceed downgrade threshold {}bit/ms in {}ms",
                    id,
                    downgrade_threshold,
                    elapsed
                );
            }
            activity
                .restricted
                .store(blacked || downgrade, Ordering::Relaxed);
        }
    }
    Ok(())
}

fn get_server_sk(key: &str) -> ResultType<String> {
    let mut key = key.to_owned();
    if let Ok(sk) = STANDARD.decode(&key) {
        if sk.len() == sign::SECRETKEYBYTES {
            log::info!("The key is a crypto private key");
            key = STANDARD.encode(&sk[(sign::SECRETKEYBYTES / 2)..]);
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

type RelayRead = Pin<Box<dyn Stream<Item = Result<Bytes, Error>> + Send>>;
type RelayWrite = Pin<Box<dyn Sink<Bytes, Error = hbb_common::anyhow::Error> + Send>>;

#[async_trait]
trait StreamTrait: Send + Sync + 'static {
    async fn recv(&mut self) -> Option<Result<Bytes, Error>>;
    fn into_halves(self: Box<Self>, raw: bool) -> (RelayRead, RelayWrite);
    fn is_ws(&self) -> bool;
    /// Bound the largest inbound frame. A no-op where the transport already
    /// has its own bound.
    fn set_max_packet_length(&mut self, n: usize);
}

#[async_trait]
impl StreamTrait for FramedStream {
    async fn recv(&mut self) -> Option<Result<Bytes, Error>> {
        self.next()
            .await
            .map(|result| result.map(|bytes| bytes.freeze()))
    }

    fn into_halves(mut self: Box<Self>, raw: bool) -> (RelayRead, RelayWrite) {
        use hbb_common::{
            bytes::Buf,
            bytes_codec::BytesCodec,
            tokio_util::codec::{Framed, FramedParts},
        };

        debug_assert!(!self.is_secured() && self.3 == 0);
        if raw {
            self.set_raw();
        }
        // Preserve pending output and avoid separate header writes on scalar-only transports.
        if self.write_buffer().is_empty() && (raw || self.0.get_ref().is_write_vectored()) {
            let parts = self.0.into_parts();
            let (reader, writer) = tokio::io::split(parts.io);
            let mut read_parts = FramedParts::new::<Bytes>(reader, parts.codec);
            read_parts.read_buf = parts.read_buf;
            read_parts.write_buf = parts.write_buf;
            let reader =
                Framed::from_parts(read_parts).map(|result| result.map(|bytes| bytes.freeze()));
            let writer = hbb_common::futures_util::sink::unfold(
                writer,
                move |mut writer, bytes: Bytes| async move {
                    if raw {
                        // A single contiguous payload has no gather-write benefit.
                        // Preserve the original single-write error semantics, including Interrupted.
                        let mut remaining = bytes.as_ref();
                        while !remaining.is_empty() {
                            let written = writer.write(remaining).await?;
                            if written == 0 {
                                return Err(Error::new(
                                    std::io::ErrorKind::WriteZero,
                                    "failed to write relay payload",
                                )
                                .into());
                            }
                            remaining = &remaining[written..];
                        }
                    } else {
                        let (header, len) = BytesCodec::encode_header(bytes.len())?;
                        let mut frame = Buf::chain(&header[..len], bytes);
                        while frame.has_remaining() {
                            if writer.write_buf(&mut frame).await? == 0 {
                                return Err(Error::new(
                                    std::io::ErrorKind::WriteZero,
                                    "failed to write frame to transport",
                                )
                                .into());
                            }
                        }
                    }
                    writer.flush().await?;
                    Ok::<_, hbb_common::anyhow::Error>(writer)
                },
            );
            return (Box::pin(reader), Box::pin(writer));
        }

        let (sink, stream) = self.0.split();
        (
            Box::pin(stream.map(|result| result.map(|bytes| bytes.freeze()))),
            Box::pin(sink.sink_map_err(hbb_common::anyhow::Error::from)),
        )
    }

    fn is_ws(&self) -> bool {
        false
    }

    fn set_max_packet_length(&mut self, n: usize) {
        self.codec_mut().set_max_packet_length(n);
    }
}

#[async_trait]
impl<S: AsyncRead + AsyncWrite + Unpin + Send + Sync + 'static> StreamTrait
    for tokio_tungstenite::WebSocketStream<S>
{
    async fn recv(&mut self) -> Option<Result<Bytes, Error>> {
        if let Some(msg) = self.next().await {
            match msg {
                Ok(msg) => match msg {
                    tungstenite::Message::Binary(bytes) => Some(Ok(bytes)),
                    _ => Some(Ok(Bytes::new())),
                },
                Err(err) => Some(Err(Error::new(std::io::ErrorKind::Other, err.to_string()))),
            }
        } else {
            None
        }
    }

    fn into_halves(self: Box<Self>, _raw: bool) -> (RelayRead, RelayWrite) {
        let (sink, stream) = (*self).split();
        let stream = stream.map(|result| match result {
            Ok(tungstenite::Message::Binary(bytes)) => Ok(bytes),
            Ok(_) => Ok(Bytes::new()),
            Err(err) => Err(Error::new(std::io::ErrorKind::Other, err.to_string())),
        });
        let sink = sink
            .with(|bytes: Bytes| {
                future::ready(Ok::<_, tungstenite::Error>(tungstenite::Message::Binary(
                    bytes,
                )))
            })
            .sink_map_err(hbb_common::anyhow::Error::from);
        (Box::pin(stream), Box::pin(sink))
    }

    fn is_ws(&self) -> bool {
        true
    }

    fn set_max_packet_length(&mut self, _n: usize) {
        // The WebSocket transport keeps its own message/frame bounds.
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::common::CONSOLE_WRITE_STALL_TIMEOUT;

    /// A handshake permit for direct `make_pair_` tests.
    fn handshake() -> HandshakePermit {
        HandshakePermit::new(Arc::new(Semaphore::new(1)).try_acquire_owned().unwrap())
    }

    /// Call `make_pair_` with the test's own handshake permit.
    async fn make_pair_test(
        stream: impl StreamTrait,
        addr: SocketAddr,
        key: &str,
        limiter: Limiter,
        admission: Arc<Admission>,
        connection: ConnectionAdmission,
    ) {
        make_pair_(
            stream,
            addr,
            key,
            limiter,
            admission,
            connection,
            handshake(),
        )
        .await
    }
    use hbb_common::bytes::BytesMut;
    use hbb_common::tokio::sync::mpsc;
    use std::fs;
    use std::{sync::atomic::AtomicBool, sync::Arc};

    const GUID: [u8; 16] = [0xab; 16];

    fn temp_dir(name: &str) -> std::path::PathBuf {
        let dir = std::env::temp_dir().join(format!(
            "deskforge-relay-{}-{}-{}",
            std::process::id(),
            name,
            uuid::Uuid::new_v4()
        ));
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    struct EnvGuard {
        name: &'static str,
        previous: Option<std::ffi::OsString>,
    }

    impl EnvGuard {
        fn set(name: &'static str, value: &std::path::Path) -> Self {
            let previous = std::env::var_os(name);
            std::env::set_var(name, value);
            Self { name, previous }
        }
    }

    impl Drop for EnvGuard {
        fn drop(&mut self) {
            match &self.previous {
                Some(value) => std::env::set_var(self.name, value),
                None => std::env::remove_var(self.name),
            }
        }
    }

    #[tokio::test]
    async fn managed_snapshot_replaces_legacy_lists_and_syncs_files() {
        let _serial = RELAY_SERIAL.lock().await;
        let dir = temp_dir("managed");
        let blacklist_file = dir.join("blacklist.txt");
        let blocklist_file = dir.join("blocklist.txt");
        let blacklist_file = blacklist_file.to_str().unwrap();
        let blocklist_file = blocklist_file.to_str().unwrap();
        let blacklist = RwLock::new(HashSet::new());
        let blocklist = RwLock::new(HashSet::new());

        // Legacy files contain stale entries, but an empty managed snapshot
        // must clear memory and rewrite the files without those entries.
        fs::write(blacklist_file, "192.0.2.1\n").unwrap();
        fs::write(blocklist_file, "192.0.2.2\n").unwrap();
        let commands: Vec<String> = Vec::new();
        let policy = crate::startup::validate_relay_commands(&commands).unwrap();
        initialize_relay_lists(
            Some(&policy),
            blacklist_file,
            blocklist_file,
            &blacklist,
            &blocklist,
        )
        .await;
        assert!(blacklist.read().await.is_empty());
        assert!(blocklist.read().await.is_empty());
        assert_eq!(fs::read_to_string(blacklist_file).unwrap(), "");
        assert_eq!(fs::read_to_string(blocklist_file).unwrap(), "");

        // Even if legacy files reappear, a nonempty managed snapshot is the
        // sole source of list state and rewrites the files to match.
        fs::write(blacklist_file, "192.0.2.1\n").unwrap();
        fs::write(blocklist_file, "192.0.2.2\n").unwrap();
        blacklist.write().await.insert("192.0.2.1".to_owned());
        blocklist.write().await.insert("192.0.2.2".to_owned());
        let commands = vec!["blocklist-add ::ffff:192.0.2.3".to_owned()];
        let policy = crate::startup::validate_relay_commands(&commands).unwrap();
        initialize_relay_lists(
            Some(&policy),
            blacklist_file,
            blocklist_file,
            &blacklist,
            &blocklist,
        )
        .await;
        let blacklist_set = blacklist.read().await;
        let blocklist_set = blocklist.read().await;
        assert!(blacklist_set.is_empty());
        assert_eq!(
            blocklist_set.iter().cloned().collect::<Vec<_>>(),
            vec!["192.0.2.3".to_owned()]
        );
        assert_eq!(fs::read_to_string(blacklist_file).unwrap(), "");
        assert_eq!(fs::read_to_string(blocklist_file).unwrap(), "192.0.2.3\n");
        drop(blacklist_set);
        drop(blocklist_set);

        fs::remove_dir_all(dir).unwrap();
    }

    #[tokio::test]
    async fn standalone_mode_loads_legacy_lists() {
        let _serial = RELAY_SERIAL.lock().await;
        let dir = temp_dir("standalone");
        let blacklist_file = dir.join("blacklist.txt");
        let blocklist_file = dir.join("blocklist.txt");
        fs::write(&blacklist_file, "192.0.2.1\n::ffff:192.0.2.1\n192.0.2.9\n").unwrap();
        fs::write(&blocklist_file, "192.0.2.2\n").unwrap();
        let blacklist_file = blacklist_file.to_str().unwrap();
        let blocklist_file = blocklist_file.to_str().unwrap();
        let blacklist = RwLock::new(HashSet::new());
        let blocklist = RwLock::new(HashSet::new());

        initialize_relay_lists(None, blacklist_file, blocklist_file, &blacklist, &blocklist).await;
        let blacklist_set = blacklist.read().await;
        let blocklist_set = blocklist.read().await;
        assert!(blacklist_set.contains("192.0.2.1"));
        assert!(blacklist_set.contains("192.0.2.9"));
        assert_eq!(
            blacklist_set.len(),
            2,
            "mapped and IPv4 entries must deduplicate"
        );
        assert!(blocklist_set.contains("192.0.2.2"));
        assert_eq!(blocklist_set.len(), 1);
        assert!(!blacklist_set.contains(""));
        assert!(!blocklist_set.contains(""));
        // Legacy files are normalized in memory and rewritten on mutation.
        assert_eq!(
            fs::read_to_string(blacklist_file).unwrap(),
            "192.0.2.1\n::ffff:192.0.2.1\n192.0.2.9\n"
        );
        assert_eq!(fs::read_to_string(blocklist_file).unwrap(), "192.0.2.2\n");
        drop(blacklist_set);
        drop(blocklist_set);

        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn start_rejects_snapshot_before_port_parse() {
        let dir = temp_dir("startup-error");
        let state_path = dir.join("state.json");
        let port_error = "not-a-port".parse::<u16>().unwrap_err().to_string();

        {
            let _guard = EnvGuard::set("DESKFORGE_NATIVE_STATE_FILE", &state_path);
            let err = start("not-a-port", "").unwrap_err();
            assert_ne!(err.to_string(), port_error);
        }

        fs::write(&state_path, "{not json").unwrap();
        {
            let _guard = EnvGuard::set("DESKFORGE_NATIVE_STATE_FILE", &state_path);
            let err = start("not-a-port", "").unwrap_err();
            assert_ne!(err.to_string(), port_error);
        }

        fs::write(&state_path, r#"["tb NaN"]"#).unwrap();
        {
            let _guard = EnvGuard::set("DESKFORGE_NATIVE_STATE_FILE", &state_path);
            let err = start("not-a-port", "").unwrap_err();
            assert_ne!(err.to_string(), port_error);
            assert!(err.to_string().contains("invalid native limit"));
        }

        fs::remove_dir_all(dir).unwrap();
    }

    /// Sets `closed` when the last clone (the last relay half) is dropped, so a
    /// leg still counts as open while either direction is in use.
    struct ClosedOnDrop {
        closed: Arc<AtomicBool>,
        lives: Arc<()>,
    }

    impl Drop for ClosedOnDrop {
        fn drop(&mut self) {
            if Arc::strong_count(&self.lives) == 1 {
                self.closed.store(true, Ordering::SeqCst);
            }
        }
    }

    /// In-memory relay leg: messages sent on `request` arrive at `recv`,
    /// everything the relay writes is collected on `relayed`, and `closed` is
    /// set when the leg is dropped.
    struct TestStream {
        incoming: mpsc::UnboundedReceiver<BytesMut>,
        outgoing: mpsc::UnboundedSender<Bytes>,
        closed: ClosedOnDrop,
    }

    #[async_trait]
    impl StreamTrait for TestStream {
        async fn recv(&mut self) -> Option<Result<Bytes, Error>> {
            self.incoming.recv().await.map(|bytes| Ok(bytes.freeze()))
        }

        fn into_halves(self: Box<Self>, _raw: bool) -> (RelayRead, RelayWrite) {
            let TestStream {
                incoming,
                outgoing,
                closed,
            } = *self;
            let read_guard = ClosedOnDrop {
                closed: closed.closed.clone(),
                lives: closed.lives.clone(),
            };
            let read = hbb_common::futures_util::stream::unfold(
                (incoming, read_guard),
                |(mut incoming, guard)| async move {
                    incoming
                        .recv()
                        .await
                        .map(|bytes| (Ok(bytes.freeze()), (incoming, guard)))
                },
            );
            let write = hbb_common::futures_util::sink::unfold(
                (outgoing, closed),
                |(outgoing, guard), bytes: Bytes| async move {
                    let _ = outgoing.send(bytes);
                    Ok::<_, hbb_common::anyhow::Error>((outgoing, guard))
                },
            );
            (Box::pin(read), Box::pin(write))
        }

        fn is_ws(&self) -> bool {
            false
        }

        fn set_max_packet_length(&mut self, _n: usize) {}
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
                closed: ClosedOnDrop {
                    closed: closed.clone(),
                    lives: Arc::new(()),
                },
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

    /// Admission limits wide enough that ordinary relay tests never hit a cap.
    fn test_limits(per_ip: usize) -> AdmissionLimits {
        AdmissionLimits {
            max_connections: 100,
            max_pending_pairs: 100,
            max_active_pairs: 100,
            max_connections_per_ip: per_ip,
        }
    }

    /// Reserve one connection and its per-IP slot, as the accept path does.
    fn reserve(admission: &Arc<Admission>, source: IpAddr) -> ConnectionAdmission {
        ConnectionAdmission {
            _connection: admission.try_connection().unwrap(),
            _ip: admission.try_ip(source).unwrap(),
        }
    }

    /// Run one relay leg against its own admission instance. Tests that inspect
    /// admission share one explicitly with `make_pair_` instead.
    fn pair(
        stream: impl StreamTrait,
        addr: SocketAddr,
        key: &str,
        limiter: Limiter,
    ) -> impl std::future::Future<Output = ()> {
        let admission = Arc::new(Admission::new(test_limits(100)));
        let connection = reserve(&admission, addr.ip());
        let key = key.to_owned();
        async move { make_pair_test(stream, addr, &key, limiter, admission, connection).await }
    }

    fn assert_idle(admission: &Admission) {
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (0, 0, 0),
            "admission counters must return to zero"
        );
        assert!(
            snapshot.per_ip.is_empty(),
            "per-ip counters must return to zero: {:?}",
            snapshot.per_ip
        );
    }

    /// Restores the process-global admission limits when dropped, so a
    /// mid-test panic cannot leave lowered caps for the other tests.
    struct RestoreLimits {
        admission: Arc<Admission>,
        limits: AdmissionLimits,
    }

    impl Drop for RestoreLimits {
        fn drop(&mut self) {
            self.admission.set_limits(self.limits);
        }
    }

    async fn wait_until(
        admission: &Admission,
        what: &str,
        predicate: impl Fn(&AdmissionSnapshot) -> bool,
    ) -> AdmissionSnapshot {
        for _ in 0..5000 {
            let snapshot = admission.snapshot();
            if predicate(&snapshot) {
                return snapshot;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        panic!("timed out waiting for {what}: {:?}", admission.snapshot());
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

    /// Push one extended grant with commercial context.
    async fn grant_context(
        uuid: &str,
        class: &str,
        scope: &str,
        channels: &str,
        bandwidth: &str,
    ) -> String {
        let line = format!(
            "relay-grant {uuid} {} 7 {class} {scope} {channels} {bandwidth}",
            libsodium_rs::utils::bin2hex(&GUID)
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
        paired_with_grant(uuid, None).await
    }

    /// [`paired`] with an explicit extended grant line.
    async fn paired_with_grant(
        uuid: &str,
        grant_line: Option<&str>,
    ) -> (
        mpsc::UnboundedSender<BytesMut>,
        mpsc::UnboundedSender<BytesMut>,
        mpsc::UnboundedReceiver<Bytes>,
    ) {
        match grant_line {
            Some(line) => assert_eq!(check_cmd(line.as_bytes(), limiter()).await, "OK"),
            None => assert_eq!(grant(uuid, GUID, 7).await, "OK"),
        }
        let first = new_leg();
        let second = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        second.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(first.stream, addr(1), "", limiter()));
        wait_parked(uuid).await;
        tokio::spawn(pair(second.stream, addr(2), "", limiter()));
        wait_paired(uuid).await;
        (first.request, second.request, second.relayed)
    }

    #[tokio::test]
    async fn a_granted_pair_relays_and_consumes_the_grant() {
        let _serial = RELAY_SERIAL.lock().await;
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
        timeout(1000, pair(third.stream, addr(3), "", limiter()))
            .await
            .unwrap();
        assert!(third.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[tokio::test]
    async fn an_ungranted_first_leg_is_closed_and_never_parked() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-no-grant";
        let leg = new_leg();
        leg.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, pair(leg.stream, addr(4), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(uuid));
    }

    #[tokio::test]
    async fn a_wrong_or_expired_grant_is_closed() {
        let _serial = RELAY_SERIAL.lock().await;
        let wrong = "test-wrong-uuid";
        assert_eq!(grant(wrong, GUID, 1).await, "OK");
        let leg = new_leg();
        leg.request
            .send(request_relay("test-other-uuid", ""))
            .unwrap();
        timeout(1000, pair(leg.stream, addr(5), "", limiter()))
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
        timeout(1000, pair(leg.stream, addr(6), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(expired));
    }

    #[tokio::test]
    async fn a_grant_expiring_between_the_legs_closes_both() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-expire-between";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(first.stream, addr(7), "", limiter()));
        wait_parked(uuid).await;

        // Expire the parked grant, then arrive as the second leg.
        GRANTS.lock().await.entries.get_mut(uuid).unwrap().expires =
            Instant::now() - Duration::from_secs(1);
        let second = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        timeout(1000, pair(second.stream, addr(8), "", limiter()))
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
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-stale-park";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        // Shorten the grant so the real sleeper wakes during the test (the
        // TTL itself is 30 s). No test hook: the sleeper is the one the relay
        // actually runs.
        GRANTS.lock().await.entries.get_mut(uuid).unwrap().expires =
            Instant::now() + Duration::from_secs(2);

        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(pair(first.stream, addr(30), "", limiter()));
        let first_generation = parked_generation(uuid).await;

        // The first leg pairs with its peer and leaves the map, but its
        // sleeper keeps waiting for the original grant lifetime.
        let peer = new_leg();
        peer.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(peer.stream, addr(31), "", limiter()));
        wait_paired(uuid).await;

        // A retry takes the same uuid: new grant, new parked leg, new sleeper.
        assert_eq!(grant(uuid, GUID, 2).await, "OK");
        let retry = new_leg();
        retry.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(retry.stream, addr(32), "", limiter()));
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
        tokio::spawn(pair(second.stream, addr(33), "", limiter()));
        wait_paired(uuid).await;
        retry.request.send(BytesMut::from(&b"payload"[..])).unwrap();
        let got = timeout(1000, second.relayed.recv()).await.unwrap().unwrap();
        assert_eq!(&got[..], b"payload");
    }

    #[tokio::test]
    async fn a_direct_entry_is_closed() {
        let _serial = RELAY_SERIAL.lock().await;
        let leg = new_leg();
        leg.request.send(request_relay("", "")).unwrap();
        timeout(1000, pair(leg.stream, addr(9), "", limiter()))
            .await
            .unwrap();
        assert!(leg.closed.load(Ordering::SeqCst));
        assert!(!PEERS.lock().await.contains_key(""));
    }

    #[tokio::test]
    async fn the_licence_key_check_still_precedes_the_grant() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-licence-uuid";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let leg = new_leg();
        leg.request.send(request_relay(uuid, "wrong")).unwrap();
        timeout(1000, pair(leg.stream, addr(10), "right", limiter()))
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
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-concurrent-pair";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        tokio::spawn(pair(first.stream, addr(20), "", limiter()));
        wait_parked(uuid).await;

        // Hold the grants lock so both second legs are queued on it, then
        // release it: one consumes the grant, the other finds neither a peer
        // nor a grant.
        let guard = GRANTS.lock().await;
        let mut second = new_leg();
        let mut third = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        third.request.send(request_relay(uuid, "")).unwrap();
        let second_task = tokio::spawn(pair(second.stream, addr(21), "", limiter()));
        let third_task = tokio::spawn(pair(third.stream, addr(22), "", limiter()));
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

    /// A gated sweep may leave an expired entry in the map for a moment; it
    /// must still never be usable, and consuming it reclaims it.
    #[test]
    fn an_expired_grant_is_unusable_before_the_gated_sweep_runs() {
        let now = Instant::now();
        let mut grants = RelayGrants::default();
        let commercial = RelayGrantContext {
            class: RelayGrantClass::Free,
            scope: Some("user:1".to_owned()),
            channels: Some(1),
            bandwidth_kbps: None,
        };
        assert_eq!(
            grants.insert("u", GUID, 1, Some(commercial), now),
            GrantInsert::Created
        );
        grants.entries.get_mut("u").unwrap().expires = now - Duration::from_millis(1);
        // Inside the sweep interval: no purge, but every lookup checks expiry.
        assert!(grants.remaining("u", now).is_none());
        assert!(grants.scope_request("u", now).is_none());
        assert!(grants.entries.contains_key("u"));
        assert!(grants.consume("u", now).is_none());
        assert!(!grants.entries.contains_key("u"));

        // Lookups are time-gated: one inside the interval keeps the entry,
        // one after it sweeps.
        assert_eq!(grants.insert("v", GUID, 1, None, now), GrantInsert::Created);
        grants.entries.get_mut("v").unwrap().expires = now - Duration::from_millis(1);
        assert!(grants
            .remaining("v", now + Duration::from_millis(500))
            .is_none());
        assert!(grants.entries.contains_key("v"));
        assert!(grants
            .remaining("v", now + Duration::from_secs(2))
            .is_none());
        assert!(!grants.entries.contains_key("v"));
    }

    #[test]
    fn grants_are_create_once_expire_and_stay_capped() {
        let now = Instant::now();
        let mut grants = RelayGrants::default();
        assert_eq!(
            grants.insert("expiring", GUID, 1, None, now),
            GrantInsert::Created
        );
        assert_eq!(grants.remaining("expiring", now), Some(GRANT_TTL));
        // A repeated push is a no-op: same expiry, no TTL extension.
        assert_eq!(
            grants.insert("expiring", GUID, 1, None, now + Duration::from_secs(10)),
            GrantInsert::Duplicate
        );
        assert_eq!(
            grants.remaining("expiring", now + Duration::from_secs(10)),
            Some(Duration::from_secs(20))
        );
        // A different target for the same uuid is refused and leaves the
        // original grant untouched.
        assert_eq!(
            grants.insert("expiring", [0xcd; 16], 2, None, now),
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
                None,
                now + Duration::from_millis(i as u64),
            );
        }
        assert_eq!(grants.entries.len(), MAX_GRANTS);
        grants.insert("new", GUID, 2, None, now + Duration::from_secs(10));
        assert_eq!(grants.entries.len(), MAX_GRANTS);
        assert!(!grants.entries.contains_key("u0"));
        assert!(grants.entries.contains_key("new"));
    }

    /// A repeated push never swaps the commercial context either: the first
    /// push wins, exactly like the target and the expiry.
    #[test]
    fn a_repeated_push_keeps_the_first_commercial_context() {
        let now = Instant::now();
        let mut grants = RelayGrants::default();
        let first = RelayGrantContext {
            class: RelayGrantClass::Free,
            scope: Some("user:1".to_owned()),
            channels: Some(1),
            bandwidth_kbps: Some(5120),
        };
        assert_eq!(
            grants.insert("u", GUID, 1, Some(first.clone()), now),
            GrantInsert::Created
        );
        let second = RelayGrantContext {
            class: RelayGrantClass::Pro,
            scope: Some("license:aa".to_owned()),
            channels: Some(100),
            bandwidth_kbps: Some(32768),
        };
        assert_eq!(
            grants.insert("u", GUID, 1, Some(second), now),
            GrantInsert::Duplicate
        );
        assert_eq!(grants.entries.get("u").unwrap().commercial, Some(first));
        assert_eq!(
            grants.scope_request("u", now).unwrap().key,
            "user:1".to_owned()
        );
        assert!(grants.scope_request("absent", now).is_none());
    }

    #[tokio::test]
    async fn the_grant_command_stores_a_grant_and_answers_ok_or_error() {
        let _serial = RELAY_SERIAL.lock().await;
        let uuid = "test-command-uuid";
        let line = format!("relay-grant {uuid} 0123456789abcdef0123456789abcdef 42");
        assert_eq!(check_cmd(line.as_bytes(), limiter()).await, "OK");
        let target = [
            0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab,
            0xcd, 0xef,
        ];
        let stored = GRANTS.lock().await.entries.get(uuid).map(|grant| {
            (
                grant.target_guid,
                grant.subject_id,
                grant.commercial.clone(),
            )
        });
        assert_eq!(stored, Some((target, 42, None)));

        // Extended form: the bounded commercial context is stored with it.
        let uuid = "test-command-extended-uuid";
        let line =
            format!("relay-grant {uuid} 0123456789abcdef0123456789abcdef 7 free user:42 1 5120");
        assert_eq!(check_cmd(line.as_bytes(), limiter()).await, "OK");
        let stored = GRANTS.lock().await.entries.get(uuid).map(|grant| {
            (
                grant.target_guid,
                grant.subject_id,
                grant.commercial.clone(),
            )
        });
        assert_eq!(
            stored,
            Some((
                target,
                7,
                Some(RelayGrantContext {
                    class: RelayGrantClass::Free,
                    scope: Some("user:42".to_owned()),
                    channels: Some(1),
                    bandwidth_kbps: Some(5120),
                })
            ))
        );

        for line in [
            "relay-grant",
            "relay-grant uuid not-a-guid 1",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 2",
            "relay-grant uuid 0123456789abcdef0123456789abcdef -1",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 4294967296",
            // Extended context is all-or-nothing and strictly bounded.
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free user:1",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free user:1 2",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 premium user:1 2 3",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 pro - 2 3",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free - 2 3",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free user:1;drop 2 3",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free user:1 0 3",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free user:1 1000001 3",
            "relay-grant uuid 0123456789abcdef0123456789abcdef 1 free user:1 2 1000000001",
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
        let _serial = RELAY_SERIAL.lock().await;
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

    // ---- Commercial relay context ----

    #[test]
    fn pair_speed_limits_never_raise_the_protective_caps() {
        let single = SINGLE_BANDWIDTH.load(Ordering::SeqCst) as f64;
        let downgrade = LIMIT_SPEED.load(Ordering::SeqCst) as f64;
        assert_eq!(pair_speed_limits(None), (single, downgrade));
        // A commercial cap below both lowers both.
        assert_eq!(
            pair_speed_limits(Some(1)),
            (single.min(1024.), downgrade.min(1024.))
        );
        // A commercial cap above them changes nothing.
        assert_eq!(pair_speed_limits(Some(u32::MAX)), (single, downgrade));
        // Zero is "no cap", never a zero-speed relay.
        assert_eq!(pair_speed_limits(Some(0)), (single, downgrade));
    }

    #[tokio::test]
    async fn scope_cap_enforced_at_n_and_n_plus_one_and_released() {
        // Serialized with the other tests that touch the process-wide scope map.
        let _serial = RELAY_SERIAL.lock().await;
        let key = "test-scope-guard";
        let request = || RelayScopeRequest {
            key: key.to_owned(),
            limit: Some(2),
            class: RelayGrantClass::Free,
            anonymous: false,
        };
        let first = RelayScopeGuard::acquire(request()).unwrap();
        let second = RelayScopeGuard::acquire(request()).unwrap();
        assert_eq!(
            RelayScopeGuard::acquire(request()).err(),
            Some("relay channel cap")
        );
        assert_eq!(lock_relay_scopes().entries.get(key), Some(&2));
        drop(first);
        let third = RelayScopeGuard::acquire(request()).unwrap();
        drop((second, third));
        // Entries are removed at zero, so the bounded map does not grow.
        assert!(!lock_relay_scopes().entries.contains_key(key));
    }

    #[test]
    fn anonymous_pool_cap_is_never_removed_or_zeroed() {
        assert_eq!(anon_free_channels(None), DEFAULT_ANON_FREE_CHANNELS);
        assert_eq!(
            anon_free_channels(Some("".into())),
            DEFAULT_ANON_FREE_CHANNELS
        );
        // 0 must not mean "no cap" (unlimited anonymous relays) and must not
        // mean "zero channels" (no anonymous relays): keep the protection.
        assert_eq!(
            anon_free_channels(Some("0".into())),
            DEFAULT_ANON_FREE_CHANNELS
        );
        assert_eq!(
            anon_free_channels(Some("abc".into())),
            DEFAULT_ANON_FREE_CHANNELS
        );
        assert_eq!(
            anon_free_channels(Some("-1".into())),
            DEFAULT_ANON_FREE_CHANNELS
        );
        assert_eq!(anon_free_channels(Some(" 16 ".into())), 16);
    }

    #[test]
    fn anonymous_scope_request_uses_the_configured_pool() {
        let context = RelayGrantContext {
            class: RelayGrantClass::Free,
            scope: None,
            channels: None,
            bandwidth_kbps: Some(5120),
        };
        let request = context.scope_request();
        assert_eq!(request.key, ANONYMOUS_SCOPE.to_owned());
        assert_eq!(
            request.limit,
            Some(ANON_FREE_CHANNELS.load(Ordering::SeqCst))
        );
        assert!(request.anonymous);

        let scoped = RelayGrantContext {
            scope: Some("user:7".to_owned()),
            channels: Some(3),
            ..context
        };
        let request = scoped.scope_request();
        assert_eq!(request.key, "user:7".to_owned());
        assert_eq!(request.limit, Some(3));
        assert!(!request.anonymous);
    }

    /// Restores the anonymous pool cap even if the test panics.
    struct RestoreAnonChannels(usize);

    impl Drop for RestoreAnonChannels {
        fn drop(&mut self) {
            ANON_FREE_CHANNELS.store(self.0, Ordering::SeqCst);
        }
    }

    #[tokio::test]
    async fn anonymous_pairs_share_one_global_pool() {
        let _serial = RELAY_SERIAL.lock().await;
        let _restore = RestoreAnonChannels(ANON_FREE_CHANNELS.swap(1, Ordering::SeqCst));
        let context = RelayGrantContext {
            class: RelayGrantClass::Free,
            scope: None,
            channels: None,
            bandwidth_kbps: None,
        };
        let first = RelayScopeGuard::acquire(context.scope_request()).unwrap();
        assert_eq!(
            RelayScopeGuard::acquire(context.scope_request()).err(),
            Some("relay channel cap")
        );
        drop(first);
        let second = RelayScopeGuard::acquire(context.scope_request()).unwrap();
        drop(second);
        assert!(!lock_relay_scopes().entries.contains_key(ANONYMOUS_SCOPE));
    }

    /// A pair rejected by its scope cap must leave the parked first leg and its
    /// unconsumed grant usable, and the slot must return when the relay ends.
    #[tokio::test]
    async fn scope_cap_rejects_the_second_pair_and_releases_at_relay_end() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(test_limits(10)));
        let source = ip("127.0.0.1");
        let scope = "test-scope-pair";
        let uuid_a = "test-scope-pair-a";
        let uuid_b = "test-scope-pair-b";

        // Pair A occupies the only channel of its scope.
        assert_eq!(
            grant_context(uuid_a, "free", scope, "1", "5120").await,
            "OK"
        );
        let first_a = new_leg();
        let second_a = new_leg();
        first_a.request.send(request_relay(uuid_a, "")).unwrap();
        second_a.request.send(request_relay(uuid_a, "")).unwrap();
        let task_a1 = tokio::spawn(make_pair_test(
            first_a.stream,
            addr(42_301),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "A parked", |snapshot| snapshot.pending == 1).await;
        let task_a2 = tokio::spawn(make_pair_test(
            second_a.stream,
            addr(42_302),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "A active", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        // Pair B in the same scope: its second leg is rejected.
        assert_eq!(
            grant_context(uuid_b, "free", scope, "1", "5120").await,
            "OK"
        );
        let first_b = new_leg();
        first_b.request.send(request_relay(uuid_b, "")).unwrap();
        let task_b1 = tokio::spawn(make_pair_test(
            first_b.stream,
            addr(42_303),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "B parked", |snapshot| snapshot.pending == 1).await;
        let second_b = new_leg();
        second_b.request.send(request_relay(uuid_b, "")).unwrap();
        make_pair_test(
            second_b.stream,
            addr(42_304),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        )
        .await;
        assert!(second_b.closed.load(Ordering::SeqCst));
        assert!(
            PEERS.lock().await.contains_key(uuid_b),
            "a quota rejection must leave the parked leg in place"
        );
        assert!(
            GRANTS
                .lock()
                .await
                .remaining(uuid_b, Instant::now())
                .is_some(),
            "a quota rejection must not consume the grant"
        );

        // Ending pair A returns the scope slot; B then pairs on its parked leg.
        drop(first_a.request);
        drop(second_a.request);
        task_a2.await.unwrap();
        let retry_b = new_leg();
        retry_b.request.send(request_relay(uuid_b, "")).unwrap();
        let task_b2 = tokio::spawn(make_pair_test(
            retry_b.stream,
            addr(42_305),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "B active", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        drop(first_b.request);
        drop(retry_b.request);
        task_b2.await.unwrap();
        task_b1.abort();
        let _ = task_b1.await;
        assert!(!lock_relay_scopes().entries.contains_key(scope));
        assert_idle(&admission);
        task_a1.abort();
        let _ = task_a1.await;
    }

    /// The distinct-scope bound is a hard admission bound: a new scope past it is
    /// refused, a scope already present is not, and releasing entries reopens
    /// room. The bound is process-wide, so the test restores it.
    #[tokio::test]
    async fn the_scope_entry_bound_refuses_new_scopes_and_recovers() {
        let _serial = RELAY_SERIAL.lock().await;
        struct Restore(usize);
        impl Drop for Restore {
            fn drop(&mut self) {
                MAX_SCOPE_ENTRIES.store(self.0, Ordering::SeqCst);
            }
        }
        let _restore = Restore(MAX_SCOPE_ENTRIES.load(Ordering::SeqCst));
        let occupied = lock_relay_scopes().entries.len();
        MAX_SCOPE_ENTRIES.store(occupied + 1, Ordering::SeqCst);

        let request = |key: &str| RelayScopeRequest {
            key: key.to_owned(),
            limit: None,
            class: RelayGrantClass::Free,
            anonymous: false,
        };
        let rejections = relay_scope_snapshot().rejections;
        let first = RelayScopeGuard::acquire(request("test-scope-bound-a")).unwrap();
        // A scope already present is admitted even at the bound.
        let second = RelayScopeGuard::acquire(request("test-scope-bound-a")).unwrap();
        // A new scope past the bound is refused and counted.
        assert!(RelayScopeGuard::acquire(request("test-scope-bound-b")).is_err());
        assert_eq!(relay_scope_snapshot().rejections, rejections + 1);
        drop(first);
        drop(second);
        // Releasing entries reopens room.
        assert!(RelayScopeGuard::acquire(request("test-scope-bound-b")).is_ok());
        assert!(!lock_relay_scopes()
            .entries
            .contains_key("test-scope-bound-a"));
    }

    #[tokio::test]
    async fn metrics_track_commercial_pairs_and_release_them() {
        let _serial = RELAY_SERIAL.lock().await;
        crate::common::init_start_time();
        let before = relay_scope_snapshot();
        let uuid = "test-metrics-commercial";
        let line = format!(
            "relay-grant {uuid} {} 7 pro test-metrics-scope 1 32768",
            libsodium_rs::utils::bin2hex(&GUID)
        );
        let (first, second, _relayed) = paired_with_grant(uuid, Some(&line)).await;
        let during = relay_scope_snapshot();
        assert_eq!(during.pro_pairs, before.pro_pairs + 1);
        assert!(during.entries >= before.entries + 1);
        let value = metrics().await;
        assert_eq!(
            value["relay_pairs_pro"].as_u64(),
            Some(during.pro_pairs as u64)
        );
        assert_eq!(
            value["relay_pairs_free"].as_u64(),
            Some(during.free_pairs as u64)
        );
        assert_eq!(
            value["relay_pairs_anonymous"].as_u64(),
            Some(during.anonymous_pairs as u64)
        );
        assert_eq!(
            value["relay_scope_entries"].as_u64(),
            Some(during.entries as u64)
        );

        drop(first);
        drop(second);
        for _ in 0..1000 {
            if relay_scope_snapshot().pro_pairs == before.pro_pairs {
                break;
            }
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        assert_eq!(relay_scope_snapshot().pro_pairs, before.pro_pairs);
    }

    // ---- Fair share of the total bandwidth ----

    #[test]
    fn fair_share_without_pro_pairs_gives_free_the_whole_total() {
        assert_eq!(
            fair_share_caps(1000, 0, 100, 0.5, 0),
            FairShareCaps {
                reserved: 0,
                free: 1000
            }
        );
        // After Pro load ended the whole total is Free's again.
        assert_eq!(
            fair_share_caps(1000, 0, 100, 0.5, 400),
            FairShareCaps {
                reserved: 0,
                free: 1000
            }
        );
        // Even a previous reservation inside the hysteresis band is released:
        // no Pro pair is connected, so there is nothing to smooth.
        assert_eq!(
            fair_share_caps(1000, 0, 100, 0.5, 5),
            FairShareCaps {
                reserved: 0,
                free: 1000
            }
        );
    }

    #[test]
    fn fair_share_reserves_pro_demand_within_the_share() {
        // One Pro pair: its own per-pair cap, below the share bound.
        assert_eq!(
            fair_share_caps(1000, 1, 100, 0.5, 0),
            FairShareCaps {
                reserved: 100,
                free: 900
            }
        );
        // Three pairs: the demand grows.
        assert_eq!(
            fair_share_caps(1000, 3, 100, 0.5, 0),
            FairShareCaps {
                reserved: 300,
                free: 700
            }
        );
        // The share bound wins over demand.
        assert_eq!(
            fair_share_caps(1000, 9, 100, 0.5, 0),
            FairShareCaps {
                reserved: 500,
                free: 500
            }
        );
    }

    #[test]
    fn fair_share_is_never_negative_and_never_reserves_above_the_total() {
        assert_eq!(
            fair_share_caps(100, usize::MAX, usize::MAX, 0.99, 0),
            FairShareCaps {
                reserved: 99,
                free: 1
            }
        );
        // A zero total has no bandwidth at all.
        assert_eq!(fair_share_caps(0, 5, 100, 0.5, 0), FairShareCaps::default());
        // A stale previous reservation is re-clamped to the current share
        // bound, never returned as-is and never overflowing the subtraction.
        assert_eq!(
            fair_share_caps(1000, 10, 100, 0.99, 995),
            FairShareCaps {
                reserved: 990,
                free: 10
            }
        );
        // A held value never exceeds the share bound either, and the Free pool
        // keeps at least one bit even on a one-bit total: a limiter cannot
        // take zero.
        assert_eq!(
            fair_share_caps(1000, 1, usize::MAX, 0.99, 1000),
            FairShareCaps {
                reserved: 990,
                free: 10
            }
        );
        assert_eq!(
            fair_share_caps(1, 1, usize::MAX, 0.99, 1),
            FairShareCaps {
                reserved: 0,
                free: 1
            }
        );
    }

    #[test]
    fn fair_share_zero_share_reserves_nothing() {
        assert_eq!(
            fair_share_caps(1000, 5, 100, 0.0, 0),
            FairShareCaps {
                reserved: 0,
                free: 1000
            }
        );
        // Out-of-range shares are clamped, a non-finite one is the default.
        assert_eq!(fair_share_caps(1000, 5, 100, -1.0, 0).reserved, 0);
        assert_eq!(fair_share_caps(1000, 5, 100, 5.0, 0).reserved, 500);
        assert_eq!(
            fair_share_caps(1000, 5, 100, f64::NAN, 0),
            fair_share_caps(1000, 5, 100, DEFAULT_PRO_RESERVED_SHARE, 0)
        );
    }

    #[test]
    fn fair_share_hysteresis_holds_small_changes() {
        // Threshold: min(total/100, pair cap/4) = min(10, 25) = 10.
        // A target within the threshold of the applied value is not applied.
        let held = fair_share_caps(1000, 1, 100, 0.5, 108);
        assert_eq!(
            held,
            FairShareCaps {
                reserved: 108,
                free: 892
            }
        );
        assert_eq!(fair_share_caps(1000, 1, 100, 0.5, 112).reserved, 100);
        // The first Pro pair always reserves, even on a tiny total where the
        // share bound is smaller than the hysteresis of a larger one.
        assert_eq!(
            fair_share_caps(10, 1, 100, 0.5, 0),
            FairShareCaps {
                reserved: 5,
                free: 5
            }
        );
    }

    #[test]
    fn fair_share_held_reservation_is_reclamped_after_a_total_decrease() {
        // A 0.99 share of 1010 applies 999, leaving Free 11 bit/s ...
        assert_eq!(
            fair_share_caps(1010, 1, 1000, 0.99, 0),
            FairShareCaps {
                reserved: 999,
                free: 11
            }
        );
        // ... lowering the total to 1000 moves the target to 990, 9 below the
        // applied value: inside the 10-bit hysteresis, so the old value is
        // held, but only up to the new share bound. Free must not stay pinned
        // to a single bit until some unrelated change.
        assert_eq!(
            fair_share_caps(1000, 1, 1000, 0.99, 999),
            FairShareCaps {
                reserved: 990,
                free: 10
            }
        );
    }

    #[test]
    fn fair_share_applies_the_computed_value_to_the_free_pool() {
        let fair = FairShare::new(1000);
        assert_eq!(fair.free_limiter.speed_limit(), 1000.0);

        // No Pro load: the Free pool is the whole total.
        fair.recompute_with(1000, 100, true);
        assert_eq!(fair.free_limiter.speed_limit(), 1000.0);

        // Two Pro pairs reserve 200: the limiter carries exactly that cap.
        fair.lock().pro_pairs = 2;
        fair.recompute_with(1000, 100, true);
        assert_eq!(fair.free_limiter.speed_limit(), 800.0);
        let snapshot = fair.snapshot();
        assert_eq!(
            (
                snapshot.reserved,
                snapshot.free_cap,
                snapshot.pro_pairs,
                snapshot.free_pairs
            ),
            (200, 800, 2, 0)
        );

        // The configured share bound is applied too.
        fair.lock().max_reserved_share = 0.1;
        fair.recompute_with(1000, 100, true);
        assert_eq!(fair.free_limiter.speed_limit(), 900.0);

        // A change inside the refresh interval is deferred, not lost...
        fair.lock().max_reserved_share = 0.5;
        fair.recompute_with(1000, 100, true);
        assert_eq!(fair.free_limiter.speed_limit(), 800.0);
        fair.lock().pro_pairs = 3;
        fair.lock().last_update = Instant::now();
        fair.recompute_with(1000, 100, false);
        assert_eq!(fair.free_limiter.speed_limit(), 800.0);
        assert!(fair.lock().pending);
        // ...and applied by the next forced recomputation.
        fair.recompute_with(1000, 100, true);
        assert_eq!(fair.free_limiter.speed_limit(), 700.0);
        assert!(!fair.lock().pending);

        // A held reservation is re-clamped to the current share bound and
        // applied, instead of keeping a stale larger pool.
        fair.lock().pro_pairs = 1;
        fair.lock().max_reserved_share = 0.99;
        fair.lock().reserved = 1000;
        fair.recompute_with(1000, usize::MAX, true);
        assert_eq!(fair.free_limiter.speed_limit(), 10.0);
        assert_eq!(fair.snapshot().free_cap, 10);
    }

    // ---- Admission and metrics coverage ----

    /// Serializes tests that inspect process-wide relay counters or park legs.
    static RELAY_SERIAL: Mutex<()> = Mutex::const_new(());

    fn ip(value: &str) -> IpAddr {
        value.parse().unwrap()
    }

    async fn tcp_pair() -> (TcpStream, TcpStream, SocketAddr) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let connect = TcpStream::connect(addr);
        let accept = listener.accept();
        let (accepted, client) = tokio::join!(accept, connect);
        (accepted.unwrap().0, client.unwrap(), addr)
    }

    #[test]
    fn connection_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 2,
            ..test_limits(100)
        }));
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
    fn relay_connection_limit_restores_the_released_contract() {
        // Released default and range for MAX_RELAY_CONNECTIONS.
        assert_eq!(relay_max_connections(None, None).unwrap(), 4096);
        assert_eq!(
            parse_max_relay_connections("MAX_RELAY_CONNECTIONS", "2").unwrap(),
            2
        );
        assert_eq!(
            parse_max_relay_connections(
                "MAX_RELAY_CONNECTIONS",
                &Semaphore::MAX_PERMITS.to_string()
            )
            .unwrap(),
            Semaphore::MAX_PERMITS
        );
        let over = (Semaphore::MAX_PERMITS + 1).to_string();
        for value in ["0", "1", "-1", "abc", "", "999999999999999999999999", &over] {
            assert_eq!(
                parse_max_relay_connections("MAX_RELAY_CONNECTIONS", value)
                    .unwrap_err()
                    .to_string(),
                format!(
                    "MAX_RELAY_CONNECTIONS must be an integer in 2..={}",
                    Semaphore::MAX_PERMITS
                )
            );
        }
    }

    #[test]
    fn canonical_relay_connection_name_wins_over_the_released_alias() {
        assert_eq!(relay_max_connections(Some("32".into()), None).unwrap(), 32);
        assert_eq!(relay_max_connections(None, Some("16".into())).unwrap(), 16);
        assert_eq!(
            relay_max_connections(Some("32".into()), Some("16".into())).unwrap(),
            32
        );
        // The selected name keeps its own diagnostic.
        assert_eq!(
            relay_max_connections(Some("1".into()), Some("16".into()))
                .unwrap_err()
                .to_string(),
            format!(
                "RELAY_MAX_CONNECTIONS must be an integer in 2..={}",
                Semaphore::MAX_PERMITS
            )
        );
    }

    #[test]
    fn pending_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_pending_pairs: 2,
            ..test_limits(100)
        }));
        let first = admission.try_pending().unwrap();
        let second = admission.try_pending().unwrap();
        assert_eq!(admission.try_pending().err(), Some("pending cap"));
        drop(first);
        let third = admission.try_pending().unwrap();
        assert_eq!(admission.snapshot().pending, 2);
        drop((second, third));
        assert_eq!(admission.snapshot().pending, 0);
    }

    #[test]
    fn active_cap_enforced_at_n_and_n_plus_one() {
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_active_pairs: 2,
            ..test_limits(100)
        }));
        let first = admission.try_active().unwrap();
        let second = admission.try_active().unwrap();
        assert_eq!(admission.try_active().err(), Some("active cap"));
        drop(first);
        let third = admission.try_active().unwrap();
        assert_eq!(admission.snapshot().active, 2);
        drop((second, third));
        assert_eq!(admission.snapshot().active, 0);
    }

    #[test]
    fn per_ip_cap_enforced_and_released_on_disconnect() {
        let admission = Arc::new(Admission::new(test_limits(2)));
        let ip_a = ip("198.51.100.1");
        let ip_b = ip("198.51.100.2");
        let a1 = admission.try_ip(ip_a).unwrap();
        let a2 = admission.try_ip(ip_a).unwrap();
        assert_eq!(admission.try_ip(ip_a).err(), Some("per-ip connection cap"));
        let b1 = admission.try_ip(ip_b).unwrap();
        assert_eq!(admission.snapshot().per_ip, vec![(ip_a, 2), (ip_b, 1)]);
        drop(a1);
        drop(a2);
        // The other source is unaffected by A's disconnect.
        assert_eq!(admission.snapshot().per_ip, vec![(ip_b, 1)]);
        let a3 = admission.try_ip(ip_a).unwrap();
        drop((a3, b1));
        assert!(admission.snapshot().per_ip.is_empty());
    }

    #[test]
    fn release_is_idempotent() {
        let admission = Arc::new(Admission::new(test_limits(100)));
        let source = ip("203.0.113.5");
        let mut guard = admission.try_ip(source).unwrap();
        guard.release();
        guard.release();
        drop(guard);
        assert!(admission.snapshot().per_ip.is_empty());

        let mut pending = admission.try_pending().unwrap();
        pending.release();
        pending.release();
        drop(pending);
        assert_eq!(admission.snapshot().pending, 0);
    }

    #[test]
    fn counters_return_to_zero() {
        let admission = Arc::new(Admission::new(test_limits(100)));
        let source = ip("192.0.2.1");
        let conn = admission.try_connection().unwrap();
        let ip_guard = admission.try_ip(source).unwrap();
        let pending = admission.try_pending().unwrap();
        let active = admission.try_active().unwrap();
        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (1, 1, 1)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 1)]);
        drop((conn, ip_guard, pending, active));
        assert_idle(&admission);
    }

    #[test]
    fn ip_reservation_transfer_never_double_counts() {
        let admission = Arc::new(Admission::new(test_limits(1)));
        let socket_ip = ip("127.0.0.1");
        let client_ip = ip("203.0.113.30");
        let guard = admission.try_ip(socket_ip).unwrap();
        let guard = transfer_ip_reservation(&admission, guard, client_ip).unwrap();
        // The socket-IP reservation is gone, not merely added to.
        assert_eq!(admission.snapshot().per_ip, vec![(client_ip, 1)]);

        // A failed transfer has already released the socket reservation, so
        // the caller rejects the connection instead of leaving it mischarged.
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

    /// A stalled WebSocket upgrade still holds its connection and per-IP
    /// reservations, so the caps bound how many can be open at once.
    #[tokio::test]
    async fn ws_upgrade_is_bounded_by_admission_before_the_handshake() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_connections: 1,
            max_pending_pairs: 1,
            max_active_pairs: 1,
            max_connections_per_ip: 1,
        }));
        let (server, client, addr) = tcp_pair().await;
        let connection = reserve(&admission, addr.ip());
        let task = tokio::spawn(make_pair(
            WsStream::Tcp(server),
            addr,
            "",
            limiter(),
            true,
            admission.clone(),
            connection,
            handshake(),
            Default::default(),
        ));
        // The client sends nothing: the upgrade is stalled, not complete.
        assert_eq!(admission.snapshot().connections, 1);
        assert_eq!(admission.snapshot().per_ip, vec![(addr.ip(), 1)]);
        assert_eq!(admission.try_connection().err(), Some("connection cap"));
        assert_eq!(
            admission.try_ip(addr.ip()).err(),
            Some("per-ip connection cap")
        );

        // Closing the peer ends the upgrade and returns the reservations.
        drop(client);
        let _ = task.await.unwrap();
        assert_idle(&admission);
    }

    /// The accept path itself reserves before spawning the handshake task: a
    /// stalled upgrade holds the only slot, and the next accepted socket is
    /// refused instead of starting another handshake.
    #[tokio::test]
    async fn stalled_ws_handshake_is_bounded_on_the_accept_path() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = admission();
        let _restore = RestoreLimits {
            admission: admission.clone(),
            limits: admission.snapshot().limits,
        };
        admission.set_limits(AdmissionLimits {
            max_connections: 1,
            max_pending_pairs: 1,
            max_active_pairs: 1,
            max_connections_per_ip: 1,
        });
        let (server, client, addr) = tcp_pair().await;
        handle_connection(
            WsStream::Tcp(server),
            addr,
            &limiter(),
            "",
            true,
            &Arc::new(Semaphore::new(1)),
            &Default::default(),
        )
        .await;
        wait_until(&admission, "the accept-path reservation", |snapshot| {
            snapshot.connections == 1 && snapshot.per_ip == vec![(addr.ip(), 1)]
        })
        .await;

        let (server2, mut client2, addr2) = tcp_pair().await;
        handle_connection(
            WsStream::Tcp(server2),
            addr2,
            &limiter(),
            "",
            true,
            &Arc::new(Semaphore::new(1)),
            &Default::default(),
        )
        .await;
        // Refused before any upgrade: the peer sees its socket closed.
        let mut buf = [0u8; 1];
        assert_eq!(
            timeout(1000, client2.read(&mut buf))
                .await
                .unwrap()
                .unwrap(),
            0
        );

        // Closing the stalled peer ends the upgrade and returns the slot.
        drop(client);
        wait_until(&admission, "release after the upgrade ends", |snapshot| {
            snapshot.connections == 0 && snapshot.per_ip.is_empty()
        })
        .await;
    }

    /// A trusted proxy's forwarded client IP takes over the per-IP reservation
    /// of the socket it arrived on: released first, acquired second.
    #[tokio::test]
    async fn trusted_forwarded_ip_moves_the_ws_reservation() {
        let _serial = RELAY_SERIAL.lock().await;
        use tokio_tungstenite::tungstenite::client::IntoClientRequest;

        let admission = Arc::new(Admission::new(test_limits(10)));
        let (server, client, addr) = tcp_pair().await;
        let socket_ip = addr.ip();
        let client_ip = ip("203.0.113.30");
        let connection = reserve(&admission, socket_ip);
        let trusted = Arc::new(vec![IpNetwork::from(ip("127.0.0.1"))]);
        let task = tokio::spawn(make_pair(
            WsStream::Tcp(server),
            addr,
            "",
            limiter(),
            true,
            admission.clone(),
            connection,
            handshake(),
            trusted,
        ));

        let mut request = format!("ws://{addr}").into_client_request().unwrap();
        request.headers_mut().insert(
            "X-Real-IP",
            tungstenite::http::HeaderValue::from_static("203.0.113.30"),
        );
        let (mut ws, _) = tokio_tungstenite::client_async(request, client)
            .await
            .unwrap();

        wait_until(&admission, "the forwarded identity", |snapshot| {
            snapshot.per_ip == vec![(client_ip, 1)]
        })
        .await;
        // Never both: the socket-IP slot was released before the client one.
        assert!(!admission
            .snapshot()
            .per_ip
            .iter()
            .any(|(entry, _)| *entry == socket_ip));

        // A first message with no uuid ends the leg; every guard returns.
        ws.send(tungstenite::Message::Binary(request_relay("", "").freeze()))
            .await
            .unwrap();
        task.await.unwrap().unwrap();
        assert_idle(&admission);
    }

    #[tokio::test(start_paused = true)]
    async fn first_message_timeout_releases_admission() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(test_limits(10)));
        let leg = new_leg();
        let connection = reserve(&admission, addr(42_011).ip());
        // No message arrives; paused time reaches the first-message bound.
        make_pair_test(
            leg.stream,
            addr(42_011),
            "",
            limiter(),
            admission.clone(),
            connection,
        )
        .await;
        assert_idle(&admission);
    }

    #[tokio::test]
    async fn malformed_first_message_releases_admission() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(test_limits(10)));
        let leg = new_leg();
        leg.request
            .send(BytesMut::from(&b"not-a-rendezvous-message"[..]))
            .unwrap();
        let connection = reserve(&admission, addr(42_012).ip());
        make_pair_test(
            leg.stream,
            addr(42_012),
            "",
            limiter(),
            admission.clone(),
            connection,
        )
        .await;
        assert_idle(&admission);
    }

    #[tokio::test]
    async fn licence_key_mismatch_releases_admission() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(test_limits(10)));
        let leg = new_leg();
        leg.request
            .send(request_relay("test-admission-licence", "wrong-key"))
            .unwrap();
        let connection = reserve(&admission, addr(42_013).ip());
        make_pair_test(
            leg.stream,
            addr(42_013),
            "expected-key",
            limiter(),
            admission.clone(),
            connection,
        )
        .await;
        assert_idle(&admission);
    }

    /// Both sockets of a relay hold one connection and one per-IP unit each,
    /// plus one active pair, until the relay closes.
    #[tokio::test]
    async fn paired_relay_holds_both_sockets_admission_until_close() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(test_limits(10)));
        let uuid = "test-admission-paired";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let source = ip("127.0.0.1");

        let first = new_leg();
        let second = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        second.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(make_pair_test(
            first.stream,
            addr(42_021),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "parked leg", |snapshot| {
            snapshot.pending == 1 && snapshot.connections == 1
        })
        .await;
        let second_task = tokio::spawn(make_pair_test(
            second.stream,
            addr(42_022),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (2, 0, 1)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 2)]);

        drop(first.request);
        drop(second.request);
        second_task.await.unwrap();
        assert_idle(&admission);

        first_task.abort();
        let _ = first_task.await;
    }

    /// A rejected second leg must leave the parked first leg (and its grant)
    /// usable: the active cap is checked before the park is taken.
    #[tokio::test]
    async fn active_cap_rejection_preserves_the_parked_leg() {
        let _serial = RELAY_SERIAL.lock().await;
        let admission = Arc::new(Admission::new(AdmissionLimits {
            max_active_pairs: 0,
            ..test_limits(10)
        }));
        let uuid = "test-admission-active-cap";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let source = ip("127.0.0.1");

        let first = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(make_pair_test(
            first.stream,
            addr(42_031),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "parked leg", |snapshot| snapshot.pending == 1).await;

        let second = new_leg();
        second.request.send(request_relay(uuid, "")).unwrap();
        make_pair_test(
            second.stream,
            addr(42_032),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        )
        .await;

        let snapshot = admission.snapshot();
        assert_eq!(
            (snapshot.connections, snapshot.pending, snapshot.active),
            (1, 1, 0)
        );
        assert_eq!(snapshot.per_ip, vec![(source, 1)]);
        assert!(
            PEERS.lock().await.contains_key(uuid),
            "the rejected pair must leave the parked leg in place"
        );
        // The grant was not consumed either: the leg is still pairable.
        assert!(GRANTS
            .lock()
            .await
            .remaining(uuid, Instant::now())
            .is_some());

        PEERS.lock().await.remove(uuid);
        first_task.abort();
        let _ = first_task.await;
        assert_idle(&admission);
    }

    const METRICS_FIELDS: &[&str] = &[
        "version",
        "uptime_secs",
        "connections",
        "connections_limit",
        "pending",
        "pending_limit",
        "active",
        "active_limit",
        "per_ip_entries",
        "per_ip_limit",
        "usage_entries",
        "relay_sessions_total",
        "relay_bytes_total",
        "downgraded_sessions_total",
        "admission_rejections",
        "relay_pairs_free",
        "relay_pairs_pro",
        "relay_pairs_anonymous",
        "relay_scope_entries",
        "relay_quota_rejections",
        "anonymous_channels_limit",
        "free_pool_bandwidth_limit",
        "pro_reserved_bandwidth",
        "fair_share_pairs_free",
        "fair_share_pairs_pro",
        "blacklist_entries",
        "blocklist_entries",
        "total_bandwidth_limit",
        "single_bandwidth_limit",
        "limit_speed",
        "downgrade_threshold",
        "downgrade_start_check_secs",
    ];

    fn metrics_json(raw: &str) -> serde_json::Value {
        assert_eq!(
            raw.trim_end().lines().count(),
            1,
            "metrics must be exactly one line: {raw:?}"
        );
        serde_json::from_str(raw.trim()).expect("metrics must be valid JSON")
    }

    async fn metrics() -> serde_json::Value {
        metrics_json(&check_cmd(b"metrics", limiter()).await)
    }

    #[tokio::test]
    async fn metrics_is_one_json_line_with_the_documented_aggregate_fields() {
        let _serial = RELAY_SERIAL.lock().await;
        crate::common::init_start_time();
        let value = metrics().await;
        let object = value.as_object().expect("metrics must be a JSON object");
        for field in METRICS_FIELDS {
            assert!(
                object.contains_key(*field),
                "missing metrics field {field}: {value}"
            );
        }
        // Exactly the documented fields: no per-session, per-peer or per-IP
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
        assert!(value["connections"].is_u64());
        assert!(value["relay_bytes_total"].is_u64());
    }

    #[tokio::test]
    async fn metrics_counters_track_admission_state() {
        let _serial = RELAY_SERIAL.lock().await;
        crate::common::init_start_time();
        let admission = admission();
        let before = metrics().await["connections"].as_u64().unwrap();
        let connection = admission.try_connection().unwrap();
        let per_ip = admission.try_ip(ip("203.0.113.77")).unwrap();
        let pending = admission.try_pending().unwrap();
        let active = admission.try_active().unwrap();
        let value = metrics().await;
        assert_eq!(value["connections"].as_u64().unwrap(), before + 1);
        assert_eq!(value["pending"].as_u64(), Some(1));
        assert_eq!(value["active"].as_u64(), Some(1));
        assert_eq!(value["per_ip_entries"].as_u64(), Some(1));
        drop((connection, per_ip, pending, active));
        let value = metrics().await;
        assert_eq!(value["connections"].as_u64().unwrap(), before);
        assert_eq!(value["pending"].as_u64(), Some(0));
        assert_eq!(value["active"].as_u64(), Some(0));
        assert_eq!(value["per_ip_entries"].as_u64(), Some(0));
    }

    #[tokio::test]
    async fn metrics_relay_counters_track_a_paired_session() {
        // Serialized with the other relay tests so the counter reset below
        // cannot race a concurrent session.
        let _serial = RELAY_SERIAL.lock().await;
        crate::common::init_start_time();
        RELAY_SESSIONS_TOTAL.store(0, Ordering::Relaxed);
        RELAY_BYTES_TOTAL.store(0, Ordering::Relaxed);
        DOWNGRADED_SESSIONS_TOTAL.store(0, Ordering::Relaxed);
        let admission = Arc::new(Admission::new(test_limits(10)));
        let uuid = "test-admission-metrics";
        let payload = b"metrics-relay-payload";
        assert_eq!(grant(uuid, GUID, 1).await, "OK");
        let source = ip("127.0.0.1");

        let first = new_leg();
        let mut second = new_leg();
        first.request.send(request_relay(uuid, "")).unwrap();
        second.request.send(request_relay(uuid, "")).unwrap();
        let first_task = tokio::spawn(make_pair_test(
            first.stream,
            addr(42_101),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "parked leg", |snapshot| snapshot.pending == 1).await;
        let second_task = tokio::spawn(make_pair_test(
            second.stream,
            addr(42_102),
            "",
            limiter(),
            admission.clone(),
            reserve(&admission, source),
        ));
        wait_until(&admission, "active pair", |snapshot| {
            snapshot.active == 1 && snapshot.pending == 0
        })
        .await;

        first.request.send(BytesMut::from(&payload[..])).unwrap();
        let relayed = timeout(1000, second.relayed.recv())
            .await
            .expect("relayed bytes must arrive")
            .expect("relay stream must stay open");
        assert_eq!(&relayed[..], &payload[..]);

        let value = metrics().await;
        assert_eq!(value["relay_sessions_total"].as_u64(), Some(1));
        assert_eq!(
            value["relay_bytes_total"].as_u64(),
            Some(payload.len() as u64)
        );
        assert_eq!(value["downgraded_sessions_total"].as_u64(), Some(0));

        drop(first.request);
        drop(second.request);
        second_task.await.unwrap();
        assert_idle(&admission);
        first_task.abort();
        let _ = first_task.await;
    }

    /// `limits` reports the same aggregate commercial configuration as
    /// `metrics`: the anonymous pool cap, the reserved share and the applied
    /// Free-pool split.
    #[tokio::test]
    async fn limits_reports_the_commercial_configuration() {
        // Serialized with the tests that swap the process-wide pool caps.
        let _serial = RELAY_SERIAL.lock().await;
        let raw = check_cmd(b"limits", limiter()).await;
        assert!(
            raw.contains(&format!(
                "anonymous channels limit: {}",
                ANON_FREE_CHANNELS.load(Ordering::SeqCst)
            )),
            "limits must show the anonymous pool cap: {raw}"
        );
        assert!(
            raw.contains("pro reserved share:"),
            "limits must show the reserved share: {raw}"
        );
        assert!(
            raw.contains("free pool:") && raw.contains("bit/s"),
            "limits must show the applied Free pool: {raw}"
        );
    }

    #[tokio::test]
    async fn metrics_command_parses_through_the_admin_cli() {
        let _serial = RELAY_SERIAL.lock().await;
        crate::common::init_start_time();
        let help = check_cmd(b"h", limiter()).await;
        assert!(help.contains("metrics"), "help must list metrics: {help}");
        // The Go API sends the command and its (empty) argument
        // space-separated; the first token selects the command.
        let raw = check_cmd(b"metrics ", limiter()).await;
        assert!(raw.trim_start().starts_with('{'));
        metrics_json(&raw);
    }
    #[tokio::test]
    async fn relay_finishes_accepted_write_after_reverse_eof() {
        let _serial = RELAY_SERIAL.lock().await;
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        for (raw, stall) in [(false, false), (false, true), (true, false), (true, true)] {
            let (client, source) = tokio::io::duplex(1024);
            let (destination, mut receiver) = tokio::io::duplex(32);
            let mut client = FramedStream::from(client, addr);
            let mut codec = BytesCodec::new();
            if raw {
                client.set_raw();
                codec.set_raw();
            }
            let mut task = tokio::spawn(relay(
                addr,
                FramedStream::from(source, addr),
                Box::new(FramedStream::from(
                    with_write_stall_timeout(destination, Duration::from_secs(2)),
                    addr,
                )),
                raw,
                Limiter::new(1024. * 1024. * 1024.),
                FairShareGuard::acquire(RelayPairClass::Free),
                uuid::Uuid::new_v4().to_string(),
                Arc::new(UsageEntry::default()),
                None,
            ));
            let payload = Bytes::from(vec![7; 128]);
            let mut expected = BytesMut::new();
            codec.encode(payload.clone(), &mut expected).unwrap();
            client.send_bytes(payload).await.unwrap();
            let mut received = vec![0; 1];
            timeout(1000, receiver.read_exact(&mut received))
                .await
                .unwrap()
                .unwrap();
            // The first write is blocked; subsequent bytes have not been accepted.
            client
                .send_bytes(Bytes::from_static(b"not yet accepted"))
                .await
                .unwrap();
            receiver.shutdown().await.unwrap();
            assert!(timeout(100, &mut task).await.is_err());
            if stall {
                let err = timeout(3000, task).await.unwrap().unwrap().unwrap_err();
                assert_eq!(
                    err.downcast_ref::<Error>().unwrap().kind(),
                    std::io::ErrorKind::TimedOut
                );
            } else {
                timeout(3000, receiver.read_to_end(&mut received))
                    .await
                    .unwrap()
                    .unwrap();
                assert_eq!(received.as_slice(), expected.as_ref());
                timeout(1000, task).await.unwrap().unwrap().unwrap();
            }
        }
    }

    #[tokio::test]
    async fn relay_finishes_shared_reservation_after_reverse_eof() {
        let _serial = RELAY_SERIAL.lock().await;
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        for raw in [false, true] {
            let (client, source) = tokio::io::duplex(1024);
            let (destination, mut receiver) = tokio::io::duplex(1024);
            let mut client = FramedStream::from(client, addr);
            let mut codec = BytesCodec::new();
            if raw {
                client.set_raw();
                codec.set_raw();
            }
            let limiter = Limiter::new(2048.);
            let mut task = tokio::spawn(relay(
                addr,
                FramedStream::from(source, addr),
                Box::new(FramedStream::from(destination, addr)),
                raw,
                limiter.clone(),
                FairShareGuard::acquire(RelayPairClass::Free),
                uuid::Uuid::new_v4().to_string(),
                Arc::new(UsageEntry::default()),
                None,
            ));
            let payload = Bytes::from(vec![7; 512]);
            let mut expected = BytesMut::new();
            codec.encode(payload.clone(), &mut expected).unwrap();
            client.send_bytes(payload.clone()).await.unwrap();
            timeout(1000, async {
                while limiter.total_bytes_consumed() != payload.len() * 8 {
                    tokio::task::yield_now().await;
                }
            })
            .await
            .unwrap();
            receiver.shutdown().await.unwrap();
            assert!(timeout(100, &mut task).await.is_err());
            let mut received = Vec::new();
            timeout(5000, receiver.read_to_end(&mut received))
                .await
                .unwrap()
                .unwrap();
            assert_eq!(received.as_slice(), expected.as_ref());
            timeout(1000, task).await.unwrap().unwrap().unwrap();
            assert_eq!(limiter.total_bytes_consumed(), payload.len() * 8);
        }
    }

    #[tokio::test]
    async fn relay_cancel_during_limiter_wait_refunds_debit() {
        let _serial = RELAY_SERIAL.lock().await;
        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (client, source) = tokio::io::duplex(1024);
        let (destination, _receiver) = tokio::io::duplex(1024);
        let mut client = FramedStream::from(client, addr);
        // 2048 bit/s: the chunk is debited synchronously, then sleeps for seconds.
        let limiter = Limiter::new(2048.);
        let task = tokio::spawn(relay(
            addr,
            FramedStream::from(source, addr),
            Box::new(FramedStream::from(destination, addr)),
            false,
            limiter.clone(),
            FairShareGuard::acquire(RelayPairClass::Free),
            uuid::Uuid::new_v4().to_string(),
            Arc::new(UsageEntry::default()),
            None,
        ));
        let payload = Bytes::from(vec![7; 512]);
        client.send_bytes(payload.clone()).await.unwrap();
        let bits = payload.len() * 8;
        timeout(1000, async {
            while limiter.total_bytes_consumed() != bits {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        task.abort();
        assert!(task.await.unwrap_err().is_cancelled());
        timeout(1000, async {
            while limiter.total_bytes_consumed() != 0 {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
        // unconsume saturates, so this only proves at least one refund; the
        // exactly-once case is discriminated in limiter_refund_is_exactly_once.
        for _ in 0..10 {
            tokio::task::yield_now().await;
        }
        assert_eq!(limiter.total_bytes_consumed(), 0);
    }

    #[tokio::test]
    async fn relay_cancel_after_send_commit_does_not_refund() {
        let _serial = RELAY_SERIAL.lock().await;
        let addr: SocketAddr = "192.0.2.1:12345".parse().unwrap();
        let (client, source) = tokio::io::duplex(1024);
        let (destination, mut receiver) = tokio::io::duplex(32);
        let mut client = FramedStream::from(client, addr);
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let task = tokio::spawn(relay(
            addr,
            FramedStream::from(source, addr),
            Box::new(FramedStream::from(destination, addr)),
            false,
            limiter.clone(),
            FairShareGuard::acquire(RelayPairClass::Free),
            uuid::Uuid::new_v4().to_string(),
            Arc::new(UsageEntry::default()),
            None,
        ));
        let payload = Bytes::from(vec![9; 128]);
        client.send_bytes(payload.clone()).await.unwrap();
        let mut prefix = [0; 1];
        timeout(1000, receiver.read_exact(&mut prefix))
            .await
            .unwrap()
            .unwrap();
        // The chunk was committed before the blocked send: bytes may already be
        // on the wire, so the debit must never be refunded after cancellation.
        let bits = payload.len() * 8;
        assert_eq!(limiter.total_bytes_consumed(), bits);
        task.abort();
        assert!(task.await.unwrap_err().is_cancelled());
        for _ in 0..10 {
            tokio::task::yield_now().await;
        }
        assert_eq!(limiter.total_bytes_consumed(), bits);
    }

    #[tokio::test]
    async fn limiter_refund_shortens_only_new_waits() {
        let _serial = RELAY_SERIAL.lock().await;
        // 4000 units/s with the default 100 ms refill: the first 1600-bit
        // debit waits about 0.4 s.
        let limiter = Limiter::new(4000.);
        let bits = 1600;
        let start = tokio::time::Instant::now();
        let waiting = tokio::spawn({
            let limiter = limiter.clone();
            async move {
                limiter.consume(bits).await;
                start.elapsed()
            }
        });
        while limiter.total_bytes_consumed() != bits {
            tokio::task::yield_now().await;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;

        let with_reservation;
        {
            // A cancelled forward refunds its debit through the guard.
            let mut reservation = LimiterReservation::new();
            let wait = reservation.consume(&limiter, bits);
            tokio::pin!(wait);
            assert!(timeout(20, &mut wait).await.is_err());
            // A consumer arriving while the debit is still reserved waits for it.
            with_reservation = limiter.consume_duration(bits);
            limiter.unconsume(bits);
        }
        // One arriving after the refund does not.
        let after_refund = limiter.consume_duration(bits);
        limiter.unconsume(bits);
        assert!(after_refund + Duration::from_millis(150) <= with_reservation);
        // The refund never shortens an already scheduled sleep: the waiting
        // task's delay was fixed at ~400 ms, and only a recalculated sleep
        // could bring it near zero. Timers never complete early, so 350 ms
        // keeps a margin while still discriminating.
        let waited = timeout(1000, waiting).await.unwrap().unwrap();
        assert!(waited >= Duration::from_millis(350));
        assert_eq!(limiter.total_bytes_consumed(), bits);
    }

    #[tokio::test]
    async fn limiter_refund_is_exactly_once() {
        let _serial = RELAY_SERIAL.lock().await;
        // 4000 units/s: capacity is 400 units, so one 400-unit refund fits in
        // the bucket while a second one would remain visible as surplus.
        let limiter = Limiter::new(4000.);
        // Drain the bucket so exactly one refund restores zero credit.
        limiter.consume_duration(400);

        {
            let mut reservation = LimiterReservation::new();
            let wait = reservation.consume(&limiter, 400);
            tokio::pin!(wait);
            assert!(timeout(1, &mut wait).await.is_err());
        }
        // After exactly one refund a 399-unit debit still has to wait...
        let waited = limiter.consume_duration(399);
        limiter.unconsume(399);
        assert!(waited > Duration::ZERO);
        assert_eq!(limiter.total_bytes_consumed(), 400);

        // ...while a second refund (which the guard must never make) leaves
        // surplus credit and makes the same debit free.
        limiter.unconsume(400);
        assert_eq!(limiter.consume_duration(399), Duration::ZERO);
        limiter.unconsume(399);
    }

    #[tokio::test]
    async fn limiter_reservation_refunds_every_debit() {
        let _serial = RELAY_SERIAL.lock().await;
        // The restricted and normal branches share one guard, so a dropped
        // reservation must refund both of its entries.
        let fast = Limiter::new(1024. * 1024. * 1024.);
        let slow = Limiter::new(2048.);
        let bits = 512;
        {
            let mut reservation = LimiterReservation::new();
            let wait = async {
                reservation.consume(&fast, bits).await;
                reservation.consume(&slow, bits).await;
            };
            tokio::pin!(wait);
            // The fast debit completes, the slow one stays reserved.
            assert!(timeout(1, &mut wait).await.is_err());
        }
        assert_eq!(fast.total_bytes_consumed(), 0);
        assert_eq!(slow.total_bytes_consumed(), 0);
    }
    async fn mixed_tcp_sink_gathers_original_payload_across_partial_writes() {
        use std::{
            io::{ErrorKind, IoSlice},
            task::{Context, Poll},
        };
        use tokio::io::ReadBuf;

        struct Probe {
            payload: Bytes,
            written: usize,
            failure: Option<(usize, ErrorKind)>,
            flushed: Arc<AtomicBool>,
        }

        impl AsyncRead for Probe {
            fn poll_read(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &mut ReadBuf<'_>,
            ) -> Poll<std::io::Result<()>> {
                Poll::Pending
            }
        }

        impl AsyncWrite for Probe {
            fn poll_write(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &[u8],
            ) -> Poll<std::io::Result<usize>> {
                panic!("unexpected scalar write")
            }

            fn is_write_vectored(&self) -> bool {
                true
            }

            fn poll_write_vectored(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                bufs: &[IoSlice<'_>],
            ) -> Poll<std::io::Result<usize>> {
                let this = self.get_mut();
                let header = [1u8, 1];
                let payload_offset = this.written.saturating_sub(header.len());
                if this.written < header.len() {
                    assert_eq!(bufs.len(), 2);
                    assert_eq!(&*bufs[0], &header[this.written..]);
                } else {
                    assert_eq!(bufs.len(), 1);
                }
                let actual = &*bufs[bufs.len() - 1];
                let expected = &this.payload[payload_offset..];
                assert_eq!(actual.as_ptr(), expected.as_ptr());
                assert_eq!(actual, expected);
                if let Some((offset, kind)) = this.failure {
                    if this.written >= offset {
                        return match kind {
                            ErrorKind::TimedOut => Poll::Pending,
                            ErrorKind::WriteZero => Poll::Ready(Ok(0)),
                            _ => Poll::Ready(Err(Error::from(kind))),
                        };
                    }
                }
                let n = if this.written == 0 {
                    1
                } else {
                    (header.len() + this.payload.len() - this.written).min(5)
                };
                this.written += n;
                Poll::Ready(Ok(n))
            }

            fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<std::io::Result<()>> {
                assert_eq!(self.written, self.payload.len() + 2);
                if let Some((offset, kind)) = self.failure {
                    assert_eq!(offset, self.written);
                    return Poll::Ready(Err(Error::from(kind)));
                }
                self.flushed.store(true, Ordering::Relaxed);
                Poll::Ready(Ok(()))
            }

            fn poll_shutdown(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
            ) -> Poll<std::io::Result<()>> {
                Poll::Ready(Ok(()))
            }
        }

        let addr = "192.0.2.1:12345".parse().unwrap();
        for failure in [
            None,
            Some((1, ErrorKind::WriteZero)),
            Some((6, ErrorKind::BrokenPipe)),
            Some((6, ErrorKind::Interrupted)),
            Some((6, ErrorKind::TimedOut)),
            Some((66, ErrorKind::BrokenPipe)),
        ] {
            let payload = Bytes::from(vec![7; 64]);
            let flushed = Arc::new(AtomicBool::new(false));
            let transport = with_write_stall_timeout(
                Probe {
                    payload: payload.clone(),
                    written: 0,
                    failure,
                    flushed: flushed.clone(),
                },
                Duration::from_millis(50),
            );
            let (_, mut sink) = Box::new(FramedStream::from(transport, addr)).into_halves(false);
            let result = timeout(2000, sink.send(payload)).await.unwrap();
            if let Some((_, kind)) = failure {
                assert_eq!(
                    result.unwrap_err().downcast_ref::<Error>().unwrap().kind(),
                    kind
                );
                assert!(!flushed.load(Ordering::Relaxed));
            } else {
                result.unwrap();
                assert!(flushed.load(Ordering::Relaxed));
            }
        }
    }

    #[tokio::test]
    async fn mixed_tcp_split_preserves_read_ahead_and_pending_output() {
        let _serial = RELAY_SERIAL.lock().await;
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        for pending in [false, true] {
            let mut client = TcpStream::connect(addr).await.unwrap();
            let (socket, peer_addr) = listener.accept().await.unwrap();
            let mut framed = FramedStream::from(
                with_write_stall_timeout(socket, RELAY_WRITE_STALL_TIMEOUT),
                peer_addr,
            );
            let payload = Bytes::from_static(b"read-ahead");
            BytesCodec::new()
                .encode(payload.clone(), framed.read_buffer_mut())
                .unwrap();
            let first = Bytes::from_static(b"pending");
            let second = Bytes::from(vec![9; 16384]);
            let mut expected = BytesMut::new();
            if pending {
                BytesCodec::new()
                    .encode(first.clone(), &mut expected)
                    .unwrap();
                framed.write_buffer_mut().extend_from_slice(&expected);
            }
            BytesCodec::new()
                .encode(second.clone(), &mut expected)
                .unwrap();
            // Construct a readable Framed state with deterministic buffered input.
            framed.0 = hbb_common::tokio_util::codec::Framed::from_parts(framed.0.into_parts());
            let (mut reader, mut writer) = Box::new(framed).into_halves(false);
            assert_eq!(
                timeout(1000, reader.next())
                    .await
                    .unwrap()
                    .unwrap()
                    .unwrap(),
                payload
            );
            let mut received = vec![0; expected.len()];
            let (sent, read) = tokio::join!(
                writer.send(second),
                timeout(1000, client.read_exact(&mut received))
            );
            sent.unwrap();
            read.unwrap().unwrap();
            assert_eq!(received.as_slice(), expected.as_ref());
        }
    }

    #[tokio::test]
    async fn relay_raw_sink_writes_original_bytes_and_propagates_errors() {
        let _serial = RELAY_SERIAL.lock().await;
        use std::{
            io,
            task::{Context, Poll},
        };
        use tokio::io::ReadBuf;

        struct Probe {
            expected: Bytes,
            offset: usize,
            error: Option<std::io::ErrorKind>,
            flushed: Arc<AtomicBool>,
        }

        impl AsyncRead for Probe {
            fn poll_read(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &mut ReadBuf<'_>,
            ) -> Poll<std::io::Result<()>> {
                Poll::Pending
            }
        }

        impl AsyncWrite for Probe {
            fn poll_write(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                buf: &[u8],
            ) -> Poll<std::io::Result<usize>> {
                let this = self.get_mut();
                let remaining = &this.expected[this.offset..];
                assert_eq!(buf, remaining);
                assert_eq!(buf.as_ptr(), remaining.as_ptr());
                if this.offset != 0 {
                    if let Some(kind) = this.error.take() {
                        return Poll::Ready(if kind == std::io::ErrorKind::WriteZero {
                            Ok(0)
                        } else {
                            Err(Error::from(kind))
                        });
                    }
                }
                let n = buf.len().min(3);
                this.offset += n;
                Poll::Ready(Ok(n))
            }

            fn poll_write_vectored(
                self: Pin<&mut Self>,
                _: &mut Context<'_>,
                _: &[std::io::IoSlice<'_>],
            ) -> Poll<io::Result<usize>> {
                panic!("raw payload must retain scalar writes");
            }

            fn is_write_vectored(&self) -> bool {
                true
            }

            fn poll_flush(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
                assert_eq!(self.offset, self.expected.len());
                self.flushed.store(true, Ordering::Relaxed);
                Poll::Ready(Ok(()))
            }

            fn poll_shutdown(self: Pin<&mut Self>, _: &mut Context<'_>) -> Poll<io::Result<()>> {
                Poll::Ready(Ok(()))
            }
        }

        let addr = "192.0.2.1:12345".parse().unwrap();
        let payload = BytesMut::from(&b"opaque relay payload"[..]).freeze();
        for error in [
            None,
            Some(std::io::ErrorKind::WriteZero),
            Some(std::io::ErrorKind::BrokenPipe),
            Some(std::io::ErrorKind::Interrupted),
        ] {
            let flushed = Arc::new(AtomicBool::new(false));
            let stream = FramedStream::from(
                Probe {
                    expected: payload.clone(),
                    offset: 0,
                    error,
                    flushed: flushed.clone(),
                },
                addr,
            );
            let (_read, mut write) = Box::new(stream).into_halves(true);
            let result = write.send(payload.clone()).await;
            if let Some(kind) = error {
                let err = result.unwrap_err();
                assert_eq!(err.downcast_ref::<Error>().unwrap().kind(), kind);
                assert!(!flushed.load(Ordering::Relaxed));
            } else {
                result.unwrap();
                assert!(flushed.load(Ordering::Relaxed));
            }
        }
    }

    #[tokio::test]
    async fn relay_raw_transition_keeps_read_ahead_and_pending_output() {
        let _serial = RELAY_SERIAL.lock().await;
        use hbb_common::{bytes_codec::BytesCodec, tokio_util::codec::Encoder};

        let addr = "192.0.2.1:12345".parse().unwrap();
        let (socket, mut remote) = tokio::io::duplex(128);
        let mut tcp = FramedStream::from(socket, addr);
        let mut wire = BytesMut::new();
        BytesCodec::new()
            .encode(Bytes::from_static(b"request"), &mut wire)
            .unwrap();
        wire.extend_from_slice(b"ahead");
        remote.write_all(&wire).await.unwrap();
        assert_eq!(tcp.recv().await.unwrap().unwrap().as_ref(), b"request");
        assert_eq!(tcp.read_buffer().as_ref(), b"ahead");
        let (mut read, _write) = Box::new(tcp).into_halves(true);
        assert_eq!(
            timeout(1000, read.next())
                .await
                .unwrap()
                .unwrap()
                .unwrap()
                .as_ref(),
            b"ahead"
        );
        remote.write_all(b"next").await.unwrap();
        assert_eq!(
            timeout(1000, read.next())
                .await
                .unwrap()
                .unwrap()
                .unwrap()
                .as_ref(),
            b"next"
        );
        remote.shutdown().await.unwrap();
        assert!(timeout(1000, read.next()).await.unwrap().is_none());

        let (socket, mut remote) = tokio::io::duplex(128);
        let mut tcp = FramedStream::from(socket, addr);
        tcp.write_buffer_mut().extend_from_slice(b"pending ");
        let (_read, mut write) = Box::new(tcp).into_halves(true);
        write.send(Bytes::from_static(b"next")).await.unwrap();
        let mut received = [0; 12];
        remote.read_exact(&mut received).await.unwrap();
        assert_eq!(&received, b"pending next");
    }
    #[test]
    fn relay_list_mutations_normalize_equivalent_ip_keys() {
        let mut set = HashSet::new();
        insert_ips(&mut set, "::ffff:192.0.2.1||2001:0DB8:0:0:0:0:0:1|");
        assert_eq!(set.len(), 2);
        assert!(set.contains("192.0.2.1"));
        assert!(set.contains("2001:db8::1"));

        remove_ips(&mut set, "192.0.2.1||2001:db8::1|");
        assert!(set.is_empty());
    }

    #[test]
    fn relay_ip_keys_normalize_mapped_and_canonical_ipv6_addresses() {
        for (input, expected) in [
            ("192.0.2.1:21117", "192.0.2.1"),
            ("[::ffff:192.0.2.1]:21117", "192.0.2.1"),
            ("[::ffff:127.0.0.1]:21117", "127.0.0.1"),
            ("[::192.0.2.1]:21117", "192.0.2.1"),
            ("[::127.0.0.1]:21117", "127.0.0.1"),
            ("[::]:21117", "0.0.0.0"),
            ("[2001:0DB8:0:0:0:0:0:1]:21117", "2001:db8::1"),
            ("[::1]:21117", "::1"),
        ] {
            let addr: SocketAddr = input.parse().unwrap();
            assert_eq!(relay_ip_key(addr), expected, "{input}");
            assert_eq!(
                normalize_relay_ip(&addr.ip().to_string()),
                expected,
                "{input}"
            );
        }
        assert_eq!(normalize_relay_ip("::"), "0.0.0.0");
        assert_eq!(normalize_relay_ip("not-an-ip"), "not-an-ip");
    }
    #[tokio::test]
    async fn console_reply_write_times_out_for_stalled_client() {
        // A reply far larger than the socket buffers, with a client that never
        // reads: the handler must give up at the console deadline and close.
        let prefix = format!("console-stall-{}", uuid::Uuid::new_v4());
        {
            let mut usage = USAGE.write().await;
            for i in 0..60_000 {
                let entry = UsageEntry::default();
                entry.store((1000, i, 1, 1));
                usage.insert(
                    format!("{prefix}-{i:06}-{}", "x".repeat(200)),
                    Arc::new(entry),
                );
            }
        }
        let limiter = Limiter::new(1024. * 1024. * 1024.);
        let expected = check_cmd(b"usage", limiter.clone()).await.len();
        assert!(expected > 8 << 20);

        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let socket = tokio::net::TcpSocket::new_v4().unwrap();
        socket.set_recv_buffer_size(4096).unwrap();
        let mut client = socket.connect(addr).await.unwrap();
        let (stream, peer_addr) = listener.accept().await.unwrap();
        handle_connection(
            WsStream::Tcp(stream),
            peer_addr,
            &limiter,
            "",
            false,
            &Arc::new(Semaphore::new(1)),
            &Default::default(),
        )
        .await;
        client.write_all(b"usage").await.unwrap();
        // Do not read: let the write deadline expire.
        tokio::time::sleep(CONSOLE_WRITE_STALL_TIMEOUT + Duration::from_secs(1)).await;

        let mut received = 0;
        let mut buf = [0u8; 64 << 10];
        let closed = timeout(5000, async {
            loop {
                match client.read(&mut buf).await {
                    Ok(0) | Err(_) => break,
                    Ok(n) => received += n,
                }
            }
        })
        .await;
        assert!(
            closed.is_ok(),
            "console connection did not close after the deadline"
        );
        assert!(
            received < expected,
            "console reply completed despite the stalled client: {received} >= {expected}"
        );
        USAGE.write().await.retain(|id, _| !id.starts_with(&prefix));
    }
}
