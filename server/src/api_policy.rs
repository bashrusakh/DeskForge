//! Registration-continuity, admission and deployment policy client.
//!
//! HBBS asks the local API whether a persisted registration is managed before
//! it replaces that registration's key or renames it, whether a new
//! connection to a registration is admitted, and whether a genuinely new
//! registration is deployed. The channel is the loopback-only
//! internal command listener documented in `api/internalcmd`: one request
//! line per connection, answered with one exact JSON line.
//!
//! Anything other than the exact answers (refused connection, timeout,
//! `ERROR`, empty or malformed answer) leaves the policy undetermined. Callers
//! must fail closed in that case: an assigned device is never silently
//! allowed to rotate its registration identity, and a connection is never
//! admitted without a confirmed allow.
//!
//! What the checks can guarantee, exactly: HBBS-local registration mutations
//! are serialized; API-side assignment changes are not distributed-locked,
//! the policy answer is a snapshot, and the residual window is bounded and
//! fail-closed (no OK while the last observed policy is managed or
//! unavailable).

use async_trait::async_trait;
use hbb_common::{
    bytes::Bytes,
    log,
    tokio::{
        io::{AsyncReadExt, AsyncWriteExt},
        net::TcpStream,
        sync::Semaphore,
        time::{timeout, Duration},
    },
};
use libsodium_rs::utils::bin2hex;
use std::{net::SocketAddr, sync::Arc};

/// Loopback port of the API internal command listener. Mirrors
/// `DefaultInternalPort` in `api/config`; a deployment can move both sides
/// with [`INTERNAL_PORT_ENV`].
const DEFAULT_INTERNAL_PORT: u16 = 21120;

/// Environment variable shared with the Go API.
///
/// It is the single representation of the port: HBBS and the Go API both read
/// it directly, and there is no config-file setting for it. An empty or unset
/// value selects [`DEFAULT_INTERNAL_PORT`]; anything that is not a usable TCP
/// port is unavailable (fail closed) and logged by HBBS, while the Go API
/// refuses to start.
const INTERNAL_PORT_ENV: &str = "RUSTDESK_API_ADMIN_INTERNAL_PORT";

/// Maximum concurrent policy queries, matching the API internal command
/// listener's connection cap (`maxConcurrentConnections` in `api/internalcmd`).
/// The listener closes excess connections instead of queueing them, and this
/// semaphore fails closed on saturation (`None`), so a registration or
/// admission decision never waits for a free slot. It stays because bounded
/// interprocess parallelism is an explicit requirement, independent of how
/// the listener disposes of excess connections.
const MAX_CONCURRENT_QUERIES: usize = 8;

/// Bound for establishing the loopback connection.
const CONNECT_TIMEOUT: Duration = Duration::from_millis(500);

/// Bound for one request/response exchange. The API answers within its own
/// 2-second handler deadline, so a slower peer is treated as unavailable.
const EXCHANGE_TIMEOUT: Duration = Duration::from_secs(2);

/// Longest accepted response. The exact peer-policy answers are 16/17 bytes
/// and `ERROR` is 5. An admission answer is `{"allow":<bool>,"reason":"<code>"}`
/// with the longest reason code plus the optional bounded commercial context
/// (`class`, `scope`, `channels`, `bandwidth_kbps`). The API caps it at 256
/// bytes, so anything longer is malformed.
const MAX_RESPONSE_BYTES: usize = 256;

/// Bounds of the admission commercial context. They are the grant grammar's
/// own bounds ([`crate::command_line`]), not a second copy: a value the grant
/// cannot carry is malformed here too.
const MAX_SCOPE_BYTES: usize = crate::command_line::MAX_RELAY_SCOPE_BYTES;
const MAX_CHANNELS: u64 = crate::command_line::MAX_RELAY_CHANNELS as u64;
const MAX_BANDWIDTH_KBPS: u64 = crate::command_line::MAX_RELAY_BANDWIDTH_KBPS as u64;

/// Bound for one admission exchange. An admission decision is on the hot
/// connection path, so it gets a tighter bound than a registration mutation;
/// a slower answer is unavailable and the connection is refused.
const ADMISSION_EXCHANGE_TIMEOUT: Duration = Duration::from_millis(500);

/// Bound for one deployment exchange. A deployment decision happens once per
/// new registration, but it runs under the registration lock, so it gets the
/// same tight bound as an admission decision; a slower answer is unavailable
/// and the registration is refused.
const DEPLOY_EXCHANGE_TIMEOUT: Duration = Duration::from_millis(500);

/// A GUID is 16 bytes, sent as 32 lower-case hex characters.
const GUID_BYTES: usize = 16;

/// Longest UUID argument accepted by the API grammar: 64 bytes as hex.
const MAX_UUID_BYTES: usize = 64;

/// Longest admission token accepted by the API grammar.
const MAX_ADMISSION_TOKEN_BYTES: usize = 256;

/// Longest switch code accepted by the API grammar.
const MAX_SWITCH_CODE_BYTES: usize = 128;

/// Longest deployment UUID argument accepted by the API grammar: 64 bytes as
/// lower-case hex.
const MAX_DEPLOY_UUID_HEX_CHARS: usize = MAX_UUID_BYTES * 2;

/// One Ed25519 registration public key as lower-case hex.
const DEPLOY_PK_HEX_CHARS: usize = 64;

const RESPONSE_MANAGED: &[u8] = br#"{"managed":true}"#;
const RESPONSE_UNMANAGED: &[u8] = br#"{"managed":false}"#;
const RESPONSE_DEPLOY_ALLOW: &[u8] = br#"{"allow":true}"#;
const RESPONSE_DEPLOY_DENY: &[u8] = br#"{"allow":false}"#;

/// Connection path of one admission request. Mirrors `model.AccessRoute` in
/// the Go API: the route is typed and reserved, and today's access matrix does
/// not change a decision based on it. This package asks `Punch` and `Relay`
/// and matches `Local` for punch replies. It has no `switch` route: HBBS
/// admits switch traffic as `Punch` or `Relay` with a switch code.
#[allow(dead_code)]
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum AdmissionRoute {
    Punch,
    Relay,
    Local,
}

impl AdmissionRoute {
    fn as_str(self) -> &'static str {
        match self {
            Self::Punch => "punch",
            Self::Relay => "relay",
            Self::Local => "local",
        }
    }
}

/// Commercial class of one admission answer.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum RelayClass {
    Free,
    Pro,
}

impl RelayClass {
    /// The wire spelling shared with the grant grammar.
    pub(crate) fn as_str(self) -> &'static str {
        match self {
            Self::Free => "free",
            Self::Pro => "pro",
        }
    }
}

/// Bounded commercial context of one RELAY admission answer. It mirrors the
/// Go `model.RelayCommercialContext`; every value is re-validated here so a
/// malformed answer can never reach the grant grammar.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct RelayCommercial {
    pub(crate) class: RelayClass,
    /// Opaque counter key; `None` is the shared anonymous pool.
    pub(crate) scope: Option<String>,
    pub(crate) channels: Option<u32>,
    pub(crate) bandwidth_kbps: Option<u32>,
}

/// One admission answer: the allow decision plus the optional commercial
/// context. `allow` is always the ACL verdict; the context is advisory caps.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct AdmissionDecision {
    pub(crate) allow: bool,
    pub(crate) commercial: Option<RelayCommercial>,
}

impl AdmissionDecision {
    /// Whether this answer confirms an allow.
    pub(crate) fn is_allowed(&self) -> bool {
        self.allow
    }
}

/// Policy for one persisted registration and one connection request.
///
/// `Some(managed)` / `Some(allow)` is returned only for a confirmed answer.
/// `None` means the policy is undetermined (channel unavailable, timeout,
/// `ERROR`, malformed answer) and callers must fail closed.
#[async_trait]
pub(crate) trait RegistrationPolicy: Send + Sync {
    async fn is_managed(&self, guid: &[u8], uuid: &Bytes) -> Option<bool>;

    /// Decide whether `operator_id` (0 for anonymous) may open `guid` on
    /// `route`. `token` is the presented session token, if any; it is a
    /// secret and is never logged. `switch_code` is the switch code presented
    /// with the request, if any; it is an opaque bearer value and is never
    /// logged either. The answer carries the optional bounded commercial
    /// context of a RELAY decision.
    async fn admission(
        &self,
        guid: &[u8],
        operator_id: u32,
        route: AdmissionRoute,
        token: Option<&str>,
        switch_code: Option<&str>,
    ) -> Option<AdmissionDecision>;

    /// Decide whether a genuinely new registration of `id` may be created.
    /// `uuid_hex` is the canonical lower-case hex UUID or `-` when empty;
    /// `pk_hex` is the registration public key as lower-case hex.
    ///
    /// `Some(true)` is a confirmed allow. `Some(false)` is a confirmed deny and
    /// `None` is undetermined (channel unavailable, timeout, `ERROR`,
    /// malformed answer); both refuse the registration.
    async fn deploy_policy(&self, id: &str, uuid_hex: &str, pk_hex: &str) -> Option<bool>;
}

/// Whether a registration mutation is allowed by `policy`.
///
/// Only a confirmed `unmanaged` answer allows it. A managed registration is
/// protected, and an undetermined policy fails closed. Authorized recovery is
/// administrative: clearing the assignment or the disable through the
/// management plane makes the next query answer `unmanaged`, after which the
/// device registers normally. There is no one-time grant.
pub(crate) async fn registration_allowed(
    policy: &dyn RegistrationPolicy,
    guid: &[u8],
    uuid: &Bytes,
) -> bool {
    matches!(policy.is_managed(guid, uuid).await, Some(false))
}

/// Policy client for the loopback API command listener.
pub(crate) struct TcpRegistrationPolicy {
    /// `None` when the deployment set an unusable port: every query is then
    /// unavailable and callers fail closed.
    port: Option<u16>,
    exchange_timeout: Duration,
    permits: Arc<Semaphore>,
}

impl TcpRegistrationPolicy {
    /// Build the production client. The port is read once at construction;
    /// unset or empty means [`DEFAULT_INTERNAL_PORT`], and an invalid value is
    /// logged and leaves the policy unavailable instead of silently using
    /// another port.
    pub(crate) fn from_env() -> Self {
        let port = internal_port(std::env::var(INTERNAL_PORT_ENV).ok().as_deref());
        if port.is_none() {
            log::error!(
                "{} is not a usable TCP port; registration and admission policy stays unavailable (fail closed)",
                INTERNAL_PORT_ENV
            );
        }
        Self {
            port,
            exchange_timeout: EXCHANGE_TIMEOUT,
            permits: Arc::new(Semaphore::new(MAX_CONCURRENT_QUERIES)),
        }
    }

    #[cfg(test)]
    fn with_timeout(port: u16, exchange_timeout: Duration) -> Self {
        Self {
            port: Some(port),
            exchange_timeout,
            permits: Arc::new(Semaphore::new(MAX_CONCURRENT_QUERIES)),
        }
    }

    /// Build the exact peer-policy request line, or `None` when the
    /// identifiers cannot be represented by the API grammar (then the policy
    /// is undetermined).
    fn request(guid: &[u8], uuid: &Bytes) -> Option<String> {
        if guid.len() != GUID_BYTES || uuid.len() > MAX_UUID_BYTES {
            return None;
        }
        let uuid = if uuid.is_empty() {
            "-".to_owned()
        } else {
            bin2hex(uuid)
        };
        Some(format!("peer-policy {} {}\n", bin2hex(guid), uuid))
    }

    /// Build the exact admission request line, or `None` when the arguments
    /// cannot be represented by the API grammar (then the policy is
    /// undetermined). The token and the switch code are validated before they
    /// are concatenated: a value with a space, a control byte or a non-ASCII
    /// byte could otherwise inject extra command tokens, so it is rejected
    /// instead. Both are always present as their own token, `-` when empty.
    fn admission_request(
        guid: &[u8],
        operator_id: u32,
        route: AdmissionRoute,
        token: Option<&str>,
        switch_code: Option<&str>,
    ) -> Option<String> {
        if guid.len() != GUID_BYTES {
            return None;
        }
        let token = match token {
            None | Some("") => "-",
            Some(token) if valid_admission_token(token) => token,
            Some(_) => return None,
        };
        let switch_code = match switch_code {
            None | Some("") => "-",
            Some(code) if valid_switch_code(code) => code,
            Some(_) => return None,
        };
        Some(format!(
            "admission {} {} {} {} {}\n",
            bin2hex(guid),
            operator_id,
            route.as_str(),
            token,
            switch_code
        ))
    }

    /// Build the exact deployment request line, or `None` when the arguments
    /// cannot be represented by the API grammar (then the policy is
    /// undetermined and the registration is refused). Every token is
    /// validated before it is concatenated: the id uses the peer-id grammar,
    /// the UUID is `-` or an even number of lower-case hex characters and the
    /// public key is exactly 64 lower-case hex characters.
    fn deploy_request(id: &str, uuid_hex: &str, pk_hex: &str) -> Option<String> {
        crate::command_line::parse_peer_id(id).ok()?;
        if uuid_hex != "-"
            && (uuid_hex.is_empty()
                || uuid_hex.len() > MAX_DEPLOY_UUID_HEX_CHARS
                || uuid_hex.len() % 2 != 0
                || !is_lower_hex(uuid_hex))
        {
            return None;
        }
        if pk_hex.len() != DEPLOY_PK_HEX_CHARS || !is_lower_hex(pk_hex) {
            return None;
        }
        Some(format!("deploy-policy {} {} {}\n", id, uuid_hex, pk_hex))
    }

    /// One bounded exchange with the API listener. Returns the raw answer on
    /// a complete read, `None` on any connection, write, read or timeout
    /// failure. Values are never logged.
    async fn exchange(&self, request: &str) -> Option<Vec<u8>> {
        self.exchange_with_timeout(request, self.exchange_timeout)
            .await
    }

    /// [`Self::exchange`] bounded by an explicit timeout.
    async fn exchange_with_timeout(
        &self,
        request: &str,
        exchange_timeout: Duration,
    ) -> Option<Vec<u8>> {
        let port = self.port?;
        let addr = SocketAddr::from(([127, 0, 0, 1], port));
        let mut stream = timeout(CONNECT_TIMEOUT, TcpStream::connect(addr))
            .await
            .ok()?
            .ok()?;
        let exchange = async {
            stream.write_all(request.as_bytes()).await.ok()?;
            // Half-close: the API accepts EOF as the line terminator and
            // answers after it.
            stream.shutdown().await.ok()?;
            let mut response = Vec::with_capacity(MAX_RESPONSE_BYTES);
            let mut buf = [0u8; MAX_RESPONSE_BYTES];
            loop {
                let n = stream.read(&mut buf).await.ok()?;
                if n == 0 {
                    return Some(response);
                }
                if response.len() + n > MAX_RESPONSE_BYTES {
                    return None;
                }
                response.extend_from_slice(&buf[..n]);
            }
        };
        timeout(exchange_timeout, exchange).await.ok().flatten()
    }
}

/// Whether `token` fits the API token grammar: 1..=256 printable ASCII
/// non-space bytes.
fn valid_admission_token(token: &str) -> bool {
    !token.is_empty()
        && token.len() <= MAX_ADMISSION_TOKEN_BYTES
        && token.bytes().all(|b| b.is_ascii_graphic())
}

/// Whether `code` fits the API switch-code grammar: 1..=128 characters of the
/// standard base64 alphabet (including padding). The code stays opaque here;
/// HBBS never decodes or logs it.
fn valid_switch_code(code: &str) -> bool {
    !code.is_empty()
        && code.len() <= MAX_SWITCH_CODE_BYTES
        && code
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'+' || b == b'/' || b == b'=')
}

/// Whether `value` is only lower-case hexadecimal digits. An empty value is
/// vacuously accepted; callers check the length first.
fn is_lower_hex(value: &str) -> bool {
    value
        .bytes()
        .all(|b| b.is_ascii_digit() || matches!(b, b'a'..=b'f'))
}

/// One admission answer. `allow` is required and strict; the commercial
/// fields are kept as raw JSON so a malformed extra can never turn a valid
/// allow into an undetermined answer.
#[derive(serde_derive::Deserialize)]
struct AdmissionAnswer {
    allow: bool,
    #[serde(default)]
    class: Option<serde_json::Value>,
    #[serde(default)]
    scope: Option<serde_json::Value>,
    #[serde(default)]
    channels: Option<serde_json::Value>,
    #[serde(default)]
    bandwidth_kbps: Option<serde_json::Value>,
}

impl AdmissionAnswer {
    /// The bounded commercial context, or `None` when the answer carries none
    /// or any commercial field is malformed or inconsistent. Dropping the
    /// context never changes the allow decision and never grants Pro on
    /// doubt: the relay proceeds with no commercial cap instead.
    fn commercial(&self) -> Option<RelayCommercial> {
        let class = match self.class.as_ref()?.as_str()? {
            "free" => RelayClass::Free,
            "pro" => RelayClass::Pro,
            _ => return None,
        };
        let scope = match self.scope.as_ref() {
            None => None,
            Some(value) => Some(valid_scope(value.as_str()?)?),
        };
        let channels = match self.channels.as_ref() {
            None => None,
            Some(value) => Some(valid_cap(value.as_u64()?, MAX_CHANNELS)?),
        };
        let bandwidth_kbps = match self.bandwidth_kbps.as_ref() {
            None => None,
            Some(value) => Some(valid_cap(value.as_u64()?, MAX_BANDWIDTH_KBPS)?),
        };
        if class == RelayClass::Pro && scope.is_none() {
            return None;
        }
        if scope.is_none() && channels.is_some() {
            // The anonymous pool cap is HBBR's own configuration.
            return None;
        }
        Some(RelayCommercial {
            class,
            scope,
            channels,
            bandwidth_kbps,
        })
    }
}

/// 1..=64 characters from `A-Z a-z 0-9 . _ : -`.
fn valid_scope(value: &str) -> Option<String> {
    if value.is_empty()
        || value.len() > MAX_SCOPE_BYTES
        || !value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b':' | b'-'))
    {
        return None;
    }
    Some(value.to_owned())
}

/// A positive cap within its wire bound, as a `u32`.
fn valid_cap(value: u64, max: u64) -> Option<u32> {
    if value == 0 || value > max {
        return None;
    }
    Some(value as u32)
}

fn admission_answer(response: &[u8]) -> Option<AdmissionDecision> {
    serde_json::from_slice::<AdmissionAnswer>(response)
        .ok()
        .map(|answer| AdmissionDecision {
            allow: answer.allow,
            commercial: answer.commercial(),
        })
}

/// One deployment answer. The wire contract is exact: only the two literal
/// answers are accepted, so `ERROR`, whitespace variants, extra fields or any
/// other body leave the policy undetermined.
fn deploy_answer(response: &[u8]) -> Option<bool> {
    match response {
        RESPONSE_DEPLOY_ALLOW => Some(true),
        RESPONSE_DEPLOY_DENY => Some(false),
        _ => None,
    }
}

#[async_trait]
impl RegistrationPolicy for TcpRegistrationPolicy {
    async fn is_managed(&self, guid: &[u8], uuid: &Bytes) -> Option<bool> {
        let Some(request) = Self::request(guid, uuid) else {
            return None;
        };
        // Fail closed on saturation: waiting would turn a full listener into
        // an unbounded registration stall.
        let _permit = match self.permits.try_acquire() {
            Ok(permit) => permit,
            Err(_) => {
                log::debug!("peer-policy query saturated");
                return None;
            }
        };
        let Some(response) = self.exchange(&request).await else {
            log::debug!("peer-policy query failed");
            return None;
        };
        match response.as_slice() {
            RESPONSE_MANAGED => Some(true),
            RESPONSE_UNMANAGED => Some(false),
            _ => {
                log::debug!("peer-policy answer rejected");
                None
            }
        }
    }

    async fn admission(
        &self,
        guid: &[u8],
        operator_id: u32,
        route: AdmissionRoute,
        token: Option<&str>,
        switch_code: Option<&str>,
    ) -> Option<AdmissionDecision> {
        let request = Self::admission_request(guid, operator_id, route, token, switch_code)?;
        // Same saturation rule as the registration query: an admission
        // decision never waits for a slot.
        let _permit = match self.permits.try_acquire() {
            Ok(permit) => permit,
            Err(_) => {
                log::debug!("admission query saturated");
                return None;
            }
        };
        let exchange_timeout = self.exchange_timeout.min(ADMISSION_EXCHANGE_TIMEOUT);
        let Some(response) = self.exchange_with_timeout(&request, exchange_timeout).await else {
            log::debug!("admission query failed");
            return None;
        };
        match admission_answer(&response) {
            Some(decision) => Some(decision),
            None => {
                log::debug!("admission answer rejected");
                None
            }
        }
    }

    async fn deploy_policy(&self, id: &str, uuid_hex: &str, pk_hex: &str) -> Option<bool> {
        let request = Self::deploy_request(id, uuid_hex, pk_hex)?;
        // Same saturation rule as the other policy queries: a deployment
        // decision never waits for a slot.
        let _permit = match self.permits.try_acquire() {
            Ok(permit) => permit,
            Err(_) => {
                log::debug!("deploy-policy query saturated");
                return None;
            }
        };
        let exchange_timeout = self.exchange_timeout.min(DEPLOY_EXCHANGE_TIMEOUT);
        let Some(response) = self.exchange_with_timeout(&request, exchange_timeout).await else {
            log::debug!("deploy-policy query failed");
            return None;
        };
        match deploy_answer(&response) {
            Some(allow) => Some(allow),
            None => {
                log::debug!("deploy-policy answer rejected");
                None
            }
        }
    }
}

/// Resolve the configured internal port. An absent or empty value selects the
/// default shared with the Go API; a value that is not a usable TCP port
/// (non-numeric, zero or out of range) is unavailable, never silently
/// replaced by the default. The Go API rejects the same value at startup.
fn internal_port(value: Option<&str>) -> Option<u16> {
    match value.map(str::trim) {
        None | Some("") => Some(DEFAULT_INTERNAL_PORT),
        Some(value) => value.parse::<u16>().ok().filter(|port| *port != 0),
    }
}

#[cfg(test)]
pub(crate) mod test_support {
    use super::*;
    use std::{
        collections::{HashSet, VecDeque},
        sync::{
            atomic::{AtomicU8, AtomicUsize, Ordering},
            Mutex,
        },
    };

    const UNAVAILABLE: u8 = 0;
    const UNMANAGED: u8 = 1;
    const MANAGED: u8 = 2;

    fn answer_byte(answer: Option<bool>) -> u8 {
        match answer {
            None => UNAVAILABLE,
            Some(false) => UNMANAGED,
            Some(true) => MANAGED,
        }
    }

    fn byte_answer(value: u8) -> Option<bool> {
        match value {
            UNMANAGED => Some(false),
            MANAGED => Some(true),
            _ => None,
        }
    }

    /// One recorded admission query, in call order.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub(crate) struct AdmissionCall {
        pub(crate) guid: Vec<u8>,
        pub(crate) operator_id: u32,
        pub(crate) route: AdmissionRoute,
        pub(crate) token: Option<String>,
        pub(crate) switch_code: Option<String>,
    }

    /// One recorded deployment query, in call order.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub(crate) struct DeployCall {
        pub(crate) id: String,
        pub(crate) uuid_hex: String,
        pub(crate) pk_hex: String,
    }

    /// Scriptable policy double shared by the registration, admission and
    /// deployment tests. Records how often and with what it was consulted so
    /// tests can prove skipped or misaddressed queries.
    pub(crate) struct FakePolicy {
        answer: AtomicU8,
        /// One answer per call, consumed before the constant `answer`.
        script: Mutex<VecDeque<u8>>,
        calls: AtomicUsize,
        admission_answer: AtomicU8,
        /// One answer per call, consumed before `admission_answer`.
        admission_script: Mutex<VecDeque<u8>>,
        /// Commercial context attached to every admission answer.
        admission_commercial: Mutex<Option<RelayCommercial>>,
        admission_calls: Mutex<Vec<AdmissionCall>>,
        deploy_answer: AtomicU8,
        /// One answer per call, consumed before `deploy_answer`.
        deploy_script: Mutex<VecDeque<u8>>,
        deploy_calls: Mutex<Vec<DeployCall>>,
    }

    impl Default for FakePolicy {
        fn default() -> Self {
            Self {
                answer: AtomicU8::new(UNAVAILABLE),
                script: Mutex::new(VecDeque::new()),
                calls: AtomicUsize::new(0),
                admission_answer: AtomicU8::new(UNAVAILABLE),
                admission_script: Mutex::new(VecDeque::new()),
                admission_commercial: Mutex::new(None),
                admission_calls: Mutex::new(Vec::new()),
                // A deployment is allowed unless a test scripts another
                // answer: the tests that do not exercise the deployment gate
                // still create registrations.
                deploy_answer: AtomicU8::new(answer_byte(Some(true))),
                deploy_script: Mutex::new(VecDeque::new()),
                deploy_calls: Mutex::new(Vec::new()),
            }
        }
    }

    impl FakePolicy {
        pub(crate) fn unavailable() -> Self {
            Self::default()
        }

        pub(crate) fn unmanaged() -> Self {
            let policy = Self::default();
            policy.set(Some(false));
            policy
        }

        pub(crate) fn managed() -> Self {
            let policy = Self::default();
            policy.set(Some(true));
            policy
        }

        /// Set the constant answer and drop any queued script.
        pub(crate) fn set(&self, answer: Option<bool>) {
            self.answer.store(answer_byte(answer), Ordering::SeqCst);
            self.script.lock().unwrap().clear();
        }

        /// Queue one answer per call, consumed before the constant answer.
        pub(crate) fn script(&self, answers: &[Option<bool>]) {
            let mut script = self.script.lock().unwrap();
            script.clear();
            script.extend(answers.iter().map(|answer| answer_byte(*answer)));
        }

        pub(crate) fn calls(&self) -> usize {
            self.calls.load(Ordering::SeqCst)
        }

        /// Set the constant admission answer and drop any queued script.
        pub(crate) fn set_admission(&self, answer: Option<bool>) {
            self.admission_answer
                .store(answer_byte(answer), Ordering::SeqCst);
            self.admission_script.lock().unwrap().clear();
        }

        /// Queue one admission answer per call, consumed before the constant
        /// admission answer.
        pub(crate) fn script_admission(&self, answers: &[Option<bool>]) {
            let mut script = self.admission_script.lock().unwrap();
            script.clear();
            script.extend(answers.iter().map(|answer| answer_byte(*answer)));
        }

        /// Attach a commercial context to every admission answer.
        pub(crate) fn set_admission_commercial(&self, commercial: Option<RelayCommercial>) {
            *self.admission_commercial.lock().unwrap() = commercial;
        }

        /// Every admission query received, in call order.
        pub(crate) fn admission_calls(&self) -> Vec<AdmissionCall> {
            self.admission_calls.lock().unwrap().clone()
        }

        /// Set the constant deployment answer and drop any queued script.
        pub(crate) fn set_deploy(&self, answer: Option<bool>) {
            self.deploy_answer
                .store(answer_byte(answer), Ordering::SeqCst);
            self.deploy_script.lock().unwrap().clear();
        }

        /// Queue one deployment answer per call, consumed before the constant
        /// deployment answer.
        pub(crate) fn script_deploy(&self, answers: &[Option<bool>]) {
            let mut script = self.deploy_script.lock().unwrap();
            script.clear();
            script.extend(answers.iter().map(|answer| answer_byte(*answer)));
        }

        /// Every deployment query received, in call order.
        pub(crate) fn deploy_calls(&self) -> Vec<DeployCall> {
            self.deploy_calls.lock().unwrap().clone()
        }
    }

    #[async_trait]
    impl RegistrationPolicy for FakePolicy {
        async fn is_managed(&self, _guid: &[u8], _uuid: &Bytes) -> Option<bool> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            let value = self
                .script
                .lock()
                .unwrap()
                .pop_front()
                .unwrap_or_else(|| self.answer.load(Ordering::SeqCst));
            byte_answer(value)
        }

        async fn admission(
            &self,
            guid: &[u8],
            operator_id: u32,
            route: AdmissionRoute,
            token: Option<&str>,
            switch_code: Option<&str>,
        ) -> Option<AdmissionDecision> {
            self.admission_calls.lock().unwrap().push(AdmissionCall {
                guid: guid.to_vec(),
                operator_id,
                route,
                token: token.map(str::to_owned),
                switch_code: switch_code.map(str::to_owned),
            });
            let value = self
                .admission_script
                .lock()
                .unwrap()
                .pop_front()
                .unwrap_or_else(|| self.admission_answer.load(Ordering::SeqCst));
            byte_answer(value).map(|allow| AdmissionDecision {
                allow,
                commercial: self.admission_commercial.lock().unwrap().clone(),
            })
        }

        async fn deploy_policy(&self, id: &str, uuid_hex: &str, pk_hex: &str) -> Option<bool> {
            self.deploy_calls.lock().unwrap().push(DeployCall {
                id: id.to_owned(),
                uuid_hex: uuid_hex.to_owned(),
                pk_hex: pk_hex.to_owned(),
            });
            let value = self
                .deploy_script
                .lock()
                .unwrap()
                .pop_front()
                .unwrap_or_else(|| self.deploy_answer.load(Ordering::SeqCst));
            byte_answer(value)
        }
    }

    /// Policy double keyed by GUID, like the API peer projection: assigned
    /// GUIDs answer `managed`, every other GUID answers `unmanaged`.
    #[derive(Default)]
    pub(crate) struct GuidPolicy {
        managed: Mutex<HashSet<Vec<u8>>>,
        calls: AtomicUsize,
    }

    impl GuidPolicy {
        pub(crate) fn new() -> Self {
            Self::default()
        }

        pub(crate) fn assign(&self, guid: &[u8]) {
            self.managed.lock().unwrap().insert(guid.to_vec());
        }

        pub(crate) fn calls(&self) -> usize {
            self.calls.load(Ordering::SeqCst)
        }
    }

    #[async_trait]
    impl RegistrationPolicy for GuidPolicy {
        async fn is_managed(&self, guid: &[u8], _uuid: &Bytes) -> Option<bool> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            Some(self.managed.lock().unwrap().contains(guid))
        }

        // No admission answer is configured: this double only models
        // registration continuity, so a connection decision is undetermined.
        async fn admission(
            &self,
            _guid: &[u8],
            _operator_id: u32,
            _route: AdmissionRoute,
            _token: Option<&str>,
            _switch_code: Option<&str>,
        ) -> Option<AdmissionDecision> {
            None
        }

        // Deployment is not modeled: a new registration is admitted.
        async fn deploy_policy(&self, _id: &str, _uuid_hex: &str, _pk_hex: &str) -> Option<bool> {
            Some(true)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use hbb_common::tokio::{
        self,
        io::{AsyncReadExt, AsyncWriteExt},
        net::TcpListener,
    };

    fn guid() -> Vec<u8> {
        vec![0xab; GUID_BYTES]
    }

    /// Serve exactly one connection: assert the complete request bytes, then
    /// write `response` (if any) and close.
    async fn serve_once(
        expected: Vec<u8>,
        response: Option<&'static [u8]>,
    ) -> (u16, tokio::task::JoinHandle<()>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let handle = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.unwrap();
            let mut request = Vec::new();
            let mut buf = [0u8; 1024];
            loop {
                let n = stream.read(&mut buf).await.unwrap();
                if n == 0 {
                    break;
                }
                request.extend_from_slice(&buf[..n]);
            }
            assert_eq!(request, expected);
            if let Some(response) = response {
                stream.write_all(response).await.unwrap();
            }
        });
        (port, handle)
    }

    async fn query(port: u16, uuid: &Bytes) -> Option<bool> {
        TcpRegistrationPolicy::with_timeout(port, Duration::from_millis(500))
            .is_managed(&guid(), uuid)
            .await
    }

    #[tokio::test]
    async fn sends_the_exact_request_line_and_accepts_the_exact_answers() {
        // 16-byte GUID as lower-case hex, UUID as lower-case hex.
        let expected = b"peer-policy abababababababababababababababab 01fe\n".to_vec();
        let (port, server) = serve_once(expected, Some(RESPONSE_MANAGED)).await;
        assert_eq!(
            query(port, &Bytes::from_static(b"\x01\xfe")).await,
            Some(true)
        );
        server.await.unwrap();

        let expected = b"peer-policy abababababababababababababababab -\n".to_vec();
        let (port, server) = serve_once(expected, Some(RESPONSE_UNMANAGED)).await;
        assert_eq!(query(port, &Bytes::new()).await, Some(false));
        server.await.unwrap();
    }

    #[tokio::test]
    async fn undetermined_answers_map_to_none() {
        for response in [
            b"ERROR".as_slice(),
            b"".as_slice(),
            br#"{"managed":true }"#.as_slice(),
            br#"{"managed":true}
"#
            .as_slice(),
        ] {
            let expected = b"peer-policy abababababababababababababababab 01fe\n".to_vec();
            let (port, server) = serve_once(expected, Some(response)).await;
            let got = query(port, &Bytes::from_static(b"\x01\xfe")).await;
            server.await.unwrap();
            assert_eq!(got, None, "{response:?}");
        }
    }

    #[tokio::test]
    async fn a_closed_connection_maps_to_none() {
        let expected = b"peer-policy abababababababababababababababab 01fe\n".to_vec();
        let (port, server) = serve_once(expected, None).await;
        assert_eq!(query(port, &Bytes::from_static(b"\x01\xfe")).await, None);
        server.await.unwrap();
    }

    #[tokio::test]
    async fn a_silent_server_times_out_to_none() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            // Hold the connection open without answering.
            tokio::time::sleep(Duration::from_secs(2)).await;
            drop(stream);
        });
        let policy = TcpRegistrationPolicy::with_timeout(port, Duration::from_millis(50));
        assert_eq!(
            policy
                .is_managed(&guid(), &Bytes::from_static(b"\x01\xfe"))
                .await,
            None
        );
        server.abort();
    }

    #[tokio::test]
    async fn an_unreachable_listener_maps_to_none() {
        // Bind and drop to obtain a loopback port nobody listens on.
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        drop(listener);
        assert_eq!(query(port, &Bytes::new()).await, None);
    }

    #[tokio::test]
    async fn saturated_queries_fail_closed_without_connecting() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let policy = TcpRegistrationPolicy {
            port: Some(port),
            exchange_timeout: Duration::from_millis(500),
            permits: Arc::new(Semaphore::new(0)),
        };
        assert_eq!(
            policy
                .is_managed(&guid(), &Bytes::from_static(b"\x01\xfe"))
                .await,
            None
        );
        // No connection was attempted: the query did not queue for a permit.
        assert!(timeout(Duration::from_millis(100), listener.accept())
            .await
            .is_err());
    }

    #[tokio::test]
    async fn a_permit_is_released_after_an_exchange() {
        let expected = b"peer-policy abababababababababababababababab 01fe\n".to_vec();
        let (port, server) = serve_once(expected, Some(RESPONSE_MANAGED)).await;
        let policy = TcpRegistrationPolicy {
            port: Some(port),
            exchange_timeout: Duration::from_millis(500),
            permits: Arc::new(Semaphore::new(1)),
        };
        assert_eq!(
            policy
                .is_managed(&guid(), &Bytes::from_static(b"\x01\xfe"))
                .await,
            Some(true)
        );
        server.await.unwrap();
        // The single permit is free again for the next query.
        assert!(
            policy.permits.try_acquire().is_ok(),
            "permit was not released"
        );
    }

    #[tokio::test]
    async fn an_oversize_response_is_rejected() {
        const OVERSIZE: [u8; MAX_RESPONSE_BYTES + 1] = [b'x'; MAX_RESPONSE_BYTES + 1];
        let expected = b"peer-policy abababababababababababababababab 01fe\n".to_vec();
        let (port, server) = serve_once(expected, Some(&OVERSIZE)).await;
        assert_eq!(query(port, &Bytes::from_static(b"\x01\xfe")).await, None);
        server.await.unwrap();
    }

    #[test]
    fn unrepresentable_identifiers_are_not_queried() {
        assert!(TcpRegistrationPolicy::request(&[0u8; 15], &Bytes::new()).is_none());
        assert!(TcpRegistrationPolicy::request(&[0u8; 17], &Bytes::new()).is_none());
        assert!(TcpRegistrationPolicy::request(&[0u8; 16], &Bytes::from(vec![0u8; 65])).is_none());
    }

    async fn admission_query(
        port: u16,
        operator_id: u32,
        route: AdmissionRoute,
        token: Option<&str>,
        switch_code: Option<&str>,
    ) -> Option<AdmissionDecision> {
        TcpRegistrationPolicy::with_timeout(port, Duration::from_millis(500))
            .admission(&guid(), operator_id, route, token, switch_code)
            .await
    }

    #[tokio::test]
    async fn sends_the_exact_admission_lines_and_accepts_only_parsed_allows() {
        // One line per route; "-" stands for an absent token and switch code.
        for (route, route_name) in [
            (AdmissionRoute::Punch, "punch"),
            (AdmissionRoute::Relay, "relay"),
            (AdmissionRoute::Local, "local"),
        ] {
            let expected =
                format!("admission abababababababababababababababab 4294967295 {route_name} - -\n")
                    .into_bytes();
            let (port, server) =
                serve_once(expected, Some(br#"{"allow":true,"reason":"own_device"}"#)).await;
            assert_eq!(
                admission_query(port, u32::MAX, route, None, None)
                    .await
                    .map(|decision| decision.allow),
                Some(true)
            );
            server.await.unwrap();
        }

        let expected = b"admission abababababababababababababababab 42 relay deadbeef -\n".to_vec();
        let (port, server) =
            serve_once(expected, Some(br#"{"allow":false,"reason":"no_grant"}"#)).await;
        assert_eq!(
            admission_query(port, 42, AdmissionRoute::Relay, Some("deadbeef"), None)
                .await
                .map(|decision| decision.allow),
            Some(false)
        );
        server.await.unwrap();

        // The token grammar's full printable range is passed through verbatim.
        const PRINTABLE: &str = "aZ09~!@#$%^&*()_+-=[]{}|;:'\",.<>/?";
        let expected =
            format!("admission abababababababababababababababab 7 local {PRINTABLE} -\n")
                .into_bytes();
        let (port, server) = serve_once(expected, Some(br#"{"allow":true,"reason":"x"}"#)).await;
        assert_eq!(
            admission_query(port, 7, AdmissionRoute::Local, Some(PRINTABLE), None)
                .await
                .map(|decision| decision.allow),
            Some(true)
        );
        server.await.unwrap();

        // A switch code is carried as its own sixth token, verbatim.
        const SWITCH_CODE: &str = "c3dpdGNoLWNvZGU=";
        let expected =
            format!("admission abababababababababababababababab 3 punch - {SWITCH_CODE}\n")
                .into_bytes();
        let (port, server) = serve_once(expected, Some(br#"{"allow":true,"reason":"x"}"#)).await;
        assert_eq!(
            admission_query(port, 3, AdmissionRoute::Punch, None, Some(SWITCH_CODE))
                .await
                .map(|decision| decision.allow),
            Some(true)
        );
        server.await.unwrap();
    }

    #[test]
    fn parses_the_shared_go_admission_fixture() {
        // Kept byte-identical with the Go fixture in
        // api/internalcmd/admission_test.go (TestServerAdmissionCommercialContext).
        let fixture = br#"{"allow":true,"reason":"unassigned_any","class":"pro","scope":"license:0123456789abcdef","channels":10,"bandwidth_kbps":32768}"#;
        let decision = admission_answer(fixture).unwrap();
        assert!(decision.allow);
        assert_eq!(
            decision.commercial,
            Some(RelayCommercial {
                class: RelayClass::Pro,
                scope: Some("license:0123456789abcdef".to_owned()),
                channels: Some(10),
                bandwidth_kbps: Some(32768),
            })
        );
        // The legacy answer stays valid and carries no context.
        let legacy = br#"{"allow":true,"reason":"unassigned_any"}"#;
        assert_eq!(
            admission_answer(legacy),
            Some(AdmissionDecision {
                allow: true,
                commercial: None
            })
        );
        // A context field without the class is not a context.
        let partial = br#"{"allow":true,"channels":1}"#;
        assert_eq!(
            admission_answer(partial),
            Some(AdmissionDecision {
                allow: true,
                commercial: None
            })
        );
    }

    #[tokio::test]
    async fn parses_bounded_commercial_context_and_drops_malformed_extras() {
        let request = b"admission abababababababababababababababab 0 relay - -\n".to_vec();

        // Complete Free context: opaque scope, per-user channel cap and the
        // per-pair bandwidth in kbit/s.
        let (port, server) = serve_once(
            request.clone(),
            Some(br#"{"allow":true,"reason":"unassigned_any","class":"free","scope":"user:42","channels":1,"bandwidth_kbps":5120}"#),
        )
        .await;
        let decision = admission_query(port, 0, AdmissionRoute::Relay, None, None)
            .await
            .unwrap();
        assert!(decision.allow);
        assert_eq!(
            decision.commercial,
            Some(RelayCommercial {
                class: RelayClass::Free,
                scope: Some("user:42".to_owned()),
                channels: Some(1),
                bandwidth_kbps: Some(5120),
            })
        );
        server.await.unwrap();

        // Pro context.
        let (port, server) = serve_once(
            request.clone(),
            Some(br#"{"allow":true,"reason":"own_device","class":"pro","scope":"license:0123456789abcdef","channels":100,"bandwidth_kbps":32768}"#),
        )
        .await;
        let decision = admission_query(port, 0, AdmissionRoute::Relay, None, None)
            .await
            .unwrap();
        assert_eq!(
            decision.commercial,
            Some(RelayCommercial {
                class: RelayClass::Pro,
                scope: Some("license:0123456789abcdef".to_owned()),
                channels: Some(100),
                bandwidth_kbps: Some(32768),
            })
        );
        server.await.unwrap();

        // Every malformed commercial extra drops only the context; the ACL
        // allow is never lost and the relay is never refused.
        for response in [
            br#"{"allow":true,"class":"premium","scope":"user:1","channels":1,"bandwidth_kbps":1}"#.as_slice(),
            br#"{"allow":true,"class":"pro","channels":1,"bandwidth_kbps":1}"#.as_slice(),
            br#"{"allow":true,"class":"free","scope":"user:1;drop","channels":1,"bandwidth_kbps":1}"#.as_slice(),
            br#"{"allow":true,"class":"free","scope":"user:1","channels":0,"bandwidth_kbps":1}"#.as_slice(),
            br#"{"allow":true,"class":"free","scope":"user:1","channels":1000001,"bandwidth_kbps":1}"#.as_slice(),
            br#"{"allow":true,"class":"free","scope":"user:1","channels":1,"bandwidth_kbps":1000000001}"#.as_slice(),
            br#"{"allow":true,"class":"free","channels":1,"bandwidth_kbps":1}"#.as_slice(),
            br#"{"allow":true,"class":"free","scope":"user:1","channels":"1","bandwidth_kbps":1}"#.as_slice(),
            br#"{"allow":true,"class":"free","scope":"user:1","channels":1,"bandwidth_kbps":-1}"#.as_slice(),
            br#"{"allow":true,"class":null,"channels":1}"#.as_slice(),
        ] {
            let (port, server) = serve_once(request.clone(), Some(response)).await;
            let decision = admission_query(port, 0, AdmissionRoute::Relay, None, None)
                .await
                .unwrap_or_else(|| panic!("allow lost for {response:?}"));
            assert!(decision.allow, "{response:?}");
            assert_eq!(decision.commercial, None, "{response:?}");
            server.await.unwrap();
        }
    }

    #[tokio::test]
    async fn undetermined_admission_answers_map_to_none() {
        for response in [
            b"ERROR".as_slice(),
            b"".as_slice(),
            br#"{"allow":true"#.as_slice(),
            br#"{"allow":"true"}"#.as_slice(),
            br#"{"reason":"own_device"}"#.as_slice(),
            br#"{"allow":true} extra"#.as_slice(),
        ] {
            let expected = b"admission abababababababababababababababab 0 punch - -\n".to_vec();
            let (port, server) = serve_once(expected, Some(response)).await;
            let got = admission_query(port, 0, AdmissionRoute::Punch, None, None).await;
            server.await.unwrap();
            assert_eq!(got, None, "{response:?}");
        }
    }

    #[tokio::test]
    async fn an_invalid_admission_token_is_rejected_before_connecting() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let long = "a".repeat(MAX_ADMISSION_TOKEN_BYTES + 1);
        for token in [
            "a b",
            "a\tb",
            "a\nb",
            "a\rb",
            "é",
            long.as_str(),
            "a\u{7f}b",
        ] {
            assert_eq!(
                admission_query(port, 0, AdmissionRoute::Punch, Some(token), None).await,
                None,
                "{token:?}"
            );
        }
        // No connection was attempted for any of them.
        assert!(timeout(Duration::from_millis(100), listener.accept())
            .await
            .is_err());
    }

    #[tokio::test]
    async fn an_invalid_switch_code_is_rejected_before_connecting() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let long = "a".repeat(MAX_SWITCH_CODE_BYTES + 1);
        for code in [
            "a b",
            "a\tb",
            "a\nb",
            "a\rb",
            "é",
            "a-b",
            "a_b",
            long.as_str(),
            "a\u{7f}b",
        ] {
            assert_eq!(
                admission_query(port, 0, AdmissionRoute::Punch, None, Some(code)).await,
                None,
                "{code:?}"
            );
        }
        // No connection was attempted for any of them.
        assert!(timeout(Duration::from_millis(100), listener.accept())
            .await
            .is_err());
    }

    #[tokio::test]
    async fn a_silent_admission_server_times_out_to_none() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            tokio::time::sleep(Duration::from_secs(2)).await;
            drop(stream);
        });
        let policy = TcpRegistrationPolicy::with_timeout(port, Duration::from_millis(50));
        assert_eq!(
            policy
                .admission(&guid(), 0, AdmissionRoute::Punch, None, None)
                .await,
            None
        );
        server.abort();
    }

    #[tokio::test]
    async fn saturated_admission_queries_fail_closed_without_connecting() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let policy = TcpRegistrationPolicy {
            port: Some(port),
            exchange_timeout: Duration::from_millis(500),
            permits: Arc::new(Semaphore::new(0)),
        };
        assert_eq!(
            policy
                .admission(&guid(), 0, AdmissionRoute::Punch, None, None)
                .await,
            None
        );
        assert!(timeout(Duration::from_millis(100), listener.accept())
            .await
            .is_err());
    }

    #[tokio::test]
    async fn an_admission_permit_is_released_after_the_exchange() {
        let expected = b"admission abababababababababababababababab 0 punch - -\n".to_vec();
        let (port, server) = serve_once(expected, Some(br#"{"allow":false,"reason":"x"}"#)).await;
        let policy = TcpRegistrationPolicy {
            port: Some(port),
            exchange_timeout: Duration::from_millis(500),
            permits: Arc::new(Semaphore::new(1)),
        };
        assert_eq!(
            policy
                .admission(&guid(), 0, AdmissionRoute::Punch, None, None)
                .await
                .map(|decision| decision.allow),
            Some(false)
        );
        server.await.unwrap();
        assert!(
            policy.permits.try_acquire().is_ok(),
            "permit was not released"
        );
    }

    async fn deploy_query(port: u16, id: &str, uuid_hex: &str, pk_hex: &str) -> Option<bool> {
        TcpRegistrationPolicy::with_timeout(port, Duration::from_millis(500))
            .deploy_policy(id, uuid_hex, pk_hex)
            .await
    }

    #[tokio::test]
    async fn sends_the_exact_deploy_request_line_and_accepts_the_exact_answers() {
        let pk = "cd".repeat(32);
        // Canonical UUID hex, and "-" for the empty UUID.
        for uuid_hex in ["01fe", "-"] {
            let expected = format!("deploy-policy 123456789 {uuid_hex} {pk}\n").into_bytes();
            let (port, server) = serve_once(expected, Some(RESPONSE_DEPLOY_ALLOW)).await;
            assert_eq!(
                deploy_query(port, "123456789", uuid_hex, &pk).await,
                Some(true)
            );
            server.await.unwrap();
        }
        // The full peer-id character set is passed through verbatim.
        let expected = format!("deploy-policy A.b_c-9 - {pk}\n").into_bytes();
        let (port, server) = serve_once(expected, Some(RESPONSE_DEPLOY_DENY)).await;
        assert_eq!(deploy_query(port, "A.b_c-9", "-", &pk).await, Some(false));
        server.await.unwrap();
    }

    #[tokio::test]
    async fn undetermined_deploy_answers_map_to_none() {
        let pk = "cd".repeat(32);
        for response in [
            b"ERROR".as_slice(),
            b"".as_slice(),
            br#"{"allow":true }"#.as_slice(),
            br#"{"allow":true}
"#
            .as_slice(),
            br#"{"allow":"true"}"#.as_slice(),
            br#"{"allow":false,"reason":"x"}"#.as_slice(),
        ] {
            let expected = format!("deploy-policy 123456789 - {pk}\n").into_bytes();
            let (port, server) = serve_once(expected, Some(response)).await;
            let got = deploy_query(port, "123456789", "-", &pk).await;
            server.await.unwrap();
            assert_eq!(got, None, "{response:?}");
        }
    }

    #[test]
    fn unrepresentable_deploy_arguments_are_not_queried() {
        let pk = "cd".repeat(32);
        assert!(TcpRegistrationPolicy::deploy_request("123456789", "-", &pk).is_some());
        let long_id = "a".repeat(crate::command_line::MAX_PEER_ID_BYTES + 1);
        for id in ["", "peer/1", "a b", long_id.as_str()] {
            assert!(
                TcpRegistrationPolicy::deploy_request(id, "-", &pk).is_none(),
                "{id:?}"
            );
        }
        let long_uuid = "ab".repeat(MAX_UUID_BYTES + 1);
        for uuid in ["", "abc", "ABC", "abzz", long_uuid.as_str()] {
            assert!(
                TcpRegistrationPolicy::deploy_request("123456789", uuid, &pk).is_none(),
                "{uuid:?}"
            );
        }
        // The full 16-byte UUID, 128 lower-case hex characters, is the
        // accepted boundary.
        assert!(TcpRegistrationPolicy::deploy_request(
            "123456789",
            &"ab".repeat(MAX_UUID_BYTES),
            &pk
        )
        .is_some());
        let upper_pk = "CD".repeat(32);
        for pk in ["", "cd", upper_pk.as_str()] {
            assert!(
                TcpRegistrationPolicy::deploy_request("123456789", "-", pk).is_none(),
                "{pk:?}"
            );
        }
    }

    #[tokio::test]
    async fn saturated_deploy_queries_fail_closed_without_connecting() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let policy = TcpRegistrationPolicy {
            port: Some(port),
            exchange_timeout: Duration::from_millis(500),
            permits: Arc::new(Semaphore::new(0)),
        };
        assert_eq!(
            policy
                .deploy_policy("123456789", "-", &"cd".repeat(32))
                .await,
            None
        );
        assert!(timeout(Duration::from_millis(100), listener.accept())
            .await
            .is_err());
    }

    #[tokio::test]
    async fn a_silent_deploy_server_times_out_to_none() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let server = tokio::spawn(async move {
            let (stream, _) = listener.accept().await.unwrap();
            tokio::time::sleep(Duration::from_secs(2)).await;
            drop(stream);
        });
        let policy = TcpRegistrationPolicy::with_timeout(port, Duration::from_millis(50));
        assert_eq!(
            policy
                .deploy_policy("123456789", "-", &"cd".repeat(32))
                .await,
            None
        );
        server.abort();
    }

    #[test]
    fn internal_port_resolves_the_shared_env_value() {
        assert_eq!(internal_port(None), Some(DEFAULT_INTERNAL_PORT));
        assert_eq!(internal_port(Some("")), Some(DEFAULT_INTERNAL_PORT));
        assert_eq!(internal_port(Some("21121")), Some(21121));
        // Invalid explicit values are unavailable, never the default.
        assert_eq!(internal_port(Some("0")), None);
        assert_eq!(internal_port(Some("not-a-port")), None);
        assert_eq!(internal_port(Some("65536")), None);
    }

    #[tokio::test]
    async fn an_unusable_internal_port_fails_closed() {
        let policy = TcpRegistrationPolicy {
            port: None,
            exchange_timeout: Duration::from_millis(10),
            permits: Arc::new(Semaphore::new(MAX_CONCURRENT_QUERIES)),
        };
        assert_eq!(
            policy.is_managed(&[0; GUID_BYTES], &Bytes::new()).await,
            None
        );
    }
}
