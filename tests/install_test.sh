#!/bin/sh
# Installer contract tests: stub downloads/daemon operations, use real Compose
# for config parsing when available. Run in a disposable directory.
set -eu
# Run baseline cases independently of how the test harness itself was invoked.
unset SUDO_UID SUDO_GID RUSTDESK_API_APP_REQUIRE_ADMIN_MFA SECRET_ENCRYPTION_KEY DESKFORGE_DOMAIN COMPOSE_FILE COMPOSE_PATH_SEPARATOR COMPOSE_PROJECT_NAME ENV_TEMPLATE STAT_FAIL MV_FAIL MV_NOOP MV_VANISH
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
trap 'exit 1' HUP INT TERM
mkdir "$TMP/bin"
export ROOT TMP
REAL_DOCKER=$(command -v docker || true)
REAL_STAT=$(command -v stat || true)
REAL_MV=$(command -v mv || true)
export REAL_DOCKER REAL_STAT REAL_MV
cat >"$TMP/bin/curl" <<'EOF'
#!/bin/sh
[ "${DOWNLOAD_FAIL:-0}" = 0 ] || exit 1
url=
out=
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o) out=$2; shift 2 ;;
        --max-time) shift 2 ;;
        -*) shift ;;
        *) url=$1; shift ;;
    esac
done
[ -n "$url" ] || exit 1
case "$url" in
    https://raw.githubusercontent.com/bashrusakh/DeskForge/main/compose.yaml)
        [ "${COMPOSE_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "$ROOT/compose.yaml" "$out" ;;
    https://raw.githubusercontent.com/bashrusakh/DeskForge/main/compose.standalone.yaml)
        [ "${COMPOSE_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "$ROOT/compose.standalone.yaml" "$out" ;;
    https://raw.githubusercontent.com/bashrusakh/DeskForge/main/.env.example)
        [ "${ENV_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "${ENV_TEMPLATE:-$ROOT/.env.example}" "$out" ;;
    https://github.com/bashrusakh/DeskForge/releases/latest/download/release-manifest.meta)
        [ -n "${LATEST_META:-}" ] || exit 1
        [ "${LATEST_META_FAIL:-0}" = 0 ] || exit 1
        cp "$LATEST_META" "$out" ;;
    https://github.com/bashrusakh/DeskForge/releases/download/*/release-manifest.meta)
        tag=${url#https://github.com/bashrusakh/DeskForge/releases/download/}
        tag=${tag%/release-manifest.meta}
        file=
        if [ -n "${META_DIR:-}" ] && [ -f "$META_DIR/$tag.meta" ]; then
            file="$META_DIR/$tag.meta"
        elif [ -n "${TARGET_TAG:-}" ] && [ "$tag" = "$TARGET_TAG" ]; then
            file=${TARGET_META:-}
        elif [ -n "${PREV_TAG:-}" ] && [ "$tag" = "$PREV_TAG" ]; then
            file=${PREV_META:-}
        fi
        [ -n "$file" ] && [ -f "$file" ] || exit 1
        cp "$file" "$out" ;;
    https://raw.githubusercontent.com/bashrusakh/DeskForge/*)
        rest=${url#https://raw.githubusercontent.com/bashrusakh/DeskForge/}
        [ -n "${UPGRADE_RAW_DIR:-}" ] && [ -f "$UPGRADE_RAW_DIR/$rest" ] || exit 1
        cp "$UPGRADE_RAW_DIR/$rest" "$out" ;;
    */api/version)
        [ "${API_FAIL:-0}" = 0 ] || exit 1
        printf '{"code":0,"message":"success","data":"%s"}\n' "${SERVED_VERSION:-${TARGET_TAG:-}}" ;;
    */api/admin/config/admin)
        [ "${CONFIG_API_FAIL:-0}" = 0 ] || exit 1
        beta=false
        [ "${SERVED_BETA:-false}" = true ] && beta=true
        printf '{"code":0,"message":"success","data":{"beta":%s,"commit":"%s","title":"DeskForge","version":"%s"}}\n' \
            "$beta" "${SERVED_COMMIT:-}" "${SERVED_VERSION:-${TARGET_TAG:-}}" ;;
    *) exit 1 ;;
esac
EOF
# DEPLOYMENT_LABELS contains one container per line with fields
# service|working_dir|project|config_files.
cat >"$TMP/bin/docker" <<'EOF'
#!/bin/sh
printf '%s|%s|%s\n' "$PWD" "${RUSTDESK_API_JWT_KEY-<unset>}" "$*" >>"$TMP/log"
printf '%s|%s\n' "${COMPOSE_FILE-<unset>}" "$*" >>"$TMP/selection"
# The installer must not let an exported encryption key mask a missing .env key.
case "$*" in
    'compose --env-file '*) [ "${SECRET_ENCRYPTION_KEY+x}" != x ] || exit 1 ;;
esac
case "${1:-}" in
    ps)
        shift
        has_all=0
        has_service=0
        want_service=
        has_working_dir=0
        want_working_dir=
        format=
        apply_filter() {
            case "$1" in
                label=com.docker.compose.service=*)
                    want_service=${1#label=com.docker.compose.service=}
                    has_service=1 ;;
                label=com.docker.compose.project.working_dir=*)
                    want_working_dir=${1#label=com.docker.compose.project.working_dir=}
                    has_working_dir=1 ;;
                *)
                    printf 'docker stub: unsupported ps filter: %s\n' "$1" >&2
                    exit 1 ;;
            esac
        }
        validate_format() {
            PS_FORMAT=$format awk '
                BEGIN {
                    fmt = ENVIRON["PS_FORMAT"]
                    while (match(fmt, /\{\{\.Label "[^"]*"\}\}/)) {
                        token = substr(fmt, RSTART, RLENGTH)
                        name = substr(token, 11, length(token) - 13)
                        if (name != "com.docker.compose.service" &&
                            name != "com.docker.compose.project.working_dir" &&
                            name != "com.docker.compose.project" &&
                            name != "com.docker.compose.project.config_files") {
                            printf "docker stub: unsupported ps format label: %s\n", name > "/dev/stderr"
                            exit 1
                        }
                        fmt = substr(fmt, 1, RSTART - 1) substr(fmt, RSTART + RLENGTH)
                    }
                    if (index(fmt, "{{")) {
                        printf "docker stub: unsupported ps format template: %s\n", ENVIRON["PS_FORMAT"] > "/dev/stderr"
                        exit 1
                    }
                }
            '
        }
        while [ "$#" -gt 0 ]; do
            case "$1" in
                -a|--all) has_all=1; shift ;;
                --filter|-f)
                    [ "$#" -ge 2 ] || { printf 'docker stub: %s requires a filter\n' "$1" >&2; exit 1; }
                    apply_filter "$2"; shift 2 ;;
                --filter=*) apply_filter "${1#--filter=}"; shift ;;
                --format)
                    [ "$#" -ge 2 ] || { printf 'docker stub: --format requires a template\n' >&2; exit 1; }
                    format=$2; shift 2 ;;
                --format=*) format=${1#--format=}; shift ;;
                *)
                    printf 'docker stub: unsupported ps argument: %s\n' "$1" >&2
                    exit 1 ;;
            esac
        done
        validate_format || exit 1
        [ "$has_all" = 1 ] || exit 0
        if [ -n "${DEPLOYMENT_LABELS:-}" ]; then
            printf '%s\n' "$DEPLOYMENT_LABELS" |
            while IFS='|' read -r f_service f_working_dir f_project f_config_files; do
                [ -n "$f_service$f_working_dir" ] || continue
                if [ "$has_service" = 1 ] && [ "$f_service" != "$want_service" ]; then continue; fi
                if [ "$has_working_dir" = 1 ] && [ "$f_working_dir" != "$want_working_dir" ]; then continue; fi
                PS_SERVICE=$f_service PS_WORKING_DIR=$f_working_dir PS_PROJECT=$f_project \
                PS_CONFIG_FILES=$f_config_files PS_FORMAT=$format awk '
                    BEGIN {
                        fmt = ENVIRON["PS_FORMAT"]
                        while (match(fmt, /\{\{\.Label "[^"]*"\}\}/)) {
                            token = substr(fmt, RSTART, RLENGTH)
                            name = substr(token, 11, length(token) - 13)
                            val = ""
                            if (name == "com.docker.compose.service") val = ENVIRON["PS_SERVICE"]
                            else if (name == "com.docker.compose.project.working_dir") val = ENVIRON["PS_WORKING_DIR"]
                            else if (name == "com.docker.compose.project") val = ENVIRON["PS_PROJECT"]
                            else if (name == "com.docker.compose.project.config_files") val = ENVIRON["PS_CONFIG_FILES"]
                            fmt = substr(fmt, 1, RSTART - 1) val substr(fmt, RSTART + RLENGTH)
                        }
                        print fmt
                    }
                '
            done
        fi
        exit 0 ;;
esac
case "$*" in
    info) [ "${DAEMON_FAIL:-0}" = 0 ]; exit ;;
    'compose version') exit 0 ;;
    *' pull') [ "${PULL_FAIL:-0}" = 0 ]; exit ;;
    *' up --no-build -d')
        [ "${UP_FAIL:-0}" = 0 ] || exit 1
        : >"$UPGRADE_STATE"
        exit 0 ;;
    *' config --quiet') [ "${CONFIG_FAIL:-0}" = 0 ] || exit 1 ;;
    *' config --images')
        printf '%s\n' "${LOCAL_IMAGE:-ghcr.io/bashrusakh/deskforge:latest}"
        exit 0 ;;
    *' ps -a -q rustdesk')
        if [ -f "$UPGRADE_STATE" ]; then
            printf '%s\n' "${NEW_CONTAINER_ID:-${CURRENT_CONTAINER_ID:-}}"
        else
            printf '%s\n' "${CURRENT_CONTAINER_ID:-}"
        fi
        exit 0 ;;
    *' port rustdesk 21114')
        [ "${PORT_MAP_FAIL:-0}" = 0 ] || exit 1
        printf '%s\n' "${API_PORT_MAP:-0.0.0.0:21114}"
        exit 0 ;;
    *' port rustdesk 443')
        [ "${PORT_MAP_FAIL:-0}" = 0 ] || exit 1
        printf '%s\n' "${HTTPS_PORT_MAP:-0.0.0.0:443}"
        exit 0 ;;
    *'--entrypoint /app/apimain rustdesk backup --out -'*)
        if [ "${BACKUP_FAIL:-0}" != 0 ]; then
            printf 'docker stub: backup command failed\n' >&2
            exit 1
        fi
        if [ -n "${MUTATE_COMPOSE_AFTER_BACKUP:-}" ]; then
            printf '\n# changed after prepare\n' >>"$MUTATE_COMPOSE_AFTER_BACKUP"
        fi
        [ "${BACKUP_EMPTY:-0}" = 0 ] || exit 0
        if [ "${BACKUP_JUNK:-0}" != 0 ]; then
            printf 'not-a-zip'
        else
            printf 'PK\003\004fake-upgrade-backup\n'
        fi
        exit 0 ;;
    pull\ *)
        [ "${UPGRADE_PULL_FAIL:-0}" = 0 ] || exit 1
        : >"$UPGRADE_PULLED"
        printf 'Pulled %s\n' "$*"
        exit 0 ;;
    tag\ *)
        printf 'Tagged %s\n' "$*"
        exit 0 ;;
    image\ inspect\ --format\ *RepoDigests*)
        printf '%s\n' "${IMAGE_DIGESTS:-}"
        exit 0 ;;
    image\ inspect\ --format\ *'.Id'*)
        if [ -f "$UPGRADE_PULLED" ]; then
            printf '%s\n' "${TARGET_IMAGE_ID:-sha256:targetimage}"
        else
            [ "${IMAGE_MISSING:-0}" = 0 ] || exit 1
            printf '%s\n' "${CURRENT_IMAGE_ID:-sha256:previousimage}"
        fi
        exit 0 ;;
    inspect\ --format\ *'.State.Running'*)
        if [ -f "$UPGRADE_STATE" ]; then
            [ "${UP_FAIL:-0}" = 0 ] && printf 'true\n'
        else
            printf '%s\n' "${CURRENT_CONTAINER_RUNNING:-true}"
        fi
        exit 0 ;;
    inspect\ --format\ *'.State.Status'*)
        if [ -f "$UPGRADE_STATE" ]; then
            printf '%s\n' "${NEW_CONTAINER_STATUS:-running}"
        else
            printf '%s\n' "${CURRENT_CONTAINER_STATUS:-running}"
        fi
        exit 0 ;;
    inspect\ --format\ *State.Health*)
        if [ -f "$UPGRADE_STATE" ]; then
            printf '%s\n' "${NEW_CONTAINER_HEALTH:-healthy}"
        else
            printf '%s\n' "${CURRENT_CONTAINER_HEALTH:-healthy}"
        fi
        exit 0 ;;
    inspect\ --format\ *'.Config.Image'*)
        printf '%s\n' "${CONTAINER_IMAGE_REF:-${LOCAL_IMAGE:-ghcr.io/bashrusakh/deskforge:latest}}"
        exit 0 ;;
    inspect\ --format\ *'.Image'*)
        if [ -f "$UPGRADE_STATE" ]; then
            printf '%s\n' "${TARGET_IMAGE_ID:-sha256:targetimage}"
        else
            printf '%s\n' "${CONTAINER_IMAGE_ID:-sha256:previousimage}"
        fi
        exit 0 ;;
    exec\ *'cat /app/resources/version'*)
        if [ "${CURRENT_CONTAINER_RUNNING:-true}" = true ]; then
            printf '%s\n' "${CURRENT_VERSION:-v1.2.2}"
            exit 0
        fi
        exit 1 ;;
esac
if [ -n "$REAL_DOCKER" ]; then exec "$REAL_DOCKER" "$@"; fi
case "$*" in
    *' config --quiet') exit 0 ;;
    *' config --environment')
        # Limited fallback for fixtures; not a substitute for real Compose.
        # Ambient shell variables override .env, matching Compose precedence.
        awk '
            BEGIN {
                n = split("RUSTDESK_API_JWT_KEY SECRET_ENCRYPTION_KEY DESKFORGE_DOMAIN", keys, " ")
                for (i = 1; i <= n; i++) {
                    k = keys[i]
                    if (k in ENVIRON) print k "=" ENVIRON[k]
                    else wanted[k] = 1
                }
            }
            {
                sep = index($0, "=")
                if (!sep) next
                k = substr($0, 1, sep - 1)
                if (!(k in wanted)) next
                v = substr($0, sep + 1)
                if (v ~ /^".*"$/) v = substr(v, 2, length(v) - 2)
                print k "=" v
                delete wanted[k]
            }
        ' .env ;;
    *) exit 1 ;;
esac
EOF
cat >"$TMP/bin/stat" <<'EOF'
#!/bin/sh
[ "${STAT_FAIL:-0}" != 1 ] || exit 1
exec "$REAL_STAT" "$@"
EOF
cat >"$TMP/bin/mv" <<'EOF'
#!/bin/sh
[ "${MV_FAIL:-0}" != 1 ] || exit 1
[ "${MV_NOOP:-0}" != 1 ] || exit 0
if [ "${MV_VANISH:-0}" = 1 ]; then
    "$REAL_MV" "$@" || exit 1
    rm -f .env
    exit 0
fi
exec "$REAL_MV" "$@"
EOF
cat >"$TMP/bin/sleep" <<'EOF'
#!/bin/sh
exit 0
EOF
chmod +x "$TMP/bin/"*
UPGRADE_STATE="$TMP/upgrade-up-state"
UPGRADE_PULLED="$TMP/upgrade-pulled-state"
export UPGRADE_STATE UPGRADE_PULLED
PATH="$TMP/bin:$PATH"
export PATH
run() { dir=$1; shift; env DESKFORGE_INSTALL_DIR="$dir" "$@" sh "$ROOT/install.sh"; }
reject() { if run "$@" >"$TMP/error" 2>&1; then echo "unexpected success: $*" >&2; exit 1; fi; }
seed() {
    mkdir -p "$1"
    cp "$ROOT/compose.yaml" "$1/compose.yaml"
    printf '%s\n' "$2" >"$1/.env"
}
snapshot() {
    cksum "$1/.env" "$1/compose.yaml"
    stat -c '%i %a %u %g' "$1/.env" "$1/compose.yaml" "$1"
}
no_start() { if grep -Eq ' (pull|up --no-build -d)$' "$TMP/log"; then echo 'unexpected Docker start/pull' >&2; exit 1; fi; }
no_temp() {
    for pattern in '.env-sync.*' '.install.*'; do
        for path in "$1"/$pattern; do
            if [ -e "$path" ] || [ -L "$path" ]; then
                printf 'unexpected temporary path: %s\n' "$path" >&2
                exit 1
            fi
        done
    done
}
no_backup() {
    for path in "$1"/.env.bak.*; do
        if [ -e "$path" ] || [ -L "$path" ]; then
            printf 'unexpected backup: %s\n' "$path" >&2
            exit 1
        fi
    done
}

# Fresh install and rerun: same files, key, modes, inode and data.
D=$TMP/fresh/deskforge
run "$D" >"$TMP/fresh.out"
grep -Fq 'Admin panel (default): http://<server-ip>:21114/admin/' "$TMP/fresh.out"
grep -Fq 'Login (default):       admin' "$TMP/fresh.out"
grep -Fq "Install directory:     $D" "$TMP/fresh.out"
grep -Fq 'JWT secret:            generated in .env' "$TMP/fresh.out"
grep -Fq "cd '$D' && env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/fresh.out"
grep -Eq '^RUSTDESK_API_JWT_KEY=[0-9a-f]{64}$' "$D/.env"
# Fresh installation defaults to mandatory MFA with a separate stable key.
grep -Fxq 'RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true' "$D/.env"
grep -Eq '^SECRET_ENCRYPTION_KEY=[0-9a-f]{64}$' "$D/.env"
jwt=$(sed -n 's/^RUSTDESK_API_JWT_KEY=//p' "$D/.env")
secret=$(sed -n 's/^SECRET_ENCRYPTION_KEY=//p' "$D/.env")
[ "$jwt" != "$secret" ]
if grep -Fq "$jwt" "$TMP/fresh.out" || grep -Fq "$secret" "$TMP/fresh.out"; then exit 1; fi
[ "$(stat -c %a "$D/.env")" = 600 ]
[ "$(stat -c %a "$D/compose.yaml")" = 640 ]
[ "$(stat -c %a "$D")" = 770 ]
for p in data data/server data/api data/uploads; do
    [ -d "$D/$p" ]
    [ "$(stat -c %a "$D/$p")" = 770 ]
done
printf 'persistent\n' >"$D/data/server/test"
before=$(snapshot "$D")
run "$D" DOWNLOAD_FAIL=1 RUSTDESK_API_JWT_KEY=ignored >"$TMP/rerun.out"
grep -Fq 'JWT secret:            preserved in .env' "$TMP/rerun.out"
if grep -Fq "$jwt" "$TMP/rerun.out" || grep -Fq "$secret" "$TMP/rerun.out"; then exit 1; fi
unset jwt secret
[ "$before" = "$(snapshot "$D")" ]
[ "$(cat "$D/data/server/test")" = persistent ]
[ "$(grep -c ' up --no-build -d$' "$TMP/log")" -eq 2 ]
if grep -E '\|ignored\|compose --env-file' "$TMP/log"; then exit 1; fi
awk -F'|' -v d="$D" '$3 ~ /^compose --env-file/ && $1 != d {exit 1}' "$TMP/log"
no_temp "$D"
echo 'PASS fresh install and unchanged rerun'

# Direct root and sudo-user ownership; check both absent and existing destinations.
if [ "$(id -u)" -eq 0 ]; then
    for p in . .env compose.yaml data data/server data/api data/uploads; do
        [ "$(stat -c '%u:%g' "$D/$p")" = '0:0' ]
    done
    for kind in fresh existing; do
        D=$TMP/sudo-$kind
        if [ "$kind" = existing ]; then
            mkdir -m 750 "$D"
            chown 65534:65534 "$D"
        fi
        run "$D" SUDO_UID=65534 SUDO_GID=65534 >"$TMP/sudo.out"
        grep -Fq "cd '$D' && sudo env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/sudo.out"
        [ "$(stat -c '%u:%g %a' "$D")" = "65534:65534 $(if [ "$kind" = fresh ]; then echo 770; else echo 750; fi)" ]
        [ "$(stat -c '%u:%g %a' "$D/.env")" = '65534:65534 600' ]
        [ "$(stat -c '%u:%g %a' "$D/compose.yaml")" = '65534:65534 640' ]
        for p in data data/server data/api data/uploads; do
            [ "$(stat -c '%u:%g %a' "$D/$p")" = '65534:65534 770' ]
        done
        chmod 750 "$D/data"
        before=$(snapshot "$D"; stat -c '%i %u:%g %a' "$D/data")
        run "$D" SUDO_UID=65533 SUDO_GID=65533 DOWNLOAD_FAIL=1
        [ "$before" = "$(snapshot "$D"; stat -c '%i %u:%g %a' "$D/data")" ]
    done
    echo 'PASS sudo ownership and unchanged existing objects'
fi

# A second fresh installation receives a different key.
run "$TMP/second"
for key in RUSTDESK_API_JWT_KEY SECRET_ENCRYPTION_KEY; do
    first=$(sed -n "s/^$key=//p" "$TMP/fresh/deskforge/.env")
    second=$(sed -n "s/^$key=//p" "$TMP/second/.env")
    [ -n "$first" ] && [ -n "$second" ] && [ "$first" != "$second" ]
done
unset first second
echo 'PASS unique generated keys'

# Explicit fresh opt-out, unchanged rerun, and missing configuration with data.
D=$TMP/opt-out
run "$D" RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=false
grep -Fxq 'RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=false' "$D/.env"
grep -Eq '^SECRET_ENCRYPTION_KEY=[0-9a-f]{64}$' "$D/.env"
before=$(snapshot "$D")
run "$D" RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true DOWNLOAD_FAIL=1
[ "$before" = "$(snapshot "$D")" ]
D=$TMP/lost-env
mkdir -p "$D/data/api"
printf 'preserve\n' >"$D/data/api/existing"
: >"$TMP/log"
reject "$D"
grep -Fq 'existing data or container without .env' "$TMP/error"
[ ! -e "$D/.env" ]
[ "$(cat "$D/data/api/existing")" = preserve ]
no_start
echo 'PASS explicit opt-out and no key replacement for existing data'

# Existing JWTs, including invalid ones, are never rewritten.
for kind in missing blank legacy valid quoted; do
    D=$TMP/$kind
    case $kind in
        missing) line='# no JWT' ;;
        blank) line='RUSTDESK_API_JWT_KEY=' ;;
        legacy) line='RUSTDESK_API_JWT_KEY=your-secret-jwt-key-change-this' ;;
        valid) line='RUSTDESK_API_JWT_KEY=keep-this' ;;
        quoted) line='RUSTDESK_API_JWT_KEY="keep-this"' ;;
    esac
    seed "$D" "$line
SECRET_ENCRYPTION_KEY=keep-secret"
    chmod 640 "$D/.env"
    chmod 770 "$D"
    before=$(snapshot "$D")
    : >"$TMP/log"
    case $kind in
        valid|quoted) run "$D" DOWNLOAD_FAIL=1 ;;
        *) reject "$D"; grep -q 'existing file unchanged' "$TMP/error"; no_start ;;
    esac
    [ "$before" = "$(snapshot "$D")" ]
done
echo 'PASS existing files and shared permissions preserved'

# A pre-existing .env must contain a usable encryption key. Do not repair
# missing keys automatically: existing data may require its original key.
for kind in missing blank quoted-blank whitespace valid quoted; do
    D=$TMP/secret-$kind
    case $kind in
        missing) line='# no secret encryption key' ;;
        blank) line='SECRET_ENCRYPTION_KEY=' ;;
        quoted-blank) line='SECRET_ENCRYPTION_KEY=""' ;;
        whitespace) line='SECRET_ENCRYPTION_KEY="   "' ;;
        valid) line='SECRET_ENCRYPTION_KEY=keep-secret' ;;
        quoted) line='SECRET_ENCRYPTION_KEY="keep-secret"' ;;
    esac
    seed "$D" "RUSTDESK_API_JWT_KEY=keep-this
$line"
    mkdir -p "$D/data/api"
    printf 'persistent\n' >"$D/data/api/existing"
    before=$(snapshot "$D")
    : >"$TMP/log"
    case $kind in
        valid|quoted)
            run "$D" DOWNLOAD_FAIL=1 SECRET_ENCRYPTION_KEY=ambient-key >"$TMP/secret.out"
            grep -q ' up --no-build -d$' "$TMP/log"
            if grep -Fq 'keep-secret' "$TMP/secret.out" || grep -Fq 'ambient-key' "$TMP/secret.out"; then exit 1; fi ;;
        *)
            reject "$D" DOWNLOAD_FAIL=1 SECRET_ENCRYPTION_KEY=ambient-key
            grep -Fq 'set SECRET_ENCRYPTION_KEY' "$TMP/error"
            grep -Fq 'restore the original key' "$TMP/error"
            if grep -Fq 'ambient-key' "$TMP/error"; then exit 1; fi
            no_start ;;
    esac
    [ "$before" = "$(snapshot "$D")" ]
    [ "$(cat "$D/data/api/existing")" = persistent ]
done
echo 'PASS encryption key validation and unchanged existing data'

# No partial configuration download; retry creates only missing files.
D=$TMP/download
reject "$D" DOWNLOAD_FAIL=1
[ ! -e "$D/compose.yaml" ]
[ ! -e "$D/.env" ]
run "$D"
echo 'PASS download failure and retry'

# Interrupted installation: Compose was published, but .env download failed.
D=$TMP/partial
: >"$TMP/log"
reject "$D" ENV_DOWNLOAD_FAIL=1
cmp "$ROOT/compose.yaml" "$D/compose.yaml"
[ ! -e "$D/.env" ]
no_start
no_temp "$D"
before=$(stat -c '%i %a %u %g' "$D/compose.yaml")
# Retry must not download or replace the already published Compose file.
run "$D" COMPOSE_DOWNLOAD_FAIL=1
cmp "$ROOT/compose.yaml" "$D/compose.yaml"
[ "$before" = "$(stat -c '%i %a %u %g' "$D/compose.yaml")" ]
grep -Eq '^RUSTDESK_API_JWT_KEY=[0-9a-f]{64}$' "$D/.env"
[ "$(stat -c %a "$D/.env")" = 600 ]
grep -q ' up --no-build -d$' "$TMP/log"
grep -Fxq 'RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true' "$D/.env"
grep -Eq '^SECRET_ENCRYPTION_KEY=[0-9a-f]{64}$' "$D/.env"
no_temp "$D"
echo 'PASS interrupted install and retry without replacing Compose'

# Configuration, pull and start errors do not modify an existing configuration.
D=$TMP/failure
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
before=$(snapshot "$D")
for error in CONFIG_FAIL PULL_FAIL UP_FAIL DAEMON_FAIL; do
    : >"$TMP/log"
    reject "$D" "$error=1"
    if grep -Fq 'DeskForge started.' "$TMP/error"; then exit 1; fi
    [ "$before" = "$(snapshot "$D")" ]
    case $error in CONFIG_FAIL|DAEMON_FAIL) no_start ;; PULL_FAIL) if grep -q ' up --no-build -d$' "$TMP/log"; then exit 1; fi ;; esac
done
echo 'PASS failure preserves configuration'

# Wrong types and dangling symlinks are not overwritten.
D=$TMP/unsafe
mkdir "$D"
ln -s "$TMP/absent" "$D/.env"
reject "$D"
[ -L "$D/.env" ]
[ ! -e "$TMP/absent" ]
echo 'PASS invalid path untouched'
# Standalone rerun without an existing container must select its file and
# never download the HTTP variant.
D=$TMP/standalone
mkdir "$D"
cp "$ROOT/compose.standalone.yaml" "$D/"
printf '%s\n' 'RUSTDESK_API_JWT_KEY=keep-this' 'SECRET_ENCRYPTION_KEY=keep-secret' 'DESKFORGE_DOMAIN=desk.example.org' >"$D/.env"
: >"$TMP/selection"
run "$D" DOWNLOAD_FAIL=1 >"$TMP/standalone.out"
[ ! -e "$D/compose.yaml" ]
grep -Fq 'compose.standalone.yaml|compose --env-file .env up --no-build -d' "$TMP/selection"
grep -Fq "cd '$D' && env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN COMPOSE_FILE='compose.standalone.yaml' COMPOSE_PATH_SEPARATOR=, docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/standalone.out"
if grep -Fq 'Inspect logs using the selected Compose project and files.' "$TMP/standalone.out"; then exit 1; fi
grep -Fq 'https://desk.example.org/admin/' "$TMP/standalone.out"

# Ambiguous files must not silently switch modes.
cp "$ROOT/compose.yaml" "$D/"
: >"$TMP/log"
reject "$D"
grep -Fq 'both standard and standalone Compose files exist' "$TMP/error"
no_start

# Ambient shell variables must not override .env for the reported admin URL.
D=$TMP/ambient-domain
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
run "$D" DOWNLOAD_FAIL=1 DESKFORGE_DOMAIN=ambient.example.org >"$TMP/ambient-domain.out"
grep -Fq 'Admin panel (default): http://<server-ip>:21114/admin/' "$TMP/ambient-domain.out"
if grep -Fq 'ambient.example.org' "$TMP/ambient-domain.out"; then exit 1; fi

D=$TMP/ambient-standalone
mkdir "$D"
cp "$ROOT/compose.standalone.yaml" "$D/"
printf '%s\n' 'RUSTDESK_API_JWT_KEY=keep-this' 'SECRET_ENCRYPTION_KEY=keep-secret' 'DESKFORGE_DOMAIN=desk.example.org' >"$D/.env"
run "$D" DOWNLOAD_FAIL=1 DESKFORGE_DOMAIN=ambient.example.org >"$TMP/ambient-standalone.out"
grep -Fq 'https://desk.example.org/admin/' "$TMP/ambient-standalone.out"
if grep -Fq 'ambient.example.org' "$TMP/ambient-standalone.out"; then exit 1; fi
echo 'PASS .env domain overrides ambient environment'

# Explicit COMPOSE_FILE from the environment or .env selects a custom Compose
# file without downloading compose.yaml.
for kind in environment dotenv; do
    D=$TMP/compose-file-$kind
    mkdir "$D"
    cp "$ROOT/compose.yaml" "$D/custom.yaml"
    {
        printf '%s\n' 'RUSTDESK_API_JWT_KEY=keep-this' 'SECRET_ENCRYPTION_KEY=keep-secret'
        if [ "$kind" = dotenv ]; then printf '%s\n' 'COMPOSE_FILE=custom.yaml'; fi
    } >"$D/.env"
    : >"$TMP/selection"
    if [ "$kind" = environment ]; then
        run "$D" DOWNLOAD_FAIL=1 COMPOSE_FILE=custom.yaml >"$TMP/compose-file.out"
        grep -Fq 'custom.yaml|compose --env-file .env up --no-build -d' "$TMP/selection"
        grep -Fq "cd '$D' && env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN COMPOSE_FILE='custom.yaml' docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/compose-file.out"
    else
        run "$D" DOWNLOAD_FAIL=1 >"$TMP/compose-file.out"
        grep -Fq '<unset>|compose --env-file .env up --no-build -d' "$TMP/selection"
        grep -Fq "cd '$D' && env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/compose-file.out"
    fi
    if grep -Fq 'Inspect logs using the selected Compose project and files.' "$TMP/compose-file.out"; then exit 1; fi
    [ ! -e "$D/compose.yaml" ]
    grep -Fq 'DeskForge started.' "$TMP/compose-file.out"
done
echo 'PASS explicit COMPOSE_FILE selection from environment and .env'

# Existing project labels preserve the original project and override order.
D=$TMP/with-override
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
printf 'services:\n  rustdesk:\n    environment:\n      TEST_OVERRIDE: "yes"\n' >"$D/compose.override.yaml"
: >"$TMP/selection"
run "$D"
grep -Fq '<unset>|compose --env-file .env up --no-build -d' "$TMP/selection"
: >"$TMP/selection"
run "$D" "DEPLOYMENT_LABELS=rustdesk|$D|custom-project|$D/compose.yaml,$D/compose.override.yaml" >"$TMP/labels.out"
grep -Fq "$D/compose.yaml,$D/compose.override.yaml|compose --env-file .env --project-directory $D -p custom-project up --no-build -d" "$TMP/selection"
grep -Fq "cd '$D' && env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN COMPOSE_FILE='$D/compose.yaml,$D/compose.override.yaml' COMPOSE_PATH_SEPARATOR=, docker compose --env-file .env --project-directory '$D' -p 'custom-project' logs | grep \"Admin Password\"" "$TMP/labels.out"
if grep -Fq 'Inspect logs using the selected Compose project and files.' "$TMP/labels.out"; then exit 1; fi

# Existing containers can use non-default storage; never create replacement
# keys even when there is no local data directory.
D=$TMP/missing-container-env
mkdir "$D"
cp "$ROOT/compose.yaml" "$D/"
: >"$TMP/log"
reject "$D" "DEPLOYMENT_LABELS=rustdesk|$D|custom-project|$D/compose.yaml"
grep -Fq 'existing data or container without .env' "$TMP/error"
[ ! -e "$D/.env" ]
no_start

D=$TMP/with-override
# More than one recorded configuration is unsafe to guess.
: >"$TMP/log"
reject "$D" "DEPLOYMENT_LABELS=rustdesk|$D|one|$D/compose.yaml
rustdesk|$D|two|$D/compose.yaml"
no_start

# Recorded container labels take priority over an explicit COMPOSE_FILE from
# the environment or .env; reuse the recorded project and ordered files.
cp "$ROOT/compose.yaml" "$D/custom.yaml"
labels="rustdesk|$D|custom-project|$D/compose.yaml,$D/compose.override.yaml"
for kind in environment dotenv; do
    if [ "$kind" = dotenv ]; then printf '%s\n' 'COMPOSE_FILE=custom.yaml' >>"$D/.env"; fi
    : >"$TMP/selection"
    if [ "$kind" = environment ]; then
        run "$D" COMPOSE_FILE=custom.yaml "DEPLOYMENT_LABELS=$labels" >/dev/null
    else
        run "$D" "DEPLOYMENT_LABELS=$labels" >/dev/null
    fi
    grep -Fq "$D/compose.yaml,$D/compose.override.yaml|compose --env-file .env --project-directory $D -p custom-project up --no-build -d" "$TMP/selection"
done
unset labels

# Containers started through a symlinked directory record the logical path.
# Match directory identity and reuse the recorded project directory, project
# and ordered files through the symlink, physical path or another symlink.
D=$TMP/symlink-real
logical=$TMP/symlink-logical
alias_link=$TMP/symlink-alias
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
printf 'services:\n  rustdesk:\n    environment:\n      TEST_OVERRIDE: "yes"\n' >"$D/compose.override.yaml"
ln -s "$D" "$logical"
ln -s "$D" "$alias_link"
for invoke in "$logical" "$D" "$alias_link"; do
    : >"$TMP/selection"
    run "$invoke" "DEPLOYMENT_LABELS=rustdesk|$logical|custom-symlink|$logical/compose.yaml,$logical/compose.override.yaml" >/dev/null
    grep -Fq "$logical/compose.yaml,$logical/compose.override.yaml|compose --env-file .env --project-directory $logical -p custom-symlink up --no-build -d" "$TMP/selection"
done
# A deployment recorded through the physical path is also reused via a symlink.
: >"$TMP/selection"
run "$logical" "DEPLOYMENT_LABELS=rustdesk|$D|custom-symlink|$D/compose.yaml,$D/compose.override.yaml" >/dev/null
grep -Fq "$D/compose.yaml,$D/compose.override.yaml|compose --env-file .env --project-directory $D -p custom-symlink up --no-build -d" "$TMP/selection"
echo 'PASS symlink deployment discovery and recorded project reuse'

# Existing .env and data without any Compose file must not be replaced.
D=$TMP/missing-config
mkdir -p "$D/data/api"
printf 'preserve\n' >"$D/data/api/existing"
printf '%s\n' 'RUSTDESK_API_JWT_KEY=keep-this' 'SECRET_ENCRYPTION_KEY=keep-secret' >"$D/.env"
: >"$TMP/log"
reject "$D"
grep -Fq 'existing deployment configuration is missing; restore its Compose files' "$TMP/error"
[ ! -e "$D/compose.yaml" ]
no_start
[ "$(cat "$D/data/api/existing")" = preserve ]

# A missing Compose configuration with an existing standalone env must not
# produce a new HTTP Compose file.
D=$TMP/missing-standalone
mkdir "$D"
printf '%s\n' 'RUSTDESK_API_JWT_KEY=keep-this' 'SECRET_ENCRYPTION_KEY=keep-secret' 'DESKFORGE_DOMAIN=desk.example.org' >"$D/.env"
: >"$TMP/log"
reject "$D"
[ ! -e "$D/compose.yaml" ]
no_start
echo 'PASS standalone, override, existing project and ambiguous deployment selection'
# Fresh standalone installation uses the standalone Compose file and stores
# the requested hostname, independent of an ambient DESKFORGE_DOMAIN.
D=$TMP/domain
env DESKFORGE_INSTALL_DIR="$D" DESKFORGE_DOMAIN=wrong.example.org sh "$ROOT/install.sh" --domain Desk.Example.org >"$TMP/domain.out"
[ ! -e "$D/compose.yaml" ]
cmp "$ROOT/compose.standalone.yaml" "$D/compose.standalone.yaml"
grep -Fxq 'DESKFORGE_DOMAIN=desk.example.org' "$D/.env"
grep -Fq 'https://desk.example.org/admin/' "$TMP/domain.out"
grep -Fq 'compose.standalone.yaml|compose --env-file .env up --no-build -d' "$TMP/selection"
before=$(cksum "$D/.env" "$D/compose.standalone.yaml")
run "$D" DOWNLOAD_FAIL=1
[ "$before" = "$(cksum "$D/.env" "$D/compose.standalone.yaml")" ]
: >"$TMP/log"
if env DESKFORGE_INSTALL_DIR="$D" sh "$ROOT/install.sh" --domain other.example.org >"$TMP/error" 2>&1; then exit 1; fi
[ "$before" = "$(cksum "$D/.env" "$D/compose.standalone.yaml")" ]
no_start
for invalid in '' localhost 127.0.0.1 https://desk.example.org desk.example.org:443 '*.example.org' '-bad.example.org' 'a..example.org' 'desk.example.org/' 'bad name.example.org'; do
    D=$TMP/invalid-domain
    if env DESKFORGE_INSTALL_DIR="$D" sh "$ROOT/install.sh" --domain "$invalid" >"$TMP/error" 2>&1; then exit 1; fi
    [ ! -e "$D" ]
done
D=$TMP/partial-domain
if env DESKFORGE_INSTALL_DIR="$D" ENV_DOWNLOAD_FAIL=1 sh "$ROOT/install.sh" --domain desk.example.org >"$TMP/error" 2>&1; then exit 1; fi
[ -f "$D/compose.standalone.yaml" ] && [ ! -e "$D/.env" ]
env DESKFORGE_INSTALL_DIR="$D" COMPOSE_DOWNLOAD_FAIL=1 sh "$ROOT/install.sh" --domain desk.example.org
grep -Fxq 'DESKFORGE_DOMAIN=desk.example.org' "$D/.env"
echo 'PASS standalone installer domain validation, retry and unchanged existing deployment'

# New template options are appended inactive, with an exact private backup.
D=$TMP/env-sync
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret
EXISTING=custom
# ALREADY=old
export EXPORTED=value'
chmod 640 "$D/.env"
cp "$D/.env" "$TMP/original-env"
cat >"$TMP/new-template" <<'EOF'
EXISTING=upstream
#ALREADY=new
EXPORTED=default
NEW_ACTIVE=1
#NEW_OPTION=example
EOF
run "$D" "ENV_TEMPLATE=$TMP/new-template"
set -- "$D"/.env.bak.*
[ "$#" -eq 1 ]
cmp "$TMP/original-env" "$1"
[ "$(stat -c %a "$1")" = 600 ]
[ "$(stat -c %a "$D/.env")" = 640 ]
head -n 5 "$D/.env" | cmp "$TMP/original-env" -
grep -Fxq '#NEW_ACTIVE=1' "$D/.env"
grep -Fxq '#NEW_OPTION=example' "$D/.env"
[ "$(grep -c 'ALREADY=' "$D/.env")" -eq 1 ]
[ "$(grep -c 'EXPORTED=' "$D/.env")" -eq 1 ]
before=$(snapshot "$D")
run "$D" "ENV_TEMPLATE=$TMP/new-template"
[ "$before" = "$(snapshot "$D")" ]
set -- "$D"/.env.bak.*
[ "$#" -eq 1 ]
run "$D" DOWNLOAD_FAIL=1
[ "$before" = "$(snapshot "$D")" ]
no_temp "$D"
echo 'PASS inactive env synchronization, backup, idempotence and download failure'

# Prose comments do not hide missing template options; export, colon, CRLF and
# a template without a trailing newline keep working and stay idempotent.
D=$TMP/env-sync-prose
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret
# RUSTDESK_PROSE_COLON: not a key
# RUSTDESK_PROSE_EQUALS = not a key
# Timezone
#KEEP_EQ=old
# KEEP_SPACED=old
#export KEEP_EXPORT=old
ACTIVE_COLON : yes
ACTIVE_EQUALS = yes'
cp "$D/.env" "$TMP/prose-original"
printf '%s\r\n' \
    'RUSTDESK_PROSE_COLON=1' \
    'RUSTDESK_PROSE_EQUALS=2' \
    'Timezone=UTC' \
    'KEEP_EQ=new' \
    'KEEP_SPACED=new' \
    'KEEP_EXPORT=new' \
    'ACTIVE_COLON: no' \
    'ACTIVE_EQUALS=no' \
    'NEW_COLON_ACTIVE: value' \
    '#NEW_COLON: value' \
    'export NEW_EXPORT=1' \
    '# PROSE_TEMPLATE: not an option' \
    '# BareWord' >"$TMP/prose-template"
printf '%s' 'NEW_NO_NEWLINE=3' >>"$TMP/prose-template"
run "$D" "ENV_TEMPLATE=$TMP/prose-template" >"$TMP/prose.out"
set -- "$D"/.env.bak.*
[ "$#" -eq 1 ]
cmp "$TMP/prose-original" "$1"
for line in '#RUSTDESK_PROSE_COLON=1' '#RUSTDESK_PROSE_EQUALS=2' '#Timezone=UTC' '#NEW_COLON_ACTIVE: value' '#NEW_COLON: value' '#export NEW_EXPORT=1' '#NEW_NO_NEWLINE=3'; do
    grep -Fxq "$line" "$D/.env"
done
for key in KEEP_EQ KEEP_SPACED KEEP_EXPORT ACTIVE_COLON ACTIVE_EQUALS; do
    [ "$(grep -c "$key" "$D/.env")" -eq 1 ]
done
if grep -Eq 'PROSE_TEMPLATE|BareWord' "$D/.env"; then exit 1; fi
before=$(snapshot "$D")
run "$D" "ENV_TEMPLATE=$TMP/prose-template"
[ "$before" = "$(snapshot "$D")" ]
set -- "$D"/.env.bak.*
[ "$#" -eq 1 ]
no_temp "$D"
echo 'PASS prose comments and template edge forms'

# Repository .env.example adds COMPOSE_FILE inactive and never appends prose.
D=$TMP/env-sync-example
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
run "$D" "ENV_TEMPLATE=$ROOT/.env.example" >"$TMP/example.out"
grep -Fxq '# New configuration options (inactive; see .env.example)' "$D/.env"
awk '
    /^# New configuration options/ { f=1; next }
    f && NF && $0 !~ /^#(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*[[:space:]]*[:=]/ { exit 1 }
' "$D/.env"
grep -Fxq '#COMPOSE_FILE=compose.yaml' "$D/.env"
if grep -Fxq '# Timezone' "$D/.env"; then exit 1; fi
no_temp "$D"
echo 'PASS repository template options without prose'

# Symlinked and hardlinked .env files skip sync without modification or backup.
D=$TMP/env-sync-symlink
mkdir -p "$D/real"
cp "$ROOT/compose.yaml" "$D/compose.yaml"
printf '%s\n' 'RUSTDESK_API_JWT_KEY=keep-this' 'SECRET_ENCRYPTION_KEY=keep-secret' >"$D/real/env"
ln -s real/env "$D/.env"
before=$(cksum "$D/real/env"; stat -c '%i %a %u %g' "$D/real/env")
run "$D" "ENV_TEMPLATE=$TMP/new-template" >"$TMP/symlink.out" 2>"$TMP/symlink.err"
[ "$before" = "$(cksum "$D/real/env"; stat -c '%i %a %u %g' "$D/real/env")" ]
grep -Fq '.env is linked; skipping template synchronization' "$TMP/symlink.err"
grep -Fq 'DeskForge started.' "$TMP/symlink.out"
[ -L "$D/.env" ]
no_backup "$D"
no_temp "$D"

D=$TMP/env-sync-hardlink
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
ln "$D/.env" "$TMP/hardlink-env-other"
[ "$(stat -c %h "$D/.env")" -gt 1 ]
before=$(cksum "$D/.env"; stat -c '%i %a %u %g' "$D/.env")
run "$D" "ENV_TEMPLATE=$TMP/new-template" >"$TMP/hardlink.out" 2>"$TMP/hardlink.err"
[ "$before" = "$(cksum "$D/.env"; stat -c '%i %a %u %g' "$D/.env")" ]
cmp "$D/.env" "$TMP/hardlink-env-other"
grep -Fq '.env is linked; skipping template synchronization' "$TMP/hardlink.err"
grep -Fq 'DeskForge started.' "$TMP/hardlink.out"
no_backup "$D"
no_temp "$D"
echo 'PASS linked .env protection'

# Root synchronization keeps existing SUDO_UID ownership and mode; backup is 600.
if [ "$(id -u)" -eq 0 ]; then
    D=$TMP/env-sync-owner
    mkdir -p "$D"
    cp "$ROOT/compose.yaml" "$D/compose.yaml"
    printf '%s\n' 'RUSTDESK_API_JWT_KEY=keep-this' 'SECRET_ENCRYPTION_KEY=keep-secret' >"$D/.env"
    chmod 640 "$D/.env"
    chown 65534:65534 "$D/.env" "$D/compose.yaml" "$D"
    cp "$D/.env" "$TMP/owner-original"
    run "$D" SUDO_UID=65534 SUDO_GID=65534 "ENV_TEMPLATE=$TMP/new-template" >"$TMP/owner.out"
    set -- "$D"/.env.bak.*
    [ "$#" -eq 1 ]
    cmp "$TMP/owner-original" "$1"
    [ "$(stat -c '%u:%g %a' "$1")" = '65534:65534 600' ]
    [ "$(stat -c '%u:%g %a' "$D/.env")" = '65534:65534 640' ]
    grep -Fxq '#NEW_ACTIVE=1' "$D/.env"
    no_temp "$D"
    echo 'PASS synchronized .env ownership and backup mode'
fi

# Sync failures leave .env unchanged with no backup or temporary directories.
D=$TMP/env-sync-download-fail
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
before=$(snapshot "$D")
run "$D" ENV_DOWNLOAD_FAIL=1 "ENV_TEMPLATE=$TMP/new-template" >"$TMP/download-fail.out" 2>"$TMP/download-fail.err"
[ "$before" = "$(snapshot "$D")" ]
grep -Fq 'could not synchronize .env template; existing values are unchanged' "$TMP/download-fail.err"
no_backup "$D"
no_temp "$D"

D=$TMP/env-sync-stat-fail
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
before=$(snapshot "$D")
run "$D" STAT_FAIL=1 "ENV_TEMPLATE=$TMP/new-template" >"$TMP/stat-fail.out" 2>"$TMP/stat-fail.err"
[ "$before" = "$(snapshot "$D")" ]
grep -Fq 'could not synchronize .env template; existing values are unchanged' "$TMP/stat-fail.err"
if grep -Fq 'linked; skipping' "$TMP/stat-fail.err" "$TMP/stat-fail.out"; then exit 1; fi
no_backup "$D"
no_temp "$D"

D=$TMP/env-sync-mv-fail
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
before=$(snapshot "$D")
run "$D" MV_FAIL=1 "ENV_TEMPLATE=$TMP/new-template" >"$TMP/mv-fail.out" 2>"$TMP/mv-fail.err"
[ "$before" = "$(snapshot "$D")" ]
grep -Fq 'could not synchronize .env template; existing values are unchanged' "$TMP/mv-fail.err"
no_backup "$D"
no_temp "$D"

D=$TMP/env-sync-mv-noop
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
before=$(snapshot "$D")
run "$D" MV_NOOP=1 "ENV_TEMPLATE=$TMP/new-template" >"$TMP/mv-noop.out" 2>"$TMP/mv-noop.err"
[ "$before" = "$(snapshot "$D")" ]
grep -Fq 'could not synchronize .env template; existing values are unchanged' "$TMP/mv-noop.err"
no_backup "$D"
no_temp "$D"

D=$TMP/env-sync-mv-vanish
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
chmod 640 "$D/.env"
cp "$D/.env" "$TMP/mv-vanish-original"
run "$D" MV_VANISH=1 "ENV_TEMPLATE=$TMP/new-template" >"$TMP/mv-vanish.out" 2>"$TMP/mv-vanish.err"
grep -Fq 'could not synchronize .env template; existing values are unchanged' "$TMP/mv-vanish.err"
[ ! -e "$D/.env" ]
set -- "$D"/.env.bak.*
[ "$#" -eq 1 ]
[ -f "$1" ]
cmp "$TMP/mv-vanish-original" "$1"
[ "$(stat -c %a "$1")" = 600 ]
no_temp "$D"
echo 'PASS sync failure cleanup and truthful stat diagnostics'

# The docker ps stub requires -a for fixtures and rejects unsupported forms.
labels='rustdesk|/tmp/project|project|/tmp/project/compose.yaml'
[ -z "$(DEPLOYMENT_LABELS="$labels" "$TMP/bin/docker" ps --format '{{.Label "com.docker.compose.service"}}')" ]
[ "$(DEPLOYMENT_LABELS="$labels" "$TMP/bin/docker" ps -a --format '{{.Label "com.docker.compose.service"}}')" = rustdesk ]
if DEPLOYMENT_LABELS="$labels" "$TMP/bin/docker" ps -a --unsupported >/dev/null 2>"$TMP/stub-error"; then exit 1; fi
grep -Fq 'unsupported ps argument: --unsupported' "$TMP/stub-error"
if "$TMP/bin/docker" ps -a --format '{{.Names}}' >/dev/null 2>&1; then exit 1; fi
if [ -z "$REAL_DOCKER" ]; then echo 'NOTE: Compose parsing stubbed; real CLI unavailable'; fi

# --- Explicit host upgrade ---------------------------------------------------
# Fixtures and stubs for the upgrade flow. Each test resets the shared upgrade
# state files so current/upgraded container identity and pulled image state do
# not leak across cases.
upgrade_reset_state() {
    rm -f "$UPGRADE_STATE" "$UPGRADE_PULLED"
    unset BACKUP_FAIL BACKUP_EMPTY BACKUP_JUNK UPGRADE_PULL_FAIL API_FAIL CONFIG_API_FAIL
    unset IMAGE_MISSING UP_FAIL PULL_FAIL PORT_MAP_FAIL DOWNLOAD_FAIL
    unset LATEST_META_FAIL COMPOSE_DOWNLOAD_FAIL ENV_DOWNLOAD_FAIL STAT_FAIL
    unset MV_FAIL MV_NOOP MV_VANISH
    unset CURRENT_VERSION SERVED_VERSION SERVED_COMMIT SERVED_BETA
    unset MUTATE_COMPOSE_AFTER_BACKUP
}
upgrade_digest() { printf 'sha256:%s' "$(sha256sum "$1" | awk '{print $1}')"; }
upgrade_write_meta() { # file tag version digest schema compose_file standalone_file
    meta_file=$1; meta_tag=$2; meta_version=$3; meta_digest=$4; meta_schema=$5
    meta_compose=$6; meta_standalone=$7
    meta_csha=$(upgrade_digest "$meta_compose")
    meta_ssha=$(upgrade_digest "$meta_standalone")
    cat >"$meta_file" <<EOF
# DeskForge release metadata fixture
format=deskforge-release-metadata
format_version=1
manifest_version=1
release.tag=$meta_tag
release.version=$meta_version
release.commit=0123456789abcdef0123456789abcdef01234567
release.channel=stable
release.release_notes_url=https://github.com/bashrusakh/DeskForge/releases/tag/$meta_tag
release.manifest_url=https://github.com/bashrusakh/DeskForge/releases/download/$meta_tag/release-manifest.json
image.repository=ghcr.io/bashrusakh/deskforge
image.tag=$meta_version
image.digest=$meta_digest
database.schema_version=$meta_schema
database.irreversible_migrations.count=1
database.irreversible_migrations.1.version=309
database.irreversible_migrations.1.summary=users.is_admin is dropped after users.role is populated
compose.count=2
compose.1.name=compose.yaml
compose.1.sha256=$meta_csha
compose.2.name=compose.standalone.yaml
compose.2.sha256=$meta_ssha
advisories.count=0
EOF
}
upgrade_fixture() { # name
    upgrade_reset_state
    TARGET_TAG=v1.2.3
    PREV_TAG=v1.2.2
    CASE=$TMP/upgrade-$1
    D=$CASE/deploy
    FIX=$CASE/release
    mkdir -p "$D" "$FIX/$TARGET_TAG"
    cp "$ROOT/compose.yaml" "$D/compose.yaml"
    cp "$ROOT/compose.yaml" "$FIX/$TARGET_TAG/compose.yaml"
    cp "$ROOT/compose.standalone.yaml" "$FIX/$TARGET_TAG/compose.standalone.yaml"
    cat >"$FIX/$TARGET_TAG/.env.example" <<'EOF'
# New inactive option
#NEW_OPTION=example
EXISTING_ACTIVE=1
#KEEP_COMMENT=old
ANOTHER_NEW=2
SECRET_NEW_KEY=target-example-value
EOF
    printf '%s\n' \
        'RUSTDESK_API_JWT_KEY=keep-this' \
        'SECRET_ENCRYPTION_KEY=keep-secret' \
        'EXISTING_ACTIVE=local' \
        '#KEEP_COMMENT=local' >"$D/.env"
    chmod 600 "$D/.env"
    chmod 640 "$D/compose.yaml"
    export TARGET_TAG PREV_TAG
    export UPGRADE_RAW_DIR="$FIX"
    export CURRENT_CONTAINER_ID=cid-current CURRENT_VERSION=v1.2.2
    export CURRENT_CONTAINER_RUNNING=true CURRENT_CONTAINER_STATUS=running CURRENT_CONTAINER_HEALTH=healthy
    export LOCAL_IMAGE=ghcr.io/bashrusakh/deskforge:latest
    export CURRENT_IMAGE_ID=sha256:previousimage TARGET_IMAGE_ID=sha256:targetimage
    export CONTAINER_IMAGE_ID=sha256:previousimage
    export CONTAINER_IMAGE_REF=ghcr.io/bashrusakh/deskforge:latest
    export NEW_CONTAINER_ID=cid-new NEW_CONTAINER_STATUS=running NEW_CONTAINER_HEALTH=healthy
    export SERVED_VERSION=v1.2.3 SERVED_COMMIT=0123456 SERVED_BETA=false
    TARGET_DIGEST='sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
    export TARGET_DIGEST
    TARGET_META=$CASE/target.meta
    PREV_META=$CASE/prev.meta
    LATEST_META=$CASE/latest.meta
    upgrade_write_meta "$TARGET_META" v1.2.3 1.2.3 "$TARGET_DIGEST" 310 \
        "$FIX/v1.2.3/compose.yaml" "$FIX/v1.2.3/compose.standalone.yaml"
    cp "$TARGET_META" "$PREV_META"
    sed -i 's/^release\.tag=v1\.2\.3$/release.tag=v1.2.2/; s/^release\.version=1\.2\.3$/release.version=1.2.2/; s/^release\.release_notes_url=.*/release.release_notes_url=https:\/\/github.com\/bashrusakh\/DeskForge\/releases\/tag\/v1.2.2/; s/^release\.manifest_url=.*/release.manifest_url=https:\/\/github.com\/bashrusakh\/DeskForge\/releases\/download\/v1.2.2\/release-manifest.json/; s/^image\.tag=1\.2\.3$/image.tag=1.2.2/' "$PREV_META"
    cp "$TARGET_META" "$LATEST_META"
    export TARGET_META PREV_META LATEST_META
}
upg_plan() { dir=$1; shift; env DESKFORGE_INSTALL_DIR="$dir" sh "$ROOT/install.sh" --upgrade "$@"; }
upg_apply() { dir=$1; shift; env DESKFORGE_INSTALL_DIR="$dir" sh "$ROOT/install.sh" --upgrade --apply "$@"; }
upg_no_mutation() {
    if grep -Eq ' (pull|tag|up --no-build -d)|(^| )(pull|tag) |run --rm.*backup' "$TMP/log"; then
        printf 'unexpected upgrade mutation:\n' >&2
        grep -Eq ' (pull|tag|up --no-build -d)|(^| )(pull|tag) |run --rm.*backup' "$TMP/log" >&2
        exit 1
    fi
}
upg_no_pull_up() {
    if grep -Eq ' (pull|tag|up --no-build -d)|(^| )(pull|tag) ' "$TMP/log"; then
        printf 'unexpected image/deployment mutation:\n' >&2
        grep -Eq ' (pull|tag|up --no-build -d)|(^| )(pull|tag) ' "$TMP/log" >&2
        exit 1
    fi
}
upg_has_log() {
    grep -Fq -- "$1" "$TMP/log" || { printf 'missing docker log: %s\n' "$1" >&2; exit 1; }
}

# Read-only plan: target equals local template, env additions shown, no writes.
upgrade_fixture plan-match
: >"$TMP/log"
before=$(snapshot "$D")
upg_plan "$D" --version v1.2.3 >"$TMP/up-plan.out"
grep -Fq 'DeskForge upgrade plan (read-only; nothing was changed)' "$TMP/up-plan.out"
grep -Fq 'Tag:                 v1.2.3' "$TMP/up-plan.out"
grep -Fq "Image digest:        $TARGET_DIGEST" "$TMP/up-plan.out"
grep -Fq 'matches target tag template exactly (no Compose file change)' "$TMP/up-plan.out"
grep -Fq 'Additions:           3 key(s)' "$TMP/up-plan.out"
for key in NEW_OPTION ANOTHER_NEW SECRET_NEW_KEY; do
    grep -Fq -- "- $key" "$TMP/up-plan.out"
done
if grep -Fq 'target-example-value' "$TMP/up-plan.out"; then exit 1; fi
grep -Fq 'Expected schema:     310' "$TMP/up-plan.out"
grep -Fq '309: users.is_admin is dropped' "$TMP/up-plan.out"
grep -Fq 'Current schema:      unknown' "$TMP/up-plan.out"
grep -Fq "Backup:              REQUIRED" "$TMP/up-plan.out"
grep -Fq "Backup destination:  $D/data/backups/upgrade-v1.2.3-<UTC timestamp>/server-backup.zip" "$TMP/up-plan.out"
grep -Fq 'Run again with --apply to perform this upgrade.' "$TMP/up-plan.out"
[ "$before" = "$(snapshot "$D")" ]
[ ! -e "$D/data/backups" ]
upg_no_mutation
upg_has_log 'config --images'
if grep -Fq 'pull' "$TMP/log"; then exit 1; fi
if grep -Fq ' up --no-build -d' "$TMP/log"; then exit 1; fi
echo 'PASS upgrade plan is read-only and matches the target template'

# Latest resolution uses the latest metadata URL then pins the resolved tag.
upgrade_fixture latest-resolution
: >"$TMP/log"
upg_plan "$D" >"$TMP/up-latest.out"
grep -Fq 'Tag:                 v1.2.3' "$TMP/up-latest.out"
# The raw template URL must be tag-pinned, never main.
if grep -Fq 'raw.githubusercontent.com/bashrusakh/DeskForge/main' "$TMP/up-latest.out"; then exit 1; fi
echo 'PASS upgrade resolves the latest tag and pins template downloads'

# Customized Compose with a changed upstream template: plan shows a unified
# diff and apply refuses before any mutation.
upgrade_fixture customized-changed
printf '\n# operator customization\n' >>"$D/compose.yaml"
# Previous release had a different template, so the target changed upstream.
cp "$ROOT/compose.yaml" "$FIX/prev-compose.yaml"
printf '\n# previous release template\n' >>"$FIX/prev-compose.yaml"
upgrade_write_meta "$PREV_META" v1.2.2 1.2.2 "$TARGET_DIGEST" 310 \
    "$FIX/prev-compose.yaml" "$FIX/v1.2.3/compose.standalone.yaml"
before=$(snapshot "$D")
upg_plan "$D" --version v1.2.3 >"$TMP/up-custom-plan.out"
grep -Fq 'Decision:            customized or unknown' "$TMP/up-custom-plan.out"
grep -Fq 'Unified diff vs target template' "$TMP/up-custom-plan.out"
grep -Fq -- '-# operator customization' "$TMP/up-custom-plan.out"
grep -Fq 'Refuse before making any change' "$TMP/up-custom-plan.out"
[ "$before" = "$(snapshot "$D")" ]
: >"$TMP/log"
if upg_apply "$D" --version v1.2.3 >"$TMP/up-custom-apply.out" 2>"$TMP/up-custom-apply.err"; then exit 1; fi
grep -Fq 'refusing to apply' "$TMP/up-custom-apply.err"
grep -Fq -- '-# operator customization' "$TMP/up-custom-apply.err"
grep -Fq 'no changes were made' "$TMP/up-custom-apply.err"
[ "$before" = "$(snapshot "$D")" ]
[ ! -e "$D/data/backups" ]
upg_no_mutation
echo 'PASS customized Compose with upstream template change shows diff and refuses apply'

# Customized Compose when the upstream template is unchanged: plan allows and
# apply keeps the operator's file untouched while upgrading the image/env.
upgrade_fixture customized-unchanged
printf '\n# operator customization\n' >>"$D/compose.yaml"
custom_before=$(cat "$D/compose.yaml")
before=$(snapshot "$D")
: >"$TMP/log"
upg_plan "$D" --version v1.2.3 >"$TMP/up-custom2-plan.out"
grep -Fq 'customized or unknown' "$TMP/up-custom2-plan.out"
grep -Fq -- '-# operator customization' "$TMP/up-custom2-plan.out"
grep -Fq 'keep this file unchanged' "$TMP/up-custom2-plan.out"
[ "$before" = "$(snapshot "$D")" ]
upg_apply "$D" --version v1.2.3 >"$TMP/up-custom2-apply.out"
[ "$(cat "$D/compose.yaml")" = "$custom_before" ]
grep -Fq 'customized file kept unchanged' "$TMP/up-custom2-apply.out"
grep -Fq 'DeskForge upgraded.' "$TMP/up-custom2-apply.out"
grep -Fq '#SECRET_NEW_KEY=target-example-value' "$D/.env"
grep -Fq '#NEW_OPTION=example' "$D/.env"
[ "$(grep -c '^# New configuration options' "$D/.env")" -eq 1 ]
upg_has_log 'pull ghcr.io/bashrusakh/deskforge@sha256:aaaa'
upg_has_log 'tag sha256:targetimage ghcr.io/bashrusakh/deskforge:latest'
upg_has_log 'up --no-build -d'
echo 'PASS customized Compose is preserved when the upstream template is unchanged'

# Previous release template -> apply replaces it, backs up first, appends only
# inactive env comments, retags the exact digest, verifies and prints rollback.
upgrade_fixture previous-replace
cp "$ROOT/compose.yaml" "$FIX/prev-compose.yaml"
printf '\n# previous release template\n' >>"$FIX/prev-compose.yaml"
cp "$ROOT/compose.yaml" "$FIX/v1.2.3/compose.yaml"
printf '\n# target release template\n' >>"$FIX/v1.2.3/compose.yaml"
cp "$FIX/prev-compose.yaml" "$D/compose.yaml"
chmod 640 "$D/compose.yaml"
# Target metadata must match the modified target template; regenerate both.
upgrade_write_meta "$TARGET_META" v1.2.3 1.2.3 "$TARGET_DIGEST" 310 \
    "$FIX/v1.2.3/compose.yaml" "$FIX/v1.2.3/compose.standalone.yaml"
cp "$TARGET_META" "$LATEST_META"
upgrade_write_meta "$PREV_META" v1.2.2 1.2.2 "$TARGET_DIGEST" 310 \
    "$FIX/prev-compose.yaml" "$FIX/v1.2.3/compose.standalone.yaml"
: >"$TMP/log"
upg_plan "$D" --version v1.2.3 >"$TMP/up-prev-plan.out"
grep -Fq 'matches previous release template' "$TMP/up-prev-plan.out"
grep -Fq '+# target release template' "$TMP/up-prev-plan.out"
upg_apply "$D" --version v1.2.3 >"$TMP/up-prev-apply.out"
cmp "$D/compose.yaml" "$FIX/v1.2.3/compose.yaml"
[ "$(stat -c %a "$D/compose.yaml")" = 640 ]
set -- "$D"/data/backups/upgrade-v1.2.3-*/server-backup.zip
[ "$#" -eq 1 ] && [ -s "$1" ]
backup_file=$1
[ "$(stat -c %a "$backup_file")" = 600 ]
rollback_dir=${backup_file%/server-backup.zip}
[ -f "$rollback_dir/rollback.txt" ]
[ "$(stat -c %a "$rollback_dir/rollback.txt")" = 600 ]
cmp "$FIX/prev-compose.yaml" "$rollback_dir/files/compose.yaml"
[ "$(stat -c %a "$rollback_dir/files/compose.yaml")" = 600 ]
[ "$(stat -c %a "$rollback_dir/files/.env")" = 600 ]
grep -Fq 'New inactive .env options added; backup:' "$TMP/up-prev-apply.out"
grep -Fq '#NEW_OPTION=example' "$D/.env"
grep -Fq '#ANOTHER_NEW=2' "$D/.env"
grep -Fq '#SECRET_NEW_KEY=target-example-value' "$D/.env"
grep -Fq 'EXISTING_ACTIVE=local' "$D/.env"
[ "$(grep -c '^#NEW_OPTION=' "$D/.env")" -eq 1 ]
grep -Fq 'Backup:                ' "$TMP/up-prev-apply.out"
grep -Fq "$backup_file" "$TMP/up-prev-apply.out"
grep -Fq 'Previous image:        ghcr.io/bashrusakh/deskforge:latest (ID sha256:previousimage)' "$TMP/up-prev-apply.out"
grep -Fq 'Served version:        v1.2.3 (matches target)' "$TMP/up-prev-apply.out"
grep -Fq 'Served commit:         0123456 (matches target)' "$TMP/up-prev-apply.out"
grep -Fq 'Rollback instructions' "$TMP/up-prev-apply.out"
grep -Fxq "     cp -p '$rollback_dir/files/.env' '$D/.env'" "$TMP/up-prev-apply.out"
grep -Fxq "     cp -p '$rollback_dir/files/compose.yaml' '$D/compose.yaml'" "$TMP/up-prev-apply.out"
grep -Fq 'env -u RUSTDESK_API_JWT_KEY -u SECRET_ENCRYPTION_KEY -u RUSTDESK_API_APP_REQUIRE_ADMIN_MFA -u DESKFORGE_DOMAIN' "$TMP/up-prev-apply.out"
upg_has_log 'run --rm --no-deps -T --pull never --entrypoint /app/apimain rustdesk backup --out -'
upg_has_log 'pull ghcr.io/bashrusakh/deskforge@sha256:aaaa'
upg_has_log 'tag sha256:targetimage ghcr.io/bashrusakh/deskforge:latest'
# backup must precede compose replacement, pull and up
awk '/run --rm.*backup --out -/{b=NR} /up --no-build -d/{u=NR} /^.*\|pull ghcr/{p=NR} END{exit !(b>0 && u>b && p>b)}' "$TMP/log"
echo 'PASS apply replaces a previous template after backup and verifies target'

# A managed Compose edit after planning/backup must refuse replacement rather
# than overwrite the operator's change.
upgrade_fixture compose-race
cp "$ROOT/compose.yaml" "$FIX/prev-compose.yaml"
printf '\n# previous release template\n' >>"$FIX/prev-compose.yaml"
cp "$ROOT/compose.yaml" "$FIX/v1.2.3/compose.yaml"
printf '\n# target release template\n' >>"$FIX/v1.2.3/compose.yaml"
cp "$FIX/prev-compose.yaml" "$D/compose.yaml"
chmod 640 "$D/compose.yaml"
upgrade_write_meta "$TARGET_META" v1.2.3 1.2.3 "$TARGET_DIGEST" 310 \
    "$FIX/v1.2.3/compose.yaml" "$FIX/v1.2.3/compose.standalone.yaml"
cp "$TARGET_META" "$LATEST_META"
upgrade_write_meta "$PREV_META" v1.2.2 1.2.2 "$TARGET_DIGEST" 310 \
    "$FIX/prev-compose.yaml" "$FIX/v1.2.3/compose.standalone.yaml"
: >"$TMP/log"
if MUTATE_COMPOSE_AFTER_BACKUP="$D/compose.yaml" upg_apply "$D" --version v1.2.3 \
    >"$TMP/race.out" 2>"$TMP/race.err"; then exit 1; fi
grep -Fq 'changed after the plan; refusing to overwrite it' "$TMP/race.err"
grep -Fq 'Rollback instructions' "$TMP/race.err"
grep -Fq '# changed after prepare' "$D/compose.yaml"
grep -Fq '# previous release template' "$D/compose.yaml"
if grep -Fq '# target release template' "$D/compose.yaml"; then exit 1; fi
upg_no_pull_up
upg_has_log 'backup --out -'
echo 'PASS managed Compose change after planning refuses overwrite'

# Backup failure fails closed before any change.
upgrade_fixture backup-fail
: >"$TMP/log"
BACKUP_FAIL=1
before=$(snapshot "$D")
if BACKUP_FAIL=1 upg_apply "$D" --version v1.2.3 >"$TMP/backup-fail.out" 2>"$TMP/backup-fail.err"; then exit 1; fi
unset BACKUP_FAIL
grep -Fq 'pre-upgrade backup failed' "$TMP/backup-fail.err"
grep -Fq 'no changes were made' "$TMP/backup-fail.err"
[ "$before" = "$(snapshot "$D")" ]
if ls "$D"/data/backups/upgrade-v1.2.3-* >/dev/null 2>&1; then exit 1; fi
upg_no_pull_up
upg_has_log 'backup --out -'
echo 'PASS apply fails closed when the pre-upgrade backup cannot be produced'

# Invalid/junk backup content also fails closed.
upgrade_fixture backup-junk
: >"$TMP/log"
before=$(snapshot "$D")
if BACKUP_EMPTY=1 upg_apply "$D" --version v1.2.3 >"$TMP/backup-empty.out" 2>"$TMP/backup-empty.err"; then exit 1; fi
grep -Fq 'pre-upgrade backup archive is empty' "$TMP/backup-empty.err"
[ "$before" = "$(snapshot "$D")" ]
if BACKUP_JUNK=1 upg_apply "$D" --version v1.2.3 >"$TMP/backup-junk.out" 2>"$TMP/backup-junk.err"; then exit 1; fi
grep -Fq 'not a complete ZIP archive' "$TMP/backup-junk.err"
[ "$before" = "$(snapshot "$D")" ]
upg_no_pull_up
echo 'PASS apply rejects empty or invalid backups before changes'

# --skip-backup is explicit and reported; rollback copies still exist.
upgrade_fixture skip-backup
: >"$TMP/log"
upg_apply "$D" --version v1.2.3 --skip-backup >"$TMP/skip.out" 2>"$TMP/skip.err"
grep -Fq 'WARNING: --skip-backup' "$TMP/skip.err"
grep -Fq 'Backup:                NOT CREATED (--skip-backup override' "$TMP/skip.out"
grep -Fq 'NOT CREATED (--skip-backup override)' "$TMP/skip.out"
if grep -Fq 'backup --out -' "$TMP/log"; then exit 1; fi
set -- "$D"/data/backups/upgrade-v1.2.3-*/files/.env
[ "$#" -eq 1 ] && [ -f "$1" ]
echo 'PASS explicit --skip-backup is reported and skips only the archive'

# Image pinned to a different tag fails before any change; pinned target tag is
# accepted and retagged to the pulled digest.
upgrade_fixture image-pin
sed -i 's#ghcr.io/bashrusakh/deskforge:latest#ghcr.io/bashrusakh/deskforge:1.2.2#' "$D/compose.yaml"
LOCAL_IMAGE=ghcr.io/bashrusakh/deskforge:1.2.2
CONTAINER_IMAGE_REF=ghcr.io/bashrusakh/deskforge:1.2.2
export LOCAL_IMAGE CONTAINER_IMAGE_REF
# Local compose now customized; keep upstream unchanged.
before=$(snapshot "$D")
: >"$TMP/log"
upg_plan "$D" --version v1.2.3 >"$TMP/pin-plan.out"
grep -Fq 'local Compose pins image tag 1.2.2' "$TMP/pin-plan.out"
grep -Fq 'refuse' "$TMP/pin-plan.out"
if upg_apply "$D" --version v1.2.3 >"$TMP/pin-apply.out" 2>"$TMP/pin-apply.err"; then exit 1; fi
grep -Fq 'local Compose pins image tag 1.2.2' "$TMP/pin-apply.err"
[ "$before" = "$(snapshot "$D")" ]
[ ! -e "$D/data/backups" ]
upg_no_mutation
# Pinned to the target tag is compatible.
sed -i 's#ghcr.io/bashrusakh/deskforge:1.2.2#ghcr.io/bashrusakh/deskforge:1.2.3#' "$D/compose.yaml"
LOCAL_IMAGE=ghcr.io/bashrusakh/deskforge:1.2.3
export LOCAL_IMAGE
upg_apply "$D" --version v1.2.3 --skip-backup >"$TMP/pin-ok.out"
grep -Fq 'DeskForge upgraded.' "$TMP/pin-ok.out"
upg_has_log 'tag sha256:targetimage ghcr.io/bashrusakh/deskforge:1.2.3'
echo 'PASS local pinned image tags are checked against the target'

# Verification waits, fails clearly and never auto-rolls back.
upgrade_fixture verification-fail
: >"$TMP/log"
if SERVED_VERSION=v9.9.9 upg_apply "$D" --version v1.2.3 --skip-backup >"$TMP/verify-fail.out" 2>"$TMP/verify-fail.err"; then exit 1; fi
grep -Fq 'verification timed out' "$TMP/verify-fail.err"
grep -Fq 'Rollback instructions' "$TMP/verify-fail.err"
if grep -Eq ' down$| restore ' "$TMP/log"; then exit 1; fi
[ "$(grep -c 'up --no-build -d$' "$TMP/log")" -eq 1 ]
echo 'PASS failed verification reports rollback without auto-rollback'

# Explicit --dry-run and invalid arguments/versions fail closed.
upgrade_fixture invalid-args
: >"$TMP/log"
before=$(snapshot "$D")
upg_plan "$D" --version v1.2.3 --dry-run >"$TMP/dry.out"
grep -Fq 'DeskForge upgrade plan (read-only; nothing was changed)' "$TMP/dry.out"
[ "$before" = "$(snapshot "$D")" ]
for args in "--version v1.2" "--version 1.2.3" "--version v01.2.3" "--version latest" "--apply --dry-run" "--skip-backup"; do
    if upg_plan "$D" $args >"$TMP/invalid.out" 2>&1; then
        printf 'unexpected upgrade success: %s\n' "$args" >&2
        exit 1
    fi
done
if env DESKFORGE_INSTALL_DIR="$D" sh "$ROOT/install.sh" --version v1.2.3 >"$TMP/invalid.out" 2>&1; then exit 1; fi
if env DESKFORGE_INSTALL_DIR="$D" sh "$ROOT/install.sh" --upgrade --domain desk.example.org >"$TMP/invalid.out" 2>&1; then exit 1; fi
if env DESKFORGE_INSTALL_DIR="$D" sh "$ROOT/install.sh" --upgrade --apply --skip-backup --dry-run >"$TMP/invalid.out" 2>&1; then exit 1; fi
[ "$before" = "$(snapshot "$D")" ]
if env DESKFORGE_INSTALL_DIR="$TMP/upgrade-missing" sh "$ROOT/install.sh" --upgrade --version v1.2.3 >"$TMP/missing.out" 2>&1; then exit 1; fi
grep -Fq 'existing deployment directory' "$TMP/missing.out"
[ ! -e "$TMP/upgrade-missing" ]
echo 'PASS invalid upgrade arguments and versions are refused'

# Standalone template selection uses compose.standalone.yaml at the tag.
upgrade_fixture standalone-plan
cp "$ROOT/compose.standalone.yaml" "$D/compose.standalone.yaml"
rm -f "$D/compose.yaml"
printf 'DESKFORGE_DOMAIN=desk.example.org\n' >>"$D/.env"
# The target manifest lists both baseline files; the standalone file matches.
upg_plan "$D" --version v1.2.3 >"$TMP/standalone-plan.out"
grep -Fq 'Target template:     compose.standalone.yaml at v1.2.3' "$TMP/standalone-plan.out"
grep -Fq 'matches target tag template exactly' "$TMP/standalone-plan.out"
echo 'PASS standalone deployment selects the standalone target template'

# Invalid metadata format/version fails closed before any change.
upgrade_fixture bad-meta
printf 'format=wrong\nformat_version=99\n' >"$TMP/bad-meta"
cp "$TMP/bad-meta" "$LATEST_META"
cp "$TMP/bad-meta" "$TARGET_META"
before=$(snapshot "$D")
if env DESKFORGE_INSTALL_DIR="$D" LATEST_META="$TARGET_META" TARGET_META="$TARGET_META" \
    UPGRADE_RAW_DIR="$FIX" sh "$ROOT/install.sh" --upgrade >"$TMP/bad-meta.out" 2>"$TMP/bad-meta.err"; then exit 1; fi
grep -Fq 'invalid or uses an unsupported format' "$TMP/bad-meta.err"
[ "$before" = "$(snapshot "$D")" ]
echo 'PASS unsupported release metadata fails closed'

# Escaped metadata values are validated and decoded for plan output without
# changing the strict metadata contract.
upgrade_fixture metadata-escapes
awk '
    /^database\.irreversible_migrations\.1\.summary=/ {
        print "database.irreversible_migrations.1.summary=migration\\nline\\\\tail"
        next
    }
    /^advisories\.count=0$/ {
        print "advisories.count=1"
        print "advisories.1.id=adv-1"
        print "advisories.1.severity=warning"
        print "advisories.1.summary=advisory\\nline\\\\tail"
        print "advisories.1.url=https://example.invalid/a"
        next
    }
    { print }
' "$TARGET_META" >"$CASE/escaped.meta"
cp "$CASE/escaped.meta" "$TARGET_META"
cp "$TARGET_META" "$LATEST_META"
upg_plan "$D" --version v1.2.3 >"$TMP/escaped-plan.out"
grep -Fq '    - 309: migration' "$TMP/escaped-plan.out"
grep -Fq '  - [warning] adv-1: advisory' "$TMP/escaped-plan.out"
grep -Fq 'line\tail' "$TMP/escaped-plan.out"
if grep -Fq 'migration\nline' "$TMP/escaped-plan.out" ||
    grep -Fq 'advisory\nline' "$TMP/escaped-plan.out"; then
    echo 'escaped metadata was printed literally' >&2
    exit 1
fi
echo 'PASS escaped metadata is decoded for plan output'

# A local digest pin with a digest-less target reports that honestly.
upgrade_fixture image-digestless
sed -i '/^image\.digest=/d' "$TARGET_META"
cp "$TARGET_META" "$LATEST_META"
LOCAL_IMAGE='ghcr.io/bashrusakh/deskforge@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'
CONTAINER_IMAGE_REF=$LOCAL_IMAGE
export LOCAL_IMAGE CONTAINER_IMAGE_REF
upg_plan "$D" --version v1.2.3 >"$TMP/digestless-plan.out"
grep -Fq 'local Compose pins image digest sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb, but the target release manifest has no digest (expected ghcr.io/bashrusakh/deskforge:1.2.3)' "$TMP/digestless-plan.out"
if grep -Fq 'not target (expected' "$TMP/digestless-plan.out"; then exit 1; fi
echo 'PASS digest-less target image message is accurate'
