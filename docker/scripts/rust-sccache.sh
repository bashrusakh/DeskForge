#!/bin/sh
# Optional compiler-result cache for cargo-chef's dependency layer only.
# Local disk backend, bounded independently for each native architecture.
set -eu

arch=$1
enabled=$2
shift 2
if [ "$enabled" != true ]; then
    exec "$@"
fi

version=0.21.0
case "$arch" in
    amd64) machine=x86_64; checksum=178e37c0b0d48f8f95f72b6ea9e1f2c1327be93822dc98de36d25c851dc65c80 ;;
    arm64) machine=aarch64; checksum=3665b29aa28a6bf40eb13cbc559a0597822d3cf6c868015de1dacd8372266918 ;;
    *) exec "$@" ;;
esac

if ! tmp=$(mktemp -d); then
    exec "$@"
fi
trap 'rm -rf "$tmp"' EXIT
asset="sccache-v${version}-${machine}-unknown-linux-musl"
bin="$tmp/$asset/sccache"
# A missing release, network error or failed checksum must not break CI.
if ! (
    cd "$tmp" &&
    curl --proto '=https' --proto-redir '=https' --connect-timeout 5 --max-time 60 -fsSL \
        "https://github.com/mozilla/sccache/releases/download/v$version/$asset.tar.gz" -o "$asset.tar.gz" &&
    printf '%s  %s\n' "$checksum" "$asset.tar.gz" | sha256sum -c - &&
    tar -xzf "$asset.tar.gz" "$asset/sccache" &&
    test -x "$bin"
); then
    echo "sccache: installation unavailable; compiling normally" >&2
    "$@"
    exit
fi

# Cache data lives only in the BuildKit mount; the binary is temporary.
export SCCACHE_DIR=/var/cache/sccache
export SCCACHE_CACHE_SIZE=1G
export SCCACHE_IGNORE_SERVER_IO_ERROR=1
if "$bin" --start-server; then
    status=0
    RUSTC_WRAPPER="$bin" CARGO_INCREMENTAL=0 "$@" || status=$?
    "$bin" --show-stats || true
    "$bin" --stop-server || true
    if [ "$status" -eq 0 ]; then
        exit 0
    fi
    # Retry once without the wrapper, using a clean target directory. A real
    # Cargo/compiler failure still fails the build with its normal exit code.
    echo "sccache: cached build failed; retrying dependency build without cache" >&2
    rm -rf target
else
    echo "sccache: server unavailable; compiling normally" >&2
fi
"$@"
