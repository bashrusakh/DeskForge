"""Real HBBR processes, native wire framing and RFC6455 clients. Test only."""
import asyncio, contextlib, hashlib, json, math, os, random, socket, ssl, subprocess, sys, tempfile, time, uuid
from websockets.asyncio.client import connect

HOST = os.environ.get("RELAY_TEST_HOST")
if not HOST:
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
        probe.connect(("192.0.2.1",9))
        HOST=probe.getsockname()[0]
PORT = 32117
HZ = os.sysconf("SC_CLK_TCK")

def frame(data):
    n = len(data)
    k = next(i for i in range(1,5) if n < 1 << (8*i-2))
    return ((n<<2)|(k-1)).to_bytes(k,"little") + data

def request():
    u = str(uuid.uuid4()).encode()
    inner = bytes([0x12,len(u)]) + u
    return bytes([0x92,0x01,len(inner)]) + inner

def stats(pid):
    with open(f"/proc/{pid}/stat") as f:
        v=f.read().rsplit(")",1)[1].split()
    with open(f"/proc/{pid}/status") as f:
        rss=next(int(x.split()[1]) for x in f if x.startswith("VmRSS:"))
    return (int(v[11])+int(v[12]))/HZ,rss,len(os.listdir(f"/proc/{pid}/fd"))

class Leg:
    def __init__(self, *, raw=False, reader=None, writer=None, ws=None):
        self.raw,self.reader,self.writer,self.ws=raw,reader,writer,ws
    @classmethod
    async def open(cls,kind,raw=False,small=False,forwarded_ip=None):
        if kind in ("w", "s"):
            port = PORT + (4 if kind == "s" else 2)
            scheme = "wss" if kind == "s" else "ws"
            tls = {"ssl": ssl.create_default_context(cafile=os.environ["RELAY_TEST_CA"])} if kind == "s" else {}
            family = socket.AF_INET6 if ":" in HOST else socket.AF_INET
            sock=socket.socket(family,socket.SOCK_STREAM)
            sock.setblocking(False)
            if small:
                sock.setsockopt(socket.SOL_SOCKET,socket.SO_RCVBUF,4096)
            await asyncio.get_running_loop().sock_connect(sock,(HOST,port))
            url_host = f"[{HOST}]" if ":" in HOST else HOST
            headers = {"X-Real-IP": forwarded_ip} if forwarded_ip else None
            ws=await connect(f"{scheme}://{url_host}:{port}",sock=sock,proxy=None,additional_headers=headers,compression=None,max_size=None,max_queue=1 if small else 16,ping_interval=None,close_timeout=5,**tls)
            return cls(ws=ws)
        family = socket.AF_INET6 if ":" in HOST else socket.AF_INET
        sock=socket.socket(family,socket.SOCK_STREAM)
        sock.setblocking(False)
        if small:
            sock.setsockopt(socket.SOL_SOCKET,socket.SO_RCVBUF,4096)
        await asyncio.get_running_loop().sock_connect(sock,(HOST,PORT))
        r,w=await asyncio.open_connection(sock=sock,limit=16384 if small else 65536)
        return cls(raw=raw,reader=r,writer=w)
    async def send(self,b,registration=False):
        if self.ws:
            await self.ws.send(b)
        else:
            self.writer.write(b if self.raw and not registration else frame(b))
            await self.writer.drain()
    async def recv(self,n):
        if self.ws:
            b=await self.ws.recv()
        elif self.raw:
            b=await self.reader.readexactly(n)
        else:
            h=await self.reader.readexactly(1)
            k=(h[0]&3)+1
            h+=await self.reader.readexactly(k-1)
            length=int.from_bytes(h,"little")>>2
            assert length==n,(length,n)
            b=await self.reader.readexactly(length)
        assert isinstance(b,bytes) and len(b)==n,(type(b),len(b),n)
        return b
    async def close(self):
        if self.ws:
            await self.ws.close()
        else:
            self.writer.close()
            with contextlib.suppress(ConnectionError):
                await self.writer.wait_closed()

async def pair(kind,small=False,both=False,forwarded_ip=None):
    legs=[]
    try:
        a=await Leg.open(kind[0],raw=kind=="tt",small=both)
        legs.append(a)
        b=await Leg.open(kind[1],raw=kind=="tt",small=small,forwarded_ip=forwarded_ip)
        legs.append(b)
        msg=request()
        await a.send(msg,True)
        await b.send(msg,True)
        ping=b"pair-confirm"
        await a.send(ping)
        assert await asyncio.wait_for(b.recv(len(ping)),5)==ping
        return a,b
    except BaseException:
        await asyncio.gather(*(leg.close() for leg in legs),return_exceptions=True)
        raise

async def wait_fds(pid, target, timeout=15):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            current = stats(pid)[2]
        except FileNotFoundError as exc:
            raise AssertionError(f"relay process {pid} exited while waiting for fd cleanup") from exc
        if current == target:
            return
        if current < target:
            raise AssertionError(f"relay fd count dropped below baseline: {current} < {target}")
        await asyncio.sleep(0.02)
    raise AssertionError(
        f"relay fd cleanup timed out: current={stats(pid)[2]}, expected={target}"
    )


async def close_pairs(ps):
    await asyncio.gather(*(x.close() for p in ps for x in p))

async def establish(kind,n):
    ps=[]
    for i in range(0,n,16):
        ps+=await asyncio.gather(*(pair(kind) for _ in range(min(16,n-i))))
    return ps

@contextlib.asynccontextmanager
async def server(binary,**overrides):
    with tempfile.TemporaryDirectory() as tmp,open(tmp+"/log","w+") as log:
        env=dict(os.environ,RUST_LOG="warn",SINGLE_BANDWIDTH="10000",TOTAL_BANDWIDTH="10000",MAX_RELAY_CONNECTIONS="4096",KEY="")
        env.update(overrides)
        env.pop("DESKFORGE_NATIVE_STATE_FILE",None)
        proc=subprocess.Popen([binary,"-p",str(PORT),"-k",""],cwd=tmp,env=env,stdout=log,stderr=log)
        try:
            for _ in range(100):
                try:
                    _,w=await asyncio.open_connection(HOST,PORT)
                    w.close()
                    await w.wait_closed()
                    break
                except OSError:
                    await asyncio.sleep(.05)
            else:
                raise RuntimeError("relay not ready")
            await asyncio.sleep(.15)
            yield proc.pid
            assert proc.poll() is None
        finally:
            proc.terminate()
            try: proc.wait(timeout=5)
            except subprocess.TimeoutExpired: proc.kill();proc.wait()
            log.seek(0)
            tail=log.read()[-2000:]
            if tail: print("relay log:",tail,flush=True)

async def throttle(binary,n):
    async with server(binary,SINGLE_BANDWIDTH="8",TOTAL_BANDWIDTH="12") as pid:
        ps=await establish("tt",n)
        counts=[0]*n
        chunk=random.Random(492).randbytes(32768)
        async def pump(i,src,dst):
            while True:
                await src.send(chunk)
                assert await dst.recv(len(chunk))==chunk
                counts[i]+=len(chunk)
        tasks=[asyncio.create_task(pump(i,src,dst)) for i,(a,b) in enumerate(ps) for src,dst in [(a,b),(b,a)]]
        try:
            await asyncio.sleep(3)
            start=time.monotonic()
            before=counts.copy()
            await asyncio.sleep(8)
            dt=time.monotonic()-start
            rates=[(x-y)*8/dt/2**20 for x,y in zip(counts,before)]
            expected=min(8*n,12)
            assert all(.5 < x <= 8*1.15 for x in rates),rates
            assert expected*.85 <= sum(rates) <= expected*1.15,(rates,expected)
            print(json.dumps({"test":"shared_bandwidth","binary":binary,"pairs":n,"expected_mibit_s":expected,"actual_mibit_s":sum(rates),"per_pair":rates}))
        finally:
            for task in tasks:task.cancel()
            await asyncio.gather(*tasks,return_exceptions=True)
            await close_pairs(ps)

