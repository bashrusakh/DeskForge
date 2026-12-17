"""Release-binary A/B on one isolated Linux network namespace; no product hooks."""
import asyncio
import contextlib
import json
import math
import os
from pathlib import Path
import re
import runpy
import statistics
import struct
import subprocess
import sys
import tempfile
import time

from relay_fixture import HOST, PORT, Leg, pair, establish, close_pairs, request, server, stats

SAMPLES = 10
KINDS = ("tt", "tw", "ww", "ts", "ss")
FIELDS = ("bytes_acked", "bytes_received", "segs_out", "segs_in", "bytes_retrans")


def emit(record):
    print(json.dumps(record, sort_keys=True), flush=True)


def network():
    # Linux TCP_INFO via iproute2. These are TCP counters, not Ethernet wire bytes.
    rows = subprocess.check_output(
        ["ss", "-Htin", "state", "established",
         f"( sport = :{PORT} or sport = :{PORT+2} or sport = :{PORT+4} )"],
        text=True,
    )
    result = {str(port): dict.fromkeys(FIELDS, 0) for port in (PORT, PORT+2, PORT+4)}
    sockets = dict.fromkeys(result, 0)
    port = None
    for line in rows.splitlines():
        if line and not line[0].isspace():
            local = line.split()[-2]
            port = local.rsplit(":", 1)[-1]
            assert port in result, line
            sockets[port] += 1
        elif port is not None:
            for field in FIELDS:
                match = re.search(rf"\b{field}:(\d+)\b", line)
                if match:
                    result[port][field] += int(match.group(1))
    # Every local IP packet crosses lo once in this isolated namespace.
    # Do not sum RX and TX (that would double-count the same traffic).
    # /proc/net/dev is resolved in the calling network namespace.
    lo = next(line.split(":",1)[1].split() for line in Path("/proc/net/dev").read_text().splitlines()
              if line.split(":",1)[0].strip()=="lo")
    return {"ports": result, "sockets": sockets,
            "lo_tx_bytes": int(lo[8]), "lo_tx_packets": int(lo[9])}


def sample(pid):
    cpu, rss, fds = stats(pid)
    net = network()
    return {"t": time.monotonic(), "cpu": cpu, "rss": rss, "fds": fds, **net}


def hwm(pid):
    return int(next(l.split()[1] for l in Path(f"/proc/{pid}/status").read_text().splitlines()
                    if l.startswith("VmHWM:")))


def percentile(values, p):
    return sorted(values)[math.ceil(p*len(values))-1] if values else None


@contextlib.contextmanager
def tls_proxy():
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp)
        cert = path/"cert.pem"
        key = path/"key.pem"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                        "-days", "1", "-subj", "/CN=relay-test",
                        "-addext", f"subjectAltName=IP:{HOST}",
                        "-keyout", str(key), "-out", str(cert)],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        config = path/"nginx.conf"
        config.write_text(f"""worker_processes 1;
error_log stderr warn;
pid {path}/nginx.pid;
events {{ worker_connections 1024; }}
http {{
    access_log off;
    client_body_temp_path {path}/client;
    proxy_temp_path {path}/proxy;
    fastcgi_temp_path {path}/fastcgi;
    uwsgi_temp_path {path}/uwsgi;
    scgi_temp_path {path}/scgi;
    server {{
        listen {HOST}:{PORT+4} ssl;
        ssl_certificate {cert};
        ssl_certificate_key {key};
        location / {{
            proxy_pass http://{HOST}:{PORT+2};
            proxy_http_version 1.1;
            proxy_set_header Upgrade $http_upgrade;
            proxy_set_header Connection "upgrade";
            proxy_buffering off;
            proxy_read_timeout 120s;
        }}
    }}
}}
""")
        subprocess.run(["nginx", "-t", "-p", tmp, "-c", str(config)], check=True)
        proc = subprocess.Popen(["nginx", "-p", tmp, "-c", str(config), "-g", "daemon off;"])
        os.environ["RELAY_TEST_CA"] = str(cert)
        try:
            # TLS clients verify the test CA and IP SAN, not insecure mode.
            for _ in range(100):
                with contextlib.suppress(OSError):
                    import socket
                    with socket.create_connection((HOST, PORT+4), .1):
                        break
                time.sleep(.05)
            else:
                raise RuntimeError("TLS proxy not ready")
            yield
        finally:
            proc.terminate()
            proc.wait(timeout=10)
            os.environ.pop("RELAY_TEST_CA", None)


async def wait_for_condition(predicate, seconds=5):
    async def poll():
        while not predicate():
            await asyncio.sleep(.02)
    await asyncio.wait_for(poll(), seconds)


async def rejected(leg, msg=None):
    try:
        if msg is not None:
            await leg.send(msg, True)
        assert await asyncio.wait_for(leg.reader.read(1), 3) == b"", "unexpected admission"
    except (ConnectionResetError, BrokenPipeError):
        pass
    finally:
        await leg.close()


async def registration_seen(pid, msg):
    uuid = msg[-36:].decode()
    await wait_for_condition(lambda: f"New relay request {uuid}" in
                             Path(f"/proc/{pid}/cwd/log").read_text())


async def admission(binary):
    # Odd capacity: two slots per pair, one remaining slot cannot admit a new
    # pair. Matching partners must still succeed at full reservation capacity.
    async with server(binary, MAX_RELAY_CONNECTIONS="5", RUST_LOG="info") as pid:
        idle = stats(pid)[2]
        ps = []
        waiting = []
        try:
            for kind in ("tt", "tw"):
                msg = request()
                a = await Leg.open("t", raw=kind == "tt")
                waiting.append((a, msg, kind))
                await a.send(msg, True)
                await registration_seen(pid, msg)
            await rejected(await Leg.open("t", raw=True), request())
            for a, msg, kind in waiting:
                b = await Leg.open(kind[1], raw=kind == "tt")
                ps.append((a,b))
                await b.send(msg, True)
                await a.send(b"paired")
                assert await asyncio.wait_for(b.recv(6), 5) == b"paired"
            await rejected(await Leg.open("t", raw=True), request())
            await close_pairs([ps.pop(0)])
            await wait_for_condition(lambda: stats(pid)[2] <= idle+2)
            ps.append(await pair("tt"))
            emit({"test":"admission_odd_capacity", "binary":binary, "result":"pass",
                  "slots":5, "complete_pairs":2})
        finally:
            await close_pairs(ps)
            await asyncio.gather(*(a.close() for a,_,_ in waiting), return_exceptions=True)
        await wait_for_condition(lambda: stats(pid)[2] == idle)
        emit({"test":"admission_cleanup","binary":binary,"fds":idle,"result":"pass"})

    # Handshake admission is independent of session reservations.
    async with server(binary, MAX_RELAY_CONNECTIONS="5") as pid:
        idle = stats(pid)[2]
        legs = [await Leg.open("t", raw=True) for _ in range(5)]
        try:
            await wait_for_condition(lambda: stats(pid)[2] >= idle+5)
            await rejected(await Leg.open("t", raw=True))
        finally:
            await asyncio.gather(*(leg.close() for leg in legs))
        await wait_for_condition(lambda: stats(pid)[2] == idle)
        await close_pairs([await pair("tt")])
        await wait_for_condition(lambda: stats(pid)[2] == idle)
        emit({"test":"handshake_capacity_and_recovery","binary":binary,"result":"pass"})

    # An unfilled pair expires under the existing 30 s registration deadline;
    # release both reserved slots and demonstrate subsequent pairing.
    async with server(binary, MAX_RELAY_CONNECTIONS="2", RUST_LOG="info") as pid:
        idle = stats(pid)[2]
        a = await Leg.open("t", raw=True)
        try:
            msg = request()
            await a.send(msg, True)
            await registration_seen(pid, msg)
            await rejected(await Leg.open("t", raw=True), request())
            assert await asyncio.wait_for(a.reader.read(1), 35) == b""
        finally:
            await a.close()
        await wait_for_condition(lambda: stats(pid)[2] == idle)
        await close_pairs([await pair("tt")])
        emit({"test":"unmatched_waiter_timeout","binary":binary,"result":"pass"})


async def measure(binary, kind, mode, round_no):
    async with server(binary) as pid:
        n = 8
        ps = await establish(kind,n)
        latency = []
        confirmed = 0
        block = bytes(range(256))*256  # 64 KiB, deterministic nonzero payload
        loops = 512 if mode in ("interactive", "ws_bulk_interactive") else 1024
        samples = []
        stopped = asyncio.Event()
        async def sampler():
            while not stopped.is_set():
                await asyncio.sleep(.25)
                if not stopped.is_set():
                    samples.append(await asyncio.to_thread(sample,pid))
        async def bulk(src,dst,seed):
            nonlocal confirmed
            for i in range(loops):
                msg = struct.pack("!II",seed,i)+block[8:]
                await src.send(msg)
                assert await dst.recv(len(msg)) == msg, (seed,i)
                confirmed += len(msg)
        async def interactive(src,dst,seed):
            nonlocal confirmed
            for i in range(200):
                msg = struct.pack("!II",seed,i)
                start=time.monotonic_ns()
                await src.send(msg)
                assert await dst.recv(len(msg)) == msg, (seed,i)
                latency.append((time.monotonic_ns()-start)/1e6)
                confirmed += len(msg)
                await asyncio.sleep(.005)
        try:
            before=await asyncio.to_thread(sample,pid)
            samples.append(before)
            monitor=asyncio.create_task(sampler())
            start=time.monotonic()
            try:
                tasks=[]
                for i,(a,b) in enumerate(ps):
                    if mode == "ws_to_tcp":
                        tasks.append(bulk(b,a,2*i))
                    elif mode == "tcp_to_ws":
                        tasks.append(bulk(a,b,2*i))
                    elif mode == "ws_bulk_interactive":
                        tasks.extend((bulk(b,a,2*i), interactive(a,b,2*i+1)))
                    else:
                        tasks.extend((bulk(a,b,2*i),
                                      (bulk if mode=="duplex" else interactive)(b,a,2*i+1)))
                await asyncio.wait_for(asyncio.gather(*tasks),60)
                elapsed=time.monotonic()-start
            finally:
                stopped.set()
                await monitor
            after=await asyncio.to_thread(sample,pid)
            samples.append(after)
            extra = (loops*len(block) if mode=="duplex" else
                     200*8 if mode in ("interactive","ws_bulk_interactive") else 0)
            expected=n*(loops*len(block)+extra)
            assert confirmed==expected, (confirmed,expected)
            assert before["sockets"]==after["sockets"], (before,after)
            assert before["sockets"][str(PORT)]+before["sockets"][str(PORT+2)]==2*n
            if "s" in kind:
                assert before["sockets"][str(PORT+4)]==kind.count("s")*n
            delta = {p:{f:after["ports"][p][f]-before["ports"][p][f] for f in FIELDS}
                     for p in before["ports"]}
            assert all(v>=0 for fields in delta.values() for v in fields.values()),delta
            # Verify actual network counters, not just application byte totals.
            assert sum(delta[p]["bytes_received"] for p in (str(PORT),str(PORT+2))) >= confirmed
            intervals=[(b["t"]-a["t"],a,b) for a,b in zip(samples,samples[1:]) if b["t"]-a["t"]>=.1]
            cpu=after["cpu"]-before["cpu"]
            assert cpu>0
            emit({"test":"ab","binary":binary,"transport":kind,"mode":mode,
                  "round":round_no,"pairs":n,"payload_bytes":confirmed,"seconds":elapsed,
                  "mibit_s":confirmed*8/elapsed/2**20,"cpu_seconds":cpu,
                  "cpu_seconds_per_gib":cpu/(confirmed/2**30),
                  "cpu_pct_one_core":100*cpu/elapsed,
                  "peak_cpu_pct_sampled":max((100*(b["cpu"]-a["cpu"])/dt for dt,a,b in intervals),default=None),
                  "rss_before_kib":before["rss"],"rss_peak_kib":hwm(pid),
                  "rss_sample_peak_kib":max(x["rss"] for x in samples),
                  "tcp_by_server_port":delta,
                  "lo_tx_bytes":after["lo_tx_bytes"]-before["lo_tx_bytes"],
                  "lo_tx_packets":after["lo_tx_packets"]-before["lo_tx_packets"],
                  "peak_lo_tx_mibit_s_sampled":max(((b["lo_tx_bytes"]-a["lo_tx_bytes"])*8/dt/2**20 for dt,a,b in intervals),default=None),
                  "p50_ms":percentile(latency,.5),"p99_ms":percentile(latency,.99),
                  "max_ms":max(latency,default=None),"latency_samples":len(latency),
                  "fd_peak":max(x["fds"] for x in samples)})
        finally:
            await close_pairs(ps)


async def trace_writes(binary, label, kind="wt"):
    # Separate traces isolate the native TCP egress socket for framed and raw sessions.
    # Run as root only inside the disposable runner network namespace.
    path = Path(f"/tmp/framed-{kind}-{label}.strace")
    count = 32
    size = 65536
    async with server(binary) as pid:
        a, b = await pair(kind)
        native_port = b.writer.get_extra_info("sockname")[1]
        proc = subprocess.Popen(
            ["strace", "-f", "-yy", "-v", "-s", "1", "-e", "trace=write,writev,sendto,sendmsg",
             "-o", str(path), "-p", str(pid)],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        def attached():
            tasks = list(Path(f"/proc/{pid}/task").iterdir())
            return bool(tasks) and all(
                any(line.startswith("TracerPid:") and int(line.split()[1]) != 0
                    for line in (task/"status").read_text().splitlines())
                for task in tasks
            )
        try:
            await wait_for_condition(attached)
            for i in range(count):
                msg = struct.pack("!I", i) + b"x"*(size-4)
                await a.send(msg)
                assert await asyncio.wait_for(b.recv(size), 5) == msg
        finally:
            proc.terminate()
            proc.wait(timeout=10)
            await close_pairs([(a,b)])
    # FD decoration is limited to this connection, not stdout or WS traffic.
    lines = [line for line in path.read_text().splitlines()
             if f":{PORT}->" in line and f":{native_port}" in line
             and re.search(r"\b(?:writev|sendmsg|write|sendto)\(", line)]
    assert lines, (label, kind, native_port, "no traced native socket writes")
    vector_writes = [line for line in lines if re.search(r"\b(?:writev|sendmsg)\(", line)]
    gathers = [line for line in vector_writes
               if "iov_len=3" in line and f"iov_len={size}" in line]
    if kind == "tt":
        assert not vector_writes, (label, "raw TCP must retain scalar writes", vector_writes)
    elif label == "candidate":
        assert gathers, "candidate did not write header and payload in one vector"
    else:
        assert not gathers, "baseline unexpectedly gathers separate header and payload"
    emit({"test":"native_tcp_syscalls", "binary":binary, "label":label, "transport":kind,
          "payload_bytes":count*size,"native_socket_write_calls":len(lines),
          "vectored_socket_writes":len(vector_writes),"header_payload_gathers":len(gathers),
          "trace_path":str(path)})


async def main():
    base, head, phase = sys.argv[1:]
    if phase == "regression":
        cases=runpy.run_path(str(Path(__file__).with_name("relay-saturation-validation.py")))
        failures=[]
        for binary in (base,head):
            try:
                await admission(binary)
            except Exception as e:
                failures.append((binary,"admission",repr(e)))
                import traceback
                traceback.print_exc()
            # Same real-socket saturation suite already used by #491, plus
            # verified TLS connections through stock nginx, with no product change.
            with tls_proxy():
                tests=[(f"duplex_{k}",lambda pid,k=k:cases["duplex_recovery"](k,pid))
                       for k in ("tt","tw","wt","ww","ts","st","ss","ss","ss")]
                tests.extend((("slow_receiver",cases["slow_receiver"]),
                              ("ping",lambda pid:cases["websocket_control"](pid,False)),
                              ("close",lambda pid:cases["websocket_control"](pid,True)),
                              ("rst",cases["reset_under_pressure"]),
                              ("isolation",cases["session_isolation"])))
                for name,run in tests:
                    try:
                        async with server(binary) as pid:
                            await run(pid)
                    except Exception as e:
                        failures.append((binary,name,repr(e)))
                        import traceback
                        traceback.print_exc()
                for n in (1,2):
                    try:
                        await cases["throttle"](binary,n)
                    except Exception as e:
                        failures.append((binary,"throttle",repr(e)))
            emit({"test":"regression_summary","binary":binary,"failures":[f for f in failures if f[0]==binary]})
        assert not failures,failures
    elif phase == "metrics":
        with tls_proxy():
            for kind in KINDS:
                modes = ["duplex","interactive"]
                if kind in ("tw","ts"):
                    modes += ["ws_to_tcp","tcp_to_ws","ws_bulk_interactive"]
                for mode in modes:
                    for i in range(SAMPLES):
                        # Alternate the order to avoid warm-cache and time drift bias.
                        for binary in ((base,head) if i%2==0 else (head,base)):
                            await measure(binary,kind,mode,i)
    elif phase == "control":
        with tls_proxy():
            for kind, mode in [("tw", "tcp_to_ws"), ("ts", "tcp_to_ws"), ("tt", "duplex")]:
                for i in range(SAMPLES):
                    for binary in ((base,head) if i%2==0 else (head,base)):
                        await measure(binary,kind,mode,i)
    elif phase == "syscalls":
        await trace_writes(base, "baseline", "wt")
        await trace_writes(head, "candidate", "wt")
        await trace_writes(base, "baseline", "tt")
        await trace_writes(head, "candidate", "tt")
    else:
        raise ValueError(phase)


if __name__=="__main__":
    asyncio.run(main())
