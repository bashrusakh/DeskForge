#!/bin/sh
set -eu

INSTALL_DIR=/opt/stacks/deskforge
BASE_URL=https://raw.githubusercontent.com/bashrusakh/DeskForge/main

fail() {
    printf 'DeskForge installer: %s\n' "$*" >&2
    exit 1
}

command -v curl >/dev/null 2>&1 || fail "curl is required."
command -v docker >/dev/null 2>&1 || fail "Docker is required; install Docker and the Compose plugin first."
docker compose version >/dev/null 2>&1 || fail "Docker Compose v2 plugin is required."
[ "$(id -u)" -eq 0 ] || fail "run this installer as root (for example, with sudo)."
docker info >/dev/null 2>&1 || fail "Docker daemon is unavailable."

umask 077
secure_dir() {
    [ ! -L "$1" ] || fail "refusing symlinked install path: $1"
    [ -d "$1" ] || fail "install path is not a directory: $1"
    owner=$(stat -c %u "$1") || fail "cannot inspect install directory: $1"
    [ "$owner" = 0 ] || [ "$owner" = "$2" ] ||
        fail "install directory has an untrusted owner: $1"
    mode=$(stat -c %a "$1") || fail "cannot inspect install directory: $1"
    case "$mode" in
        *[2367][0-7]|*[0-7][2367]) fail "install directory is writable by non-root users: $1" ;;
    esac
}
secure_file() {
    [ ! -L "$1" ] || fail "refusing symlinked file: $1"
    [ -f "$1" ] || fail "refusing non-regular file: $1"
    [ "$(stat -c %u "$1")" = 0 ] || fail "refusing non-root-owned file: $1"
    mode=$(stat -c %a "$1") || fail "cannot inspect file: $1"
    case "$mode" in
        *[2367][0-7]|*[0-7][2367]) fail "file is writable by non-root users: $1" ;;
    esac
}
for path in /opt /opt/stacks "$INSTALL_DIR"; do
    [ ! -L "$path" ] || fail "refusing symlinked install path: $path"
done
secure_dir /opt 0
if [ ! -e /opt/stacks ]; then
    mkdir -m 755 /opt/stacks || fail "cannot create /opt/stacks"
fi
stacks_owner=0
case "${SUDO_UID-}" in
    ''|*[!0-9]*) ;;
    *) stacks_owner=$SUDO_UID ;;
esac
secure_dir /opt/stacks "$stacks_owner"
if [ ! -e "$INSTALL_DIR" ]; then
    mkdir -m 700 "$INSTALL_DIR" || fail "cannot create $INSTALL_DIR"
fi
secure_dir "$INSTALL_DIR" 0
chmod 700 "$INSTALL_DIR" || fail "cannot secure $INSTALL_DIR"
for path in "$INSTALL_DIR/compose.yaml" "$INSTALL_DIR/.env"; do
    [ ! -e "$path" ] || secure_file "$path"
done
for path in "$INSTALL_DIR/data" "$INSTALL_DIR/data/server" "$INSTALL_DIR/data/api" "$INSTALL_DIR/data/uploads"; do
    [ ! -L "$path" ] || fail "refusing symlinked data path: $path"
done

tmp_dir=$(mktemp -d "$INSTALL_DIR/.install.XXXXXX") || fail "cannot create a temporary directory in $INSTALL_DIR"
cleanup() {
    rm -rf "$tmp_dir"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

curl -fsSL "$BASE_URL/compose.yaml" -o "$tmp_dir/compose.yaml" ||
    fail "could not download Compose configuration from $BASE_URL"
curl -fsSL "$BASE_URL/.env.example" -o "$tmp_dir/.env.example" ||
    fail "could not download environment template from $BASE_URL"

if [ -e "$INSTALL_DIR/compose.yaml" ]; then
    cp "$INSTALL_DIR/compose.yaml" "$tmp_dir/compose.yaml" ||
        fail "could not stage existing compose.yaml"
fi

if [ ! -e "$INSTALL_DIR/.env" ]; then
    cp "$tmp_dir/.env.example" "$tmp_dir/.env" ||
        fail "could not prepare .env"
else
    cp -p "$INSTALL_DIR/.env" "$tmp_dir/.env" ||
        fail "could not preserve existing .env"
    chmod 600 "$tmp_dir/.env" || fail "could not secure .env"
fi

compose_config_valid() {
    (cd "$tmp_dir" && env -u RUSTDESK_API_JWT_KEY \
        docker compose --env-file "$tmp_dir/.env" -f "$tmp_dir/compose.yaml" config --quiet) \
        >/dev/null 2>&1
}

jwt_state() {
    (cd "$tmp_dir" && env -i PATH="$PATH" HOME=/root \
        docker compose --env-file "$tmp_dir/.env" -f "$tmp_dir/compose.yaml" config --environment 2>/dev/null) |
        awk '
            /^RUSTDESK_API_JWT_KEY=/ {
                value=substr($0, length("RUSTDESK_API_JWT_KEY=") + 1)
                found=1
            }
            END {
                if (!found) print "missing"
                else if (value == "") print "blank"
                else if (value == "your-secret-jwt-key-change-this") print "legacy"
                else print "valid"
            }
        '
}

compose_config_valid || fail "staged Compose configuration is invalid; inspect compose.yaml and .env."
key_state=$(jwt_state) || fail "could not inspect the JWT key in the staged Compose environment."
case "$key_state" in
    blank|legacy)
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
        /^[[:space:]]*RUSTDESK_API_JWT_KEY[[:space:]]*=/ {
            if (!replaced) { print key; replaced=1 }
            next
        }
        { print }
        END { if (!replaced) print key }
    ' "$tmp_dir/.env" >"$tmp_dir/.env.new" || fail "could not update JWT key"
    mv "$tmp_dir/.env.new" "$tmp_dir/.env" || fail "could not update JWT key"
    ;;
    valid) ;;
    *) fail "the staged Compose environment has no usable JWT key; set RUSTDESK_API_JWT_KEY in $INSTALL_DIR/.env and rerun." ;;
esac
compose_config_valid || fail "final staged Compose configuration is invalid; inspect compose.yaml and .env."
key_state=$(jwt_state) || fail "could not verify the JWT key in the final staged Compose environment."
[ "$key_state" = valid ] ||
    fail "Compose does not resolve a nonempty non-placeholder JWT key; set RUSTDESK_API_JWT_KEY manually in $INSTALL_DIR/.env and rerun."
chmod 600 "$tmp_dir/.env" || fail "could not secure .env"
if [ ! -e "$INSTALL_DIR/compose.yaml" ]; then
    install -m 644 "$tmp_dir/compose.yaml" "$INSTALL_DIR/compose.yaml" ||
        fail "could not install compose.yaml"
fi
install -m 600 "$tmp_dir/.env" "$INSTALL_DIR/.env" ||
    fail "could not install .env"
mkdir -p "$INSTALL_DIR/data/server" "$INSTALL_DIR/data/api" "$INSTALL_DIR/data/uploads" ||
    fail "could not create persistent data directories"

cd "$INSTALL_DIR" || fail "cannot enter $INSTALL_DIR"
docker compose --env-file .env -f compose.yaml pull ||
    fail "image pull failed; existing services were not restarted"
docker compose --env-file .env -f compose.yaml up --no-build -d ||
    fail "service start failed; inspect with: cd $INSTALL_DIR && docker compose logs"
printf 'DeskForge is running. Files and data are in %s\n' "$INSTALL_DIR"
