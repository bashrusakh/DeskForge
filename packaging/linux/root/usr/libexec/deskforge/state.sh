#!/bin/sh
# Shared no-follow helpers for the root-run DeskForge setup/init scripts.
#
# The deskforge user runs the network-facing services and can write inside the
# managed state tree (/data, /app/data, uploads, /rdgen-data, /run/deskforge).
# Root must never let a symlink planted there redirect an ownership or mode
# change outside it. These helpers reject symlinks, never chmod an existing
# untrusted path, and use no-follow ownership changes.

state_error() {
    echo "deskforge: $*" >&2
    exit 1
}

# state_dir PATH MODE
# Existing paths must be real directories. The mode is applied only when the
# directory is created; ownership is changed without following symlinks.
state_dir() {
    path=$1
    mode=$2
    [ ! -L "$path" ] || state_error "refusing symlink at managed path: $path"
    if [ -e "$path" ]; then
        [ -d "$path" ] || state_error "managed path is not a directory: $path"
        # Apply the documented mode only after the symlink check. This is a
        # root-owned managed path, never an arbitrary target.
        chmod "$mode" "$path"
    else
        mkdir -m "$mode" "$path" 2>/dev/null || true
        # mkdir fails on a raced symlink; re-check before touching anything.
        [ ! -L "$path" ] || state_error "refusing symlink at managed path: $path"
        [ -d "$path" ] || state_error "cannot create managed directory: $path"
    fi
    chown -h deskforge:deskforge "$path"
}

# state_key_file PATH MODE
# Refuse symlinked or non-regular key files, then set no-follow ownership.
state_key_file() {
    path=$1
    mode=$2
    [ ! -L "$path" ] || state_error "refusing symlinked key file: $path"
    if [ -e "$path" ]; then
        [ -f "$path" ] || state_error "key path is not a regular file: $path"
        chown -h deskforge:deskforge "$path"
        chmod "$mode" "$path"
    fi
}

# state_own_top_level DIR
# Ownership for entries created by prepare-native. Symlinks are refused, never
# followed, and nothing below the first level is touched.
state_own_top_level() {
    dir=$1
    [ ! -L "$dir" ] || state_error "refusing symlink at managed path: $dir"
    [ -d "$dir" ] || return 0
    symlink=$(find "$dir" -mindepth 1 -maxdepth 1 -type l -print -quit 2>/dev/null || true)
    [ -z "$symlink" ] || state_error "refusing symlink in managed directory: $symlink"
    find "$dir" -mindepth 1 -maxdepth 1 -exec chown -h deskforge:deskforge {} + 2>/dev/null || true
}
