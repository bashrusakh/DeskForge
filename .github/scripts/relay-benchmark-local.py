"""Isolated loopback-host benchmark of real relay binaries; no external traffic."""
import asyncio, json, math, os, resource, socket, subprocess, sys, tempfile, time, uuid

# Non-loopback interface is necessary: HBBR reserves loopback TCP for admin commands.
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.connect(("192.0.2.1", 9))
HOST = s.getsockname()[0]
s.close()
PORT = 32117
PAYLOAD = b"x" * 32768
PING = b"input123"
HZ = os.sysconf("SC_CLK_TCK")

def request():
    u = str(uuid.uuid4()).encode()
    inner = bytes([0x12, len(u)]) + u
    msg = bytes([0x92, 0x01, len(inner)]) + inner
    assert len(msg) < 64
    return bytes([len(msg) << 2]) + msg

def stats(pid):
    with open(f"/proc/{pid}/stat") as f:
        v = f.read().rsplit(")", 1)[1].split()
    with open(f"/proc/{pid}/status") as f:
        rss = next(int(x.split()[1]) for x in f if x.startswith("VmRSS:"))
    return (int(v[11]) + int(v[12])) / HZ, rss, len(os.listdir(f"/proc/{pid}/fd"))

async def pair():
    msg = request()
    a, aw = await asyncio.open_connection(HOST, PORT)
    b, bw = await asyncio.open_connection(HOST, PORT)
    for w in (aw, bw):
        w.write(msg)
        await w.drain()
    aw.write(PING)
    await aw.drain()
    assert await asyncio.wait_for(b.readexactly(len(PING)), 5) == PING
    return a, aw, b, bw

async def close_pairs(pairs):
    for _, aw, _, bw in pairs:
        aw.close()
        bw.close()
    await asyncio.gather(*(w.wait_closed() for _, a, _, b in pairs for w in (a,b)), return_exceptions=True)

async def establish(n):
    pairs = []
    for _ in range(0,n,16):
        pairs.extend(await asyncio.gather(*(pair() for _ in range(min(16,n-len(pairs))))))
    return pairs

async def run(binary, capacity=False):
    with tempfile.TemporaryDirectory() as tmp:
        env = dict(os.environ, RUST_LOG="warn", SINGLE_BANDWIDTH="10000", TOTAL_BANDWIDTH="10000",
                   MAX_RELAY_CONNECTIONS="4096", KEY="")
        env.pop("DESKFORGE_NATIVE_STATE_FILE", None)
        with open(tmp+"/log", "w+") as log:
            proc = subprocess.Popen([binary,"-p",str(PORT),"-k",""], cwd=tmp, env=env, stdout=log, stderr=log)
            try:
                for _ in range(100):
                    try:
                        _, w = await asyncio.open_connection(HOST,PORT)
                        w.close()
                        await w.wait_closed()
                        break
                    except OSError:
                        await asyncio.sleep(.05)
                else:
                    raise RuntimeError("relay not ready")
                if capacity:
                    for n in (128,512,1024,2048):
                        pairs = await establish(n)
                        await asyncio.sleep(.1)
                        print(json.dumps({"binary":binary,"pairs":n,"rss_kib":stats(proc.pid)[1],"fds":stats(proc.pid)[2]}),flush=True)
                        await close_pairs(pairs)
                        await asyncio.sleep(.3)
                    return
                pairs = await establish(16)
                latencies = []
                count = 0
                end = time.monotonic() + 8
                before = stats(proc.pid)
                peak = before[1]
                async def bulk(p):
                    nonlocal count
                    a, aw, b, bw = p
                    while time.monotonic() < end:
                        aw.write(PAYLOAD)
                        await aw.drain()
                        assert await b.readexactly(len(PAYLOAD)) == PAYLOAD
                        count += len(PAYLOAD)
                async def ping(p):
                    a, aw, b, bw = p
                    while time.monotonic() < end:
                        t = time.monotonic_ns()
                        bw.write(PING)
                        await bw.drain()
                        assert await a.readexactly(len(PING)) == PING
                        latencies.append((time.monotonic_ns()-t)/1e6)
                        await asyncio.sleep(.01)
                async def sample():
                    nonlocal peak
                    while time.monotonic() < end:
                        peak = max(peak, stats(proc.pid)[1])
                        await asyncio.sleep(.05)
                start = time.monotonic()
                await asyncio.wait_for(asyncio.gather(*(bulk(p) for p in pairs),*(ping(p) for p in pairs),sample()),20)
                dt = time.monotonic()-start
                after = stats(proc.pid)
                latencies.sort()
                print(json.dumps({"binary":binary,"pairs":16,"duration_s":dt,"mibit_s":count*8/dt/2**20,
                    "cpu_pct_one_core":100*(after[0]-before[0])/dt,"peak_rss_kib":max(peak,after[1]),
                    "p99_ms":latencies[math.ceil(.99*len(latencies))-1],"samples":len(latencies),"fds":after[2]}),flush=True)
                await close_pairs(pairs)
            finally:
                proc.terminate()
                try: proc.wait(timeout=5)
                except subprocess.TimeoutExpired: proc.kill(); proc.wait()
                if proc.returncode not in (0,-15):
                    log.seek(0)
                    print(log.read()[-3000:],flush=True)

async def main():
    soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
    resource.setrlimit(resource.RLIMIT_NOFILE,(min(hard,32768),hard))
    base, head = sys.argv[1:]
    for binary in (base,head,head,base,base,head):
        await run(binary)
    for binary in (base,head):
        await run(binary,True)

asyncio.run(main())
