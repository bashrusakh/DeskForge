#![cfg(target_os = "linux")]

use hbb_common::{
    anyhow::{anyhow, Error},
    bytes::Bytes,
    futures_util::{Sink, SinkExt, Stream, StreamExt},
    protobuf::Message as _,
    rendezvous_proto::{RendezvousMessage, RequestRelay},
    tcp::FramedStream,
    tokio::{
        self,
        net::TcpStream,
        sync::mpsc,
        time::{sleep, timeout},
    },
    ResultType,
};
use serde_json::json;
use std::{
    env, fs,
    pin::Pin,
    time::{Duration, Instant},
};
use tokio_tungstenite::{client_async, tungstenite::Message};

type Tx = Pin<Box<dyn Sink<Bytes, Error = Error> + Send>>;
type Rx = Pin<Box<dyn Stream<Item = ResultType<Bytes>> + Send>>;

struct Peer {
    tx: Tx,
    rx: Rx,
}

async fn connect(host: &str, port: u16, ws: bool, request: &RendezvousMessage) -> Peer {
    let addr = (host, if ws { port + 2 } else { port });
    let socket = TcpStream::connect(addr).await.unwrap();
    socket.set_nodelay(true).unwrap();
    let local = socket.local_addr().unwrap();
    assert!(
        !local.ip().is_loopback(),
        "HBBR treats loopback TCP connections as management commands"
    );
    if ws {
        let (mut client, _) = client_async("ws://localhost/", socket).await.unwrap();
        client
            .send(Message::Binary(request.write_to_bytes().unwrap().into()))
            .await
            .unwrap();
        let (sink, stream) = client.split();
        Peer {
            tx: Box::pin(
                sink.with(|bytes: Bytes| async move {
                    Ok::<_, tokio_tungstenite::tungstenite::Error>(Message::Binary(bytes))
                })
                .sink_map_err(Error::from),
            ),
            rx: Box::pin(stream.map(|msg| match msg? {
                Message::Binary(bytes) => Ok(bytes),
                other => Err(anyhow!("unexpected benchmark message: {other:?}")),
            })),
        }
    } else {
        let mut client = FramedStream::from(socket, local);
        client.send(request).await.unwrap();
        let (sink, stream) = client.0.split();
        Peer {
            tx: Box::pin(sink.sink_map_err(Error::from)),
            rx: Box::pin(stream.map(|result| Ok(result?.freeze()))),
        }
    }
}

async fn receive(rx: &mut Rx, expected: &Bytes) {
    let actual = rx.next().await.expect("relay closed").unwrap();
    assert_eq!(&actual, expected);
}

async fn exchange(from: &mut Peer, to: &mut Peer, payload: &Bytes) {
    let (result, ()) = tokio::join!(from.tx.send(payload.clone()), receive(&mut to.rx, payload));
    result.unwrap();
}

async fn pair(host: &str, port: u16, mixed: bool) -> (Peer, Peer) {
    let mut request = RendezvousMessage::new();
    request.set_request_relay(RequestRelay {
        uuid: uuid::Uuid::new_v4().to_string(),
        ..Default::default()
    });
    let mut a = connect(host, port, !mixed, &request).await;
    let mut b = connect(host, port, true, &request).await;
    // Confirm pairing and touch both read buffers before taking the idle/active baseline.
    let warmup = Bytes::from(vec![0x42; 4096]);
    exchange(&mut a, &mut b, &warmup).await;
    exchange(&mut b, &mut a, &warmup).await;
    (a, b)
}

fn payloads(tag: u8, sizes: &[usize]) -> Vec<Bytes> {
    (0..32)
        .map(|i| {
            let mut data = vec![tag; sizes[i % sizes.len()]];
            data[0..8].copy_from_slice(&(i as u64).to_le_bytes());
            Bytes::from(data)
        })
        .collect()
}

async fn send_many(tx: &mut Tx, messages: &[Bytes], count: usize) -> u64 {
    let start = Instant::now();
    for i in 0..count {
        tx.send(messages[i % messages.len()].clone()).await.unwrap();
    }
    start.elapsed().as_micros() as u64
}

async fn receive_many(rx: &mut Rx, messages: &[Bytes], count: usize, delay: Duration) {
    for i in 0..count {
        if !delay.is_zero() {
            sleep(delay).await;
        }
        receive(rx, &messages[i % messages.len()]).await;
    }
}

fn total_bytes(messages: &[Bytes], count: usize) -> usize {
    (0..count).map(|i| messages[i % messages.len()].len()).sum()
}

async fn reverse_sender(tx: &mut Tx, timestamps: mpsc::Sender<Instant>, messages: &[Bytes]) {
    for i in 0..100 {
        timestamps.send(Instant::now()).await.unwrap();
        tx.send(messages[i % messages.len()].clone()).await.unwrap();
        sleep(Duration::from_millis(2)).await;
    }
}

async fn reverse_receiver(
    rx: &mut Rx,
    mut timestamps: mpsc::Receiver<Instant>,
    messages: &[Bytes],
) -> Vec<u64> {
    let mut latency = Vec::new();
    for i in 0..100 {
        let start = timestamps.recv().await.unwrap();
        receive(rx, &messages[i % messages.len()]).await;
        latency.push(start.elapsed().as_nanos() as u64);
    }
    latency
}

struct Sample {
    bytes: usize,
    latency_ns: Vec<u64>,
    bulk_send_us: u64,
}

async fn workload(a: &mut Peer, b: &mut Peer, kind: &str) -> Sample {
    let mut sample = Sample {
        bytes: 0,
        latency_ns: Vec::new(),
        bulk_send_us: 0,
    };
    match kind {
        "interactive" => {
            let messages = payloads(1, &[64, 128, 256]);
            for i in 0..4000 {
                let message = &messages[i % messages.len()];
                let start = Instant::now();
                if i % 2 == 0 {
                    exchange(a, b, message).await;
                    exchange(b, a, message).await;
                } else {
                    exchange(b, a, message).await;
                    exchange(a, b, message).await;
                }
                sample.latency_ns.push(start.elapsed().as_nanos() as u64);
                sample.bytes += message.len() * 2;
            }
        }
        "bulk" | "bulk_long" | "bulk_default_rate" => {
            let ab = payloads(2, &[16 << 10, 64 << 10, 256 << 10]);
            let ba = payloads(3, &[16 << 10, 64 << 10, 256 << 10]);
            let count = match kind {
                "bulk_long" => 8192,
                "bulk_default_rate" => 256,
                _ => 512,
            };
            let (send_ab, (), send_ba, ()) = tokio::join!(
                send_many(&mut a.tx, &ab, count),
                receive_many(&mut b.rx, &ab, count, Duration::ZERO),
                send_many(&mut b.tx, &ba, count),
                receive_many(&mut a.rx, &ba, count, Duration::ZERO),
            );
            sample.bytes = total_bytes(&ab, count) + total_bytes(&ba, count);
            sample.bulk_send_us = send_ab.max(send_ba);
        }
        "slow" | "slow_ws_to_tcp" => {
            if kind == "slow_ws_to_tcp" {
                std::mem::swap(a, b);
            }
            let ab = payloads(4, &[64 << 10]);
            let ba = payloads(5, &[128]);
            let (tx, rx) = mpsc::channel(100);
            let count = 512;
            let (send_ab, (), (), reverse_latency) = tokio::join!(
                send_many(&mut a.tx, &ab, count),
                receive_many(&mut b.rx, &ab, count, Duration::from_millis(5)),
                reverse_sender(&mut b.tx, tx, &ba),
                reverse_receiver(&mut a.rx, rx, &ba),
            );
            sample.bytes = total_bytes(&ab, count) + total_bytes(&ba, 100);
            sample.bulk_send_us = send_ab;
            sample.latency_ns = reverse_latency;
        }
        _ => panic!("unknown workload: {kind}"),
    }
    sample
}

// Linux process accounting for the separate, uninstrumented HBBR binary.
fn process_stats(pid: u32) -> (u64, u64, u64) {
    let stat = fs::read_to_string(format!("/proc/{pid}/stat")).unwrap();
    let fields: Vec<_> = stat
        .rsplit_once(')')
        .unwrap()
        .1
        .split_whitespace()
        .collect();
    let cpu_ticks = fields[11].parse::<u64>().unwrap() + fields[12].parse::<u64>().unwrap();
    let status = fs::read_to_string(format!("/proc/{pid}/status")).unwrap();
    let kib = |key: &str| {
        status
            .lines()
            .find_map(|line| line.strip_prefix(key))
            .unwrap()
            .split_whitespace()
            .next()
            .unwrap()
            .parse::<u64>()
            .unwrap()
    };
    let smaps = fs::read_to_string(format!("/proc/{pid}/smaps_rollup")).unwrap();
    let rss = smaps
        .lines()
        .find_map(|line| line.strip_prefix("Rss:"))
        .unwrap()
        .split_whitespace()
        .next()
        .unwrap()
        .parse::<u64>()
        .unwrap();
    (cpu_ticks, rss, kib("VmHWM:"))
}

fn percentile_us(sorted: &[u64], p: usize) -> Option<f64> {
    if sorted.is_empty() {
        None
    } else {
        Some(sorted[(sorted.len() * p).div_ceil(100) - 1] as f64 / 1000.0)
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[ignore = "requires an external HBBR experiment process"]
async fn measure_relay() {
    timeout(Duration::from_secs(90), async {
        let host = env::var("DF_BENCH_HOST").unwrap();
        let port = env::var("DF_BENCH_PORT").unwrap().parse::<u16>().unwrap();
        let pid = env::var("DF_BENCH_PID").unwrap().parse::<u32>().unwrap();
        let topology = env::var("DF_BENCH_TOPOLOGY").unwrap();
        assert!(matches!(topology.as_str(), "mixed" | "ws"));
        let kind = env::var("DF_BENCH_WORKLOAD").unwrap();
        let count = if kind == "idle" { 128 } else { 4 };
        let empty = process_stats(pid);
        let mut pairs = Vec::with_capacity(count);
        for _ in 0..count {
            pairs.push(pair(&host, port, topology == "mixed").await);
        }
        let before = process_stats(pid);
        let start = Instant::now();
        let mut samples = Vec::new();
        if kind == "idle" {
            sleep(Duration::from_secs(3)).await;
        } else {
            let mut tasks = tokio::task::JoinSet::new();
            for (mut a, mut b) in pairs.drain(..) {
                let kind = kind.clone();
                tasks.spawn(async move {
                    let result = workload(&mut a, &mut b, &kind).await;
                    (a, b, result)
                });
            }
            while let Some(result) = tasks.join_next().await {
                let (a, b, sample) = result.unwrap();
                pairs.push((a, b));
                samples.push(sample);
            }
        }
        let elapsed = start.elapsed().as_secs_f64();
        let after = process_stats(pid);
        // Keep all sockets alive until the server metrics have been read.
        assert_eq!(pairs.len(), count);
        if kind == "idle" {
            let probe = Bytes::from_static(b"still connected");
            for (a, b) in &mut pairs {
                exchange(a, b, &probe).await;
                exchange(b, a, &probe).await;
            }
        }
        let bytes: usize = samples.iter().map(|sample| sample.bytes).sum();
        let bulk_send_us = samples.iter().map(|sample| sample.bulk_send_us).max();
        let mut latencies: Vec<_> = samples
            .into_iter()
            .flat_map(|sample| sample.latency_ns)
            .collect();
        latencies.sort_unstable();
        println!(
            "BENCH_RESULT {}",
            json!({
                "pairs": count,
                "payload_bytes": bytes,
                "elapsed_s": elapsed,
                "server_cpu_ticks": after.0 - before.0,
                "empty_rss_kib": empty.1,
                "connected_rss_kib": before.1,
                "end_rss_kib": after.1,
                "peak_rss_kib": after.2,
                "latency_samples": latencies.len(),
                "p50_us": percentile_us(&latencies, 50),
                "p99_us": percentile_us(&latencies, 99),
                "max_bulk_send_us": bulk_send_us,
            })
        );
    })
    .await
    .expect("benchmark exceeded deadline");
}
