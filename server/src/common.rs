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
    log,
    tokio::io::AsyncWrite,
    ResultType,
};
use ini::Ini;
use libsodium_rs::crypto_sign as sign;
use std::{
    io::prelude::*,
    io::Read,
    net::SocketAddr,
    pin::Pin,
    time::{Duration, Instant, SystemTime},
};
use tokio_io_timeout::TimeoutWriter;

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
        "REQUIRE-KX-V1" => Some("REQUIRE_KX_V1"),
        "HBBS-METRICS-PORT" => Some("HBBS_METRICS_PORT"),
        "HBBR-METRICS-PORT" => Some("HBBR_METRICS_PORT"),
        "METRICS-ADDR" => Some("METRICS_ADDR"),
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
