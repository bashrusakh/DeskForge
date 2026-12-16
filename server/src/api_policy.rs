//! Registration-continuity policy client.
//!
//! HBBS asks the local API whether a persisted registration is managed before
//! it replaces that registration's key or renames it. The channel is the
//! loopback-only internal command listener documented in `api/internalcmd`:
//! one request line per connection, answered with one exact JSON line.
//!
//! Anything other than the two exact answers (refused connection, timeout,
//! `ERROR`, empty or malformed answer) leaves the policy undetermined. Callers
//! must fail closed in that case: an assigned device is never silently
//! allowed to rotate its registration identity.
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
/// HBBS reads only this environment variable, never the Go config file. The
/// API resolves `admin.internal-port` from its own `config.yaml` or from this
/// environment variable (viper), so a port configured only in `config.yaml`
/// is a deployment misconfiguration: the API listens there while HBBS keeps
/// querying [`DEFAULT_INTERNAL_PORT`].
const INTERNAL_PORT_ENV: &str = "RUSTDESK_API_ADMIN_INTERNAL_PORT";

/// Bound for establishing the loopback connection.
const CONNECT_TIMEOUT: Duration = Duration::from_millis(500);

/// Bound for one request/response exchange. The API answers within its own
/// 2-second handler deadline, so a slower peer is treated as unavailable.
const EXCHANGE_TIMEOUT: Duration = Duration::from_secs(2);

/// Longest accepted response. The exact answers are 16/17 bytes and `ERROR`
/// is 5; the API never sends more, so anything longer is malformed.
const MAX_RESPONSE_BYTES: usize = 64;

/// Maximum concurrent policy queries, matching the API internal command
/// listener's connection cap (`maxConcurrentConnections` in `api/internalcmd`).
/// The listener closes excess connections instead of queueing them, and this
/// semaphore fails closed on saturation (`None`), so a registration decision
/// never waits for a free slot. It stays because bounded interprocess
/// parallelism is an explicit requirement, independent of how the listener
/// disposes of excess connections.
const MAX_CONCURRENT_QUERIES: usize = 8;

/// A GUID is 16 bytes, sent as 32 lower-case hex characters.
const GUID_BYTES: usize = 16;

/// Longest UUID argument accepted by the API grammar: 64 bytes as hex.
const MAX_UUID_BYTES: usize = 64;

const RESPONSE_MANAGED: &[u8] = br#"{"managed":true}"#;
const RESPONSE_UNMANAGED: &[u8] = br#"{"managed":false}"#;

/// Registration-continuity policy for one persisted registration.
///
/// `Some(managed)` is returned only for a confirmed answer. `None` means the
/// policy is undetermined (channel unavailable, timeout, `ERROR`, malformed
/// answer) and callers must fail closed.
#[async_trait]
pub(crate) trait RegistrationPolicy: Send + Sync {
    async fn is_managed(&self, guid: &[u8], uuid: &Bytes) -> Option<bool>;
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
    port: u16,
    exchange_timeout: Duration,
    permits: Arc<Semaphore>,
}

impl TcpRegistrationPolicy {
    /// Build the production client. The port is read once at construction;
    /// unset, empty, `0` or invalid values mean [`DEFAULT_INTERNAL_PORT`].
    pub(crate) fn from_env() -> Self {
        let port = internal_port(std::env::var(INTERNAL_PORT_ENV).ok().as_deref());
        Self {
            port,
            exchange_timeout: EXCHANGE_TIMEOUT,
            permits: Arc::new(Semaphore::new(MAX_CONCURRENT_QUERIES)),
        }
    }

    #[cfg(test)]
    fn with_timeout(port: u16, exchange_timeout: Duration) -> Self {
        Self {
            port,
            exchange_timeout,
            permits: Arc::new(Semaphore::new(MAX_CONCURRENT_QUERIES)),
        }
    }

    /// Build the exact request line, or `None` when the identifiers cannot be
    /// represented by the API grammar (then the policy is undetermined).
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

    /// One bounded exchange with the API listener. Returns the raw answer on
    /// a complete read, `None` on any connection, write, read or timeout
    /// failure. Values are never logged.
    async fn exchange(&self, request: &str) -> Option<Vec<u8>> {
        let addr = SocketAddr::from(([127, 0, 0, 1], self.port));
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
        timeout(self.exchange_timeout, exchange)
            .await
            .ok()
            .flatten()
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
}

/// Resolve the configured internal port. An absent, empty, zero or unparsable
/// value falls back to the default shared with the Go API, matching the Go
/// side, where `Admin.Init` maps `0` to `DefaultInternalPort`.
fn internal_port(value: Option<&str>) -> u16 {
    value
        .and_then(|value| value.parse::<u16>().ok())
        .filter(|port| *port != 0)
        .unwrap_or(DEFAULT_INTERNAL_PORT)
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

    /// Scriptable policy double shared by the registration tests. Records how
    /// often it was consulted so tests can prove skipped queries.
    #[derive(Default)]
    pub(crate) struct FakePolicy {
        answer: AtomicU8,
        /// One answer per call, consumed before the constant `answer`.
        script: Mutex<VecDeque<u8>>,
        calls: AtomicUsize,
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
            port,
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
            port,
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

    #[test]
    fn internal_port_defaults_to_the_shared_value() {
        assert_eq!(internal_port(None), DEFAULT_INTERNAL_PORT);
        assert_eq!(internal_port(Some("")), DEFAULT_INTERNAL_PORT);
        assert_eq!(internal_port(Some("0")), DEFAULT_INTERNAL_PORT);
        assert_eq!(internal_port(Some("not-a-port")), DEFAULT_INTERNAL_PORT);
        assert_eq!(internal_port(Some("21121")), 21121);
    }
}
