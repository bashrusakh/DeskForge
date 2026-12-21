#![cfg(unix)]

//! Process-level acceptance smoke for WS-only mode: the real HBBS/HBBR
//! binaries must open only the unix WebSocket endpoint.

use hbb_common::{
    futures_util::{SinkExt, StreamExt},
    protobuf::Message as _,
    rendezvous_proto::*,
    tokio::{
        self,
        net::{TcpListener, TcpStream, UnixStream},
        time::{sleep, timeout, Duration, Instant},
    },
};
use std::{
    path::{Path, PathBuf},
    process::{Child, Command, Stdio},
};
use tokio_tungstenite::{client_async, tungstenite::Message, WebSocketStream};

type Ws = WebSocketStream<UnixStream>;

const TOTAL_TIMEOUT: Duration = Duration::from_secs(60);
const START_TIMEOUT: Duration = Duration::from_secs(30);
const POLL: Duration = Duration::from_millis(50);

struct TempDir(PathBuf);

impl TempDir {
    fn new(name: &str) -> Self {
        let path = std::env::temp_dir().join(format!(
            "deskforge-ws-only-{name}-{}-{}",
            std::process::id(),
            uuid::Uuid::new_v4()
        ));
        std::fs::create_dir_all(&path).unwrap();
        Self(path)
    }

    fn path(&self) -> &Path {
        &self.0
    }
}

impl Drop for TempDir {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

struct ChildGuard(Child);

impl ChildGuard {
    fn spawn(bin: &str, dir: &Path, args: &[String], log: &Path, db: &Path) -> Self {
        let out = std::fs::File::create(log).unwrap();
        let err = out.try_clone().unwrap();
        let child = Command::new(bin)
            .args(args)
            .current_dir(dir)
            .env("DB_URL", db)
            // Readiness waits for the INFO "Start" line; the caller's RUST_LOG
            // must not filter it.
            .env_remove("RUST_LOG")
            .stdin(Stdio::null())
            .stdout(out)
            .stderr(err)
            .spawn()
            .unwrap();
        Self(child)
    }

    fn exited(&mut self) -> Option<std::process::ExitStatus> {
        self.0.try_wait().unwrap()
    }
}

impl Drop for ChildGuard {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

fn log_text(log: &Path) -> String {
    std::fs::read_to_string(log).unwrap_or_default()
}

/// Reserve a base port whose `offsets` are all bindable, then release them.
async fn free_base_port(offsets: &[i32]) -> u16 {
    for _ in 0..50 {
        let probe = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let base = probe.local_addr().unwrap().port() as i32;
        drop(probe);
        if offsets
            .iter()
            .any(|off| !(1..=u16::MAX as i32).contains(&(base + off)))
        {
            continue;
        }
        let mut held = Vec::new();
        let mut free = true;
        for off in offsets {
            match TcpListener::bind(("127.0.0.1", (base + off) as u16)).await {
                Ok(listener) => held.push(listener),
                Err(_) => {
                    free = false;
                    break;
                }
            }
        }
        drop(held);
        if free {
            return base as u16;
        }
    }
    panic!("could not find a free set of consecutive ports");
}

async fn wait_serving(child: &mut ChildGuard, log: &Path) -> Result<(), String> {
    let deadline = Instant::now() + START_TIMEOUT;
    loop {
        if let Some(status) = child.exited() {
            return Err(format!(
                "server exited before its serving loop ({status}):\n{}",
                log_text(log)
            ));
        }
        let text = log_text(log);
        if text
            .lines()
            .any(|line| line.trim_end().ends_with("] Start"))
        {
            return Ok(());
        }
        if Instant::now() >= deadline {
            return Err(format!("server did not reach its serving loop:\n{text}"));
        }
        sleep(POLL).await;
    }
}

/// Start one binary in WS-only mode on a unix socket, retrying port races.
async fn start_ws_only(bin: &str, dir: &Path, offsets: &[i32]) -> (ChildGuard, u16) {
    let socket = dir.join("ws.sock");
    let log = dir.join("server.log");
    let db = dir.join("db.sqlite3");
    let mut last_error = String::new();
    for _ in 0..3 {
        let port = free_base_port(offsets).await;
        let args = [
            "--ws-only=Y".to_owned(),
            format!("--ws-socket={}", socket.display()),
            "-p".to_owned(),
            port.to_string(),
            "-k".to_owned(),
            "_".to_owned(),
        ];
        let mut child = ChildGuard::spawn(bin, dir, &args, &log, &db);
        match wait_serving(&mut child, &log).await {
            Ok(()) => return (child, port),
            Err(error) => last_error = error,
        }
    }
    panic!("server never started: {last_error}");
}

async fn connect_ws(socket: &Path) -> Ws {
    let deadline = Instant::now() + START_TIMEOUT;
    loop {
        if let Ok(stream) = UnixStream::connect(socket).await {
            if let Ok((ws, _)) = client_async("ws://localhost/", stream).await {
                return ws;
            }
        }
        assert!(
            Instant::now() < deadline,
            "WebSocket handshake on {} did not succeed",
            socket.display()
        );
        sleep(POLL).await;
    }
}

async fn assert_tcp_refused(port: u16) {
    let addr = std::net::SocketAddr::from(([127, 0, 0, 1], port));
    let result = timeout(Duration::from_secs(2), TcpStream::connect(addr))
        .await
        .expect("TCP connect attempt hung");
    assert!(result.is_err(), "TCP port {port} is open in WS-only mode");
}

async fn hbbs_ws_only() {
    let dir = TempDir::new("hbbs");
    let (_child, port) = start_ws_only(env!("CARGO_BIN_EXE_hbbs"), dir.path(), &[-1, 0, 2]).await;
    let mut ws = connect_ws(&dir.path().join("ws.sock")).await;

    let mut request = RendezvousMessage::new();
    request.set_test_nat_request(TestNatRequest::default());
    ws.send(Message::Binary(request.write_to_bytes().unwrap().into()))
        .await
        .unwrap();
    let reply = timeout(Duration::from_secs(5), async {
        loop {
            match ws.next().await {
                Some(Ok(Message::Binary(bytes))) => {
                    break RendezvousMessage::parse_from_bytes(&bytes).unwrap()
                }
                Some(Ok(_)) => continue,
                other => panic!("unexpected WebSocket message: {other:?}"),
            }
        }
    })
    .await
    .expect("no rendezvous reply over the unix socket");
    match reply.union {
        Some(rendezvous_message::Union::TestNatResponse(response)) => {
            assert!(response.port > 0, "unix peer has no address: {response:?}");
        }
        other => panic!("unexpected rendezvous reply: {other:?}"),
    }

    for port in [port - 1, port, port + 2] {
        assert_tcp_refused(port).await;
    }
    std::net::UdpSocket::bind(("0.0.0.0", port))
        .expect("HBBS opened its ID UDP port in WS-only mode");
}

async fn hbbr_ws_only() {
    let dir = TempDir::new("hbbr");
    let (_child, port) = start_ws_only(env!("CARGO_BIN_EXE_hbbr"), dir.path(), &[0, 2]).await;
    let _ws = connect_ws(&dir.path().join("ws.sock")).await;
    for port in [port, port + 2] {
        assert_tcp_refused(port).await;
    }
}

#[test]
fn ws_only_opens_no_native_listeners() {
    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .unwrap();
    runtime.block_on(async {
        timeout(TOTAL_TIMEOUT, async {
            hbbs_ws_only().await;
            hbbr_ws_only().await;
        })
        .await
        .expect("WS-only smoke test timed out");
    });
}
