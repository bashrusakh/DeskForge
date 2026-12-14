#!/bin/sh
# Exercise the fallback contract without a network or an actual compiler.
set -eu
helper="$(cd "$(dirname "$0")/../.." && pwd)/docker/scripts/rust-sccache.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
mkdir mock
export PATH="$tmp/mock:$PATH"
export TRACE="$tmp/trace"
export MOCK_SERVER="$tmp/mock/sccache"
printf '%s\n' https://example.invalid fake-cache-token READ_ONLY > config

cat > mock/curl <<'EOF'
#!/bin/sh
test "${DOWNLOAD_FAIL:-0}" = 0
EOF
cat > mock/sha256sum <<'EOF'
#!/bin/sh
cat >/dev/null
test "${CHECKSUM_FAIL:-0}" = 0
EOF
cat > mock/tar <<'EOF'
#!/bin/sh
set -eu
mkdir -p "$(dirname "$3")"
cp "$MOCK_SERVER" "$3"
EOF
cat > mock/sccache <<'EOF'
#!/bin/sh
case "$1" in
    --start-server)
        test "$ACTIONS_RESULTS_URL" = https://example.invalid &&
        test "$ACTIONS_RUNTIME_TOKEN" = fake-cache-token &&
        test "$SCCACHE_GHA_RW_MODE" = READ_ONLY &&
        test "$SCCACHE_GHA_VERSION" = deskforge-docker-amd64-v1 &&
        test "${START_FAIL:-0}" = 0 ;;
    --show-stats|--stop-server) exit 0 ;;
    *) exit 99 ;;
esac
EOF
cat > mock/compile <<'EOF'
#!/bin/sh
set -eu
test -z "${ACTIONS_RUNTIME_TOKEN:-}"
if [ -n "${RUSTC_WRAPPER:-}" ]; then
    echo cached >> "$TRACE"
    if [ "${WRAPPER_FAIL:-0}" = 1 ]; then
        mkdir -p target
        touch target/stale
        exit 23
    fi
else
    echo direct >> "$TRACE"
    test ! -e target/stale
fi
exit "${COMPILE_STATUS:-0}"
EOF
chmod +x mock/*

check() {
    expected=$1
    shift
    : > "$TRACE"
    "$@"
    test "$(cat "$TRACE")" = "$expected"
}
check direct sh "$helper" amd64 missing compile
check direct sh "$helper" amd64 /dev/null compile
check direct env DOWNLOAD_FAIL=1 sh "$helper" amd64 config compile
check direct env CHECKSUM_FAIL=1 sh "$helper" amd64 config compile
check direct env START_FAIL=1 sh "$helper" amd64 config compile
check cached sh "$helper" amd64 config compile
check "$(printf 'cached\ndirect')" env WRAPPER_FAIL=1 sh "$helper" amd64 config compile
status=0
env WRAPPER_FAIL=1 COMPILE_STATUS=7 sh "$helper" amd64 config compile || status=$?
test "$status" = 7
echo "Rust sccache fallback tests passed"
