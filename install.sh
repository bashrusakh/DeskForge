#!/bin/sh
# DeskForge installer.
#
# Access model (standard Linux and Docker):
#   * Docker operations need access to the Docker daemon: run as root, or as an
#     account in the docker group. Access is verified by talking to the daemon,
#     never inferred from UID, sudo state or directory ownership. Docker access
#     is root-equivalent on the host.
#   * Filesystem operations use the invoking account's ordinary POSIX access to
#     the install directory (owner, group or ACL). Root ownership is not
#     required, and the installer never changes the owner or mode of an existing
#     directory.
set -eu

DEFAULT_INSTALL_DIR=/opt/stacks/deskforge
INSTALL_DIR=${DESKFORGE_INSTALL_DIR:-$DEFAULT_INSTALL_DIR}
BASE_URL=https://raw.githubusercontent.com/bashrusakh/DeskForge/main
LEGACY_JWT_PLACEHOLDER=your-secret-jwt-key-change-this

fail() {
    printf 'DeskForge installer: %s\n' "$*" >&2
    exit 1
}

note() {
    printf 'DeskForge installer: %s\n' "$*" >&2
}

while [ "${INSTALL_DIR%/}" != "$INSTALL_DIR" ]; do
    INSTALL_DIR=${INSTALL_DIR%/}
done
case "/$INSTALL_DIR/" in
    */./*|*/../*)
        fail "DESKFORGE_INSTALL_DIR must not contain '.' or '..' path components: $INSTALL_DIR"
        ;;
esac
case "$INSTALL_DIR" in
    ''|/) fail "DESKFORGE_INSTALL_DIR must name a directory below the filesystem root." ;;
    /*) ;;
    *) fail "DESKFORGE_INSTALL_DIR must be an absolute path: $INSTALL_DIR" ;;
esac

# --- Docker access -----------------------------------------------------------
# Docker is the privilege boundary for container operations. Check the client,
# the Compose plugin and daemon access instead of guessing from the account.
command -v curl >/dev/null 2>&1 || fail "curl is required."
command -v docker >/dev/null 2>&1 ||
    fail "Docker is required; install Docker Engine and the Compose plugin first."
docker compose version >/dev/null 2>&1 ||
    fail "the Docker Compose v2 plugin is required (docker compose)."
if ! docker info >/dev/null 2>&1; then
    if [ "$(id -u)" -eq 0 ]; then
        fail "cannot access the Docker daemon as root. Is Docker running? Check the daemon (for example: systemctl status docker) and retry."
    fi
    fail "cannot access the Docker daemon as $(id -un). Start Docker, then either run as root or with sudo, or add this account to the docker group and log in again: sudo usermod -aG docker $(id -un). Docker access is root-equivalent, so only trusted administrators should have it."
fi

# --- Install directory -------------------------------------------------------
# Use ordinary filesystem access. Existing directories are only inspected:
# their owner, group and mode are never changed.
[ ! -L "$INSTALL_DIR" ] || fail "refusing symlinked install directory: $INSTALL_DIR"
if [ -e "$INSTALL_DIR" ]; then
    [ -d "$INSTALL_DIR" ] || fail "install path is not a directory: $INSTALL_DIR"
else
    # Missing parents keep the previous shared 755 policy (independent of the
    # caller umask); only the leaf is private to the installing account.
    parent=$(dirname "$INSTALL_DIR")
    ( umask 022 && mkdir -p "$parent" ) 2>/dev/null ||
        fail "cannot create $parent as $(id -un). Choose a writable location with DESKFORGE_INSTALL_DIR=/absolute/path, or run with sufficient privileges (for example sudo)."
    mkdir -m 700 "$INSTALL_DIR" 2>/dev/null ||
        fail "cannot create $INSTALL_DIR as $(id -un). Choose a writable location with DESKFORGE_INSTALL_DIR=/absolute/path, or run with sufficient privileges (for example sudo)."
    [ ! -L "$INSTALL_DIR" ] || fail "refusing symlinked install directory: $INSTALL_DIR"
fi
# Staged files, temporary directories and new data directories are private.
umask 077
if [ ! -w "$INSTALL_DIR" ] || [ ! -x "$INSTALL_DIR" ]; then
    fail "no write access to $INSTALL_DIR as $(id -un). Ask its owner or group for access, choose another location with DESKFORGE_INSTALL_DIR=/absolute/path, or run with sufficient privileges (for example sudo)."
fi
mode=$(stat -c %a "$INSTALL_DIR") || fail "cannot inspect $INSTALL_DIR"
if [ $((0$mode & 002)) -ne 0 ]; then
    note "warning: $INSTALL_DIR is writable by other. Anyone on the host could replace compose.yaml or .env and control the containers, which is equivalent to administrator access."
fi

# Paths the installer or the containers write. Refuse symlinks and wrong types
# so nothing is written through a link to an unexpected location. Parent
# components of the install path are resolved with normal Linux semantics and
# must be trusted; they are not ownership-checked.
for path in "$INSTALL_DIR/compose.yaml" "$INSTALL_DIR/.env" \
    "$INSTALL_DIR/data" "$INSTALL_DIR/data/server" "$INSTALL_DIR/data/api" \
    "$INSTALL_DIR/data/uploads"; do
    [ ! -L "$path" ] || fail "refusing symlinked path: $path"
done
if [ -e "$INSTALL_DIR/compose.yaml" ] && [ ! -f "$INSTALL_DIR/compose.yaml" ]; then
    fail "not a regular file: $INSTALL_DIR/compose.yaml"
fi
if [ -e "$INSTALL_DIR/.env" ] && [ ! -f "$INSTALL_DIR/.env" ]; then
    fail "not a regular file: $INSTALL_DIR/.env"
fi
for path in data data/server data/api data/uploads; do
    if [ -e "$INSTALL_DIR/$path" ] && [ ! -d "$INSTALL_DIR/$path" ]; then
        fail "not a directory: $INSTALL_DIR/$path"
    fi
done
if [ -e "$INSTALL_DIR/compose.yaml" ] && [ ! -r "$INSTALL_DIR/compose.yaml" ]; then
    fail "cannot read $INSTALL_DIR/compose.yaml as $(id -un); run as an account with access or fix its permissions."
fi
if [ -e "$INSTALL_DIR/.env" ] && [ ! -r "$INSTALL_DIR/.env" ]; then
    fail "cannot read $INSTALL_DIR/.env as $(id -un); it holds the JWT key and the existing configuration, so it is never replaced blindly. Run as an account with access or fix its permissions."
fi
if [ -e "$INSTALL_DIR/compose.yaml" ]; then
    mode=$(stat -c %a "$INSTALL_DIR/compose.yaml") || fail "cannot inspect compose.yaml"
    if [ $((0$mode & 022)) -ne 0 ]; then
        note "warning: $INSTALL_DIR/compose.yaml is writable by group or other. Whoever can edit it can control the containers, which is equivalent to administrator access."
    fi
fi
if [ -e "$INSTALL_DIR/.env" ]; then
    mode=$(stat -c %a "$INSTALL_DIR/.env") || fail "cannot inspect .env"
    if [ $((0$mode & 066)) -ne 0 ]; then
        note "warning: $INSTALL_DIR/.env is accessible to group or other. It holds the JWT key; restrict it to 600, or 640 for a trusted administrator group."
    fi
fi

# Persistent data directories are resolved before any configuration write, so a
# failure cannot leave .env with a new JWT while running containers keep the old
# one. Existing data directories are never re-owned or re-moded.
if ! mkdir -p "$INSTALL_DIR/data/server" "$INSTALL_DIR/data/api" "$INSTALL_DIR/data/uploads" 2>/dev/null; then
    if [ -d "$INSTALL_DIR/data" ]; then
        note "warning: cannot create the data subdirectories as $(id -un); $INSTALL_DIR/data already exists and the container runs as root, so continuing (Docker creates missing bind sources at up)."
    else
        fail "could not create persistent data directories"
    fi
fi

tmp_dir=$(mktemp -d "$INSTALL_DIR/.install.XXXXXX") ||
    fail "cannot create a temporary directory in $INSTALL_DIR"
cleanup() {
    rm -rf "$tmp_dir"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# Stage the active configuration: existing files are preserved byte for byte,
# missing files come from the published templates.
if [ -e "$INSTALL_DIR/compose.yaml" ]; then
    cp "$INSTALL_DIR/compose.yaml" "$tmp_dir/compose.yaml" ||
        fail "could not stage existing compose.yaml"
else
    curl -fsSL "$BASE_URL/compose.yaml" -o "$tmp_dir/compose.yaml" ||
        fail "could not download compose.yaml from $BASE_URL"
fi
if [ -e "$INSTALL_DIR/.env" ]; then
    cp "$INSTALL_DIR/.env" "$tmp_dir/.env" || fail "could not stage existing .env"
else
    curl -fsSL "$BASE_URL/.env.example" -o "$tmp_dir/.env" ||
        fail "could not download the environment template from $BASE_URL"
fi
chmod 600 "$tmp_dir/.env" || fail "could not secure the staged .env"

# Run Compose against the staged files only. The shell's own JWT variable is
# dropped so .env stays the single active source of the key.
compose() {
    env -u RUSTDESK_API_JWT_KEY docker compose \
        --env-file "$tmp_dir/.env" -f "$tmp_dir/compose.yaml" "$@"
}

compose config --quiet >/dev/null 2>&1 ||
    fail "staged Compose configuration is invalid; inspect compose.yaml and .env."

jwt_state() {
    compose config --environment >"$tmp_dir/.compose-environment" 2>/dev/null ||
        return 1
    awk -v legacy="$LEGACY_JWT_PLACEHOLDER" '
            /^RUSTDESK_API_JWT_KEY=/ {
                value=substr($0, length("RUSTDESK_API_JWT_KEY=") + 1)
                found=1
            }
            END {
                if (!found) print "missing"
                else if (value == "") print "blank"
                else if (value == legacy) print "legacy"
                else print "valid"
            }
        ' "$tmp_dir/.compose-environment"
}

key_state=$(jwt_state) ||
    fail "could not read the Compose environment while checking the JWT key; inspect compose.yaml and .env."
case "$key_state" in
    missing|blank|legacy)
        if command -v openssl >/dev/null 2>&1; then
            jwt_key=$(openssl rand -hex 32) || fail "could not generate JWT key with openssl"
        else
            jwt_key=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n') ||
                fail "could not generate JWT key"
        fi
        [ "${#jwt_key}" -eq 64 ] || fail "JWT key generation returned an invalid value"
        printf 'RUSTDESK_API_JWT_KEY=%s\n' "$jwt_key" >"$tmp_dir/.jwt-key" ||
            fail "could not prepare JWT key"
        unset jwt_key
        awk -v keyfile="$tmp_dir/.jwt-key" '
            BEGIN { if ((getline key < keyfile) <= 0) exit 1; close(keyfile) }
            BEGIN { replaced=0 }
            /^[[:space:]]*(export[[:space:]]+)?RUSTDESK_API_JWT_KEY[[:space:]]*=/ {
                if (!replaced) { print key; replaced=1 }
                next
            }
            { print }
            END { if (!replaced) print key }
        ' "$tmp_dir/.env" >"$tmp_dir/.env.new" || fail "could not update the JWT key"
        chmod 600 "$tmp_dir/.env.new" || fail "could not secure the updated .env"
        mv "$tmp_dir/.env.new" "$tmp_dir/.env" || fail "could not update the JWT key"
        ;;
    valid) ;;
    *) fail "could not read the JWT key state; set RUSTDESK_API_JWT_KEY in $INSTALL_DIR/.env and rerun." ;;
esac
compose config --quiet >/dev/null 2>&1 ||
    fail "final staged Compose configuration is invalid; inspect compose.yaml and .env."
key_state=$(jwt_state) ||
    fail "could not verify the JWT key in the final staged Compose environment."
[ "$key_state" = valid ] ||
    fail "Compose does not resolve a nonempty non-placeholder JWT key; set RUSTDESK_API_JWT_KEY manually in $INSTALL_DIR/.env and rerun."

# Install configuration. Existing files keep their content. A rewritten .env
# keeps a safe mode: 600, or 640 only when the original group is preserved.
if [ ! -e "$INSTALL_DIR/compose.yaml" ]; then
    chmod 644 "$tmp_dir/compose.yaml" || fail "could not set compose.yaml mode"
    mv -n "$tmp_dir/compose.yaml" "$INSTALL_DIR/compose.yaml" ||
        fail "could not install compose.yaml"
fi
if [ ! -e "$INSTALL_DIR/.env" ]; then
    mv "$tmp_dir/.env" "$INSTALL_DIR/.env" || fail "could not install .env"
elif ! cmp -s "$tmp_dir/.env" "$INSTALL_DIR/.env"; then
    old_mode=$(stat -c %a "$INSTALL_DIR/.env") || fail "cannot inspect existing .env"
    old_uid=$(stat -c %u "$INSTALL_DIR/.env") || fail "cannot inspect existing .env"
    old_gid=$(stat -c %g "$INSTALL_DIR/.env") || fail "cannot inspect existing .env"
    # Safe envelope: never group-write, other-read or other-write. Group read
    # (640) is kept only when the original group can genuinely be preserved.
    new_mode=600
    if [ $((0$old_mode & 040)) -ne 0 ]; then
        if [ "$(id -u)" -eq 0 ]; then
            new_mode=640
        else
            for gid in $(id -G); do
                if [ "$gid" = "$old_gid" ]; then
                    new_mode=640
                fi
            done
        fi
    fi
    chmod "$new_mode" "$tmp_dir/.env" || fail "could not set .env mode"
    if [ "$(id -u)" -eq 0 ]; then
        if ! chown "$old_uid:$old_gid" "$tmp_dir/.env"; then
            new_mode=600
            chmod 600 "$tmp_dir/.env" || fail "could not secure .env"
            note "warning: could not preserve .env ownership; installing it 600."
        fi
    elif [ "$new_mode" = 640 ]; then
        if ! chgrp "$old_gid" "$tmp_dir/.env" 2>/dev/null; then
            new_mode=600
            chmod 600 "$tmp_dir/.env" || fail "could not secure .env"
        fi
    fi
    if [ "$new_mode" = 640 ] && [ "$(stat -c %g "$tmp_dir/.env")" != "$old_gid" ]; then
        new_mode=600
        chmod 600 "$tmp_dir/.env" || fail "could not secure .env"
    fi
    mv -f "$tmp_dir/.env" "$INSTALL_DIR/.env" ||
        fail "could not update $INSTALL_DIR/.env (insufficient directory permission?)"
    if [ $((0$old_mode & 077)) -ne $((0$new_mode & 077)) ]; then
        note "warning: tightened .env mode from $old_mode to $new_mode."
    fi
    if [ "$new_mode" = 600 ] && [ $((0$old_mode & 040)) -ne 0 ]; then
        note "warning: .env was group-readable and GID $old_gid cannot be preserved; it is now 600. The new JWT is owner-only (the previous one may have been exposed to that group)."
    fi
    if [ "$new_mode" = 600 ] && [ $((0$old_mode & 004)) -ne 0 ]; then
        note "warning: .env was readable by other; it is now 600."
    fi
    if [ "$(id -u)" -ne 0 ] && [ "$old_uid" != "$(id -u)" ]; then
        note "warning: updated .env is now owned by $(id -un); it was owned by UID $old_uid."
    fi
fi

cd "$INSTALL_DIR" || fail "cannot enter $INSTALL_DIR"
env -u RUSTDESK_API_JWT_KEY docker compose --env-file .env -f compose.yaml pull ||
    fail "image pull failed; existing services were not restarted"
env -u RUSTDESK_API_JWT_KEY docker compose --env-file .env -f compose.yaml up --no-build -d ||
    fail "service start failed; inspect with: cd $INSTALL_DIR && docker compose logs"
printf 'DeskForge is running. Files and data are in %s\n' "$INSTALL_DIR"
