#!/usr/bin/env bash
set -euo pipefail
script=.github/scripts/go-docker-cache.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
id=$(printf 'a%.0s' {1..64})
deps=$(printf 'b%.0s' {1..64})
other_id=$(printf 'c%.0s' {1..64})
other_deps=$(printf 'd%.0s' {1..64})
key() { bash "$script" key amd64 "$1" "$2" 42 1 "$3"; }
get() { sed -n "s/^$1=//p"; }
actual=$(key "$id" "$deps" docker/Dockerfile)
prefix=$(printf '%s\n' "$actual" | get prefix)
toolchain=$(printf '%s\n' "$actual" | get toolchain-prefix)
new_key=$(printf '%s\n' "$actual" | get key)
sed 's/^FROM rust:/FROM rust-other:/' docker/Dockerfile > "$tmp/docker"
test "$(key "$id" "$deps" "$tmp/docker")" = "$actual"
sed 's/^FROM golang:/FROM golang-other:/' docker/Dockerfile > "$tmp/docker"
test "$(key "$id" "$deps" "$tmp/docker")" != "$actual"
test "$(key "$other_id" "$deps" docker/Dockerfile)" != "$actual"
fallback=$(key "$id" "$other_deps" docker/Dockerfile)
test "$(printf '%s\n' "$fallback" | get toolchain-prefix)" = "$toolchain"
test "$(printf '%s\n' "$fallback" | get prefix)" != "$prefix"
old_prefix=$(printf '%s\n' "$fallback" | get prefix)
root="$tmp/cache"
mkdir -p "$root/go-mod/cache/download" "$root/go-build/$id"
plan() { bash "$script" plan "$root" "$id" "$prefix" "$toolchain" "$new_key" "$1"; }
expect_plan() {
  local result
  result=$(plan "$1")
  test "$(printf '%s\n' "$result" | get inject)" = "$2"
  test "$(printf '%s\n' "$result" | get needs-save)" = "$3"
  test "$(printf '%s\n' "$result" | get seed)" = "$4"
}
expect_plan "" false true "$new_key"
printf '%s\n' "$prefix" > "$root/identity"
expect_plan "$prefix-1-1" false true "$new_key"
printf 'module' > "$root/go-mod/cache/download/mod.zip"
printf 'action' > "$root/go-build/$id/cache-a"
expect_plan "$prefix-1-1" false true "$new_key"
printf 'data' > "$root/go-build/$id/cache-d"
expect_plan "$prefix-1-1" true false "$prefix-1-1"
printf '%s\n' "$old_prefix" > "$root/identity"
expect_plan "$old_prefix-1-1" true true "$new_key"
expect_plan "$prefix-1-1" false true "$new_key"
printf '%s\n' "wrong" > "$root/identity"
expect_plan "wrong-1-1" false true "$new_key"
echo "Go Docker cache policy tests passed"
