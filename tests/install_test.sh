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
case "$2" in
    */compose.yaml) [ "${COMPOSE_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "$ROOT/compose.yaml" "$4" ;;
    */compose.standalone.yaml) [ "${COMPOSE_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "$ROOT/compose.standalone.yaml" "$4" ;;
    */.env.example) [ "${ENV_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "${ENV_TEMPLATE:-$ROOT/.env.example}" "$4" ;;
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
    *' up --no-build -d') [ "${UP_FAIL:-0}" = 0 ]; exit ;;
    *' config --quiet') [ "${CONFIG_FAIL:-0}" = 0 ] || exit 1 ;;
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
chmod +x "$TMP/bin/"*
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
grep -Fq "docker compose --project-directory '$D' logs | grep \"Admin Password\"" "$TMP/fresh.out"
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
        grep -Fq "sudo docker compose --project-directory '$D' logs | grep \"Admin Password\"" "$TMP/sudo.out"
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
grep -Fq "cd '$D' && COMPOSE_FILE='compose.standalone.yaml' COMPOSE_PATH_SEPARATOR=, docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/standalone.out"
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
        grep -Fq "cd '$D' && COMPOSE_FILE='custom.yaml' docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/compose-file.out"
    else
        run "$D" DOWNLOAD_FAIL=1 >"$TMP/compose-file.out"
        grep -Fq '<unset>|compose --env-file .env up --no-build -d' "$TMP/selection"
        grep -Fq "cd '$D' && docker compose --env-file .env logs | grep \"Admin Password\"" "$TMP/compose-file.out"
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
grep -Fq "cd '$D' && COMPOSE_FILE='$D/compose.yaml,$D/compose.override.yaml' COMPOSE_PATH_SEPARATOR=, docker compose --env-file .env --project-directory '$D' -p 'custom-project' logs | grep \"Admin Password\"" "$TMP/labels.out"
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
