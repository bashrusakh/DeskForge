"""Black-box saturation checks against two pinned HBBR release binaries."""
import struct
from relay_fixture import *

CHUNK=65536
COUNT=256

def transport(leg):
    return leg.ws.transport if leg.ws else leg.writer.transport

def pause(leg):
    if not leg.ws:
        transport(leg).pause_reading()

def resume(leg):
    if not leg.ws:
        transport(leg).resume_reading()

def payload(seed,i):
    return struct.pack("!II",seed,i)+bytes([seed%251])*(CHUNK-8)

async def send_all(leg,seed,n=COUNT):
    transport(leg).set_write_buffer_limits(high=65536,low=16384)
    for i in range(n):
        await leg.send(payload(seed,i))

async def recv_all(leg,seed,n=COUNT,first=0):
    for i in range(first,first+n):
        assert await leg.recv(CHUNK)==payload(seed,i),(seed,i)

async def blocked(leg,task):
    # A finite producer must remain pending at its transport high watermark.
    # This proves actual write-side backpressure, not just a paused coroutine.
    async def check():
        while not task.done():
            if transport(leg).get_write_buffer_size()>=65536:
                await asyncio.sleep(.2)
                if not task.done() and transport(leg).get_write_buffer_size()>=65536:
                    return transport(leg).get_write_buffer_size()
            await asyncio.sleep(.01)
        # Preserve the actual transport error if the producer failed rather
        # than mistaking it for successful completion without saturation.
        task.result()
        raise AssertionError("producer completed before reaching sustained backpressure")
    return await asyncio.wait_for(check(),12)

async def fds_restored(pid,idle):
    async def check():
        while stats(pid)[2]>idle:
            await asyncio.sleep(.05)
    await asyncio.wait_for(check(),15)
    return stats(pid)[2]

async def dispose(ps,tasks):
    for t in tasks:t.cancel()
    await asyncio.gather(*tasks,return_exceptions=True)
    for p in ps:
        for leg in p:
            transport(leg).abort()
    await asyncio.gather(*(leg.close() for p in ps for leg in p),return_exceptions=True)

async def duplex_recovery(kind,pid):
    idle=stats(pid)[2]
    a,b=await pair(kind,small=True,both=True)
    # WSS adds two proxy-side TCP legs and TLS buffering per pair. The
    # 16 MiB workload was insufficient to reliably saturate that path.
    count=1024 if "s" in kind else COUNT
    tasks=[]
    try:
        pause(a);pause(b)
        left=asyncio.create_task(send_all(a,1,count))
        right=asyncio.create_task(send_all(b,2,count))
        tasks.extend([left,right])
        high=await asyncio.gather(blocked(a,left),blocked(b,right))
        # Resume only B's reads. A->B must finish while B->A stays blocked.
        resume(b)
        await asyncio.wait_for(asyncio.gather(left,recv_all(b,1,count)),20)
        assert not right.done(),"reverse producer was not still blocked"
        # Resume A and demand every byte in the original order.
        resume(a)
        await asyncio.wait_for(asyncio.gather(right,recv_all(a,2,count)),20)
        # Repeated asymmetric saturation, with the opposite leg blocked.
        for src,dst,seed in [(a,b,3),(b,a,4)]:
            pause(dst)
            flood=asyncio.create_task(send_all(src,seed,count))
            tasks.append(flood)
            await blocked(src,flood)
            msg=b"reverse-control"
            await dst.send(msg)
            assert await asyncio.wait_for(src.recv(len(msg)),2)==msg
            resume(dst)
            await asyncio.wait_for(asyncio.gather(flood,recv_all(dst,seed,count)),20)
        print(json.dumps({"test":"duplex_recovery","transport":kind,"initial_write_buffers":high,"bytes_verified":4*CHUNK*count,"alternating_directions":2,"result":"pass"}))
    finally:
        await dispose([(a,b)],tasks)
    assert await fds_restored(pid,idle)==idle

async def slow_receiver(pid):
    # One admitted 12 MiB WS frame becomes one framed TCP write. The
    # receiver consumes 128 KiB every 0.5 s, so delivery exceeds 30 s
    # while making continuous progress. A pre-existing TCP send buffer
    # may finish accepting before the receiver finishes, so record the
    # kernel Send-Q and distinguish that from an end-to-end delay.
    idle=stats(pid)[2]
    a,b=await pair("wt",small=True)
    data=random.Random(492).randbytes(12*1024*1024)
    expected=frame(data)
    await a.send(data)
    start=time.monotonic()
    received=bytearray()
    positive_sendq_after_30=False
    dest_port=b.writer.get_extra_info("sockname")[1]
    try:
        while len(received)<len(expected):
            received.extend(await asyncio.wait_for(b.reader.readexactly(min(131072,len(expected)-len(received))),5))
            await asyncio.sleep(.5)
            if time.monotonic()-start>30:
                rows=subprocess.check_output(["ss","-Htn","state","established",f"( sport = :{PORT} and dport = :{dest_port} )"],text=True).splitlines()
                positive_sendq_after_30 |= any(len(row.split())>=2 and int(row.split()[1])>0 for row in rows)
        assert received==expected
        elapsed=time.monotonic()-start
        assert elapsed>30
        print(json.dumps({"test":"slow_receiver","elapsed_s":elapsed,"bytes_verified":len(received),"kernel_sendq_nonempty_after_30s":positive_sendq_after_30,"result":"pass"}))
    finally:
        await dispose([(a,b)],[])
    assert await fds_restored(pid,idle)==idle

async def websocket_control(pid,closing):
    idle=stats(pid)[2]
    a,b=await pair("tw",small=True)
    tasks=[]
    try:
        flood=asyncio.create_task(send_all(a,5))
        tasks.append(flood)
        await blocked(a,flood)
        if closing:
            # Close can truncate application traffic; RFC6455 does not
            # require delivery of queued data after Close. Verify the
            # close response itself, not just transport disappearance.
            closer=asyncio.create_task(b.ws.close(code=1000))
            tasks.append(closer)
            await asyncio.sleep(.1)
            async def drain():
                from websockets.exceptions import ConnectionClosed
                try:
                    while True:await b.ws.recv()
                except ConnectionClosed:
                    pass
            await asyncio.wait_for(asyncio.gather(closer,drain()),10)
            assert b.ws.close_code==1000,b.ws.close_code
            print(json.dumps({"test":"ws_close_under_pressure","close_code":b.ws.close_code,"result":"pass"}))
        else:
            pong=await b.ws.ping(b"relay-pressure")
            # A Pong shares the congested output. Permit it to wait until
            # the receiver drains; don't require control-frame priority.
            await asyncio.wait_for(asyncio.gather(flood,recv_all(b,5),pong),25)
            print(json.dumps({"test":"ws_ping_under_pressure","bytes_verified":COUNT*CHUNK,"result":"pass"}))
    finally:
        await dispose([(a,b)],tasks)
    assert await fds_restored(pid,idle)==idle

async def reset_under_pressure(pid):
    idle=stats(pid)[2]
    a,b=await pair("tt",small=True,both=True)
    tasks=[]
    try:
        pause(a);pause(b)
        tasks=[asyncio.create_task(send_all(a,6)),asyncio.create_task(send_all(b,7))]
        await asyncio.gather(blocked(a,tasks[0]),blocked(b,tasks[1]))
        transport(b).get_extra_info("socket").setsockopt(socket.SOL_SOCKET,socket.SO_LINGER,struct.pack("ii",1,0))
        transport(b).abort()
        resume(a)
        async def drain_to_end():
            try:
                while await a.reader.read(65536):pass
            except ConnectionError:pass
        await asyncio.wait_for(drain_to_end(),10)
        print(json.dumps({"test":"tcp_rst_under_duplex_pressure","result":"pass"}))
    finally:
        await dispose([(a,b)],tasks)
    assert await fds_restored(pid,idle)==idle

async def session_isolation(pid):
    idle=stats(pid)[2]
    baseline=stats(pid)[1]
    pairs=[]
    tasks=[]
    peak=baseline
    try:
        for k in ("tt","tw","wt","ww")*4:
            pairs.append(await pair(k,small=True,both=True))
        for i,(a,b) in enumerate(pairs):
            pause(a);pause(b)
            tasks.extend([asyncio.create_task(send_all(a,20+i*2)),asyncio.create_task(send_all(b,21+i*2))])
        await asyncio.gather(*(blocked(leg,task) for p,t in zip(pairs,range(0,len(tasks),2)) for leg,task in zip(p,tasks[t:t+2])))
        samples=[]
        healthy=await pair("tt")
        try:
            for i in range(10):
                assert all(not t.done() for t in tasks)
                peak=max(peak,stats(pid)[1])
                msg=struct.pack("!Q",i)
                start=time.monotonic()
                await healthy[0].send(msg)
                assert await asyncio.wait_for(healthy[1].recv(len(msg)),2)==msg
                samples.append((time.monotonic()-start)*1000)
                await asyncio.sleep(.2)
        finally:
            await close_pairs([healthy])
        for a,b in pairs:resume(a);resume(b)
        await asyncio.wait_for(asyncio.gather(*tasks,*(recv_all(leg,seed) for i,(a,b) in enumerate(pairs) for leg,seed in [(b,20+i*2),(a,21+i*2)])),30)
        print(json.dumps({"test":"saturated_session_isolation","pairs":len(pairs),"bytes_verified":len(pairs)*2*COUNT*CHUNK,"healthy_max_ms":max(samples),"initial_rss_kib":baseline,"blocked_rss_kib":peak,"result":"pass"}))
    finally:
        await dispose(pairs,tasks)
    print(json.dumps({"test":"saturation_cleanup","initial_fds":idle,"final_fds":await fds_restored(pid,idle),"final_rss_kib":stats(pid)[1]}))

async def main():
    failures=[]
    for binary in sys.argv[1:]:
        print("revision",binary,flush=True)
        cases=[(f"duplex_{k}",lambda pid,k=k:duplex_recovery(k,pid)) for k in ("tt","tw","wt","ww")]
        cases += [("slow_receiver",slow_receiver),("ws_ping",lambda pid:websocket_control(pid,False)),("ws_close",lambda pid:websocket_control(pid,True)),("rst",reset_under_pressure),("isolation",session_isolation)]
        # Fresh real process for each case; continue on independent failures.
        for name,run in cases:
            try:
                async with server(binary) as pid:
                    await run(pid)
            except Exception as e:
                import traceback
                traceback.print_exc()
                failures.append((binary,name,repr(e)))
                print(json.dumps({"test":name,"result":"fail","error":repr(e)}))
        for n in (1,2):
            try:await throttle(binary,n)
            except Exception as e:
                failures.append((binary,"shared_bandwidth",repr(e)))
                print(repr(e))
    print(json.dumps({"failures":failures}))
    assert not failures,failures
if __name__ == "__main__":
    asyncio.run(main())
