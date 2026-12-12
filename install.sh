#!/bin/sh
# DeskForge installer: installs the published image and starts it with Compose.
#
# Standard Linux/Docker access model: Docker access means root or the docker
# group (root-equivalent); filesystem access is ordinary POSIX access to the
# install directory, with no owner checks and no re-owning of existing paths;
# .env holds the JWT key and is kept private.
set -eu

INSTALL_DIR=${DESKFORGE_INSTALL_DIR:-/opt/stacks/deskforge}
BASE_URL=https://raw.githubusercontent.com/bashrusakh/DeskForge/main
LEGACY_JWT=your-secret-jwt-key-change-this

fail() { printf 'DeskForge installer: %s\n' "$*" >&2; exit 1; }
note() { printf 'DeskForge installer: %s\n' "$*" >&2; }

while [ "${INSTALL_DIR%/}" != "$INSTALL_DIR" ]; do INSTALL_DIR=${INSTALL_DIR%/}; done
case "/$INSTALL_DIR/" in
    */./*|*/../*) fail "DESKFORGE_INSTALL_DIR must not contain '.' or '..': $INSTALL_DIR" ;;
esac
case "$INSTALL_DIR" in
    ''|/) fail "DESKFORGE_INSTALL_DIR must be a directory below /." ;;
    /*) ;;
    *) fail "DESKFORGE_INSTALL_DIR must be absolute: $INSTALL_DIR" ;;
esac

# Docker access: check the daemon itself, not the account or sudo state.
command -v curl >/dev/null 2>&1 || fail "curl is required."
command -v docker >/dev/null 2>&1 || fail "Docker Engine with the Compose v2 plugin is required."
docker compose version >/dev/null 2>&1 || fail "the Docker Compose v2 plugin is required."
if ! docker info >/dev/null 2>&1; then
    fail "cannot access the Docker daemon as $(id -un). Start Docker, then run as root or with sudo, or join the docker group: sudo usermod -aG docker $(id -un). Docker access is root-equivalent."
fi

# Install directory: ordinary filesystem access. Existing directories are only
# inspected; their owner, group and mode are never changed.
[ ! -L "$INSTALL_DIR" ] || fail "refusing symlinked install directory: $INSTALL_DIR"
if [ -e "$INSTALL_DIR" ]; then
    [ -d "$INSTALL_DIR" ] || fail "install path is not a directory: $INSTALL_DIR"
else
    parent=$(dirname "$INSTALL_DIR")
    ( umask 022 && mkdir -p "$parent" ) 2>/dev/null || fail "cannot create $parent"
    mkdir -m 700 "$INSTALL_DIR" 2>/dev/null || fail "cannot create $INSTALL_DIR"
fi
[ -w "$INSTALL_DIR" ] && [ -x "$INSTALL_DIR" ] ||
    fail "no write access to $INSTALL_DIR as $(id -un). Use a writable DESKFORGE_INSTALL_DIR, group access, or sudo."
umask 077
mode=$(stat -c %a "$INSTALL_DIR")
[ $((0$mode & 002)) -eq 0 ] || note "warning: $INSTALL_DIR is writable by other."

# Paths written by the installer or the containers: refuse symlinks and wrong
# types. Parent components follow normal Linux semantics and must be trusted.
for p in compose.yaml .env data data/server data/api data/uploads; do
    [ ! -L "$INSTALL_DIR/$p" ] || fail "refusing symlinked path: $INSTALL_DIR/$p"
done
for p in compose.yaml .env; do
    [ ! -e "$INSTALL_DIR/$p" ] || [ -f "$INSTALL_DIR/$p" ] || fail "not a regular file: $INSTALL_DIR/$p"
    [ ! -e "$INSTALL_DIR/$p" ] || [ -r "$INSTALL_DIR/$p" ] || fail "cannot read $INSTALL_DIR/$p as $(id -un)"
done
for p in data data/server data/api data/uploads; do
    [ ! -e "$INSTALL_DIR/$p" ] || [ -d "$INSTALL_DIR/$p" ] || fail "not a directory: $INSTALL_DIR/$p"
done

# Data directories are resolved before any configuration write, so a failure
# cannot leave a new JWT in .env while running containers keep the old one.
# Existing data is never re-owned; the container runs as root and can use it.
if ! mkdir -p "$INSTALL_DIR/data/server" "$INSTALL_DIR/data/api" "$INSTALL_DIR/data/uploads" 2>/dev/null; then
    [ -d "$INSTALL_DIR/data" ] || fail "could not create persistent data directories"
    note "warning: cannot create data subdirectories as $(id -un); using existing $INSTALL_DIR/data."
fi

env_existed=0
[ ! -e "$INSTALL_DIR/.env" ] || env_existed=1
tmp=$(mktemp -d "$INSTALL_DIR/.install.XXXXXX") || fail "cannot create a temporary directory in $INSTALL_DIR"
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

# Initial configuration only; existing compose.yaml and .env are kept.
if [ ! -e "$INSTALL_DIR/compose.yaml" ]; then
    curl -fsSL "$BASE_URL/compose.yaml" -o "$tmp/compose.yaml" || fail "could not download compose.yaml"
    chmod 644 "$tmp/compose.yaml"
    mv -n "$tmp/compose.yaml" "$INSTALL_DIR/compose.yaml" || fail "could not install compose.yaml"
fi
if [ "$env_existed" -eq 0 ]; then
    curl -fsSL "$BASE_URL/.env.example" -o "$tmp/.env" || fail "could not download .env.example"
    mv "$tmp/.env" "$INSTALL_DIR/.env" || fail "could not install .env"
fi

# Validate and run in the install directory, exactly as the runtime resolves it.
cd "$INSTALL_DIR" || fail "cannot enter $INSTALL_DIR"
compose() { env -u RUSTDESK_API_JWT_KEY docker compose --env-file .env -f compose.yaml "$@"; }
compose config --quiet >/dev/null 2>&1 || fail "Compose configuration is invalid; inspect compose.yaml and .env."

# Classify the JWT from the resolved service environment (what the container
# actually receives), not from Compose's interpolation variables.
jwt_state() {
    compose config --format json >"$tmp/config.json" 2>/dev/null || return 1
    awk -v legacy="$LEGACY_JWT" '
        /"RUSTDESK_API_JWT_KEY"/ {
            v=$0
            sub(/^.*"RUSTDESK_API_JWT_KEY"[[:space:]]*:[[:space:]]*"/, "", v)
            sub(/".*$/, "", v)
            value=v; found=1
        }
        END {
            if (!found) print "missing"
            else if (value == "") print "blank"
            else if (value == legacy) print "legacy"
            else print "valid"
        }' "$tmp/config.json"
}

state=$(jwt_state) || fail "could not read the container environment from Compose."
if [ -e .env ]; then
    mode=$(stat -c %a .env)
    [ $((0$mode & 066)) -eq 0 ] ||
        note "warning: .env is accessible to group/other; it holds the JWT key. Shared administrators can chmod 640 themselves."
fi
case "$state" in
    valid) ;;
    missing|blank|legacy)
        # Existing .env: pull first, so a failed pull leaves .env untouched.
        # Fresh installs have no running container to desynchronize.
        pulled=0
        if [ "$env_existed" -eq 1 ]; then
            compose pull || fail "image pull failed; .env was not modified"
            pulled=1
        fi
        if command -v openssl >/dev/null 2>&1; then
            jwt=$(openssl rand -hex 32)
        else
            jwt=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
        fi
        [ "${#jwt}" -eq 64 ] || fail "JWT key generation returned an invalid value"
        printf 'RUSTDESK_API_JWT_KEY=%s\n' "$jwt" >"$tmp/.jwt"
        unset jwt
        awk -v keyfile="$tmp/.jwt" '
            BEGIN { getline key < keyfile; close(keyfile); replaced=0 }
            /^[[:space:]]*(export[[:space:]]+)?RUSTDESK_API_JWT_KEY[[:space:]]*=/ {
                if (!replaced) { print key; replaced=1 }
                next
            }
            { print }
            END { if (!replaced) print key }' .env >"$tmp/.env.new" || fail "could not update the JWT key"
        # In-place update keeps owner, group and ACLs; it is not atomic.
        if [ -w .env ] && chmod 600 .env 2>/dev/null; then
            cat "$tmp/.env.new" >.env || fail "could not update .env"
        elif [ -w . ]; then
            note "warning: cannot tighten .env in place; replacing it (ownership and ACLs are not preserved)."
            mv -f "$tmp/.env.new" .env || fail "could not update .env"
        else
            fail "cannot update .env as $(id -un); use sudo or make it writable."
        fi
        compose config --quiet >/dev/null 2>&1 || fail "Compose configuration is invalid after the JWT update."
        [ "$(jwt_state)" = valid ] || fail "Compose does not resolve a nonempty non-placeholder JWT key; check that compose.yaml passes .env (env_file) and set RUSTDESK_API_JWT_KEY in .env."
        ;;
esac
[ "${pulled:-0}" -eq 1 ] || compose pull || fail "image pull failed; existing services were not restarted"
compose up --no-build -d || fail "service start failed; inspect with: cd $INSTALL_DIR && docker compose logs"
printf 'DeskForge is running. Files and data are in %s\n' "$INSTALL_DIR"
