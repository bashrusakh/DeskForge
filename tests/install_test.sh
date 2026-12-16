#!/bin/sh
# Installer contract tests: stub downloads/daemon operations, use real Compose
# for config parsing when available. Run in a disposable directory.
set -eu
# Run baseline cases independently of how the test harness itself was invoked.
unset SUDO_UID SUDO_GID RUSTDESK_API_APP_REQUIRE_ADMIN_MFA SECRET_ENCRYPTION_KEY COMPOSE_FILE COMPOSE_PATH_SEPARATOR COMPOSE_PROJECT_NAME
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
trap 'exit 1' HUP INT TERM
mkdir "$TMP/bin"
export ROOT TMP
REAL_DOCKER=$(command -v docker || true)
export REAL_DOCKER
cat >"$TMP/bin/curl" <<'EOF'
#!/bin/sh
[ "${DOWNLOAD_FAIL:-0}" = 0 ] || exit 1
case "$2" in
    */compose.yaml) [ "${COMPOSE_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "$ROOT/compose.yaml" "$4" ;;
    */.env.example) [ "${ENV_DOWNLOAD_FAIL:-0}" = 0 ] || exit 1; cp "${ENV_TEMPLATE:-$ROOT/.env.example}" "$4" ;;
    *) exit 1 ;;
esac
EOF
cat >"$TMP/bin/docker" <<'EOF'
#!/bin/sh
printf '%s|%s|%s\n' "$PWD" "${RUSTDESK_API_JWT_KEY-<unset>}" "$*" >>"$TMP/log"
printf '%s|%s\n' "${COMPOSE_FILE-<unset>}" "$*" >>"$TMP/selection"
# The installer must not let an exported encryption key mask a missing .env key.
case "$*" in
    'compose --env-file '*) [ "${SECRET_ENCRYPTION_KEY+x}" != x ] || exit 1 ;;
esac
case "$*" in
    'ps -a --filter '*)
        printf '%s\n' "${DEPLOYMENT_LABELS:-}"
        exit 0 ;;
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
        awk '/^(RUSTDESK_API_JWT_KEY|SECRET_ENCRYPTION_KEY|DESKFORGE_DOMAIN)=/ {k=substr($0,1,index($0,"="));v=substr($0,index($0,"=")+1); if(v ~ /^".*"$/) v=substr(v,2,length(v)-2); print k v}' .env ;;
    *) exit 1 ;;
esac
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
grep -Fq 'https://desk.example.org/admin/' "$TMP/standalone.out"

# Ambiguous files must not silently switch modes.
cp "$ROOT/compose.yaml" "$D/"
: >"$TMP/log"
reject "$D"
grep -Fq 'both standard and standalone Compose files exist' "$TMP/error"
no_start

# Existing project labels preserve the original project and override order.
D=$TMP/with-override
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
printf 'services:\n  rustdesk:\n    environment:\n      TEST_OVERRIDE: "yes"\n' >"$D/compose.override.yaml"
: >"$TMP/selection"
run "$D"
grep -Fq '<unset>|compose --env-file .env up --no-build -d' "$TMP/selection"
: >"$TMP/selection"
run "$D" "DEPLOYMENT_LABELS=custom-project|$D/compose.yaml,$D/compose.override.yaml"
grep -Fq "$D/compose.yaml,$D/compose.override.yaml|compose --env-file .env --project-directory $D -p custom-project up --no-build -d" "$TMP/selection"

# Existing containers can use non-default storage; never create replacement
# keys even when there is no local data directory.
D=$TMP/missing-container-env
mkdir "$D"
cp "$ROOT/compose.yaml" "$D/"
: >"$TMP/log"
reject "$D" "DEPLOYMENT_LABELS=custom-project|$D/compose.yaml"
grep -Fq 'existing data or container without .env' "$TMP/error"
[ ! -e "$D/.env" ]
no_start

D=$TMP/with-override
# More than one recorded configuration is unsafe to guess.
: >"$TMP/log"
reject "$D" "DEPLOYMENT_LABELS=one|$D/compose.yaml
two|$D/compose.yaml"
no_start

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
echo 'PASS inactive env synchronization, backup, idempotence and download failure'

if [ -z "$REAL_DOCKER" ]; then echo 'NOTE: Compose parsing stubbed; real CLI unavailable'; fi
 "$TMP/log"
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
grep -Fq 'https://desk.example.org/admin/' "$TMP/standalone.out"

# Ambiguous files must not silently switch modes.
cp "$ROOT/compose.yaml" "$D/"
: >"$TMP/log"
reject "$D"
grep -Fq 'both standard and standalone Compose files exist' "$TMP/error"
no_start

# Existing project labels preserve the original project and override order.
D=$TMP/with-override
seed "$D" 'RUSTDESK_API_JWT_KEY=keep-this
SECRET_ENCRYPTION_KEY=keep-secret'
printf 'services:\n  rustdesk:\n    environment:\n      TEST_OVERRIDE: "yes"\n' >"$D/compose.override.yaml"
: >"$TMP/selection"
run "$D"
grep -Fq '<unset>|compose --env-file .env up --no-build -d' "$TMP/selection"
: >"$TMP/selection"
run "$D" "DEPLOYMENT_LABELS=custom-project|$D/compose.yaml,$D/compose.override.yaml"
grep -Fq "$D/compose.yaml,$D/compose.override.yaml|compose --env-file .env --project-directory $D -p custom-project up --no-build -d" "$TMP/selection"

# Existing containers can use non-default storage; never create replacement
# keys even when there is no local data directory.
D=$TMP/missing-container-env
mkdir "$D"
cp "$ROOT/compose.yaml" "$D/"
: >"$TMP/log"
reject "$D" "DEPLOYMENT_LABELS=custom-project|$D/compose.yaml"
grep -Fq 'existing data or container without .env' "$TMP/error"
[ ! -e "$D/.env" ]
no_start

D=$TMP/with-override
# More than one recorded configuration is unsafe to guess.
: >"$TMP/log"
reject "$D" "DEPLOYMENT_LABELS=one|$D/compose.yaml
two|$D/compose.yaml"
no_start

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
if [ -z "$REAL_DOCKER" ]; then echo 'NOTE: Compose parsing stubbed; real CLI unavailable'; fi
