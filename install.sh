#!/bin/sh
# Install the published DeskForge image; preserve existing configuration values.
set -eu

INSTALL_DIR=${DESKFORGE_INSTALL_DIR:-/opt/stacks/deskforge}
BASE_URL=https://raw.githubusercontent.com/bashrusakh/DeskForge/main
fail() { printf 'DeskForge installer: %s\n' "$*" >&2; exit 1; }

requested_domain=
case "$#" in
    0) ;;
    1) [ "$1" = "--help" ] || fail "usage: install.sh [--domain hostname]"
       printf 'Usage: install.sh [--domain hostname]\nWithout --domain, install HTTP or update an existing deployment.\nUse --domain for a fresh standalone HTTPS installation.\n'
       exit 0 ;;
    2) [ "$1" = "--domain" ] || fail "usage: install.sh [--domain hostname]"
       requested_domain=$2
       # A bare ASCII DNS hostname, not a URL, IP literal, wildcard or port.
       printf '%s\n' "$requested_domain" | LC_ALL=C awk '
           NR != 1 { bad=1 }
           NR == 1 {
               if (length($0)>253 || $0 !~ /^[A-Za-z0-9.-]+$/ ||
                   $0 !~ /[.]/ || $0 ~ /^[0-9.]+$/) bad=1
               n=split($0,labels,".")
               for (i=1;i<=n;i++)
                   if (length(labels[i])>63 || labels[i] !~ /^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$/) bad=1
           }
           END { exit (NR!=1 || bad) }
       ' || fail "--domain requires a bare DNS hostname (e.g. desk.example.org)"
       requested_domain=$(printf '%s' "$requested_domain" | LC_ALL=C tr 'A-Z' 'a-z') ;;
    *) fail "usage: install.sh [--domain hostname]" ;;
esac

case "$INSTALL_DIR" in /*) ;; *) fail "DESKFORGE_INSTALL_DIR must be absolute" ;; esac
case "/$INSTALL_DIR/" in */./*|*/../*) fail "DESKFORGE_INSTALL_DIR must not contain . or .." ;; esac
[ -n "$(printf '%s' "$INSTALL_DIR" | tr -d /)" ] || fail "choose a directory below /"

command -v curl >/dev/null 2>&1 || fail "curl is required"
command -v docker >/dev/null 2>&1 || fail "Docker is required"
docker compose version >/dev/null 2>&1 || fail "Docker Compose v2 is required"
docker info >/dev/null 2>&1 || fail "cannot access Docker; check the daemon and your permissions"

# Own only newly created objects; sudo must not turn a user's install into root's.
owner=
sudo_prefix=
if [ "$(id -u)" -eq 0 ]; then
    owner="${SUDO_UID:-0}:${SUDO_GID:-0}"
    if [ "${SUDO_UID:-0}" != 0 ]; then sudo_prefix="sudo "; fi
fi
own_new() { if [ -n "$owner" ]; then chown "$owner" "$@"; fi; }

if [ ! -e "$INSTALL_DIR" ]; then
    mkdir -p "$(dirname "$INSTALL_DIR")"
    mkdir -m 770 "$INSTALL_DIR"
    own_new "$INSTALL_DIR"
fi
cd "$INSTALL_DIR" || fail "cannot enter $INSTALL_DIR"
for file in compose.yaml compose.yml docker-compose.yaml docker-compose.yml compose.standalone.yaml .env; do
    if [ -e "$file" ] || [ -L "$file" ]; then
        [ -f "$file" ] && [ -r "$file" ] || fail "cannot read regular file $file"
    fi
done

# Existing containers record the actual project and ordered Compose files.
# Reuse both, including overrides and manually chosen project names. Refuse
# ambiguous deployments rather than creating a second project and new volumes.
project=
files=
need_compose=0
working_dir=$(pwd -P)
deployments=$(docker ps -a \
    --filter "label=com.docker.compose.project.working_dir=$working_dir" \
    --filter "label=com.docker.compose.service=rustdesk" \
    --format '{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.project.config_files"}}') ||
    fail "cannot inspect existing Compose deployments"
deployments=$(printf '%s\n' "$deployments" | sort -u)
newline='
'
case "$deployments" in
    *"$newline"*) fail "multiple existing Compose configurations; update the intended project manually" ;;
    ?*)
        project=${deployments%%|*}
        files=${deployments#*|}
        [ -n "$project" ] && [ -n "$files" ] && [ "$project" != "$deployments" ] ||
            fail "incomplete Compose deployment labels; update manually"
        ;;
esac

# Let Compose parse explicit COMPOSE_FILE settings itself, including from
# .env. This check recognizes the assignment only, never evaluates dotenv.
dotenv_has() {
    [ -f .env ] && grep -Eq "^[[:space:]]*(export[[:space:]]+)?$1[[:space:]]*=" .env
}
if [ -n "$requested_domain" ]; then
    # Explicit fresh-install mode must never change existing keys, data,
    # project identity or the deployment topology.
    [ -z "$project" ] && [ ! -e .env ] && [ ! -e data ] && [ ! -L data ] ||
        fail "--domain is for a fresh installation; update existing deployments without it"
    [ -z "${COMPOSE_FILE:-}" ] && [ -z "${COMPOSE_PROJECT_NAME:-}" ] ||
        fail "--domain cannot be combined with explicit Compose selection"
    for file in compose.yaml compose.yml docker-compose.yaml docker-compose.yml; do
        [ ! -e "$file" ] || fail "--domain cannot replace an existing standard Compose file"
    done
    files=compose.standalone.yaml
    if [ ! -e "$files" ]; then need_compose=1; fi
    # The supplied hostname is stored in .env, not inherited from the shell.
    unset DESKFORGE_DOMAIN
elif [ -z "$files" ]; then
    if [ -n "${COMPOSE_FILE:-}" ] || dotenv_has COMPOSE_FILE; then
        : # explicit selection is handled by Compose
    else
        standard=0
        for file in compose.yaml compose.yml docker-compose.yaml docker-compose.yml; do
            if [ -f "$file" ]; then standard=1; fi
        done
        if [ -f compose.standalone.yaml ]; then
            [ "$standard" = 0 ] ||
                fail "both standard and standalone Compose files exist; set COMPOSE_FILE to select the deployment"
            files=compose.standalone.yaml
        elif [ "$standard" = 0 ]; then
            if [ -e .env ] && { [ -e data ] || [ -L data ] || dotenv_has DESKFORGE_DOMAIN; }; then
                fail "existing deployment configuration is missing; restore its Compose files"
            fi
            need_compose=1
        fi
    fi
fi

jwt_status=preserved
if [ ! -e .env ]; then
    # Never generate replacement keys for an existing deployment.
    if [ -n "$project" ] || [ -e data ] || [ -L data ]; then
        fail "existing data or container without .env; restore the original .env and encryption keys before starting"
    fi
    jwt_status=generated
    mfa_policy=${RUSTDESK_API_APP_REQUIRE_ADMIN_MFA:-true}
    case "$mfa_policy" in true|false) ;; *) fail "RUSTDESK_API_APP_REQUIRE_ADMIN_MFA must be true or false" ;; esac
fi

# Stage downloads privately and publish only new files, never overwrite.
if [ "$need_compose" = 1 ] || [ ! -e .env ]; then
    (
        umask 077
        tmp=$(mktemp -d .install.XXXXXX)
        trap 'rm -rf "$tmp"' EXIT
        trap 'exit 1' HUP INT TERM
        if [ "$need_compose" = 1 ]; then
            compose_name=compose.yaml
            if [ -n "$requested_domain" ]; then compose_name=compose.standalone.yaml; fi
            curl -fsSL "$BASE_URL/$compose_name" -o "$tmp/$compose_name"
            chmod 640 "$tmp/$compose_name"
            own_new "$tmp/$compose_name"
            ln -T "$tmp/$compose_name" "$compose_name"
        fi
        if [ ! -e .env ]; then
            curl -fsSL "$BASE_URL/.env.example" -o "$tmp/template"
            jwt=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
            [ "${#jwt}" -eq 64 ] || fail "could not generate JWT key"
            secret=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
            [ "${#secret}" -eq 64 ] && [ "$secret" != "$jwt" ] || fail "could not generate independent encryption key"
            sed -e '/^RUSTDESK_API_JWT_KEY=/d' -e '/^SECRET_ENCRYPTION_KEY=/d' -e '/^RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=/d' "$tmp/template" >"$tmp/.env"
            printf '\nRUSTDESK_API_JWT_KEY=%s\nSECRET_ENCRYPTION_KEY=%s\nRUSTDESK_API_APP_REQUIRE_ADMIN_MFA=%s\n' "$jwt" "$secret" "$mfa_policy" >>"$tmp/.env"
            if [ -n "$requested_domain" ]; then
                printf 'DESKFORGE_DOMAIN=%s\n' "$requested_domain" >>"$tmp/.env"
            fi
            chmod 600 "$tmp/.env"
            own_new "$tmp/.env"
            ln -T "$tmp/.env" .env
        fi
    )
fi

# Check the .env value using Compose's own dotenv parser; custom service
# overrides are the administrator's responsibility, not an installer policy.
compose() {
    if [ -n "$project" ]; then set -- --project-directory "$working_dir" -p "$project" "$@"; fi
    if [ -n "$files" ]; then
        env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA \
            COMPOSE_FILE="$files" COMPOSE_PATH_SEPARATOR=, docker compose --env-file .env "$@"
    else
        # Compose's default discovery includes compose.override.yaml.
        env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA \
            docker compose --env-file .env "$@"
    fi
}
compose config --quiet
values=$(compose config --environment) || fail "cannot read Compose environment"
printf '%s\n' "$values" | awk '
    /^RUSTDESK_API_JWT_KEY=/ {
        v=substr($0,index($0,"=")+1)
        valid=(v ~ /[^[:space:]]/ && v != "your-secret-jwt-key-change-this")
    }
    END { exit !valid }
' || fail "set a unique RUSTDESK_API_JWT_KEY in $INSTALL_DIR/.env before starting (existing file unchanged)"
printf '%s\n' "$values" | awk '
    /^SECRET_ENCRYPTION_KEY=/ {
        v=substr($0,index($0,"=")+1)
        valid=(v ~ /[^[:space:]]/)
    }
    END { exit !valid }
' || fail "set SECRET_ENCRYPTION_KEY in $INSTALL_DIR/.env before starting (existing file unchanged); restore the original key if one was used, otherwise generate one with openssl rand -hex 32"
domain=$(printf '%s\n' "$values" | awk '/^DESKFORGE_DOMAIN=/ {print substr($0,index($0,"=")+1)}')
unset values

# Append template additions as comments only, after a successful update.
# Keep the original file byte-for-byte in a private backup before replacement.
sync_env() (
    umask 077
    if [ -L .env ] || [ "$(stat -c %h .env)" != 1 ]; then
        printf 'DeskForge installer: .env is linked; skipping template synchronization\n' >&2
        exit 0
    fi
    tmp=$(mktemp -d .env-sync.XXXXXX) || exit 1
    trap 'rm -rf "$tmp"' EXIT
    trap 'exit 1' HUP INT TERM
    curl -fsSL "$BASE_URL/.env.example" -o "$tmp/template" || exit 1
    identity=$(stat -c '%d:%i:%h:%u:%g:%a' .env) || exit 1
    cp -p .env "$tmp/original" || exit 1
    # Count active and commented keys as present, including exported keys and
    # Compose's colon delimiter. Never evaluate values or uncomment defaults.
    awk '
        function key(line, k) {
            sub(/^[[:space:]]*/, "", line)
            sub(/^#[[:space:]]*/, "", line)
            sub(/^export[[:space:]]+/, "", line)
            if (line !~ /^[A-Za-z_][A-Za-z0-9_]*([[:space:]]*[:=]|[[:space:]]*$)/) return ""
            k=line
            sub(/[^A-Za-z0-9_].*$/, "", k)
            return k
        }
        FNR == NR { k=key($0); if (k != "") seen[k]=1; next }
        {
            line=$0
            sub(/\r$/, "", line)
            k=key(line)
            if (k == "" || seen[k] || line !~ /[=:]/) next
            seen[k]=1
            sub(/^[[:space:]]*#?[[:space:]]*/, "", line)
            print "#" line
        }
    ' "$tmp/original" "$tmp/template" >"$tmp/additions" || exit 1
    [ -s "$tmp/additions" ] || exit 0
    cp -p "$tmp/original" "$tmp/next" || exit 1
    printf '\n# New configuration options (inactive; see .env.example)\n' >>"$tmp/next" || exit 1
    cat "$tmp/additions" >>"$tmp/next" || exit 1
    cp -p "$tmp/original" "$tmp/backup" || exit 1
    chmod 600 "$tmp/backup" || exit 1
    # Do not overwrite an intervening edit or a replaced file.
    [ ! -L .env ] && [ "$(stat -c '%d:%i:%h:%u:%g:%a' .env)" = "$identity" ] &&
        cmp -s .env "$tmp/original" || exit 1
    suffix=$(printf '%s' "$tmp" | sed 's/.*\.//')
    backup=".env.bak.$(date -u +%Y%m%dT%H%M%SZ).$suffix"
    ln -T "$tmp/backup" "$backup" || exit 1
    mv -T "$tmp/next" .env || exit 1
    printf 'New inactive .env options added; backup: %s/%s\n' "$INSTALL_DIR" "$backup"
)

# New data directories are private to the deployment owner/group.
# Never re-own or chmod existing data.
if [ ! -e data ]; then
    (umask 007; mkdir -p data/server data/api data/uploads)
    own_new data data/server data/api data/uploads
fi
compose pull
compose up --no-build -d
if [ "$jwt_status" = preserved ]; then
    sync_env || printf 'DeskForge installer: could not synchronize .env template; existing values are unchanged\n' >&2
fi
printf '\nDeskForge started.\n\n'
if [ -n "$domain" ]; then
    printf 'Admin panel (configured): https://%s/admin/\n' "$domain"
else
    printf 'Admin panel (default): http://<server-ip>:21114/admin/\n'
fi
if [ -n "$project" ]; then printf 'Compose project:       %s\n' "$project"; fi
if [ -n "$files" ]; then printf 'Compose files:         %s\n' "$files"; fi
printf 'Login (default):       admin\n'
printf 'Install directory:     %s\n' "$INSTALL_DIR"
printf 'JWT secret:            %s in .env\n' "$jwt_status"
if [ "$jwt_status" = generated ]; then
    printf 'Secret encryption key: generated in .env (back up; do not rotate)\n'
    printf 'Administrator 2FA:    %s (set RUSTDESK_API_APP_REQUIRE_ADMIN_MFA in .env)\n' "$mfa_policy"
    if [ -z "$domain" ]; then
        printf 'Configure HTTPS before entering credentials or enrolling 2FA remotely.\n'
    else
        printf 'Ensure public DNS points to this host and TCP ports 80/443 are reachable for ACME.\n'
    fi
fi
printf '\nInitial admin password:\n'
quoted_dir=$(printf '%s' "$INSTALL_DIR" | sed "s/'/'\\\\''/g")
if [ -n "$files" ] || [ -n "${COMPOSE_FILE:-}" ] || dotenv_has COMPOSE_FILE || [ -n "$project" ]; then
    printf '  Inspect logs using the selected Compose project and files.\n'
else
    printf '  %sdocker compose --project-directory '\''%s'\'' logs | grep "Admin Password"\n' "$sudo_prefix" "$quoted_dir"
fi
