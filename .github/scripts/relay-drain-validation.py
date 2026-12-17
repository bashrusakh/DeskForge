"""Real HBBR processes, native wire framing and RFC6455 clients. Test only."""
import asyncio, contextlib, hashlib, json, math, os, random, socket, subprocess, sys, tempfile, time, uuid
from websockets.asyncio.client import connect

HOST = socket.gethostbyname(socket.gethostname())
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
    async def open(cls,kind,raw=False,small=False):
        if kind=="w":
            ws=await connect(f"ws://{HOST}:{PORT+2}",compression=None,max_size=None,ping_interval=None,close_timeout=1)
            return cls(ws=ws)
        sock=socket.socket()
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

async def pair(kind,small=False):
    a=await Leg.open(kind[0],raw=kind=="tt")
    b=await Leg.open(kind[1],raw=kind=="tt",small=small)
    msg=request()
    await a.send(msg,True)
    await b.send(msg,True)
    ping=b"pair-confirm"
    await a.send(ping)
    assert await asyncio.wait_for(b.recv(len(ping)),5)==ping
    return a,b

async def close_pairs(ps):
    await asyncio.gather(*(x.close() for p in ps for x in p))

async def establish(kind,n):
    ps=[]
    for i in range(0,n,16):
        ps+=await asyncio.gather(*(pair(kind) for _ in range(min(16,n-i))))
    return ps

@contextlib.asynccontextmanager
async def server(binary):
    with tempfile.TemporaryDirectory() as tmp,open(tmp+"/log","w+") as log:
        env=dict(os.environ,RUST_LOG="warn",SINGLE_BANDWIDTH="10000",TOTAL_BANDWIDTH="10000",MAX_RELAY_CONNECTIONS="4096",KEY="")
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

async def integrity(kind):
    a,b=await pair(kind)
    # Both directions: distinct, ordered, variable-size payloads across every
    # native header-width boundary exercised by ordinary session traffic.
    rng=random.Random(489)
    sizes=[1,63,64,127,16383,16384,65536,131073,262144,4194305]
    left=[rng.randbytes(n) for n in sizes]
    right=[rng.randbytes(n) for n in reversed(sizes)]
    async def send_many(leg,items):
        for x in items: await leg.send(x)
    async def receive_many(leg,items):
        for x in items: assert await leg.recv(len(x))==x
    try:
        # Keep each direction independent; readers run concurrently with writers.
        await asyncio.wait_for(asyncio.gather(send_many(a,left),receive_many(b,left),send_many(b,right),receive_many(a,right)),30)
    finally:
        await close_pairs([(a,b)])
    print(json.dumps({"test":"integrity","transport":kind,"bytes_each":sum(sizes),"result":"pass"}))

async def measure(binary,kind,mode,n=16):
    async with server(binary) as pid:
        ps=await establish(kind,n)
        count=0
        latency=[]
        peak=stats(pid)[1]
        block=random.Random(490).randbytes(32768)
        end=time.monotonic()+5
        before=stats(pid)
        async def bulk(src,dst):
            nonlocal count
            while time.monotonic()<end:
                await src.send(block)
                assert await dst.recv(len(block))==block
                count+=len(block)
        async def ping(src,dst):
            i=0
            while time.monotonic()<end:
                msg=i.to_bytes(8,"little")
                t=time.monotonic_ns()
                await src.send(msg)
                assert await dst.recv(len(msg))==msg
                latency.append((time.monotonic_ns()-t)/1e6)
                i+=1
                await asyncio.sleep(.01)
        async def sample():
            nonlocal peak
            while time.monotonic()<end:
                peak=max(peak,stats(pid)[1])
                await asyncio.sleep(.05)
        # One measured reverse path per pair in interactive mode. Duplex
        # bulk uses independent full-size traffic in both directions instead.
        start=time.monotonic()
        tasks=[sample()]
        for a,b in ps:
            tasks.extend([bulk(a,b),ping(b,a) if mode=="interactive" else bulk(b,a)])
        await asyncio.wait_for(asyncio.gather(*tasks),25)
        dt=time.monotonic()-start
        after=stats(pid)
        latency.sort()
        print(json.dumps({"test":"benchmark","binary":binary,"transport":kind,"mode":mode,"pairs":n,"seconds":dt,"mibit_s":count*8/dt/2**20,"cpu_pct":100*(after[0]-before[0])/dt,"peak_rss_kib":max(peak,after[1]),"p99_ms":latency[math.ceil(.99*len(latency))-1] if latency else None,"samples":len(latency),"fds":after[2]}))
        await close_pairs(ps)

async def backpressure(candidate):
    # Real TCP socket buffers, not a mock. Stop receiving on one side,
    # send until the sender's drain is demonstrably blocked, then test the
    # reverse path *before* resuming the forward receive.
    a,b=await pair("tt",small=True)
    b.writer.transport.pause_reading()
    a.writer.transport.set_write_buffer_limits(high=65536,low=16384)
    chunk=random.Random(491).randbytes(65536)
    async def flood():
        for i in range(2048):
            await a.send(chunk)
        raise AssertionError("sender never reached backpressure")
    task=asyncio.create_task(flood())
    try:
        async def wait_blocked():
            while True:
                assert not task.done(),"sender completed before backpressure"
                if a.writer.transport.get_write_buffer_size()>=65536:
                    await asyncio.sleep(.15)
                    if a.writer.transport.get_write_buffer_size()>=65536:
                        return
                await asyncio.sleep(.005)
        await asyncio.wait_for(wait_blocked(),10)
        data=b"reverse-control"
        t=time.monotonic()
        await b.send(data)
        try:
            assert await asyncio.wait_for(a.recv(len(data)),1)==data
            delivered=True
        except asyncio.TimeoutError:
            delivered=False
        print(json.dumps({"test":"real_socket_backpressure","candidate":candidate,"reverse_before_drain":delivered,"elapsed_ms":(time.monotonic()-t)*1000}))
        if candidate: assert delivered
        else: assert not delivered,"baseline did not reproduce blockage"
    finally:
        task.cancel()
        await asyncio.gather(task,return_exceptions=True)
        b.writer.transport.resume_reading()
        a.writer.transport.abort()
        b.writer.transport.abort()
        await close_pairs([(a,b)])

async def churn(pid):
    idle=stats(pid)[2]
    for _ in range(4):
        ps=await establish("tt",128)
        await close_pairs(ps)
    async def restored():
        while stats(pid)[2]>idle+2:
            await asyncio.sleep(.05)
    await asyncio.wait_for(restored(),10)
    print(json.dumps({"test":"connection_churn","pairs":512,"initial_fds":idle,"final_fds":stats(pid)[2],"result":"pass"}))

async def drain_half_close(candidate):
    # WS->framed TCP makes the admitted payload boundary observable.
    # After the first byte of a single frame arrives, the whole message has
    # already been received by HBBR. The TCP leg then stops *sending*, not reading.
    a,b=await pair("wt",small=True)
    data=random.Random(491).randbytes(8*1024*1024)
    try:
        await a.send(data)
        prefix=await asyncio.wait_for(b.reader.readexactly(1),5)
        expected=frame(data)
        assert prefix==expected[:1]
        b.writer.write_eof()
        await asyncio.sleep(.2)
        received=prefix+await asyncio.wait_for(b.reader.read(),25)
        print(json.dumps({"test":"drain_half_close","candidate":candidate,"expected":len(expected),"received":len(received),"exact":received==expected}))
        if candidate:
            assert received==expected
        else:
            assert len(received)<len(expected) and expected.startswith(received),"baseline must reproduce partial frame"
    finally:
        await close_pairs([(a,b)])

async def main():
    base,head=sys.argv[1:]
    for binary in (base,head):
        async with server(binary) as pid:
            for kind in ("tt","tw","ww"):
                await integrity(kind)
            await drain_half_close(binary==head)
            # Both versions already contain the duplex fix from #490.
            await backpressure(True)
            await churn(pid)
    for kind in ("tt","tw","ww"):
        for mode in ("interactive","duplex"):
            for binary in (base,head,head,base,base,head):
                await measure(binary,kind,mode)

asyncio.run(main())
