#!/usr/bin/env python3
"""Regenerate the browser protobuf TypeScript from ./protos.

Single source of truth: protos/message.proto + protos/rendezvous.proto
(see protos/PROVENANCE.md). Generation runs Buf with the locally
installed ts-proto 2.25.6 plugin (protoc-gen-ts_proto), then writes the
result to the browser core source directory.

Fails non-zero when Buf or the plugin is missing or generation fails.
Run after installing
dependencies in this directory (`bun install --frozen-lockfile --ignore-scripts`):
the install script validates the Buf binary and can fall back to an npm download,
but the lockfile's optional platform package provides it, so no fallback is needed.

    python3 ts_proto.py
"""

import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
PROTOS_DIR = SCRIPT_DIR / "protos"
BIN_DIR = SCRIPT_DIR / "node_modules" / ".bin"
BUF = SCRIPT_DIR / "node_modules" / "@bufbuild" / "buf" / "bin" / "buf"
PLUGIN = SCRIPT_DIR / "node_modules" / "ts-proto" / "protoc-gen-ts_proto"
STAGING_DIR = SCRIPT_DIR / ".proto-gen-out"
GENERATED = ["message.ts", "rendezvous.ts"]
TARGET_DIR = SCRIPT_DIR / "src"


def main():
    if not BUF.exists():
        sys.exit(f"error: buf not found at {BUF}; run bun install --frozen-lockfile --ignore-scripts in {SCRIPT_DIR}")
    if not PLUGIN.exists():
        sys.exit(f"error: ts-proto plugin not found at {PLUGIN}; run bun install --frozen-lockfile --ignore-scripts in {SCRIPT_DIR}")
    for name in GENERATED:
        if not (PROTOS_DIR / f"{name[:-3]}.proto").exists():
            sys.exit(f"error: vendored proto missing for {name}")
    if not TARGET_DIR.is_dir():
        sys.exit(f"error: target directory missing: {TARGET_DIR}")

    bun = shutil.which("bun")
    if not bun:
        sys.exit("error: bun not found on PATH; install Bun from https://bun.sh")
    expected = json.loads((SCRIPT_DIR / "node_modules" / "@bufbuild" / "buf" / "package.json").read_text(encoding="utf-8"))["version"]
    actual = subprocess.run([bun, str(BUF), "--version"], capture_output=True, text=True, check=True).stdout.strip()
    if actual != expected:
        sys.exit(f"error: buf version mismatch: package.json has {expected}, {BUF} reports {actual}")

    if STAGING_DIR.exists():
        shutil.rmtree(STAGING_DIR)
    env = dict(os.environ)
    env["PATH"] = str(BIN_DIR) + os.pathsep + env.get("PATH", "")
    try:
        subprocess.run([bun, str(BUF), "generate"], cwd=PROTOS_DIR, env=env, check=True)
    except (OSError, subprocess.CalledProcessError) as e:
        shutil.rmtree(STAGING_DIR, ignore_errors=True)
        sys.exit(f"error: buf generate failed: {e}")

    try:
        staged = []
        for name in GENERATED:
            src = STAGING_DIR / name
            if not src.is_file():
                sys.exit(f"error: generation did not produce {name}")
            text = src.read_text(encoding="utf-8")
            if "protobufjs" in text or 'from "long"' in text or "from 'long'" in text:
                sys.exit(f"error: {name} still references protobufjs/long; refusing to publish")
            if "@bufbuild/protobuf/wire" not in text:
                sys.exit(f"error: {name} does not import @bufbuild/protobuf/wire; refusing to publish")
            staged.append(src)
        # Validate every output before replacing any existing generated file.
        for src in staged:
            shutil.copyfile(src, TARGET_DIR / src.name)
    finally:
        shutil.rmtree(STAGING_DIR, ignore_errors=True)

    print("protobuf TypeScript regenerated in the browser core")


if __name__ == "__main__":
    main()
