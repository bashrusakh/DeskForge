"""Compare real HBBR shared-limiter reservations across concurrent teardown.

Four WS->framed TCP pairs each submit one 1 MiB message. The global 4
Mibit/s limiter queues roughly eight seconds of work. A separate native
TCP pair probes the same process before/after teardown. A control keeps
all sessions alive; FIN and RST differ only in receiver teardown.
"""
import struct
from relay_fixture import *

PAIRS=4
SIZE=1024*1024
RATE=4
EXPECTED=PAIRS*SIZE
REPEATS=3

def transport(leg):
    return leg.ws.transport if leg.ws else leg.writer.transport

async def abort_all(ps):
    for p in ps:
        for leg in p:
            transport(leg).abort()
    await asyncio.gather(*(leg.close() for p in ps for leg in p),return_exceptions=True)

async def wait_fds(pid,maximum):
    while stats(pid)[2]>maximum:
        await asyncio.sleep(.02)
    return stats(pid)[2]

async def probe(pair_,i):
    a,b=pair_
    msg=struct.pack("!Q",i)
    start=time.monotonic()
    await a.send(msg)
    assert await asyncio.wait_for(b.recv(len(msg)),20)==msg
    return (time.monotonic()-start)*1000

async def case(binary,mode,rep):
    async with server(binary,TOTAL_BANDWIDTH=str(RATE)) as pid:
        idle=stats(pid)[2]
        healthy=await pair("tt")
        ps=[]
        tasks=[]
        try:
            ps=await establish("wt",PAIRS)
            healthy_fds=idle+2
            assert stats(pid)[2]==healthy_fds+PAIRS*2
            pre=await probe(healthy,0)
            data=[random.Random(491+rep*PAIRS+i).randbytes(SIZE) for i in range(PAIRS)]
            expected=[frame(d) for d in data]
            started=time.monotonic()
            await asyncio.wait_for(asyncio.gather(*(a.send(d) for (a,b),d in zip(ps,data))),1.5)
            await asyncio.sleep(.25)
            # No message has reached any receiver before the intervention.
            # The long subsequent healthy-probe wait and the unclosed control
            # establish global contention; a sender's send() alone is not
            # proof that HBBR reserved the entire message.
            async def no_output(b):
                try:
                    got=await asyncio.wait_for(b.reader.read(1),.05)
                except asyncio.TimeoutError:
                    return
                raise AssertionError(("payload or EOF before intervention",len(got)))
            await asyncio.gather(*(no_output(b) for a,b in ps))
            assert time.monotonic()-started<1.8,"setup crossed first reservation deadline"
            intervention=time.monotonic()
            if mode=="fin":
                for a,b in ps:
                    b.writer.write_eof()
            elif mode=="rst":
                for a,b in ps:
                    b.writer.get_extra_info("socket").setsockopt(socket.SOL_SOCKET,socket.SO_LINGER,struct.pack("ii",1,0))
                    transport(b).abort()
            elif mode!="control":
                raise ValueError(mode)

            async def collect(b,want):
                if mode=="rst":
                    return 0
                if mode=="fin":
                    got=await asyncio.wait_for(b.reader.read(),20)
                    assert want.startswith(got),"corrupted or duplicated payload"
                else:
                    got=await asyncio.wait_for(b.reader.readexactly(len(want)),20)
                    assert got==want
                return len(got)

            async def closed():
                await asyncio.wait_for(wait_fds(pid,healthy_fds),20)
                return (time.monotonic()-intervention)*1000

            if mode=="rst":
                # Establish that the cancelled sessions really are gone before
                # sending the probe whose delay measures residual limiter debt.
                close_ms=await asyncio.wait_for(closed(),2)
            elif mode=="fin":
                closing=asyncio.create_task(closed())
                tasks.append(closing)
                await asyncio.sleep(.1)
            else:
                close_ms=None
                await asyncio.sleep(.1)
            probe_start=time.monotonic()
            reader=asyncio.gather(*(collect(b,want) for (a,b),want in zip(ps,expected)))
            tasks.append(reader)
            first=await probe(healthy,1)
            got=await reader
            if mode=="fin":
                close_ms=await closing
            recovery=[await probe(healthy,i) for i in range(2,12)]
            framed=sum(map(len,expected))
            # The healthy probe must see the queued budget, otherwise the
            # fixture did not establish the intended shared-limiter condition.
            assert 3500<first<12000,("global contention missing or excessive",first)
            assert max(recovery)<500,("limiter did not recover",recovery)
            if mode=="control":
                assert sum(got)==framed
            if mode=="fin":
                # #492 must drain all admitted messages, the baseline must
                # reproduce cancellation. No silent PASS if neither is true.
                if "ad7d4c27" in binary:
                    assert got==list(map(len,expected)),got
                else:
                    assert sum(got)<framed,got
            if mode=="rst":
                assert close_ms is not None and close_ms<2000
            print(json.dumps({"test":"limiter_teardown","binary":binary,"mode":mode,"repeat":rep,"victim_pairs":PAIRS,"expected_payload_bytes":EXPECTED,"expected_framed_bytes":framed,"received_framed_bytes":sum(got),"received_per_pair":got,"baseline_probe_ms":pre,"first_probe_after_intervention_ms":first,"probe_start_after_intervention_ms":(probe_start-intervention)*1000,"fd_cleanup_ms":close_ms,"recovered_probe_max_ms":max(recovery),"recovered_probe_median_ms":sorted(recovery)[len(recovery)//2],"rss_kib":stats(pid)[1]}),flush=True)
        finally:
            for t in tasks:t.cancel()
            await asyncio.gather(*tasks,return_exceptions=True)
            await abort_all(ps+[healthy])
        assert await asyncio.wait_for(wait_fds(pid,idle),15)==idle
        print(json.dumps({"test":"fd_cleanup","binary":binary,"mode":mode,"repeat":rep,"fds":idle}))

async def main():
    failures=[]
    base,head=sys.argv[1:]
    # Alternate versions within each repetition to reduce runner drift.
    for rep in range(REPEATS):
        for mode in ("control","fin","rst"):
            for binary in ((base,head) if rep%2==0 else (head,base)):
                try:await case(binary,mode,rep)
                except Exception as e:
                    import traceback
                    traceback.print_exc()
                    failures.append((binary,mode,rep,repr(e)))
    print(json.dumps({"failures":failures}))
    assert not failures,failures
asyncio.run(main())
