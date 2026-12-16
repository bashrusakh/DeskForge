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

# Existing containers record the actual project directory, project and ordered
# Compose files. Match directories by identity so deployments started through
# a symlink are found from the physical path or another symlink too. Reuse the
# recorded values, including overrides and manually chosen project names.
# Refuse ambiguous deployments rather than creating another project and volumes.
project=
files=
need_compose=0
physical_dir=$(pwd -P)
working_dir=$physical_dir
containers=$(docker ps -a \
    --filter "label=com.docker.compose.service=rustdesk" \
    --format '{{.Label "com.docker.compose.project.working_dir"}}|{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.project.config_files"}}') ||
    fail "cannot inspect existing Compose deployments"
newline='
'
deployments=$(
    printf '%s\n' "$containers" |
    while IFS= read -r container; do
        recorded_dir=${container%%|*}
        rest=${container#*|}
        project_name=${rest%%|*}
        config_files=${rest#*|}
        case "$recorded_dir" in /*) ;; *) continue ;; esac
        if [ "$recorded_dir" != "$physical_dir" ]; then
            resolved_dir=$(CDPATH= cd -P "$recorded_dir" 2>/dev/null && pwd -P) || continue
            [ "$resolved_dir" = "$physical_dir" ] || continue
        fi
        printf '%s|%s|%s\n' "$recorded_dir" "$project_name" "$config_files"
    done
)
deployments=$(printf '%s\n' "$deployments" | sort -u)
case "$deployments" in
    *"$newline"*) fail "multiple existing Compose configurations; update the intended project manually" ;;
    ?*)
        recorded_dir=${deployments%%|*}
        rest=${deployments#*|}
        project=${rest%%|*}
        files=${rest#*|}
        [ "$deployments" != "$recorded_dir" ] &&
        [ "$rest" != "$project" ] &&
        [ "$rest" != "$files" ] &&
        [ -n "$recorded_dir" ] && [ -n "$project" ] && [ -n "$files" ] ||
            fail "incomplete Compose deployment labels; update manually"
        working_dir=$recorded_dir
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
        env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN \
            COMPOSE_FILE="$files" COMPOSE_PATH_SEPARATOR=, docker compose --env-file .env "$@"
    else
        # Compose's default discovery includes compose.override.yaml.
        env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN \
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
    tmp=
    backup=
    next_id=
    original_id=
    current_id=
    backup_created=0
    committed=0
    cleanup() {
        status=$?
        trap - EXIT HUP INT TERM
        keep_backup=0
        if [ "$committed" = 1 ]; then
            keep_backup=1
        else
            current_id=$(stat -c '%d:%i' .env 2>/dev/null) || current_id=
            if [ -L .env ] || [ ! -f .env ] ||
                [ -z "$original_id" ] || [ -z "$current_id" ] ||
                [ "$current_id" != "$original_id" ]; then
                keep_backup=1
            fi
        fi
        if [ -n "$backup" ] && [ "$keep_backup" != 1 ]; then
            if [ "$backup_created" = 1 ]; then
                rm -f "$backup" || :
            elif [ -n "$tmp" ] && [ -e "$backup" ] && [ -e "$tmp/backup" ]; then
                b_id=$(stat -c '%d:%i' "$backup" 2>/dev/null) || b_id=
                t_id=$(stat -c '%d:%i' "$tmp/backup" 2>/dev/null) || t_id=
                if [ -n "$b_id" ] && [ "$b_id" = "$t_id" ]; then rm -f "$backup" || :; fi
            fi
        fi
        if [ -n "$tmp" ]; then rm -rf "$tmp" || :; fi
        exit "$status"
    }
    trap cleanup EXIT
    trap 'exit 1' HUP INT TERM
    if [ -L .env ]; then
        printf 'DeskForge installer: .env is linked; skipping template synchronization\n' >&2
        exit 0
    fi
    links=$(stat -c %h .env) || {
        printf 'DeskForge installer: cannot inspect .env; skipping template synchronization\n' >&2
        exit 1
    }
    case "$links" in
        1) ;;
        ''|*[!0-9]*)
            printf 'DeskForge installer: cannot inspect .env; skipping template synchronization\n' >&2
            exit 1 ;;
        *)
            printf 'DeskForge installer: .env is linked; skipping template synchronization\n' >&2
            exit 0 ;;
    esac
    tmp=$(mktemp -d .env-sync.XXXXXX) || exit 1
    curl -fsSL "$BASE_URL/.env.example" -o "$tmp/template" || exit 1
    identity=$(stat -c '%d:%i:%h:%u:%g:%a' .env) || exit 1
    original_id=${identity%:*:*:*:*}
    cp -p .env "$tmp/original" || exit 1
    # Count active and commented keys as present, including exported keys and
    # Compose's colon delimiter. Never evaluate values or uncomment defaults.
    # Prose comments with key-like text are not assignments.
    awk '
        function key(line,    commented, spaced, k, rest) {
            sub(/\r$/, "", line)
            sub(/^[[:space:]]+/, "", line)
            commented=0
            spaced=0
            if (substr(line, 1, 1) == "#") {
                commented=1
                line=substr(line, 2)
                if (line ~ /^[[:space:]]/) spaced=1
                sub(/^[[:space:]]+/, "", line)
            }
            sub(/^export[[:space:]]+/, "", line)
            if (line !~ /^[A-Za-z_][A-Za-z0-9_]*/) return ""
            match(line, /^[A-Za-z_][A-Za-z0-9_]*/)
            k=substr(line, 1, RLENGTH)
            rest=substr(line, RLENGTH + 1)
            if (rest ~ /^[[:space:]]*:/) {
                if (commented && spaced) return ""
            } else if (rest ~ /^[[:space:]]*=/) {
                if (commented && spaced && rest ~ /^[[:space:]]/) return ""
            } else {
                return ""
            }
            return k
        }
        FNR == NR { k=key($0); if (k != "") seen[k]=1; next }
        {
            line=$0
            sub(/\r$/, "", line)
            k=key(line)
            if (k == "" || seen[k]) next
            seen[k]=1
            sub(/^[[:space:]]*#?[[:space:]]*/, "", line)
            print "#" line
        }
    ' "$tmp/original" "$tmp/template" >"$tmp/additions" || exit 1
    [ -s "$tmp/additions" ] || exit 0
    cp -p "$tmp/original" "$tmp/next" || exit 1
    printf '\n# New configuration options (inactive; see .env.example)\n' >>"$tmp/next" || exit 1
    cat "$tmp/additions" >>"$tmp/next" || exit 1
    next_id=$(stat -c '%d:%i' "$tmp/next") || exit 1
    cp -p "$tmp/original" "$tmp/backup" || exit 1
    chmod 600 "$tmp/backup" || exit 1
    suffix=$(printf '%s' "$tmp" | sed 's/.*\.//')
    backup=".env.bak.$(date -u +%Y%m%dT%H%M%SZ).$suffix"
    if ln -T "$tmp/backup" "$backup"; then
        backup_created=1
    else
        backup=
        exit 1
    fi
    # Best-effort recheck immediately before replacement; POSIX sh has no atomic CAS.
    [ ! -L .env ] && [ -f .env ] && [ ! -d .env ] &&
        [ "$(stat -c '%d:%i:%h:%u:%g:%a' .env)" = "$identity" ] &&
        cmp -s .env "$tmp/original" || exit 1
    mv -f "$tmp/next" .env || exit 1
    [ ! -L .env ] && [ -f .env ] &&
        [ "$(stat -c '%d:%i' .env)" = "$next_id" ] || exit 1
    committed=1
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
quote_sh() {
    printf "'"
    printf '%s' "$1" | sed "s/'/'\\\\''/g"
    printf "'"
}
if [ -n "$files" ] || [ -n "${COMPOSE_FILE:-}" ] || dotenv_has COMPOSE_FILE || [ -n "$project" ]; then
    compose_env=
    if [ -n "$files" ]; then
        compose_env="COMPOSE_FILE=$(quote_sh "$files") COMPOSE_PATH_SEPARATOR=,"
    elif [ -n "${COMPOSE_FILE:-}" ]; then
        compose_env="COMPOSE_FILE=$(quote_sh "$COMPOSE_FILE")"
        if [ -n "${COMPOSE_PATH_SEPARATOR:-}" ]; then
            compose_env="$compose_env COMPOSE_PATH_SEPARATOR=$(quote_sh "$COMPOSE_PATH_SEPARATOR")"
        fi
    fi
    compose_args="--env-file .env"
    if [ -n "$project" ]; then
        compose_args="$compose_args --project-directory $(quote_sh "$working_dir") -p $(quote_sh "$project")"
    fi
    if [ -n "$compose_env" ] && [ -n "$sudo_prefix" ]; then
        compose_cmd="${sudo_prefix}env $compose_env "
    elif [ -n "$compose_env" ]; then
        compose_cmd="$compose_env "
    else
        compose_cmd=$sudo_prefix
    fi
    printf '  cd %s && %sdocker compose %s logs | grep "Admin Password"\n' \
        "$(quote_sh "$INSTALL_DIR")" "$compose_cmd" "$compose_args"
else
    printf '  %sdocker compose --project-directory %s logs | grep "Admin Password"\n' \
        "$sudo_prefix" "$(quote_sh "$INSTALL_DIR")"
fi
