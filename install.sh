#!/bin/sh
# Install the published DeskForge image; preserve existing configuration values.
set -eu

INSTALL_DIR=${DESKFORGE_INSTALL_DIR:-/opt/stacks/deskforge}
BASE_URL=https://raw.githubusercontent.com/bashrusakh/DeskForge/main
RELEASE_REPOSITORY=bashrusakh/DeskForge
RELEASE_BASE=https://github.com/$RELEASE_REPOSITORY/releases
RAW_RELEASE_BASE=https://raw.githubusercontent.com/$RELEASE_REPOSITORY
RELEASE_METADATA_FILENAME=release-manifest.meta
fail() { printf 'DeskForge installer: %s\n' "$*" >&2; exit 1; }
usage() {
    printf '%s\n' \
        'Usage:' \
        '  install.sh [--domain hostname]' \
        '  install.sh --upgrade [--version vMAJOR.MINOR.PATCH] [--apply] [--dry-run] [--skip-backup]' \
        'Without --domain, install HTTP or update an existing deployment.' \
        'Use --domain for a fresh standalone HTTPS installation.' \
        '--upgrade prints a read-only upgrade plan; --apply performs it explicitly.' \
        '--skip-backup overrides the required pre-upgrade backup (reported; not recommended).'
}
quote_sh() {
    printf "'"
    printf '%s' "$1" | sed "s/'/'\\\\''/g"
    printf "'"
}
validate_stable_tag() {
    printf '%s\n' "$1" | LC_ALL=C awk '
        NR == 1 && length($0) <= 129 && /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/ { ok=1 }
        END { exit !(NR == 1 && ok) }
    '
}

mode=install
requested_domain=
upgrade_version=
upgrade_apply=0
upgrade_dry_run=0
upgrade_skip_backup=0
seen_domain=0
seen_version=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --help)
            [ "$#" -eq 1 ] || fail "usage: install.sh [--domain hostname] | install.sh --upgrade [--version vMAJOR.MINOR.PATCH] [--apply] [--dry-run] [--skip-backup]"
            usage
            exit 0 ;;
        --upgrade)
            [ "$mode" = install ] || fail "--upgrade specified more than once"
            mode=upgrade; shift ;;
        --domain)
            [ "$#" -ge 2 ] || fail "usage: install.sh [--domain hostname]"
            [ "$seen_domain" = 0 ] || fail "--domain specified more than once"
            seen_domain=1; requested_domain=$2; shift 2 ;;
        --version)
            [ "$#" -ge 2 ] || fail "--version requires a canonical stable vMAJOR.MINOR.PATCH tag"
            [ "$seen_version" = 0 ] || fail "--version specified more than once"
            seen_version=1; upgrade_version=$2; shift 2 ;;
        --apply)
            upgrade_apply=1; shift ;;
        --dry-run)
            upgrade_dry_run=1; shift ;;
        --skip-backup)
            upgrade_skip_backup=1; shift ;;
        *)
            fail "usage: install.sh [--domain hostname] | install.sh --upgrade [--version vMAJOR.MINOR.PATCH] [--apply] [--dry-run] [--skip-backup]" ;;
    esac
done

if [ "$mode" = upgrade ]; then
    [ "$seen_domain" = 0 ] || fail "--domain cannot be combined with --upgrade"
    [ "$upgrade_dry_run" = 0 ] || [ "$upgrade_apply" = 0 ] || fail "--apply and --dry-run cannot be combined"
    [ "$upgrade_skip_backup" = 0 ] || [ "$upgrade_apply" = 1 ] || fail "--skip-backup requires --apply"
    if [ "$seen_version" = 1 ]; then
        validate_stable_tag "$upgrade_version" || fail "--version must be a canonical stable vMAJOR.MINOR.PATCH tag"
    fi
else
    if [ "$seen_version" = 1 ] || [ "$upgrade_apply" = 1 ] || [ "$upgrade_dry_run" = 1 ] || [ "$upgrade_skip_backup" = 1 ]; then
        fail "usage: install.sh [--domain hostname] | install.sh --upgrade [--version vMAJOR.MINOR.PATCH] [--apply] [--dry-run] [--skip-backup]"
    fi
fi

if [ "$seen_domain" = 1 ]; then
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
    requested_domain=$(printf '%s' "$requested_domain" | LC_ALL=C tr 'A-Z' 'a-z')
fi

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

if [ "$mode" = upgrade ]; then
    [ -e "$INSTALL_DIR" ] || fail "upgrade requires an existing deployment directory $INSTALL_DIR"
    [ -d "$INSTALL_DIR" ] || fail "upgrade requires a directory at $INSTALL_DIR"
elif [ ! -e "$INSTALL_DIR" ]; then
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
if [ "$mode" = upgrade ]; then
    [ "$need_compose" = 0 ] || fail "upgrade requires an existing Compose deployment in $INSTALL_DIR"
    [ -e .env ] || fail "upgrade requires an existing .env file in $INSTALL_DIR"
    [ -f .env ] && [ ! -L .env ] && [ -r .env ] || fail "upgrade requires a regular, readable .env file (not a symlink) in $INSTALL_DIR"
fi
if [ ! -e .env ]; then
    # Never generate replacement keys for an existing deployment.
    if [ -n "$project" ] || [ -e data ] || [ -L data ]; then
        fail "existing data or container without .env; restore the original .env and encryption keys before starting"
    fi
    jwt_status=generated
    mfa_policy=${RUSTDESK_API_APP_REQUIRE_ADMIN_MFA:-true}
    case "$mfa_policy" in true|false) ;; *) fail "RUSTDESK_API_APP_REQUIRE_ADMIN_MFA must be true or false" ;; esac
fi

# Print one KEY<TAB>#commented line per template setting absent from the local
# .env. Active and commented keys count as present, including exported keys and
# Compose's colon delimiter. Values are never evaluated or uncommented; prose
# comments with key-like text are not assignments.
env_additions_raw() (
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
            print k "\t#" line
        }
    ' "$1" "$2"
)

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

# Print the shell command prefix used to invoke Compose for this deployment.
# It mirrors the runtime compose() wrapper, including the environment resets,
# so copy-pasted operational commands behave the same as the script.
compose_command_prefix() {
    prefix=
    if [ -n "$sudo_prefix" ]; then prefix=$sudo_prefix; fi
    prefix="${prefix}env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN"
    if [ -n "$files" ]; then
        prefix="$prefix COMPOSE_FILE=$(quote_sh "$files") COMPOSE_PATH_SEPARATOR=,"
    elif [ -n "${COMPOSE_FILE:-}" ]; then
        prefix="$prefix COMPOSE_FILE=$(quote_sh "$COMPOSE_FILE")"
        if [ -n "${COMPOSE_PATH_SEPARATOR:-}" ]; then
            prefix="$prefix COMPOSE_PATH_SEPARATOR=$(quote_sh "$COMPOSE_PATH_SEPARATOR")"
        fi
    fi
    prefix="$prefix docker compose --env-file .env"
    if [ -n "$project" ]; then
        prefix="$prefix --project-directory $(quote_sh "$working_dir") -p $(quote_sh "$project")"
    fi
    printf '%s' "$prefix"
}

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
    env_template=${1:-"$BASE_URL/.env.example"}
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
    case "$env_template" in
        /*) cp "$env_template" "$tmp/template" || exit 1 ;;
        *) curl -fsSL "$env_template" -o "$tmp/template" || exit 1 ;;
    esac
    identity=$(stat -c '%d:%i:%h:%u:%g:%a' .env) || exit 1
    original_id=${identity%:*:*:*:*}
    cp -p .env "$tmp/original" || exit 1
    env_additions_raw "$tmp/original" "$tmp/template" >"$tmp/additions.raw" || exit 1
    [ -s "$tmp/additions.raw" ] || exit 0
    cp -p "$tmp/original" "$tmp/next" || exit 1
    printf '\n# New configuration options (inactive; see .env.example)\n' >>"$tmp/next" || exit 1
    awk -F '\t' '{ sub(/^[^\t]*\t/, ""); print }' "$tmp/additions.raw" >>"$tmp/next" || exit 1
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

# --- Explicit upgrade -------------------------------------------------------
upgrade_template_for_file() {
    case "$1" in
        compose.yaml|compose.yml|docker-compose.yaml|docker-compose.yml) printf 'compose.yaml' ;;
        compose.standalone.yaml) printf 'compose.standalone.yaml' ;;
        *) return 1 ;;
    esac
}

upgrade_override_for_base() {
    case "$1" in
        compose.yaml) printf 'compose.override.yaml' ;;
        compose.yml) printf 'compose.override.yml' ;;
        docker-compose.yaml) printf 'docker-compose.override.yaml' ;;
        docker-compose.yml) printf 'docker-compose.override.yml' ;;
        *) return 1 ;;
    esac
}

upgrade_parse_image_ref() {
    ref=$1
    up_ref_digest=
    rest=$ref
    case "$rest" in
        *@*) up_ref_digest=${rest#*@}; rest=${rest%@*} ;;
    esac
    up_ref_tag=
    up_ref_repo=$rest
    last=${rest##*/}
    case "$last" in
        *:*)
            up_ref_tag=${last##*:}
            up_ref_repo=${rest%:*}
            ;;
    esac
}

upgrade_meta_get_decoded() {
    value=$(upgrade_meta_get "$1" "$2") || return 1
    printf '%s\n' "$value" | LC_ALL=C awk '
        BEGIN {
            nl=sprintf("%c", 10)
            cr=sprintf("%c", 13)
            bs=sprintf("%c", 92)
        }
        {
            s=$0
            out=""
            for (i=1; i<=length(s); i++) {
                c=substr(s, i, 1)
                if (c == bs && i < length(s)) {
                    n=substr(s, i+1, 1)
                    if (n == "n") { out=out nl; i++; continue }
                    if (n == "r") { out=out cr; i++; continue }
                    if (n == bs) { out=out bs; i++; continue }
                }
                out=out c
            }
            printf "%s", out
        }
    '
}

upgrade_sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sum=$(sha256sum "$1" 2>/dev/null | awk '{print $1}')
    elif command -v shasum >/dev/null 2>&1; then
        sum=$(shasum -a 256 "$1" 2>/dev/null | awk '{print $1}')
    elif command -v openssl >/dev/null 2>&1; then
        sum=$(openssl dgst -sha256 "$1" 2>/dev/null | awk '{print $NF}')
    else
        return 1
    fi
    [ "${#sum}" -eq 64 ] || return 1
    printf '%s\n' "$sum" | LC_ALL=C awk '/^[0-9a-f]+$/ { ok=1 } END { exit !ok }' || return 1
    printf 'sha256:%s\n' "$sum"
}

upgrade_meta_get() {
    awk -v prefix="$2=" '
        index($0, prefix) == 1 { print substr($0, length(prefix) + 1); found=1; exit }
        END { if (!found) exit 1 }
    ' "$1"
}

upgrade_meta_compose_sha() (
    count=$(upgrade_meta_get "$1" compose.count) || exit 1
    i=1
    while [ "$i" -le "$count" ]; do
        name=$(upgrade_meta_get "$1" "compose.$i.name") || exit 1
        if [ "$name" = "$2" ]; then
            upgrade_meta_get "$1" "compose.$i.sha256"
            exit $?
        fi
        i=$((i+1))
    done
    exit 1
)

upgrade_validate_metadata() {
    [ -f "$1" ] || { printf 'release metadata: %s is not a file\n' "$1" >&2; return 1; }
    LC_ALL=C awk '
        function fail(msg) { printf "release metadata: %s\n", msg > "/dev/stderr"; bad=1 }
        function req(key, pattern) {
            if (!(key in seen)) { fail("missing " key); return 0 }
            if (pattern != "" && seen[key] !~ pattern) { fail("invalid " key); return 0 }
            return 1
        }
        function valid_sha(value) {
            return value ~ /^sha256:/ && length(value) == 71 && substr(value, 8) ~ /^[0-9a-f]+$/
        }
        BEGIN { bad=0; cr=sprintf("%c", 13) }
        /^[[:space:]]*$/ { next }
        /^#/ { next }
        {
            if (index($0, cr) > 0) { fail("line " NR " contains a carriage return"); next }
            eq=index($0, "=")
            if (eq <= 1) { fail("line " NR " has no key=value"); next }
            key=substr($0, 1, eq-1)
            val=substr($0, eq+1)
            if (key !~ /^[a-z][a-z0-9_.]*$/) { fail("line " NR " has invalid key " key); next }
            if (key in seen) { fail("duplicate key " key); next }
            seen[key]=val
            allowed = (key ~ /^(format|format_version|manifest_version)$/ ||
                key ~ /^release\.(tag|version|commit|channel|release_notes_url|manifest_url)$/ ||
                key ~ /^image\.(repository|tag|digest)$/ ||
                key == "database.schema_version" ||
                key == "database.irreversible_migrations.count" ||
                key ~ /^database\.irreversible_migrations\.[1-9][0-9]*\.(version|summary)$/ ||
                key == "compose.count" ||
                key ~ /^compose\.[1-9][0-9]*\.(name|sha256)$/ ||
                key == "advisories.count" ||
                key ~ /^advisories\.[1-9][0-9]*\.(id|severity|summary|url)$/)
            if (!allowed) fail("unknown key " key)
        }
        END {
            if (bad) exit 1
            req("format", "^deskforge-release-metadata$")
            req("format_version", "^1$")
            req("manifest_version", "^1$")
            if (req("release.tag", "^v(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$")) {
                if (length(seen["release.tag"]) > 129) fail("invalid release.tag")
            }
            if (req("release.version", "^[0-9]+\\.[0-9]+\\.[0-9]+$") && ("release.tag" in seen)) {
                tag=seen["release.tag"]
                sub(/^v/, "", tag)
                if (tag != seen["release.version"]) fail("release.version does not match release.tag")
            }
            if (req("release.commit", "^[0-9a-f]+$")) {
                if (length(seen["release.commit"]) != 40) fail("invalid release.commit")
            }
            req("release.channel", "^stable$")
            req("release.release_notes_url", "^https://[^[:space:]]+$")
            if (("release.manifest_url" in seen) && seen["release.manifest_url"] !~ /^https:\/\/[^[:space:]]+$/) fail("invalid release.manifest_url")
            req("image.repository", "^[^[:space:]]+$")
            if ("image.tag" in seen) {
                if (seen["image.tag"] !~ /^[A-Za-z0-9_][A-Za-z0-9_.-]*$/ || length(seen["image.tag"]) > 128) fail("invalid image.tag")
            }
            if (("image.digest" in seen) && !valid_sha(seen["image.digest"])) fail("invalid image.digest")
            if (!("image.tag" in seen) && !("image.digest" in seen)) fail("image.tag or image.digest is required")
            req("database.schema_version", "^[1-9][0-9]*$")
            if (req("database.irreversible_migrations.count", "^(0|[1-9][0-9]*)$")) {
                mcount=seen["database.irreversible_migrations.count"] + 0
                for (i=1; i<=mcount; i++) {
                    req("database.irreversible_migrations." i ".version", "^[1-9][0-9]*$")
                    req("database.irreversible_migrations." i ".summary", ".+")
                }
            } else mcount=-1
            if (req("compose.count", "^(0|[1-9][0-9]*)$")) {
                ccount=seen["compose.count"] + 0
                if (ccount < 1) fail("compose.count must be positive")
                for (i=1; i<=ccount; i++) {
                    if (req("compose." i ".name", "^(compose\\.yaml|compose\\.standalone\\.yaml)$")) {
                        cname=seen["compose." i ".name"]
                        if (cname in cnames) fail("duplicate compose entry " cname)
                        cnames[cname]=1
                    }
                    if (req("compose." i ".sha256", "")) {
                        if (!valid_sha(seen["compose." i ".sha256"])) fail("invalid compose." i ".sha256")
                    }
                }
            } else ccount=-1
            if (req("advisories.count", "^(0|[1-9][0-9]*)$")) {
                acount=seen["advisories.count"] + 0
                for (i=1; i<=acount; i++) {
                    req("advisories." i ".id", ".+")
                    req("advisories." i ".severity", ".+")
                    req("advisories." i ".summary", ".+")
                    if (("advisories." i ".url" in seen) && seen["advisories." i ".url"] !~ /^https:\/\/[^[:space:]]+$/) fail("invalid advisories." i ".url")
                }
            } else acount=-1
            for (k in seen) {
                if (k ~ /^database\.irreversible_migrations\.[0-9]+\./) {
                    rest=substr(k, length("database.irreversible_migrations.") + 1)
                    idx=rest
                    sub(/\..*$/, "", idx)
                    if (mcount >= 0 && idx + 0 > mcount) fail("index out of range: " k)
                } else if (k ~ /^compose\.[0-9]+\./) {
                    rest=substr(k, length("compose.") + 1)
                    idx=rest
                    sub(/\..*$/, "", idx)
                    if (ccount >= 0 && idx + 0 > ccount) fail("index out of range: " k)
                } else if (k ~ /^advisories\.[0-9]+\./) {
                    rest=substr(k, length("advisories.") + 1)
                    idx=rest
                    sub(/\..*$/, "", idx)
                    if (acount >= 0 && idx + 0 > acount) fail("index out of range: " k)
                }
            }
            if (bad) exit 1
        }
    ' "$1"
}

upgrade_parse_file_list() {
    printf '%s\n' "$1" | awk -F, 'NF { for (i=1; i<=NF; i++) { f=$i; gsub(/^[[:space:]]+|[[:space:]]+$/, "", f); if (f != "") print f } }'
}

upgrade_dotenv_value() {
    [ -f .env ] || return 1
    awk -v name="$1" '
        function trim(value) {
            gsub(/^[[:space:]]+|[[:space:]]+$/, "", value)
            return value
        }
        BEGIN {
            pattern = "^[[:space:]]*(export[[:space:]]+)?" name "[[:space:]]*="
            q=sprintf("%c", 39)
        }
        $0 ~ pattern {
            line=$0
            sub(pattern, "", line)
            sub(/\r$/, "", line)
            line=trim(line)
            if ((substr(line,1,1) == "\"" && substr(line,length(line),1) == "\"") ||
                (substr(line,1,1) == q && substr(line,length(line),1) == q)) {
                line=substr(line,2,length(line)-2)
            }
            print line
            found=1
            exit
        }
        END { if (!found) exit 1 }
    ' .env
}

upgrade_file_in_deployment() {
    p=$1
    case "$p" in
        /*) dir=${p%/*} ;;
        *) dir=$(dirname "$p") ;;
    esac
    physical=$(CDPATH= cd -P "$dir" 2>/dev/null && pwd -P) || return 1
    [ "$physical" = "$(pwd -P)" ]
}

upgrade_image_from_file() {
    [ -r "$1" ] || return 1
    awk '
        function trim(value) {
            sub(/^[[:space:]]+/, "", value)
            sub(/[[:space:]]+$/, "", value)
            return value
        }
        /^[[:space:]]*image:[[:space:]]*/ {
            line=$0
            sub(/^[[:space:]]*image:[[:space:]]*/, "", line)
            sub(/[[:space:]]*#.*$/, "", line)
            line=trim(line)
            q=sprintf("%c", 39)
            if (length(line) >= 2 && ((substr(line,1,1) == "\"" && substr(line,length(line),1) == "\"") ||
                (substr(line,1,1) == q && substr(line,length(line),1) == q))) {
                line=substr(line,2,length(line)-2)
            }
            print line
            n++
        }
        END { exit (n == 1 ? 0 : 1) }
    ' "$1"
}

upgrade_resolve_files() {
    up_ordered_files_nl=
    up_managed_file=
    up_managed_destination=
    up_template_name=
    up_diff_file=
    up_managed_issue=
    up_additional_files_nl=
    up_files_display=
    up_managed_count=0
    up_diff_template=
    raw_list=
    if [ -n "$files" ]; then
        up_ordered_files_nl=$(upgrade_parse_file_list "$files")
    elif [ -n "${COMPOSE_FILE:-}" ]; then
        up_ordered_files_nl=$(upgrade_parse_file_list "$COMPOSE_FILE")
    elif dotenv_has COMPOSE_FILE; then
        raw_list=$(upgrade_dotenv_value COMPOSE_FILE 2>/dev/null || true)
        [ -z "$raw_list" ] || up_ordered_files_nl=$(upgrade_parse_file_list "$raw_list")
    else
        primary=
        for candidate in compose.yaml compose.yml docker-compose.yaml docker-compose.yml; do
            if [ -f "$candidate" ]; then primary=$candidate; break; fi
        done
        [ -n "$primary" ] || fail "upgrade requires an existing standard Compose file (compose.yaml or compose.standalone.yaml)"
        up_ordered_files_nl=$primary
        override=$(upgrade_override_for_base "$primary" 2>/dev/null || true)
        if [ -n "$override" ] && [ -f "$override" ]; then
            up_ordered_files_nl="$up_ordered_files_nl
$override"
        fi
    fi
    if [ -z "$up_ordered_files_nl" ]; then
        fail "upgrade cannot identify the deployment Compose files"
    fi
    while IFS= read -r f; do
        [ -n "$f" ] || continue
        base=${f##*/}
        tmpl=$(upgrade_template_for_file "$base" 2>/dev/null || true)
        if [ -n "$tmpl" ] && upgrade_file_in_deployment "$f"; then
            up_managed_count=$((up_managed_count+1))
            if [ "$up_managed_count" -gt 1 ]; then
                up_managed_issue="multiple standard Compose files are selected; select one explicitly"
                up_managed_file=
                up_template_name=
                [ -n "$up_diff_file" ] || { up_diff_file=$f; up_diff_template=$tmpl; }
            elif [ -L "$f" ] || [ ! -f "$f" ]; then
                up_managed_issue="managed Compose file $f is missing or not a regular, non-symlink file"
                [ -n "$up_diff_file" ] || { up_diff_file=$f; up_diff_template=$tmpl; }
                up_managed_file=
                up_template_name=
            else
                links=$(stat -c %h "$f" 2>/dev/null || echo 0)
                up_managed_file=$base
                up_template_name=$tmpl
                up_diff_file=$base
                up_diff_template=$tmpl
                if [ "$links" != 1 ]; then
                    up_managed_issue="managed Compose file $f is hard-linked; refusing to overwrite it"
                    up_managed_file=
                    up_template_name=
                fi
            fi
        else
            if [ -n "$up_additional_files_nl" ]; then
                up_additional_files_nl="$up_additional_files_nl
$f"
            else
                up_additional_files_nl=$f
            fi
            if [ -f "$f" ] && [ ! -L "$f" ] && [ -z "$up_diff_file" ]; then
                up_diff_file=$f
                if ! up_diff_template=$(upgrade_template_for_file "$base"); then
                    up_diff_template=compose.yaml
                fi
            fi
        fi
    done <<EOF
$up_ordered_files_nl
EOF
    if [ -z "$up_managed_file" ]; then
        [ -n "$up_managed_issue" ] || up_managed_issue="no standard managed Compose file was identified"
        if [ -z "$up_diff_file" ] || [ ! -r "$up_diff_file" ]; then
            first_file=$(printf '%s\n' "$up_ordered_files_nl" | awk 'NF{print; exit}')
            if [ -n "$first_file" ] && [ -r "$first_file" ]; then
                up_diff_file=$first_file
                if ! up_diff_template=$(upgrade_template_for_file "${first_file##*/}"); then
                    up_diff_template=compose.yaml
                fi
            fi
        fi
        [ -n "$up_template_name" ] || up_template_name=${up_diff_template:-compose.yaml}
    fi
    if [ -z "$up_managed_issue" ] && [ -n "$up_managed_file" ]; then
        # A managed file is safe to compare and (when it matches the previous
        # release template) replace.
        [ -r "$up_managed_file" ] || fail "cannot read $up_managed_file"
        case "$up_managed_file" in
            /*) up_managed_destination=$up_managed_file ;;
            *) up_managed_destination="$INSTALL_DIR/$up_managed_file" ;;
        esac
    fi
    [ -n "$up_template_name" ] || up_template_name=compose.yaml
    up_files_display=$(printf '%s\n' "$up_ordered_files_nl" | awk 'NF{ if (out != "") out=out ", "; out=out $0 } END{ print out }')
    up_additional_display=$(printf '%s\n' "$up_additional_files_nl" | awk 'NF{ if (out != "") out=out ", "; out=out $0 } END{ print out }')
}

upgrade_have_sha256() {
    command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 || command -v openssl >/dev/null 2>&1
}

upgrade_load_release_metadata() {
    upgrade_have_sha256 || fail "upgrade requires sha256sum, shasum or openssl to verify the release templates"
    up_meta="$up_tmp/target.meta"
    if [ -n "$upgrade_version" ]; then
        meta_url="$RELEASE_BASE/download/$upgrade_version/$RELEASE_METADATA_FILENAME"
    else
        meta_url="$RELEASE_BASE/latest/download/$RELEASE_METADATA_FILENAME"
    fi
    curl -fsSL "$meta_url" -o "$up_meta" || fail "cannot read the published release metadata ($meta_url)"
    [ -s "$up_meta" ] || fail "the published release metadata is empty"
    upgrade_validate_metadata "$up_meta" || fail "the published release metadata is invalid or uses an unsupported format"
    up_target_tag=$(upgrade_meta_get "$up_meta" release.tag) || fail "release metadata has no release.tag"
    if [ -n "$upgrade_version" ] && [ "$up_target_tag" != "$upgrade_version" ]; then
        fail "release metadata tag $up_target_tag does not match requested --version $upgrade_version"
    fi
    validate_stable_tag "$up_target_tag" || fail "release metadata has a non-canonical stable tag"
    up_target_version=$(upgrade_meta_get "$up_meta" release.version) || fail "release metadata has no release.version"
    up_target_commit=$(upgrade_meta_get "$up_meta" release.commit) || fail "release metadata has no release.commit"
    up_target_channel=$(upgrade_meta_get "$up_meta" release.channel) || fail "release metadata has no release.channel"
    up_target_notes_url=$(upgrade_meta_get "$up_meta" release.release_notes_url) || fail "release metadata has no release_notes_url"
    up_target_manifest_url=$(upgrade_meta_get "$up_meta" release.manifest_url 2>/dev/null || true)
    [ -n "$up_target_manifest_url" ] || up_target_manifest_url="$RELEASE_BASE/download/$up_target_tag/release-manifest.json"
    up_image_repo=$(upgrade_meta_get "$up_meta" image.repository) || fail "release metadata has no image.repository"
    up_image_tag=$(upgrade_meta_get "$up_meta" image.tag 2>/dev/null || true)
    up_image_digest=$(upgrade_meta_get "$up_meta" image.digest 2>/dev/null || true)
    up_schema=$(upgrade_meta_get "$up_meta" database.schema_version) || fail "release metadata has no database.schema_version"
    up_migr_count=$(upgrade_meta_get "$up_meta" database.irreversible_migrations.count) || fail "release metadata has no irreversible migration count"
    up_adv_count=$(upgrade_meta_get "$up_meta" advisories.count) || fail "release metadata has no advisory count"
}

upgrade_fetch_release_templates() {
    up_target_template="$up_tmp/target-compose"
    curl -fsSL "$RAW_RELEASE_BASE/$up_target_tag/$up_template_name" -o "$up_target_template" ||
        fail "cannot download the $up_target_tag $up_template_name template"
    [ -s "$up_target_template" ] || fail "the downloaded $up_template_name template is empty"
    up_target_compose_sha=$(upgrade_sha256 "$up_target_template") || fail "cannot hash the downloaded $up_template_name template"
    up_manifest_compose_sha=$(upgrade_meta_compose_sha "$up_meta" "$up_template_name" 2>/dev/null || true)
    [ -n "$up_manifest_compose_sha" ] || fail "release metadata has no Compose baseline for $up_template_name"
    [ "$up_target_compose_sha" = "$up_manifest_compose_sha" ] ||
        fail "the downloaded $up_template_name template does not match the release manifest baseline"
    up_target_compose_sha=$up_manifest_compose_sha
    up_env_template="$up_tmp/env-template"
    curl -fsSL "$RAW_RELEASE_BASE/$up_target_tag/.env.example" -o "$up_env_template" ||
        fail "cannot download the $up_target_tag .env.example template"
    [ -s "$up_env_template" ] || fail "the downloaded .env.example template is empty"
}

upgrade_detect_deployment() {
    up_container_id=$(compose ps -a -q rustdesk 2>/dev/null | awk 'NF{print; exit}' || true)
    up_container_running=
    up_current_version=
    up_current_version_source=
    up_current_image_id=
    up_current_image_ref=
    up_current_digests=
    if [ -n "$up_container_id" ]; then
        up_container_running=$(docker inspect --format '{{.State.Running}}' "$up_container_id" 2>/dev/null || true)
        up_current_image_id=$(docker inspect --format '{{.Image}}' "$up_container_id" 2>/dev/null || true)
        up_current_image_ref=$(docker inspect --format '{{.Config.Image}}' "$up_container_id" 2>/dev/null || true)
        if [ "$up_container_running" = true ]; then
            up_current_version=$(docker exec "$up_container_id" cat /app/resources/version 2>/dev/null | tr -d '\r\n' || true)
            if [ -n "$up_current_version" ]; then up_current_version_source="running container"; fi
        fi
        if [ -n "$up_current_image_id" ]; then
            up_current_digests=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$up_current_image_id" 2>/dev/null |
                awk 'NF{printf "%s%s", sep, $0; sep=" "}' || true)
        fi
    fi
    up_compose_images=$(compose config --images 2>/dev/null) || up_compose_images=
    up_image_count=$(printf '%s\n' "$up_compose_images" | awk 'NF{n++} END{print n+0}')
    up_local_image_ref=
    up_image_source=
    if [ "$up_image_count" = 1 ]; then
        up_local_image_ref=$(printf '%s\n' "$up_compose_images" | awk 'NF{print; exit}')
        up_image_source="compose config --images"
    elif [ "$up_image_count" = 0 ]; then
        img_file=
        if [ -n "$up_managed_file" ]; then img_file=$up_managed_file
        elif [ -n "$up_diff_file" ]; then img_file=$up_diff_file
        fi
        if [ -n "$img_file" ]; then
            candidate=$(upgrade_image_from_file "$img_file" 2>/dev/null || true)
            case "$candidate" in
                ''|*'$'*) ;;
                *) up_local_image_ref=$candidate; up_image_source="Compose file" ;;
            esac
        fi
    fi
    if [ -n "$up_local_image_ref" ]; then
        up_current_local_image_id=$(docker image inspect --format '{{.Id}}' "$up_local_image_ref" 2>/dev/null || true)
        if [ -z "$up_current_digests" ]; then
            up_current_digests=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$up_local_image_ref" 2>/dev/null |
                awk 'NF{printf "%s%s", sep, $0; sep=" "}' || true)
        fi
    else
        up_current_local_image_id=
    fi

    # Use a pinned tag as the current release when the running container
    # version is unavailable.
    upgrade_parse_image_ref "$up_local_image_ref"
    current_version_from_image=
    case "$up_ref_tag" in
        v[0-9]*) current_version_from_image=$up_ref_tag ;;
        [0-9]*) current_version_from_image="v$up_ref_tag" ;;
    esac
    if [ -n "$current_version_from_image" ] && ! validate_stable_tag "$current_version_from_image"; then
        current_version_from_image=
    fi
    up_prev_version_candidate=
    if validate_stable_tag "$up_current_version" 2>/dev/null; then
        up_prev_version_candidate=$up_current_version
    elif [ -z "$up_current_version" ] && [ -n "$current_version_from_image" ]; then
        up_prev_version_candidate=$current_version_from_image
    fi
    up_previous_image_ref=${up_local_image_ref:-$up_current_image_ref}
    up_previous_image_id=${up_current_local_image_id:-$up_current_image_id}
    up_previous_digests=$up_current_digests
}

upgrade_resolve_previous_metadata() {
    up_prev_known=0
    up_prev_meta=
    up_prev_compose_sha=
    up_prev_network_used=0
    if [ -n "$up_prev_version_candidate" ]; then
        if [ "$up_prev_version_candidate" = "$up_target_tag" ]; then
            cp "$up_meta" "$up_tmp/prev.meta" || fail "cannot copy release metadata for comparison"
            up_prev_meta="$up_tmp/prev.meta"
            up_prev_known=1
        else
            up_prev_network_used=1
            prev_url="$RELEASE_BASE/download/$up_prev_version_candidate/$RELEASE_METADATA_FILENAME"
            if curl -fsSL "$prev_url" -o "$up_tmp/prev.meta" 2>/dev/null &&
                [ -s "$up_tmp/prev.meta" ] &&
                upgrade_validate_metadata "$up_tmp/prev.meta" 2>/dev/null; then
                prev_tag=$(upgrade_meta_get "$up_tmp/prev.meta" release.tag 2>/dev/null || true)
                if [ "$prev_tag" = "$up_prev_version_candidate" ]; then
                    up_prev_meta="$up_tmp/prev.meta"
                    up_prev_known=1
                fi
            fi
        fi
        if [ "$up_prev_known" = 1 ]; then
            up_prev_compose_sha=$(upgrade_meta_compose_sha "$up_prev_meta" "$up_template_name" 2>/dev/null || true)
        fi
    fi
}

upgrade_classify_compose() {
    up_upstream_unchanged=0
    if [ -n "$up_prev_compose_sha" ] && [ "$up_target_compose_sha" = "$up_prev_compose_sha" ]; then
        up_upstream_unchanged=1
    fi

    if [ -n "$up_managed_file" ] && [ -z "$up_managed_issue" ]; then
        if cmp -s "$up_managed_file" "$up_target_template"; then
            up_compose_decision=target
        else
            local_compose_sha=$(upgrade_sha256 "$up_managed_file") || fail "cannot hash the local Compose file"
            if [ -n "$up_prev_compose_sha" ] && [ "$local_compose_sha" = "$up_prev_compose_sha" ]; then
                up_compose_decision=previous
            else
                up_compose_decision=customized
            fi
        fi
    else
        up_compose_decision=customized
    fi
    up_compose_diff=
    if [ "$up_compose_decision" != target ]; then
        diff_file=${up_managed_file:-$up_diff_file}
        if [ -z "$diff_file" ] || [ ! -r "$diff_file" ]; then
            fail "cannot read the local Compose file for comparison"
        fi
        diff_status=0
        diff -u --label "$diff_file" --label "$up_template_name (target $up_target_tag)" \
            "$diff_file" "$up_target_template" >"$up_tmp/compose.diff" 2>/dev/null || diff_status=$?
        [ "$diff_status" -le 1 ] || fail "cannot produce the Compose difference"
        up_compose_diff="$up_tmp/compose.diff"
    fi
}

upgrade_classify_image() {
    if [ -n "$up_image_digest" ]; then
        up_pull_ref="$up_image_repo@$up_image_digest"
    else
        [ -n "$up_image_tag" ] || fail "release metadata has no image digest or tag"
        up_pull_ref="$up_image_repo:$up_image_tag"
    fi

    up_apply_image_ref=
    if [ "$up_compose_decision" = previous ]; then
        target_template_image=$(upgrade_image_from_file "$up_target_template" 2>/dev/null || true)
        case "$target_template_image" in
            ''|*'$'*) up_apply_image_ref= ;;
            *) up_apply_image_ref=$target_template_image ;;
        esac
        current_managed_image=$(upgrade_image_from_file "$up_managed_file" 2>/dev/null || true)
        if [ -n "$up_local_image_ref" ] && [ -n "$current_managed_image" ] &&
            [ "$up_local_image_ref" != "$current_managed_image" ]; then
            up_additional_image_mismatch=1
        else
            up_additional_image_mismatch=0
        fi
    else
        up_apply_image_ref=$up_local_image_ref
        up_additional_image_mismatch=0
    fi
    upgrade_parse_image_ref "$up_apply_image_ref"
    up_image_compatible=0
    up_image_retag=0
    up_image_issue=
    if [ -z "$up_apply_image_ref" ]; then
        up_image_issue="cannot determine the image reference Compose will run"
    elif [ "$up_additional_image_mismatch" = 1 ]; then
        up_image_issue="a Compose override changes the image reference; merge the template manually"
    elif [ "$up_ref_repo" != "$up_image_repo" ]; then
        up_image_issue="local Compose image repository $up_ref_repo differs from target $up_image_repo"
    elif [ -n "$up_ref_digest" ]; then
        if [ -n "$up_image_digest" ] && [ "$up_ref_digest" = "$up_image_digest" ]; then
            up_image_compatible=1
            up_image_retag=0
        elif [ -n "$up_image_digest" ]; then
            up_image_issue="local Compose pins image digest $up_ref_digest, not target $up_image_digest"
        else
            up_image_issue="local Compose pins image digest $up_ref_digest, but the target release manifest has no digest (expected $up_image_repo:${up_image_tag:-$up_target_version})"
        fi
    else
        effective_tag=${up_ref_tag:-latest}
        case "$effective_tag" in
            latest|stable)
                up_image_compatible=1
                up_image_retag=1
                ;;
            *)
                if { [ -n "$up_image_tag" ] && [ "$effective_tag" = "$up_image_tag" ]; } ||
                    [ "$effective_tag" = "$up_target_version" ]; then
                    up_image_compatible=1
                    up_image_retag=1
                else
                    if [ -n "$up_image_digest" ]; then
                        up_image_issue="local Compose pins image tag $effective_tag; target is $up_image_repo:${up_image_tag:-$up_target_version} ($up_image_digest)"
                    else
                        up_image_issue="local Compose pins image tag $effective_tag; target is $up_image_repo:${up_image_tag:-$up_target_version}"
                    fi
                fi
                ;;
        esac
    fi

    up_apply_allowed=1
    up_apply_block_reason=
    if [ "$up_image_compatible" != 1 ]; then
        up_apply_allowed=0
        up_apply_block_reason=$up_image_issue
    fi
    if [ "$up_compose_decision" = customized ]; then
        if [ -n "$up_managed_issue" ]; then
            if [ "$up_apply_allowed" = 1 ]; then
                up_apply_allowed=0
                up_apply_block_reason="$up_managed_issue; merge the Compose template manually"
            fi
        elif [ "$up_upstream_unchanged" != 1 ]; then
            if [ "$up_apply_allowed" = 1 ]; then
                up_apply_allowed=0
                if [ -z "$up_prev_compose_sha" ]; then
                    up_apply_block_reason="the local Compose file is customized or unknown and the previous release template could not be verified; merge the diff manually"
                else
                    up_apply_block_reason="the local Compose file is customized and the target template changed; merge the diff manually"
                fi
            fi
        fi
    fi
}

upgrade_compute_environment() {
    up_env_linked=0
    if [ -L .env ] || [ "$(stat -c %h .env 2>/dev/null || echo 1)" != 1 ]; then
        up_env_linked=1
    fi
    up_env_additions=0
    up_env_keys=
    if [ "$up_env_linked" = 0 ]; then
        env_additions_raw .env "$up_env_template" >"$up_tmp/env-additions" ||
            fail "cannot compare .env with the target template"
        up_env_additions=$(awk 'END{print NR+0}' "$up_tmp/env-additions")
        up_env_keys=$(awk -F '\t' 'NF{print $1}' "$up_tmp/env-additions")
    fi
}

upgrade_prepare() {
    upgrade_load_release_metadata
    upgrade_resolve_files
    upgrade_fetch_release_templates
    upgrade_detect_deployment
    upgrade_resolve_previous_metadata
    upgrade_classify_compose
    upgrade_classify_image
    upgrade_compute_environment
}

upgrade_print_plan() {
    printf 'DeskForge upgrade plan (read-only; nothing was changed)\n\n'
    printf 'Target release:\n'
    printf '  Tag:                 %s\n' "$up_target_tag"
    printf '  Version:             %s\n' "$up_target_version"
    printf '  Commit:              %s\n' "$up_target_commit"
    printf '  Channel:             %s\n' "$up_target_channel"
    printf '  Image repository:    %s\n' "$up_image_repo"
    if [ -n "$up_image_tag" ]; then printf '  Image tag:           %s\n' "$up_image_tag"; fi
    if [ -n "$up_image_digest" ]; then printf '  Image digest:        %s\n' "$up_image_digest"; fi
    printf '  Release notes:       %s\n' "$up_target_notes_url"
    printf '  Manifest:            %s\n' "$up_target_manifest_url"
    printf '\nCurrent deployment:\n'
    printf '  Install directory:   %s\n' "$INSTALL_DIR"
    if [ -n "$project" ]; then
        printf '  Compose project:     %s\n' "$project"
    else
        printf '  Compose project:     (Compose default)\n'
    fi
    printf '  Project directory:   %s\n' "$working_dir"
    printf '  Compose files:       %s\n' "$up_files_display"
    display_current_image=${up_local_image_ref:-$up_current_image_ref}
    if [ -n "$display_current_image" ]; then
        printf '  Current image:       %s\n' "$display_current_image"
        if [ -n "$up_current_local_image_id" ]; then printf '  Current image ID:    %s\n' "$up_current_local_image_id"; fi
        if [ -n "$up_current_digests" ]; then printf '  Current digest(s):   %s\n' "$up_current_digests"; fi
        if [ -n "$up_image_source" ]; then printf '  Image source:        %s\n' "$up_image_source"; fi
    else
        printf '  Current image:       unknown (not determinable)\n'
    fi
    if [ -n "$up_current_version" ]; then
        printf '  Current version:     %s (%s)\n' "$up_current_version" "${up_current_version_source:-reported}"
    elif [ -n "$up_prev_version_candidate" ]; then
        printf '  Current version:     %s (from image reference)\n' "$up_prev_version_candidate"
    else
        printf '  Current version:     unknown (not determinable)\n'
    fi
    if [ -n "$up_additional_display" ]; then
        printf '  Additional Compose files (operator-owned, left untouched): %s\n' "$up_additional_display"
    fi
    printf '\nCompose:\n'
    printf '  Managed file:        %s\n' "${up_managed_file:-none}"
    printf '  Target template:     %s at %s\n' "$up_template_name" "$up_target_tag"
    case "$up_compose_decision" in
        target)
            printf '  Decision:            matches target tag template exactly (no Compose file change)\n' ;;
        previous)
            printf '  Decision:            matches previous release template (safe to replace with target template on --apply)\n' ;;
        *)
            if [ "$up_apply_allowed" = 1 ]; then
                printf '  Decision:            customized or unknown (never overwritten; target template is unchanged from the previous release, so --apply will keep this file unchanged)\n'
            else
                printf '  Decision:            customized or unknown (never overwritten; --apply will refuse and stop before changes)\n'
            fi ;;
    esac
    if [ -n "$up_managed_issue" ]; then printf '  Note:                %s\n' "$up_managed_issue"; fi
    if [ -n "$up_compose_diff" ]; then
        printf '  Unified diff vs target template:\n'
        sed 's/^/    /' "$up_compose_diff"
    fi
    printf '\nEnvironment:\n'
    printf '  Target template:     %s/%s/.env.example\n' "$RAW_RELEASE_BASE" "$up_target_tag"
    if [ "$up_env_linked" = 1 ]; then
        printf '  Additions:           skipped (.env is linked; existing file is not modified)\n'
    elif [ "$up_env_additions" -gt 0 ]; then
        printf '  Additions:           %s key(s) absent from .env; appended as inactive comments only on --apply:\n' "$up_env_additions"
        printf '%s\n' "$up_env_keys" | awk 'NF{ print "    - " $0 }'
    else
        printf '  Additions:           none\n'
    fi
    printf '  Existing values and active settings are never activated or replaced.\n'
    printf '\nDatabase and backup:\n'
    printf '  Expected schema:     %s\n' "$up_schema"
    printf '  Current schema:      unknown (not read; this plan does not open the database)\n'
    printf '  Irreversible migrations in target:\n'
    if [ "$up_migr_count" = 0 ]; then
        printf '    - none\n'
    else
        i=1
        while [ "$i" -le "$up_migr_count" ]; do
            mv=$(upgrade_meta_get "$up_meta" "database.irreversible_migrations.$i.version")
            ms=$(upgrade_meta_get_decoded "$up_meta" "database.irreversible_migrations.$i.summary") ||
                fail "cannot read irreversible migration summary $i"
            printf '    - %s: %s\n' "$mv" "$ms"
            i=$((i+1))
        done
    fi
    printf '  Migrations run automatically when the API starts. Irreversible migrations\n'
    printf '  (for example schema 309 drops users.is_admin) cannot be undone by changing\n'
    printf '  the image back; restore the pre-upgrade backup before starting the previous\n'
    printf '  image after a schema migration.\n'
    printf '  Backup:              REQUIRED before changes (explicit --skip-backup overrides it)\n'
    printf '  Backup destination:  %s/data/backups/upgrade-%s-<UTC timestamp>/server-backup.zip\n' "$INSTALL_DIR" "$up_target_tag"
    printf '  Rollback copies:     %s/data/backups/upgrade-%s-<UTC timestamp>/files/ (.env and Compose copies, mode 0600)\n' "$INSTALL_DIR" "$up_target_tag"
    printf '  Backup coverage:     local data, configuration, database and the local artifact root; S3 artifact storage is not included.\n'
    if [ -z "$up_current_local_image_id" ]; then
        printf '  Note:                the current image is not present locally; --apply requires it for the pre-upgrade backup (or --skip-backup)\n'
    fi
    printf '\nAdvisories:\n'
    if [ "$up_adv_count" = 0 ]; then
        printf '  none\n'
    else
        i=1
        while [ "$i" -le "$up_adv_count" ]; do
            aid=$(upgrade_meta_get_decoded "$up_meta" "advisories.$i.id") ||
                fail "cannot read advisory $i id"
            asev=$(upgrade_meta_get_decoded "$up_meta" "advisories.$i.severity") ||
                fail "cannot read advisory $i severity"
            asum=$(upgrade_meta_get_decoded "$up_meta" "advisories.$i.summary") ||
                fail "cannot read advisory $i summary"
            aurl=$(upgrade_meta_get_decoded "$up_meta" "advisories.$i.url" 2>/dev/null || true)
            printf '  - [%s] %s: %s' "$asev" "$aid" "$asum"
            if [ -n "$aurl" ]; then printf ' (%s)' "$aurl"; fi
            printf '\n'
            i=$((i+1))
        done
    fi
    printf '  Release notes:       %s\n' "$up_target_notes_url"
    printf '\nApply will:\n'
    if [ "$up_apply_allowed" != 1 ]; then
        printf '  Refuse before making any change: %s\n' "$up_apply_block_reason"
        printf '  Merge the shown template changes manually, then rerun the plan and apply.\n'
    else
        printf '  1. Create and verify a pre-upgrade server backup archive (unless --skip-backup)\n'
        printf '  2. Copy the current .env and Compose files privately for rollback\n'
        case "$up_compose_decision" in
            previous) printf '  3. Replace %s with the target template\n' "$up_managed_destination" ;;
            customized) printf '  3. Keep the customized Compose file %s unchanged\n' "${up_managed_file:-$up_diff_file}" ;;
            *) printf '  3. Leave the Compose file unchanged\n' ;;
        esac
        printf '  4. Append target .env.example additions as inactive comments only\n'
        printf '  5. Pull %s and pin it to %s\n' "$up_pull_ref" "$up_apply_image_ref"
        printf '  6. Recreate the deployment with the existing project and Compose files; wait for health\n'
        printf '  7. Verify served /api/version and commit against the target; report schema expectations\n'
        printf '  8. Print rollback instructions (no automatic rollback)\n'
    fi
    prev_network_note=
    if [ "$up_prev_network_used" = 1 ]; then prev_network_note=' and the previous release metadata'; fi
    printf '\nNetwork: this plan read only the tag-pinned release metadata, .env.example and\n'
    printf 'Compose template from GitHub%s; no image was pulled and no container or\n' "$prev_network_note"
    printf 'deployment file was changed.\n'
    if [ "$upgrade_apply" = 0 ]; then
        printf '\nRun again with --apply to perform this upgrade.\n'
    fi
}

upgrade_print_rollback() {
    printf '\nRollback instructions (manual; nothing is reverted automatically):\n'
    if [ "$up_backup_created" = 1 ]; then
        printf '  Backup archive:        %s\n' "$up_backup_path"
    else
        printf '  Backup archive:        NOT CREATED (--skip-backup override)\n'
    fi
    printf '  Rollback file copies:  %s/files\n' "$up_rollback_dir"
    printf '  Rollback record:       %s/rollback.txt\n' "$up_rollback_dir"
    printf '  Previous image ref:    %s\n' "${up_previous_image_ref:-unknown}"
    printf '  Previous image ID:     %s\n' "${up_previous_image_id:-unknown}"
    if [ -n "$up_previous_digests" ]; then
        printf '  Previous image digest: %s\n' "$up_previous_digests"
    else
        printf '  Previous image digest: unknown\n'
    fi
    printf '  Target schema:         %s (migrations run at API startup)\n' "$up_schema"
    cmd=$(compose_command_prefix)
    printf '\n  1. Stop the deployment:\n'
    printf '     cd %s && %s down\n' "$(quote_sh "$INSTALL_DIR")" "$cmd"
    printf '  2. Restore the previous .env / Compose file copies (if they changed):\n'
    printf '     cp -p %s %s\n' "$(quote_sh "$up_rollback_dir/files/.env")" "$(quote_sh "$INSTALL_DIR/.env")"
    if [ -n "$up_managed_destination" ] && [ "$up_compose_changed" = 1 ]; then
        printf '     cp -p %s %s\n' "$(quote_sh "$up_rollback_dir/files/$up_managed_basename")" "$(quote_sh "$up_managed_destination")"
    fi
    printf '  3. Restore the previous image at the Compose image reference:\n'
    if [ -n "$up_previous_image_id" ]; then
        printf '     docker tag %s %s\n' "$(quote_sh "$up_previous_image_id")" "$(quote_sh "${up_previous_image_ref:-$up_apply_image_ref}")"
    elif [ -n "$up_previous_image_ref" ]; then
        printf '     docker pull %s\n' "$(quote_sh "$up_previous_image_ref")"
        printf '     # If the reference is a floating tag, supply the previous image digest instead.\n'
    else
        printf '     # Previous image identity was unknown; supply the previous image or digest.\n'
    fi
    if [ "$up_backup_created" = 1 ]; then
        rel_backup=${up_backup_path#"$INSTALL_DIR"/}
        printf '  4. If a database migration ran, restore the backup BEFORE starting the old image\n'
        printf '     (the /deployment mount is required for the archive path):\n'
        printf '     cd %s && %s run --rm --no-deps --entrypoint /app/apimain rustdesk restore %s --dry-run\n' \
            "$(quote_sh "$INSTALL_DIR")" "$cmd" "$(quote_sh "/deployment/$rel_backup")"
        printf '     cd %s && %s run --rm --no-deps --entrypoint /app/apimain rustdesk restore %s\n' \
            "$(quote_sh "$INSTALL_DIR")" "$cmd" "$(quote_sh "/deployment/$rel_backup")"
        printf '     Do not skip the restore after an irreversible schema migration.\n'
    else
        printf '  4. No pre-upgrade backup archive exists (--skip-backup); restore your own backup\n'
        printf '     before starting the old image if a migration ran.\n'
    fi
    printf '  5. Start the previous deployment:\n'
    printf '     cd %s && %s up --no-build -d\n' "$(quote_sh "$INSTALL_DIR")" "$cmd"
    printf '\n  Re-pinning only the image or tag is NOT enough after a schema migration:\n'
    printf '  restore the pre-upgrade backup and data first; older binaries may not read a\n'
    printf '  newer schema.\n'
}

upgrade_fail_after_change() {
    printf 'DeskForge upgrade: %s\n' "$*" >&2
    upgrade_print_rollback >&2
    exit 1
}

upgrade_resolve_api_base() {
    mapping=
    if [ -n "$domain" ]; then
        mapping=$(compose port rustdesk 443 2>/dev/null | awk 'NF{print; exit}' || true)
        [ -n "$mapping" ] || return 1
        port=${mapping##*:}
        case "$port" in ''|*[!0-9]*) return 1 ;; esac
        if [ "$port" = 443 ]; then
            printf 'https://%s' "$domain"
        else
            printf 'https://%s:%s' "$domain" "$port"
        fi
    else
        mapping=$(compose port rustdesk 21114 2>/dev/null | awk 'NF{print; exit}' || true)
        [ -n "$mapping" ] || return 1
        case "$mapping" in
            *:*) host=${mapping%:*}; port=${mapping##*:} ;;
            *) host=0.0.0.0; port=$mapping ;;
        esac
        case "$port" in ''|*[!0-9]*) return 1 ;; esac
        case "$host" in
            ''|0.0.0.0|'::'|'[::]') host=127.0.0.1 ;;
            '['*']') ;;
            *:*) host="[$host]" ;;
        esac
        printf 'http://%s:%s' "$host" "$port"
    fi
}

upgrade_http_get() {
    curl -fsS --max-time 5 "$1" 2>/dev/null
}

upgrade_verify() {
    api_base=$(upgrade_resolve_api_base) ||
        upgrade_fail_after_change "cannot determine the published API port for verification (compose port); verify /api/version manually"
    up_served_commit=
    up_verified_commit=0
    body=
    status=
    health=
    attempts=0
    while [ "$attempts" -lt 90 ]; do
        attempts=$((attempts+1))
        cid=$(compose ps -a -q rustdesk 2>/dev/null | awk 'NF{print; exit}' || true)
        status=
        health=
        if [ -n "$cid" ]; then
            status=$(docker inspect --format '{{.State.Status}}' "$cid" 2>/dev/null || true)
            health=$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$cid" 2>/dev/null || true)
            if [ "$status" = exited ] || [ "$status" = dead ]; then
                upgrade_fail_after_change "the upgraded container is $status before verification"
            fi
            if [ "$health" = unhealthy ]; then
                upgrade_fail_after_change "the upgraded container became unhealthy during verification"
            fi
            if [ "$status" = running ] && [ -n "$up_target_image_id" ]; then
                running_image_id=$(docker inspect --format '{{.Image}}' "$cid" 2>/dev/null || true)
                if [ "$running_image_id" != "$up_target_image_id" ]; then
                    upgrade_fail_after_change "the running container image ID ${running_image_id:-unknown} does not match the target image ID $up_target_image_id"
                fi
            fi
        fi
        if [ "$status" = running ] && [ "$health" = healthy ]; then
            body=$(upgrade_http_get "$api_base/api/version" || true)
            if [ -n "$body" ] &&
                printf '%s' "$body" | grep -Fq '"code":0' &&
                printf '%s' "$body" | grep -Fq "\"data\":\"$up_target_tag\""; then
                admin_body=$(upgrade_http_get "$api_base/api/admin/config/admin" || true)
                if [ -n "$admin_body" ]; then
                    if printf '%s' "$admin_body" | grep -Fq '"version":'; then
                        if ! printf '%s' "$admin_body" | grep -Fq "\"version\":\"$up_target_tag\""; then
                            upgrade_fail_after_change "served /api/admin/config/admin version does not match target $up_target_tag"
                        fi
                    fi
                    if printf '%s' "$admin_body" | grep -Fq '"beta":true'; then
                        upgrade_fail_after_change "served image reports a beta marker for stable target $up_target_tag"
                    fi
                    served_commit=$(printf '%s\n' "$admin_body" | awk '{
                        if (match($0, /"commit":"[0-9a-f]+"/)) {
                            print substr($0, RSTART + 10, RLENGTH - 11); exit
                        }
                    }')
                    case "$served_commit" in
                        ''|*[!0-9a-f]*) served_commit= ;;
                    esac
                    if [ -n "$served_commit" ]; then
                        commit_ok=0
                        case "$up_target_commit" in "$served_commit"*) commit_ok=1 ;; esac
                        if [ "${#served_commit}" -ge 7 ] && [ "${#served_commit}" -le 40 ] && [ "$commit_ok" = 1 ]; then
                            up_served_commit=$served_commit
                            up_verified_commit=1
                        else
                            upgrade_fail_after_change "served commit $served_commit does not match target commit $up_target_commit"
                        fi
                    fi
                fi
                return 0
            fi
        fi
        sleep 2 || break
    done
    detail="status=${status:-unknown} health=${health:-unknown}"
    if [ -n "$body" ]; then detail="$detail served_version=$body"; fi
    upgrade_fail_after_change "verification timed out after 180s ($detail); check the deployment with docker compose ps and logs"
}

upgrade_apply_changes() {
    if [ "$up_apply_allowed" != 1 ]; then
        printf 'DeskForge upgrade: refusing to apply: %s\n' "$up_apply_block_reason" >&2
        if [ -n "$up_compose_diff" ]; then
            printf 'Compose decision and pending diff:\n' >&2
            sed 's/^/  /' "$up_compose_diff" >&2
        fi
        fail "no changes were made"
    fi
    if [ "$upgrade_skip_backup" != 1 ] && [ -z "$up_current_local_image_id" ]; then
        fail "the current image ${up_previous_image_ref:-unknown} is not present locally; the pre-upgrade backup cannot run (pull the current image or use --skip-backup)"
    fi
    upgrade_create_rollback_dir
    upgrade_create_backup
    upgrade_copy_rollback_files
    upgrade_replace_compose
    upgrade_sync_env_template
    upgrade_pull_and_tag_image
    compose up --no-build -d || upgrade_fail_after_change "failed to start the upgraded deployment"
    upgrade_verify
    upgrade_print_summary
}

upgrade_create_rollback_dir() {
    umask 077
    up_backup_base="$INSTALL_DIR/data/backups"
    up_stamp=$(date -u +%Y%m%dT%H%M%SZ)
    up_rollback_dir="$up_backup_base/upgrade-$up_target_tag-$up_stamp"
    if [ ! -d "$INSTALL_DIR/data" ]; then
        mkdir "$INSTALL_DIR/data" || fail "cannot create $INSTALL_DIR/data"
        chmod 700 "$INSTALL_DIR/data" || :
        own_new "$INSTALL_DIR/data"
    fi
    if [ ! -d "$up_backup_base" ]; then
        mkdir "$up_backup_base" || fail "cannot create $up_backup_base"
        chmod 700 "$up_backup_base" || :
        own_new "$up_backup_base"
    fi
    mkdir "$up_rollback_dir" || fail "cannot create rollback directory $up_rollback_dir"
    chmod 700 "$up_rollback_dir" || fail "cannot secure rollback directory $up_rollback_dir"
    own_new "$up_rollback_dir"
    up_backup_path="$up_rollback_dir/server-backup.zip"
    up_backup_created=0
    up_compose_changed=0
    up_managed_basename=
    if [ -n "$up_managed_file" ]; then up_managed_basename=${up_managed_file##*/}; fi

    {
        printf 'target_tag=%s\n' "$up_target_tag"
        printf 'target_version=%s\n' "$up_target_version"
        printf 'target_commit=%s\n' "$up_target_commit"
        printf 'target_schema=%s\n' "$up_schema"
        printf 'started_at=%s\n' "$up_stamp"
        printf 'previous_image_ref=%s\n' "${up_previous_image_ref:-}"
        printf 'previous_image_id=%s\n' "${up_previous_image_id:-}"
        printf 'previous_digests=%s\n' "${up_previous_digests:-}"
        printf 'compose_decision=%s\n' "$up_compose_decision"
    } >"$up_rollback_dir/rollback.txt" || {
        rm -rf "$up_rollback_dir" || :
        fail "cannot write rollback metadata"
    }
    chmod 600 "$up_rollback_dir/rollback.txt" || fail "cannot secure rollback metadata"
    own_new "$up_rollback_dir/rollback.txt"
}

upgrade_create_backup() {
    if [ "$upgrade_skip_backup" = 1 ]; then
        printf 'DeskForge upgrade: WARNING: --skip-backup: no pre-upgrade server backup archive was created.\n' >&2
        return 0
    fi
    up_backup_tmp="$up_rollback_dir/.server-backup.tmp"
    up_backup_log="$up_tmp/backup.log"
    if compose run --rm --no-deps -T --pull never --entrypoint /app/apimain rustdesk backup --out - \
        >"$up_backup_tmp" 2>"$up_backup_log"; then
        :
    else
        backup_status=$?
        rm -f "$up_backup_tmp" || :
        rm -rf "$up_rollback_dir" || :
        printf 'DeskForge upgrade: pre-upgrade backup failed (exit %s); no changes were made.\n' "$backup_status" >&2
        if [ -s "$up_backup_log" ]; then sed 's/^/  /' "$up_backup_log" >&2; fi
        printf '  If the running release has no local backup command, create a backup with the documented procedure or rerun with --skip-backup after your own backup.\n' >&2
        exit 1
    fi
    if [ ! -s "$up_backup_tmp" ]; then
        rm -f "$up_backup_tmp" || :
        rm -rf "$up_rollback_dir" || :
        fail "the pre-upgrade backup archive is empty; no changes were made"
    fi
    backup_magic=$(od -An -tx1 -N4 "$up_backup_tmp" | tr -d ' \n') || backup_magic=
    if [ "$backup_magic" != "504b0304" ]; then
        rm -f "$up_backup_tmp" || :
        rm -rf "$up_rollback_dir" || :
        fail "the pre-upgrade backup is not a complete ZIP archive; no changes were made"
    fi
    mv "$up_backup_tmp" "$up_backup_path" || {
        rm -rf "$up_rollback_dir" || :
        fail "cannot store the pre-upgrade backup archive; no changes were made"
    }
    chmod 600 "$up_backup_path" || fail "cannot secure the pre-upgrade backup archive"
    own_new "$up_backup_path"
    up_backup_created=1
}

upgrade_copy_rollback_file() {
    src=$1
    dest="$up_rollback_dir/files/$2"
    cp -p "$src" "$dest" || fail "cannot copy $src for rollback"
    chmod 600 "$dest" || fail "cannot secure rollback copy $dest"
}

upgrade_copy_rollback_files() {
    mkdir "$up_rollback_dir/files" || fail "cannot create rollback file directory"
    chmod 700 "$up_rollback_dir/files" || fail "cannot secure rollback file directory"
    own_new "$up_rollback_dir/files"
    upgrade_copy_rollback_file .env .env
    while IFS= read -r f; do
        [ -n "$f" ] || continue
        [ -f "$f" ] && [ ! -L "$f" ] || continue
        dest_name=${f##*/}
        [ -e "$up_rollback_dir/files/$dest_name" ] && continue
        upgrade_copy_rollback_file "$f" "$dest_name"
    done <<EOF
$up_ordered_files_nl
EOF
    if [ -n "$up_managed_file" ] && [ ! -e "$up_rollback_dir/files/$up_managed_basename" ]; then
        upgrade_copy_rollback_file "$up_managed_file" "$up_managed_basename"
    fi
}

upgrade_replace_compose() {
    if [ "$up_compose_decision" = previous ]; then
        managed=$up_managed_file
        rollback_copy="$up_rollback_dir/files/$up_managed_basename"
        if [ -L "$managed" ] || [ ! -f "$managed" ]; then
            upgrade_fail_after_change "managed Compose file changed during the upgrade; refusing to overwrite it"
        fi
        current_compose_sha=$(upgrade_sha256 "$managed") ||
            upgrade_fail_after_change "cannot hash $managed before replacement"
        if [ "$current_compose_sha" != "$up_prev_compose_sha" ]; then
            upgrade_fail_after_change "managed Compose file changed after the plan; refusing to overwrite it"
        fi
        identity=$(stat -c '%d:%i:%h:%u:%g:%a' "$managed" 2>/dev/null) ||
            upgrade_fail_after_change "cannot inspect $managed before replacement"
        mode=$(stat -c '%a' "$managed") || upgrade_fail_after_change "cannot read the mode of $managed"
        uid_gid=$(stat -c '%u:%g' "$managed") || upgrade_fail_after_change "cannot read the owner of $managed"
        if [ -L "$managed" ] || [ ! -f "$managed" ] || ! cmp -s "$managed" "$rollback_copy"; then
            upgrade_fail_after_change "managed Compose file changed during the upgrade; refusing to overwrite it"
        fi
        managed_dir=$(dirname "$managed")
        tmp_next=$(mktemp "$managed_dir/.compose-upgrade.XXXXXX") ||
            upgrade_fail_after_change "cannot create a temporary Compose file"
        cp "$up_target_template" "$tmp_next" || {
            rm -f "$tmp_next" || :
            upgrade_fail_after_change "cannot stage the target Compose template"
        }
        chmod "$mode" "$tmp_next" || {
            rm -f "$tmp_next" || :
            upgrade_fail_after_change "cannot set Compose file permissions"
        }
        if [ "$(id -u)" -eq 0 ]; then
            chown "$uid_gid" "$tmp_next" || {
                rm -f "$tmp_next" || :
                upgrade_fail_after_change "cannot set Compose file ownership"
            }
        fi
        if [ -L "$managed" ] || [ ! -f "$managed" ] ||
            [ "$(stat -c '%d:%i:%h:%u:%g:%a' "$managed" 2>/dev/null)" != "$identity" ] ||
            ! cmp -s "$managed" "$rollback_copy"; then
            rm -f "$tmp_next" || :
            upgrade_fail_after_change "managed Compose file changed during the upgrade; refusing to overwrite it"
        fi
        mv -f "$tmp_next" "$managed" || {
            rm -f "$tmp_next" || :
            upgrade_fail_after_change "cannot replace $managed"
        }
        up_compose_changed=1
        cmp -s "$managed" "$up_target_template" ||
            upgrade_fail_after_change "replaced Compose file does not match the target template"
        printf 'Compose:               replaced %s with the target template\n' "$managed"
    elif [ "$up_compose_decision" = customized ]; then
        printf 'Compose:               customized file kept unchanged (%s)\n' "${up_managed_file:-$up_diff_file}"
    else
        printf 'Compose:               already matches the target template (no change)\n'
    fi
}

upgrade_sync_env_template() {
    if [ "$up_env_linked" = 1 ]; then
        printf 'DeskForge upgrade: .env is linked; template additions skipped (existing file unchanged)\n' >&2
        return 0
    fi
    if sync_env "$up_env_template" >"$up_tmp/env-sync.out" 2>"$up_tmp/env-sync.err"; then
        if [ -s "$up_tmp/env-sync.out" ]; then sed 's/^/  /' "$up_tmp/env-sync.out"; fi
    else
        if [ -s "$up_tmp/env-sync.err" ]; then sed 's/^/  /' "$up_tmp/env-sync.err" >&2; fi
        upgrade_fail_after_change "could not synchronize the .env template"
    fi
}

upgrade_pull_and_tag_image() {
    if [ -n "$up_previous_image_ref" ]; then
        previous_id_now=$(docker image inspect --format '{{.Id}}' "$up_previous_image_ref" 2>/dev/null || true)
        if [ -n "$previous_id_now" ]; then up_previous_image_id=$previous_id_now; fi
    fi
    docker pull "$up_pull_ref" || upgrade_fail_after_change "cannot pull target image $up_pull_ref"
    target_image_id=$(docker image inspect --format '{{.Id}}' "$up_pull_ref" 2>/dev/null || true)
    case "$target_image_id" in
        ''|*[!0-9a-zA-Z:._-]*) upgrade_fail_after_change "cannot verify the pulled target image $up_pull_ref" ;;
    esac
    if [ "$up_image_retag" = 1 ]; then
        docker tag "$target_image_id" "$up_apply_image_ref" ||
            upgrade_fail_after_change "cannot tag target image as $up_apply_image_ref"
        tagged_id=$(docker image inspect --format '{{.Id}}' "$up_apply_image_ref" 2>/dev/null || true)
        [ "$tagged_id" = "$target_image_id" ] ||
            upgrade_fail_after_change "local image $up_apply_image_ref does not resolve to the pulled target image"
    else
        existing_id=$(docker image inspect --format '{{.Id}}' "$up_apply_image_ref" 2>/dev/null || true)
        [ "$existing_id" = "$target_image_id" ] ||
            upgrade_fail_after_change "local image $up_apply_image_ref does not resolve to the pulled target image"
    fi
    up_target_image_id=$target_image_id
    printf 'Image:                 pulled %s and pinned it to %s\n' "$up_pull_ref" "$up_apply_image_ref"
}

upgrade_print_summary() {
    printf '\nDeskForge upgraded.\n\n'
    printf 'Target release:        %s (%s, commit %s)\n' "$up_target_tag" "$up_target_version" "$up_target_commit"
    printf 'Compose:               '
    case "$up_compose_decision" in
        previous) printf 'replaced %s with target template\n' "$up_managed_destination" ;;
        customized) printf 'customized file kept unchanged (%s)\n' "${up_managed_file:-$up_diff_file}" ;;
        *) printf 'already matched target template (no change)\n' ;;
    esac
    if [ "$up_env_linked" = 1 ]; then
        printf 'Environment:           additions skipped (.env is linked)\n'
    elif [ "$up_env_additions" -gt 0 ]; then
        printf 'Environment:           %s inactive option(s) added as comments\n' "$up_env_additions"
    else
        printf 'Environment:           no template additions\n'
    fi
    if [ "$up_backup_created" = 1 ]; then
        printf 'Backup:                %s\n' "$up_backup_path"
    else
        printf 'Backup:                NOT CREATED (--skip-backup override; restore your own backup on rollback)\n'
    fi
    printf 'Rollback copies:       %s/files\n' "$up_rollback_dir"
    printf 'Previous image:        %s (ID %s)\n' "${up_previous_image_ref:-unknown}" "${up_previous_image_id:-unknown}"
    printf 'Upgraded image:        %s (ID %s)\n' "$up_apply_image_ref" "$up_target_image_id"
    printf 'Health:                healthy\n'
    printf 'Served version:        %s (matches target)\n' "$up_target_tag"
    if [ "$up_verified_commit" = 1 ]; then
        printf 'Served commit:         %s (matches target)\n' "$up_served_commit"
    else
        printf 'Served commit:         not verified (public config check unavailable)\n'
    fi
    printf 'Schema:                target expects %s; migrations run at API startup; the live schema\n' "$up_schema"
    printf '                       was not read by this command. Verify with `apimain config-doctor`\n'
    printf '                       (or Admin UI > Server > Upgrade).\n'
    upgrade_print_rollback
}

run_upgrade() {
    up_tmp=$(mktemp -d) || fail "cannot create a temporary directory for the upgrade"
    trap 'rm -rf "$up_tmp"' EXIT
    trap 'exit 1' HUP INT TERM
    upgrade_prepare
    if [ "$upgrade_apply" = 1 ]; then
        upgrade_apply_changes
    else
        upgrade_print_plan
    fi
}

if [ "$mode" = upgrade ]; then
    run_upgrade
    exit 0
fi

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
printf '  cd %s && %s logs | grep "Admin Password"\n' \
    "$(quote_sh "$INSTALL_DIR")" "$(compose_command_prefix)"
