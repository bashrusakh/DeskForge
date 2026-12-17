#!/usr/bin/env python3
"""Compare release HBBR binaries differing only in the WS read target (Linux)."""

import argparse
import json
import ipaddress
import os
from pathlib import Path
import random
import shutil
import socket
import subprocess
import tempfile
import time

SIZES = (4, 8, 16, 32, 64, 128)
BASELINE = "read_buffer_size(64 * 1024)"


def run(args, cwd, **kwargs):
    return subprocess.run(args, cwd=cwd, check=True, text=True, **kwargs)


def local_relay_host():
    # A connection to an address owned by this host stays local, but HBBR
    # recognizes only literal loopback source addresses as the management plane.
    interfaces = json.loads(run(
        ["ip", "-j", "-4", "address", "show", "scope", "global"],
        Path.cwd(), stdout=subprocess.PIPE,
    ).stdout)
    for interface in interfaces:
        if "UP" not in interface.get("flags", []):
            continue
        for address in interface.get("addr_info", []):
            host = address["local"]
            if not ipaddress.ip_address(host).is_loopback:
                return host
    raise RuntimeError("benchmark requires a local non-loopback IPv4 address")


def free_port():
    for _ in range(100):
        with socket.socket() as first, socket.socket() as second:
            first.bind(("127.0.0.1", 0))
            port = first.getsockname()[1]
            if port > 65533:
                continue
            try:
                second.bind(("127.0.0.1", port + 2))
            except OSError:
                continue
            return port
    raise RuntimeError("no adjacent relay ports available")


def wait_ready(server, host, port):
    deadline = time.monotonic() + 10
    for target in (port, port + 2):
        while True:
            if server.poll() is not None:
                raise RuntimeError("HBBR exited during startup")
            try:
                with socket.create_connection((host, target), timeout=0.2):
                    break
            except OSError:
                if time.monotonic() >= deadline:
                    raise RuntimeError("HBBR listeners did not become ready")
                time.sleep(0.05)


def build_variants(worktree, scratch, sizes):
    server = worktree / "server"
    source = server / "src/relay_server.rs"
    original = source.read_text()
    if original.count(BASELINE) != 1:
        raise RuntimeError("baseline changed; re-audit the HBBR config before running")
    target = scratch / "target"
    env = dict(os.environ, CARGO_TARGET_DIR=str(target))
    binaries = {}
    try:
        for size in sizes:
            source.write_text(original.replace(BASELINE, f"read_buffer_size({size} * 1024)"))
            run(["cargo", "build", "--release", "--locked", "--bin", "hbbr"], server, env=env)
            binary = scratch / f"hbbr-{size}"
            shutil.copy2(target / "release/hbbr", binary)
            binaries[size] = binary
    finally:
        source.write_text(original)
    # Compile the same stock client once; never change client settings between variants.
    result = run(
        ["cargo", "test", "--release", "--locked", "--test", "relay_ws_benchmark",
         "--no-run", "--message-format=json"],
        server, env=env, stdout=subprocess.PIPE,
    )
    executables = [
        item["executable"]
        for item in map(json.loads, result.stdout.splitlines())
        if item.get("reason") == "compiler-artifact"
        and item.get("target", {}).get("name") == "relay_ws_benchmark"
        and item.get("executable")
    ]
    if len(executables) != 1:
        raise RuntimeError("expected exactly one benchmark client executable")
    return binaries, Path(executables[0])


def read_syscall_summary(path):
    # With -D the tracee is our child; strace writes its summary just after
    # the tracee exits. Wait for the complete totals row, not a partial file.
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        if path.exists():
            summary = path.read_text()
            rows = {}
            for line in summary.splitlines():
                fields = line.split()
                if len(fields) in (2, 3) and fields[0].isdigit():
                    if fields[-1] == "total":
                        if not rows or int(fields[0]) != sum(row["calls"] for row in rows.values()):
                            raise RuntimeError(f"incomplete strace summary:\n{summary}")
                        return rows
                    rows[fields[-1]] = {
                        "calls": int(fields[0]),
                        "errors": int(fields[1]) if len(fields) == 3 else 0,
                    }
        time.sleep(0.05)
    raise RuntimeError("strace did not produce a complete syscall summary")


def measure(binary, client, topology, workload, scratch, host, syscall_profile=False):
    port = free_port()
    with tempfile.TemporaryDirectory(dir=scratch) as directory:
        cwd = Path(directory)
        # Use the verified HBBR defaults for the shaped workload only.
        # All other cases keep the same elevated rate as the initial experiment.
        single, total = (32, 1024) if workload == "bulk_default_rate" else (100000, 100000)
        env = dict(os.environ, RUST_LOG="info", SINGLE_BANDWIDTH=str(single),
                   TOTAL_BANDWIDTH=str(total), MAX_RELAY_CONNECTIONS="4096")
        with (cwd / "server.log").open("w+") as log:
            command = [str(binary), "--port", str(port), "--key", ""]
            trace_path = cwd / "syscalls.txt"
            if syscall_profile:
                command = [
                    "strace", "-D", "-f", "-c",
                    "--summary-columns=calls,errors,name",
                    "-e", "trace=read,readv,recvfrom,recvmsg,recvmmsg,write,writev,"
                          "sendto,sendmsg,sendmmsg,epoll_wait,epoll_pwait,epoll_pwait2,futex",
                    "-o", str(trace_path), *command,
                ]
            server = subprocess.Popen(
                command,
                cwd=cwd, env=env, stdout=log, stderr=subprocess.STDOUT,
            )
            succeeded = False
            try:
                wait_ready(server, host, port)
                client_env = dict(
                    os.environ, DF_BENCH_HOST=host, DF_BENCH_PORT=str(port),
                    DF_BENCH_PID=str(server.pid),
                    DF_BENCH_TOPOLOGY=topology, DF_BENCH_WORKLOAD=workload,
                )
                result = run(
                    [str(client), "--ignored", "--exact", "measure_relay", "--nocapture"],
                    cwd, env=client_env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                    timeout=120,
                )
                lines = [line.split("BENCH_RESULT ", 1)[1]
                         for line in result.stdout.splitlines() if "BENCH_RESULT " in line]
                if len(lines) != 1:
                    raise RuntimeError(f"missing/duplicate measurement:\n{result.stdout}")
                metrics = json.loads(lines[0])
                metrics.update(single_mibits_s=single, total_mibits_s=total)
                succeeded = True
            except subprocess.CalledProcessError as error:
                print(error.stdout, flush=True)
                raise
            finally:
                server.terminate()
                try:
                    server.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    server.kill()
                    server.wait()
                log.seek(0)
                output = log.read()
                if output and not succeeded:
                    print(output, flush=True)
            if syscall_profile:
                # Trace includes setup/teardown; timing under ptrace is not
                # performance evidence and must not be mixed with plain runs.
                metrics = {
                    "pairs": metrics["pairs"],
                    "payload_bytes": metrics["payload_bytes"],
                    "syscalls": read_syscall_summary(trace_path),
                    "single_mibits_s": single,
                    "total_mibits_s": total,
                }
            return metrics


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repetitions", type=int, default=10)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--sizes", type=int, nargs="+", default=SIZES)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--syscall-profile", action="store_true",
                       help="trace server syscalls separately from performance measurements")
    modes.add_argument("--bulk-confirmation", action="store_true",
                        help="repeat only extended bulk and default-rate bulk workloads")
    args = parser.parse_args()
    if (args.repetitions < 1 or 64 not in args.sizes or len(set(args.sizes)) != len(args.sizes)
            or not set(args.sizes).issubset(SIZES)):
        parser.error("use distinct supported sizes including 64 KiB and at least one repetition")
    repo = Path(__file__).resolve().parents[1]
    head = run(["git", "rev-parse", "HEAD"], repo, stdout=subprocess.PIPE).stdout.strip()
    args.output = args.output.resolve()
    args.output.parent.mkdir(parents=True, exist_ok=True)
    rng = random.Random(497)
    host = local_relay_host()
    with tempfile.TemporaryDirectory(prefix="deskforge-ws-bench-") as directory:
        scratch = Path(directory)
        worktree = scratch / "worktree"
        run(["git", "worktree", "add", "--detach", str(worktree), head], repo)
        try:
            binaries, client = build_variants(worktree, scratch, args.sizes)
            with args.output.open("x") as output:
                def record(value):
                    line = json.dumps(value, sort_keys=True)
                    print(line, flush=True)
                    output.write(line + "\n")
                    output.flush()

                record({
                    "kind": "metadata", "head": head, "uname": list(os.uname()),
                    "cpu_count": os.cpu_count(), "clock_ticks": os.sysconf("SC_CLK_TCK"),
                    "cpu_model": next((line for line in Path("/proc/cpuinfo").read_text().splitlines()
                                       if line.startswith("model name")), None),
                    "sizes_kib": args.sizes, "repetitions": args.repetitions,
                    "bulk_confirmation": args.bulk_confirmation, "write_kib": 64,
                    "syscall_profile": args.syscall_profile,
                    "address_mode": "local non-loopback IPv4",
                    "latency": {"interactive": "RTT", "slow": "reverse one-way",
                                "slow_ws_to_tcp": "reverse one-way"},
                })
                for repetition in range(args.repetitions):
                    if args.syscall_profile:
                        cases = [(t, w) for t in ("ws", "mixed")
                                 for w in ("interactive", "bulk")]
                    elif args.bulk_confirmation:
                        cases = [(t, w) for t in ("ws", "mixed")
                                 for w in ("bulk_long", "bulk_default_rate")]
                    else:
                        cases = [(t, w) for t in ("ws", "mixed")
                                 for w in ("interactive", "bulk", "idle", "slow")]
                        cases.append(("mixed", "slow_ws_to_tcp"))
                    rng.shuffle(cases)
                    for topology, workload in cases:
                        order = list(args.sizes)
                        rng.shuffle(order)
                        for size in order:
                            print(f"CASE repetition={repetition + 1} topology={topology} "
                                  f"workload={workload} read_kib={size}", flush=True)
                            metrics = measure(
                                binaries[size], client, topology, workload, scratch, host,
                                syscall_profile=args.syscall_profile,
                            )
                            metrics.update(kind="sample", repetition=repetition + 1,
                                           topology=topology, workload=workload, read_kib=size)
                            record(metrics)
        finally:
            run(["git", "worktree", "remove", "--force", str(worktree)], repo)


if __name__ == "__main__":
    main()
