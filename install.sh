#!/bin/sh
# Install the published DeskForge image; existing configuration is read-only.
set -eu

INSTALL_DIR=${DESKFORGE_INSTALL_DIR:-/opt/stacks/deskforge}
BASE_URL=https://raw.githubusercontent.com/bashrusakh/DeskForge/main
fail() { printf 'DeskForge installer: %s\n' "$*" >&2; exit 1; }

case "$INSTALL_DIR" in /*) ;; *) fail "DESKFORGE_INSTALL_DIR must be absolute" ;; esac
case "/$INSTALL_DIR/" in */./*|*/../*) fail "DESKFORGE_INSTALL_DIR must not contain . or .." ;; esac
[ -n "$(printf '%s' "$INSTALL_DIR" | tr -d /)" ] || fail "choose a directory below /"

command -v curl >/dev/null 2>&1 || fail "curl is required"
command -v docker >/dev/null 2>&1 || fail "Docker is required"
docker compose version >/dev/null 2>&1 || fail "Docker Compose v2 is required"
docker info >/dev/null 2>&1 || fail "cannot access Docker; check the daemon and your permissions"

mkdir -p "$INSTALL_DIR" || fail "cannot create $INSTALL_DIR"
cd "$INSTALL_DIR" || fail "cannot enter $INSTALL_DIR"
for file in compose.yaml .env; do
    if [ -e "$file" ] || [ -L "$file" ]; then
        [ -f "$file" ] && [ -r "$file" ] || fail "cannot read regular file $file"
    fi
done

jwt_status=preserved
[ -e .env ] || jwt_status=generated

# Stage downloads privately and publish only new files, never overwrite.
if [ ! -e compose.yaml ] || [ ! -e .env ]; then
    (
        umask 077
        tmp=$(mktemp -d .install.XXXXXX)
        trap 'rm -rf "$tmp"' EXIT
        trap 'exit 1' HUP INT TERM
        if [ ! -e compose.yaml ]; then
            curl -fsSL "$BASE_URL/compose.yaml" -o "$tmp/compose.yaml"
            chmod 644 "$tmp/compose.yaml"
            ln -T "$tmp/compose.yaml" compose.yaml
        fi
        if [ ! -e .env ]; then
            curl -fsSL "$BASE_URL/.env.example" -o "$tmp/template"
            jwt=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
            [ "${#jwt}" -eq 64 ] || fail "could not generate JWT key"
            sed '/^RUSTDESK_API_JWT_KEY=/d' "$tmp/template" >"$tmp/.env"
            printf '\nRUSTDESK_API_JWT_KEY=%s\n' "$jwt" >>"$tmp/.env"
            chmod 600 "$tmp/.env"
            ln -T "$tmp/.env" .env
        fi
    )
fi

# Check the .env value using Compose's own dotenv parser; custom service
# overrides are the administrator's responsibility, not an installer policy.
compose() { env -u RUSTDESK_API_JWT_KEY docker compose --env-file .env -f compose.yaml "$@"; }
compose config --quiet
values=$(compose config --environment) || fail "cannot read Compose environment"
printf '%s\n' "$values" | awk '
    /^RUSTDESK_API_JWT_KEY=/ {
        v=substr($0,index($0,"=")+1)
        valid=(v ~ /[^[:space:]]/ && v != "your-secret-jwt-key-change-this")
    }
    END { exit !valid }
' || fail "set a unique RUSTDESK_API_JWT_KEY in $INSTALL_DIR/.env before starting (existing file unchanged)"
unset values

# New data directories are private to the deployment owner/group.
# Never re-own or chmod existing data.
if [ ! -e data ]; then
    (umask 007; mkdir -p data/server data/api data/uploads)
    if [ "$(id -u)" -eq 0 ]; then
        chown --reference=. data data/server data/api data/uploads
    fi
fi
compose pull
compose up --no-build -d
printf '\nDeskForge started.\n\n'
printf 'Admin panel (default): http://<server-ip>:21114/admin/\n'
printf 'Login (default):       admin\n'
printf 'Install directory:     %s\n' "$INSTALL_DIR"
printf 'JWT secret:            %s in .env\n' "$jwt_status"
printf '\nInitial admin password (from the install directory; use sudo if needed):\n'
printf '  docker compose --env-file .env -f compose.yaml logs | grep "Admin Password"\n'
