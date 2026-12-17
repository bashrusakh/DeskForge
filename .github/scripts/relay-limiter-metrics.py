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

SAMPLES = 3
KINDS = ("tt", "tw", "wt", "ww")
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


async def measure(binary, kind, mode, round_no, rate):
    async with server(binary, TOTAL_BANDWIDTH=str(rate)) as pid:
        idle_fds = stats(pid)[2]
        n = 8
        ps = await establish(kind,n)
        latency = []
        confirmed = 0
        block = bytes(range(256))*256  # 64 KiB, deterministic nonzero payload
        loops = 256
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
                  "round":round_no,"aggregate_limit_mibit_s":rate,"pairs":n,"payload_bytes":confirmed,"seconds":elapsed,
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
        deadline = time.monotonic() + 15
        while stats(pid)[2] > idle_fds and time.monotonic() < deadline:
            await asyncio.sleep(.05)
        assert stats(pid)[2] == idle_fds, (stats(pid)[2], idle_fds)
        emit({"test":"fd_cleanup","binary":binary,"transport":kind,"aggregate_limit_mibit_s":rate,"round":round_no,"fds":idle_fds})



async def main():
    base, head = sys.argv[1:]
    for i in range(SAMPLES):
        for kind in KINDS:
            for rate in (10000, 128):
                for binary in ((base,head) if i%2==0 else (head,base)):
                    await measure(binary,kind,"interactive",i,rate)

if __name__ == "__main__":
    asyncio.run(main())
