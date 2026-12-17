#!/usr/bin/env python3
"""Exercise HBBR live IP policy identity over TCP and proxied WebSocket relays."""
import asyncio
import ipaddress
import json
import os
import sys
import time
import traceback

from websockets.exceptions import WebSocketException

from relay_fixture import HOST, PORT, Leg, close_pairs, frame, pair, request, server, stats, wait_fds


async def command(cmd):
    reader, writer = await asyncio.open_connection("127.0.0.1", PORT)
    try:
        writer.write(cmd.encode())
        await writer.drain()
        return (await asyncio.wait_for(reader.read(), 5)).decode().strip()
    finally:
        writer.close()
        try:
            await writer.wait_closed()
        except (ConnectionError, OSError):
            pass


def alternate_ip(value):
    address = ipaddress.ip_address(value)
    return f"::ffff:{address}" if address.version == 4 else address.exploded


async def assert_usage_peer(expected_ip):
    deadline = time.monotonic() + 5
    rows = []
    while time.monotonic() < deadline:
        rows = [line for line in (await command("u")).splitlines() if line.strip()]
        if rows:
            break
        await asyncio.sleep(0.05)
    assert len(rows) == 1, f"expected one active relay, got: {rows!r}"
    endpoint = rows[0].split()[0].rstrip(":")
    peer_ip, _port = endpoint.rsplit(":", 1)
    actual = ipaddress.ip_address(peer_ip)
    expected = ipaddress.ip_address(expected_ip)
    if expected.version == 4:
        assert actual.version == 6 and actual.ipv4_mapped == expected, (
            f"expected mapped peer for {expected}, got {actual}"
        )
    else:
        assert actual == expected, f"expected native IPv6 peer {expected}, got {actual}"


async def sample(label, counts, expected_mibit):
    before = counts[0]
    started = time.monotonic()
    await asyncio.sleep(4)
    rate = (counts[0] - before) * 8 / (time.monotonic() - started) / (2 ** 20)
    print(json.dumps({"sample": label, "mibit_per_second": round(rate, 3), "expected": expected_mibit}), flush=True)
    assert expected_mibit * 0.8 <= rate <= expected_mibit * 1.2, (
        f"{label}: measured {rate:.3f} Mibit/s, expected {expected_mibit}"
    )


async def pump(source, destination, counts, payload):
    while True:
        await source.send(payload)
        received = await destination.recv(len(payload))
        assert received == payload
        counts[0] += len(received)


async def run_blacklist(binary, forwarded_ip=None, policy_ip=None):
    policy_ip = policy_ip or HOST
    alias = alternate_ip(policy_ip)
    kind = "tw" if forwarded_ip else "tt"
    async with server(
        binary,
        SINGLE_BANDWIDTH="8",
        TOTAL_BANDWIDTH="12",
        LIMIT_SPEED="2",
    ) as pid:
        idle_fds = stats(pid)[2]
        peers = [await pair(kind, forwarded_ip=forwarded_ip)]
        counts = [0]
        payload = os.urandom(32768)
        tasks = [
            asyncio.create_task(pump(peers[0][0], peers[0][1], counts, payload)),
            asyncio.create_task(pump(peers[0][1], peers[0][0], counts, payload)),
        ]
        try:
            await asyncio.sleep(2)
            await sample("unlimited", counts, 8)
            await assert_usage_peer(policy_ip)

            await command("ba " + policy_ip)
            assert await command("b " + policy_ip) == "true"
            assert await command("b " + alias) == "true"
            await asyncio.sleep(3)
            await sample("canonical-add", counts, 2)

            await command("br " + alias)
            assert await command("b " + policy_ip) == "false"
            assert await command("b " + alias) == "false"
            await asyncio.sleep(3)
            await sample("alias-remove", counts, 8)

            await command("ba " + alias)
            assert await command("b " + policy_ip) == "true"
            await asyncio.sleep(3)
            await sample("alias-add", counts, 2)

            await command("br " + policy_ip)
            assert await command("b " + alias) == "false"
            await asyncio.sleep(3)
            await sample("canonical-remove", counts, 8)
        finally:
            for task in tasks:
                task.cancel()
            await asyncio.gather(*tasks, return_exceptions=True)
            await close_pairs(peers)
        await wait_fds(pid, idle_fds)


async def expect_tcp_blocked():
    reader, writer = await asyncio.open_connection(HOST, PORT)
    try:
        writer.write(frame(request()))
        try:
            await writer.drain()
        except (ConnectionError, OSError):
            return
        data = await asyncio.wait_for(reader.read(1), 5)
        assert data == b"", f"blocklisted TCP connection remained open: {data!r}"
    finally:
        writer.close()
        try:
            await writer.wait_closed()
        except (ConnectionError, OSError):
            pass


async def expect_ws_blocked(forwarded_ip):
    try:
        leg = await Leg.open("w", forwarded_ip=forwarded_ip)
    except WebSocketException:
        return
    try:
        try:
            await leg.send(request(), True)
            await asyncio.wait_for(leg.recv(1), 5)
        except (WebSocketException, ConnectionError, OSError, asyncio.IncompleteReadError):
            return
        raise AssertionError(f"blocklisted forwarded WebSocket peer was accepted: {forwarded_ip}")
    finally:
        await leg.close()


async def run_blocklist(binary, forwarded_ip=None, policy_ip=None):
    policy_ip = policy_ip or HOST
    alias = alternate_ip(policy_ip)
    kind = "tw" if forwarded_ip else "tt"
    async with server(binary) as pid:
        idle_fds = stats(pid)[2]
        peers = []
        try:
            peers = [await pair(kind, forwarded_ip=forwarded_ip)]
            await assert_usage_peer(policy_ip)

            await command("Ba " + policy_ip)
            assert await command("B " + policy_ip) == "true"
            assert await command("B " + alias) == "true"
            await wait_fds(pid, idle_fds)
            await close_pairs(peers)
            peers = []

            if forwarded_ip:
                await expect_ws_blocked(forwarded_ip)
            else:
                await expect_tcp_blocked()

            await command("Br " + alias)
            assert await command("B " + policy_ip) == "false"
            assert await command("B " + alias) == "false"

            peers = [await pair(kind, forwarded_ip=forwarded_ip)]
            await close_pairs(peers)
            peers = []
            await wait_fds(pid, idle_fds)
        finally:
            if peers:
                await close_pairs(peers)


async def run_mode(binary, mode):
    if mode == "blacklist":
        await run_blacklist(binary)
    elif mode == "blocklist":
        await run_blocklist(binary)
    elif mode == "ws-blacklist":
        forwarded = "::ffff:192.0.2.2"
        await run_blacklist(binary, forwarded_ip=forwarded, policy_ip="192.0.2.2")
    elif mode == "ws-blocklist":
        forwarded = "::ffff:192.0.2.2"
        await run_blocklist(binary, forwarded_ip=forwarded, policy_ip="192.0.2.2")
    else:
        raise ValueError(f"unknown mode: {mode}")


async def main():
    if len(sys.argv) != 3:
        raise SystemExit("usage: relay-ip-identity.py HBBR_BINARY MODE")
    binary, mode = sys.argv[1:]
    failures = []
    for repeat in range(1, 4):
        try:
            await run_mode(binary, mode)
            print(json.dumps({"mode": mode, "host": HOST, "repeat": repeat, "result": "pass"}), flush=True)
        except Exception as exc:
            traceback.print_exc()
            failures.append({"repeat": repeat, "error": repr(exc)})
            break
    print(json.dumps({"mode": mode, "host": HOST, "repeats": 3, "failures": failures}), flush=True)
    if failures:
        raise SystemExit(1)


if __name__ == "__main__":
    asyncio.run(main())
