#!/usr/bin/env bash
set -euo pipefail
script=.github/scripts/go-ci-cache.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mod=$tmp/mod
build=$tmp/build
marker=$tmp/manifest
prefix=go-ci-v1-toolchain-deps
plan() { bash "$script" plan "$mod" "$build" "$marker" "$prefix" "$1"; }
get() { sed -n "s/^$1=//p"; }
finalize() { bash "$script" finalize "$mod" "$build" "$marker" "$1" "$2" | get save; }
test "$(plan '' | get needs-save)" = true
mkdir -p "$mod/cache/download/example" "$build"
printf 'zip' > "$mod/cache/download/example/a.zip"
printf 'action' > "$build/a-a"
test "$(finalize true missing)" = false
test ! -e "$marker"
printf 'data' > "$build/a-d"
test "$(finalize true missing)" = true
test "$(plan "$prefix-1-1" | get needs-save)" = false
test "$(plan "go-ci-v1-toolchain-other-1-1" | get needs-save)" = true
warm=$(plan "$prefix-1-1")
before=$(printf '%s\n' "$warm" | get modules)
test "$(finalize false "$before")" = false
printf 'zip' > "$mod/cache/download/example/b.zip"
test "$(finalize false "$before")" = true
test "$(plan "$prefix-2-1" | get needs-save)" = false
# A partial cache must be repaired even if the primary dependency identity matches.
rm "$build/a-d"
test "$(plan "$prefix-2-1" | get needs-save)" = true
test "$(finalize true "$before")" = false
printf 'data' > "$build/a-d"
test "$(finalize true "$before")" = true
rm "$mod/cache/download/example/b.zip"
test "$(plan "$prefix-3-1" | get needs-save)" = true
printf 'Go CI cache policy tests passed\n'
