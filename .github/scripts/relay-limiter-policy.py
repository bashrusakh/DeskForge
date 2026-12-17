"""Policy and sustained cancellation checks against exact HBBR release binaries."""
import struct
import ipaddress
from relay_fixture import *

async def command(cmd):
    r,w=await asyncio.open_connection("127.0.0.1",PORT)
    try:
        w.write(cmd.encode())
        await w.drain()
        return (await asyncio.wait_for(r.read(),3)).decode().strip()
    finally:
        w.close()
        await w.wait_closed()

async def policy(binary,mode):
    env=dict(SINGLE_BANDWIDTH="8",TOTAL_BANDWIDTH="12",LIMIT_SPEED="2")
    if mode=="downgrade":
        env.update(DOWNGRADE_THRESHOLD="0.25",DOWNGRADE_START_CHECK="5")
    async with server(binary,**env) as pid:
        n=2 if mode=="dynamic" else 1
        idle=stats(pid)[2]
        ps=await establish("tt",n)
        counts=[0]*n
        chunk=random.Random(501).randbytes(32768)
        async def pump(i,src,dst):
            while True:
                await src.send(chunk)
                assert await dst.recv(len(chunk))==chunk
                counts[i]+=len(chunk)
        tasks=[asyncio.create_task(pump(i,src,dst)) for i,(a,b) in enumerate(ps) for src,dst in ((a,b),(b,a))]
        async def sample(label,expected,duration=4):
            t=time.monotonic()
            before=counts.copy()
            await asyncio.sleep(duration)
            rates=[(x-y)*8/(time.monotonic()-t)/2**20 for x,y in zip(counts,before)]
            assert all(x>0 for x in rates),rates
            assert expected*.80<=sum(rates)<=expected*1.20,(label,rates,expected)
            print(json.dumps({"test":"policy","binary":binary,"mode":mode,"phase":label,"expected_mibit_s":expected,"actual_mibit_s":sum(rates),"per_pair":rates}),flush=True)
        try:
            if mode=="dynamic":
                await asyncio.sleep(2)
                await sample("initial",12)
                await command("tb 4")
                assert await command("tb")=="4Mb/s"
                await asyncio.sleep(2)
                await sample("reduced",4)
                await command("tb 16")
                assert await command("tb")=="16Mb/s"
                await asyncio.sleep(2)
                await sample("increased",16)
            elif mode=="blacklist":
                await asyncio.sleep(2)
                await sample("initial",8)
                # Usage keys expose the actual address selected by HBBR for
                # this session. Do not silently substitute the fixture's IPv4.
                usage=await command("u")
                rows=usage.splitlines()
                assert len(rows)==1,usage
                ip,port=rows[0].split()[0].rstrip(":").rsplit(":",1)
                actual=ipaddress.ip_address(ip)
                assert isinstance(actual,ipaddress.IPv6Address) and actual.ipv4_mapped==ipaddress.ip_address(HOST),usage
                assert int(port) in {leg.writer.get_extra_info("sockname")[1] for leg in ps[0]},usage
                print(json.dumps({"test":"blacklist_identity","binary":binary,"configured":HOST,"session_ip":ip,"usage":usage}),flush=True)
                await command("ba "+HOST)
                assert await command("b "+HOST)=="true"
                await asyncio.sleep(3)
                # Reproduce #516 explicitly on both pinned binaries; this is
                # NOT a passing canonical IPv4 enforcement test.
                await sample("canonical_ipv4_known_failure_516",8)
                await command("br "+HOST)
                assert await command("b "+HOST)=="false"
                await command("ba "+ip)
                assert await command("b "+ip)=="true"
                await asyncio.sleep(3)
                await sample("mapped_address_enforced",2)
                await command("br "+ip)
                assert await command("b "+ip)=="false"
                await asyncio.sleep(3)
                await sample("restored",8)
            else:
                await sample("initial",8,3)
                await asyncio.sleep(5)
                await sample("downgraded",2)
        finally:
            for t in tasks:t.cancel()
            await asyncio.gather(*tasks,return_exceptions=True)
            await close_pairs(ps)
        await wait_fds(pid,idle)

async def wait_fds(pid,target):
    async def poll():
        while stats(pid)[2]>target:
            await asyncio.sleep(.02)
        assert stats(pid)[2]==target
    await asyncio.wait_for(poll(),15)

async def probe(pair_,label):
    msg=label.encode()
    t=time.monotonic()
    await pair_[0].send(msg)
    assert await asyncio.wait_for(pair_[1].recv(len(msg)),40)==msg
    return (time.monotonic()-t)*1000

async def churn(binary,rep):
    async with server(binary,TOTAL_BANDWIDTH="4") as pid:
        idle=stats(pid)[2]
        healthy=await pair("tt")
        victims=await establish("wt",6)
        assert stats(pid)[2]==idle+14
        outstanding=None
        data=random.Random(501+rep).randbytes(1024*1024)
        cleanup=[]
        try:
            pre=await probe(healthy,"before")
            start=time.monotonic()
            for wave in range(3):
                group=victims[wave*2:wave*2+2]
                await asyncio.wait_for(asyncio.gather(*(a.send(data) for a,b in group)),1.5)
                await asyncio.sleep(.2)
                async def no_output(b):
                    try:
                        got=await asyncio.wait_for(b.reader.read(1),.05)
                    except asyncio.TimeoutError:
                        return
                    raise AssertionError(("victim delivered data before RST",len(got)))
                await asyncio.gather(*(no_output(b) for a,b in group))
                t=time.monotonic()
                for a,b in group:
                    b.writer.get_extra_info("socket").setsockopt(socket.SOL_SOCKET,socket.SO_LINGER,struct.pack("ii",1,0))
                    b.writer.transport.abort()
                await wait_fds(pid,idle+2+2*(6-2*(wave+1)))
                cleanup.append((time.monotonic()-t)*1000)
                if wave==0:
                    outstanding=asyncio.create_task(probe(healthy,"already waiting"))
            assert time.monotonic()-start<3.5,"churn setup too slow"
            # The other direction uses the same healthy session and global limiter.
            arriving=asyncio.create_task(probe((healthy[1],healthy[0]),"newly arriving"))
            first,second=await asyncio.gather(outstanding,arriving)
            recovered=await probe(healthy,"recovered")
            assert first>1000 and second>5000,(first,second)
            assert recovered<500,recovered
            print(json.dumps({"test":"abort_churn","binary":binary,"repeat":rep,"victims":6,"submitted_bytes":6*len(data),"pre_ms":pre,"already_waiting_ms":first,"new_arrival_ms":second,"recovered_ms":recovered,"fd_cleanup_ms":cleanup,"rss_kib":stats(pid)[1]}),flush=True)
        finally:
            if outstanding is not None and not outstanding.done():
                outstanding.cancel()
                await asyncio.gather(outstanding,return_exceptions=True)
            for a,b in victims+[healthy]:
                for leg in (a,b):
                    (leg.ws.transport if leg.ws else leg.writer.transport).abort()
            await asyncio.gather(*(leg.close() for p in victims+[healthy] for leg in p),return_exceptions=True)
        await wait_fds(pid,idle)

async def main():
    base,head=sys.argv[1:]
    failures=[]
    for rep in range(3):
        for binary in ((base,head) if rep%2==0 else (head,base)):
            for mode in ("blacklist",):
                try:
                    if mode=="churn":await churn(binary,rep)
                    else:await policy(binary,mode)
                except Exception as e:
                    import traceback
                    traceback.print_exc()
                    failures.append((binary,mode,rep,repr(e)))
    print(json.dumps({"failures":failures}))
    assert not failures,failures
if __name__=="__main__":
    asyncio.run(main())
