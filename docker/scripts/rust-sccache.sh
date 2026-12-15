#!/bin/sh
# Optional compiler-result cache for cargo-chef's dependency layer only.
# Without CI credentials, this is exactly the ordinary Cargo build.
set -eu

arch=$1
config=$2
shift 2
if [ ! -s "$config" ]; then
    exec "$@"
fi
if ! {
    IFS= read -r url &&
    IFS= read -r token &&
    IFS= read -r mode
} < "$config" || [ -z "$url" ] || [ -z "$token" ]; then
    echo "sccache: invalid cache configuration; compiling normally" >&2
    exec "$@"
fi
case "$mode" in
    READ_ONLY|READ_WRITE) ;;
    *) exec "$@" ;;
esac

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

# Only the cache daemon needs the runtime credentials. Neither the binary
# nor its temporary local cache should survive this Docker RUN.
export SCCACHE_DIR="$tmp/cache"
export SCCACHE_IGNORE_SERVER_IO_ERROR=1
# OpenDAL selects legacy Cache API v1 unless this flag is present.
if ACTIONS_CACHE_SERVICE_V2=1 ACTIONS_RESULTS_URL="$url" ACTIONS_RUNTIME_TOKEN="$token" \
    SCCACHE_GHA_VERSION="deskforge-docker-$arch-v1" SCCACHE_GHA_RW_MODE="$mode" \
    SCCACHE_CACHE_READ_TIMEOUT_SECS=10 "$bin" --start-server; then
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
