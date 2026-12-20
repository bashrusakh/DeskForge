"""Live HBBR regression coverage for normalized relay IP policy keys."""
import asyncio
import contextlib
import json
import os
import random
import socket
import subprocess
import sys
import tempfile
import time
import uuid

from websockets.asyncio.client import connect
from websockets.exceptions import ConnectionClosed

HOST = os.environ["RELAY_TEST_HOST"]
HOST6 = os.environ["RELAY_TEST_HOST6"]
PORT = 32117
# Audit context of the relay grants the pairing helper pushes: a valid 32-hex
# peer GUID and a numeric subject id.
GRANT_GUID = "0123456789abcdef" * 2
GRANT_SUBJECT = 1


def frame(data):
    n = len(data)
    width = next(i for i in range(1, 5) if n < 1 << (8 * i - 2))
    return ((n << 2) | (width - 1)).to_bytes(width, "little") + data


def relay_request():
    relay_uuid = str(uuid.uuid4())
    inner = bytes([0x12, len(relay_uuid)]) + relay_uuid.encode()
    return relay_uuid, bytes([0x92, 0x01, len(inner)]) + inner


class Peer:
    def __init__(self, reader=None, writer=None, ws=None):
        self.reader, self.writer, self.ws = reader, writer, ws

    async def send(self, data):
        if self.ws is not None:
            await self.ws.send(data)
        else:
            self.writer.write(frame(data))
            await self.writer.drain()

    async def recv(self, size):
        if self.ws is not None:
            data = await self.ws.recv()
        else:
            header = await self.reader.readexactly(1)
            width = (header[0] & 3) + 1
            header += await self.reader.readexactly(width - 1)
            length = int.from_bytes(header, "little") >> 2
            assert length == size, (length, size)
            data = await self.reader.readexactly(length)
        assert isinstance(data, bytes) and len(data) == size, (type(data), len(data), size)
        return data

    async def wait_closed(self):
        if self.ws is not None:
            try:
                await asyncio.wait_for(self.ws.recv(), 5)
            except ConnectionClosed:
                return
            raise AssertionError("WebSocket relay session remained open")
        try:
            data = await asyncio.wait_for(self.reader.read(1), 5)
        except ConnectionError:
            return
        assert data == b"", f"TCP relay session remained open or sent data: {data!r}"

    async def close(self):
        if self.ws is not None:
            with contextlib.suppress(ConnectionClosed):
                await self.ws.close()
        else:
            self.writer.close()
            with contextlib.suppress(ConnectionError):
                await self.writer.wait_closed()


async def open_peer(kind, host, headers=None):
    if kind == "ws":
        family = socket.AF_INET6 if ":" in host else socket.AF_INET
        sock = socket.socket(family, socket.SOCK_STREAM)
        sock.setblocking(False)
        sock.bind((host, 0, 0, 0) if family == socket.AF_INET6 else (host, 0))
        address = (host, PORT + 2, 0, 0) if family == socket.AF_INET6 else (host, PORT + 2)
        await asyncio.get_running_loop().sock_connect(sock, address)
        uri_host = f"[{host}]" if family == socket.AF_INET6 else host
        ws = await connect(
            f"ws://{uri_host}:{PORT + 2}",
            sock=sock,
            proxy=None,
            compression=None,
            additional_headers=headers,
            max_size=None,
            ping_interval=None,
            close_timeout=2,
        )
        return Peer(ws=ws)
    family = socket.AF_INET6 if ":" in host else socket.AF_INET
    sock = socket.socket(family, socket.SOCK_STREAM)
    sock.setblocking(False)
    if family == socket.AF_INET6:
        sock.bind((host, 0, 0, 0))
        address = (host, PORT, 0, 0)
    else:
        sock.bind((host, 0))
        address = (host, PORT)
    await asyncio.get_running_loop().sock_connect(sock, address)
    reader, writer = await asyncio.open_connection(sock=sock)
    return Peer(reader=reader, writer=writer)


async def pair(kind, host, headers=None):
    peers = [await open_peer(kind, host, headers), await open_peer(kind, host, headers)]
    try:
        # This branch admits relay legs only with a live HBBS-issued grant for
        # the requested uuid, so push one through the loopback control port
        # before the two legs arrive.
        relay_uuid, request = relay_request()
        grant = await command(f"relay-grant {relay_uuid} {GRANT_GUID} {GRANT_SUBJECT}")
        assert grant == "OK", grant
        await peers[0].send(request)
        await peers[1].send(request)
        probe = b"ip-policy-pair"
        await peers[0].send(probe)
        assert await asyncio.wait_for(peers[1].recv(len(probe)), 5) == probe
        return peers
    except Exception:
        await asyncio.gather(*(peer.close() for peer in peers), return_exceptions=True)
        raise


async def command(value):
    reader, writer = await asyncio.open_connection("127.0.0.1", PORT)
    try:
        writer.write(value.encode())
        await writer.drain()
        return (await asyncio.wait_for(reader.read(), 3)).decode().strip()
    finally:
        writer.close()
        with contextlib.suppress(ConnectionError):
            await writer.wait_closed()


async def assert_blocklist(kind, host, headers, add_ip, query_ip, remove_ip):
    peers = await pair(kind, host, headers)
    try:
        await command("Ba " + add_ip)
        assert await command("B " + query_ip) == "true"
        await asyncio.gather(*(peer.wait_closed() for peer in peers))

        blocked = await open_peer(kind, host, headers)
        try:
            _, request = relay_request()
            with contextlib.suppress(ConnectionError, OSError, ConnectionClosed):
                await blocked.send(request)
            await blocked.wait_closed()
        finally:
            await blocked.close()

        await command("Br " + remove_ip)
        assert await command("B " + query_ip) == "false"
        healthy = await pair(kind, host, headers)
        await asyncio.gather(*(peer.close() for peer in healthy))
        print(json.dumps({"test": "blocklist", "transport": kind, "host": host, "ip": add_ip}), flush=True)
    finally:
        await asyncio.gather(*(peer.close() for peer in peers), return_exceptions=True)


async def assert_active_blacklist(kind, host, headers, add_ip, query_ip, remove_ip):
    peers = await pair(kind, host, headers)
    transferred = 0
    chunk = random.Random(516).randbytes(32768)

    async def pump():
        nonlocal transferred
        while True:
            await peers[0].send(chunk)
            await peers[1].recv(len(chunk))
            transferred += len(chunk)

    async def sample(label, expected):
        before = transferred
        started = time.monotonic()
        await asyncio.sleep(3)
        rate = (transferred - before) * 8 / (time.monotonic() - started) / 2**20
        assert expected * 0.75 <= rate <= expected * 1.25, (label, rate, expected)
        print(json.dumps({
            "test": "active_blacklist",
            "transport": kind,
            "host": host,
            "phase": label,
            "expected_mibit_s": expected,
            "actual_mibit_s": rate,
        }), flush=True)

    task = asyncio.create_task(pump())
    try:
        await asyncio.sleep(2)
        await sample("unrestricted", 8)
        await command("ba " + add_ip)
        assert await command("b " + query_ip) == "true"
        await asyncio.sleep(2)
        await sample("blacklisted", 2)
        await command("br " + remove_ip)
        assert await command("b " + query_ip) == "false"
        await asyncio.sleep(2)
        await sample("restored", 8)
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        await asyncio.gather(*(peer.close() for peer in peers), return_exceptions=True)

@contextlib.asynccontextmanager
async def server(binary, trusted_proxies=None):
    with tempfile.TemporaryDirectory() as tmp, open(os.path.join(tmp, "log"), "w+") as log:
        # The netns test hosts stand in for the reverse proxy: this branch only
        # honors forwarded client-IP headers from configured trusted proxies.
        env = dict(
            os.environ,
            RUST_LOG="warn",
            SINGLE_BANDWIDTH="8",
            TOTAL_BANDWIDTH="10000",
            LIMIT_SPEED="2",
            RELAY_TRUSTED_PROXIES=f"{HOST},{HOST6}",
            KEY="",
        )
        env.pop("DESKFORGE_NATIVE_STATE_FILE", None)
        if trusted_proxies is None:
            env.pop("TRUSTED_PROXIES", None)
        else:
            env["TRUSTED_PROXIES"] = ",".join(trusted_proxies)
        proc = subprocess.Popen([binary, "-p", str(PORT), "-k", ""], cwd=tmp, env=env, stdout=log, stderr=log)
        try:
            for _ in range(100):
                try:
                    _, writer = await asyncio.open_connection(HOST, PORT)
                    writer.close()
                    await writer.wait_closed()
                    break
                except OSError:
                    await asyncio.sleep(0.05)
            else:
                raise RuntimeError("HBBR relay port did not become ready")
            await asyncio.sleep(0.15)
            yield
            assert proc.poll() is None, "HBBR exited during policy tests"
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
            log.seek(0)
            tail = log.read()[-3000:]
            if tail:
                print("HBBR log:", tail, flush=True)


async def assert_forwarded_ignored(kind, host, headers, forwarded_ip):
    """Without trusted proxies a forwarded header must not change identity."""
    peers = await pair(kind, host, headers)
    try:
        await command("Ba " + forwarded_ip)
        assert await command("B " + forwarded_ip) == "true"
        # Blocking the forwarded address must not close a session whose real
        # peer is unblocked: the header was ignored. Cover the relay's ~1s
        # blocklist enforcement cadence.
        probe = b"forwarded-ignored"
        for _ in range(3):
            await peers[0].send(probe)
            assert await asyncio.wait_for(peers[1].recv(len(probe)), 5) == probe
            await asyncio.sleep(1)
        await command("Br " + forwarded_ip)
        assert await command("B " + forwarded_ip) == "false"
        print(json.dumps({"test": "untrusted_forwarded_ignored", "transport": kind, "host": host}), flush=True)
    finally:
        await asyncio.gather(*(peer.close() for peer in peers), return_exceptions=True)


async def main():
    # No trusted proxies by default: forwarded headers are ignored.
    async with server(sys.argv[1]):
        await assert_forwarded_ignored("ws", HOST6, {"X-Real-IP": "::ffff:" + HOST}, HOST)
    # Forwarded addresses drive policy only for configured proxy peers.
    async with server(sys.argv[1], [HOST, HOST6]):
        await assert_active_blacklist("tcp", HOST, None, HOST, "::ffff:" + HOST, "::ffff:" + HOST)
        await assert_active_blacklist(
            "tcp", HOST6, None, "2001:0DB8:0:0:0:0:0:1", "2001:db8::1", "2001:db8::1"
        )
        # The socket peer is IPv6; policy identity comes from the forwarded mapped IPv4.
        await assert_active_blacklist(
            "ws", HOST6, {"X-Real-IP": "::ffff:" + HOST}, HOST, "::ffff:" + HOST, "::ffff:" + HOST
        )
        await assert_blocklist("tcp", HOST, None, "::ffff:" + HOST, HOST, HOST)
        await assert_blocklist(
            "tcp", HOST6, None, "2001:0DB8:0:0:0:0:0:1", "2001:db8::1", "2001:db8::1"
        )
        # The socket peer is not blocked; the forwarded client address is.
        await assert_blocklist(
            "ws", HOST6, {"X-Real-IP": "::ffff:" + HOST}, HOST, "::ffff:" + HOST, "::ffff:" + HOST
        )
        await assert_blocklist(
            "ws",
            HOST,
            {"X-Forwarded-For": "2001:0DB8:0:0:0:0:0:2"},
            "2001:db8::2",
            "2001:db8::2",
            "2001:0DB8:0:0:0:0:0:2",
        )


if __name__ == "__main__":
    asyncio.run(main())
