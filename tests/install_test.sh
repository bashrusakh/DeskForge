#!/bin/sh
# DeskForge installer regression test. Runs unprivileged in a temporary fixture.
#
# Docker and curl are stubbed at the external boundary (daemon operations and
# downloads); `docker compose config` uses the real CLI when it is available.
set -u

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
INSTALLER=$ROOT/install.sh
TMP=$(mktemp -d "${TMPDIR:-/tmp}/deskforge-installer.XXXXXX") || exit 1
trap 'rm -rf "$TMP"' EXIT
trap 'exit 1' HUP INT TERM

BIN=$TMP/bin
LOG=$TMP/docker.log
mkdir -p "$BIN" "$TMP/templates"
cp "$ROOT/compose.yaml" "$ROOT/.env.example" "$TMP/templates/"
REAL_DOCKER=$(command -v docker 2>/dev/null || true)

PASS=0
FAIL=0
ok() { printf 'ok   %s\n' "$1"; PASS=$((PASS + 1)); }
bad() { printf 'FAIL %s\n' "$1"; FAIL=$((FAIL + 1)); }
check() { # check NAME COMMAND...
    _name=$1
    shift
    if "$@" >/dev/null 2>&1; then ok "$_name"; else bad "$_name"; fi
}
check_grep() { # check_grep NAME PATTERN FILE
    _name=$1
    if grep -q "$2" "$3" 2>/dev/null; then ok "$_name"; else bad "$_name"; fi
}
check_eq() { # check_eq NAME EXPECTED ACTUAL
    if [ "$2" = "$3" ]; then ok "$1"; else bad "$1 (expected [$2], got [$3])"; fi
}

# --- stubs -----------------------------------------------------------------
cat >"$BIN/curl" <<'EOF'
#!/bin/sh
out=
url=
while [ $# -gt 0 ]; do
    case $1 in
        -o) out=$2; shift 2 ;;
        -*) shift ;;
        *) url=$1; shift ;;
    esac
done
[ -n "$out" ] || exit 2
case $url in
    */compose.yaml) cp "$TEMPLATES/compose.yaml" "$out" ;;
    */.env.example) cp "$TEMPLATES/.env.example" "$out" ;;
    *) exit 22 ;;
esac
EOF

cat >"$BIN/docker" <<'EOF'
#!/bin/sh
# External boundary: daemon operations are stubbed; config is delegated to the
# real CLI when available, otherwise the service environment comes from .env.
printf '%s|%s|%s\n' "$PWD" "${RUSTDESK_API_JWT_KEY-<unset>}" "$*" >>"$DOCKER_STUB_LOG"
if [ "$1" = info ]; then
    [ "${DOCKER_STUB_INFO_FAIL:-0}" = 1 ] && exit 1
    exit 0
fi
if [ "$1" = compose ]; then
    [ "${2-}" = version ] && exit 0
    for a in "$@"; do
        case $a in
            pull)
                [ "${DOCKER_STUB_PULL_FAIL:-0}" = 1 ] && exit 1
                cksum .env 2>/dev/null >>"$DOCKER_STUB_LOG.pull-env" || true
                exit 0 ;;
            up) exit 0 ;;
        esac
    done
fi
if [ -n "$REAL_DOCKER" ]; then exec "$REAL_DOCKER" "$@"; fi
case "$*" in
    *" config --quiet") exit 0 ;;
    *" config --environment")
        awk '/^RUSTDESK_API_JWT_KEY=/ { v=substr($0,index($0,"=")+1); if(v ~ /^".*"$/) v=substr(v,2,length(v)-2); print "RUSTDESK_API_JWT_KEY=" v }' .env
        exit 0 ;;
    *" config --format json")
        printf '{"services":{"rustdesk":{"environment":{'
        awk -F= '/^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*=/ {
            k=$1; sub(/^[[:space:]]*(export[[:space:]]+)?/, "", k); sub(/[[:space:]]*$/, "", k)
            v=substr($0, index($0, "=") + 1)
            sub(/^[[:space:]]*/, "", v); sub(/[[:space:]]*$/, "", v)
            if (v ~ /^".*"$/) { v=substr(v, 2, length(v) - 2) }
            printf "%s\"%s\":\"%s\"", sep, k, v; sep="," }' .env
        printf '}}}\n'
        exit 0 ;;
esac
exit 1
EOF
chmod 755 "$BIN/curl" "$BIN/docker"

run_installer() { # run_installer DIR [ENV=value...]
    dir=$1
    shift
    env PATH="$BIN:$PATH" DESKFORGE_INSTALL_DIR="$dir" DOCKER_STUB_LOG="$LOG" \
        TEMPLATES="$TMP/templates" REAL_DOCKER="$REAL_DOCKER" "$@" sh "$INSTALLER"
}

seed_dir() { # seed_dir DIR [JWT-LINE]
    dir=$1
    mkdir -p "$dir"
    cp "$TMP/templates/compose.yaml" "$dir/compose.yaml"
    grep -v '^RUSTDESK_API_JWT_KEY=' "$TMP/templates/.env.example" >"$dir/.env"
    [ $# -lt 2 ] || printf '%s\n' "$2" >>"$dir/.env"
}

# --- fresh install ---------------------------------------------------------
D=$TMP/fresh/deskforge
if run_installer "$D" >"$TMP/fresh.out" 2>&1; then ok fresh-run; else bad fresh-run; cat "$TMP/fresh.out"; fi
check_eq fresh-dir-mode 700 "$(stat -c %a "$D" 2>/dev/null)"
check_eq fresh-env-mode 600 "$(stat -c %a "$D/.env" 2>/dev/null)"
check_eq fresh-compose-mode 644 "$(stat -c %a "$D/compose.yaml" 2>/dev/null)"
check fresh-data-dirs test -d "$D/data/server" -a -d "$D/data/api" -a -d "$D/data/uploads"
check_grep fresh-jwt '^RUSTDESK_API_JWT_KEY=[0-9a-f]\{64\}$' "$D/.env"
check_grep fresh-pull 'compose --env-file .env -f compose.yaml pull' "$LOG"
check_grep fresh-up 'up --no-build -d' "$LOG"
# M1: every Compose call that resolves files runs from the install directory.
if awk -F'|' -v d="$D" '$3 ~ /^compose / && $3 !~ /^compose version/ && $1 != d' "$LOG" | grep -q .; then
    bad compose-cwd
else
    ok compose-cwd
fi

# --- rerun preserves configuration, JWT and data ---------------------------
printf 'data\n' >"$D/data/server/peer.dat"
before_env=$(cksum "$D/.env")
before_compose=$(cksum "$D/compose.yaml")
before_data=$(cksum "$D/data/server/peer.dat")
run_installer "$D" >"$TMP/rerun.out" 2>&1 && ok rerun-run || bad rerun-run
check_eq rerun-env "$before_env" "$(cksum "$D/.env")"
check_eq rerun-compose "$before_compose" "$(cksum "$D/compose.yaml")"
check_eq rerun-data "$before_data" "$(cksum "$D/data/server/peer.dat")"

# --- JWT states ------------------------------------------------------------
jwt_case() { # jwt_case NAME JWT-LINE EXPECT (kept|repaired)
    name=$1
    dir=$TMP/jwt-$name/deskforge
    seed_dir "$dir" "$2"
    chmod 644 "$dir/.env"
    before=$(cksum "$dir/.env")
    before_mode=$(stat -c %a "$dir/.env")
    run_installer "$dir" >"$TMP/jwt-$name.out" 2>&1 && ok "jwt-$name-run" || bad "jwt-$name-run"
    case $3 in
        kept)
            check_eq "jwt-$name-kept" "$before" "$(cksum "$dir/.env")"
            check_eq "jwt-$name-mode-kept" "$before_mode" "$(stat -c %a "$dir/.env")"
            check_grep "jwt-$name-warning" 'accessible to group/other' "$TMP/jwt-$name.out"
            ;;
        repaired)
            check_grep "jwt-$name-repaired" '^RUSTDESK_API_JWT_KEY=[0-9a-f]\{64\}$' "$dir/.env"
            check_eq "jwt-$name-mode" 640 "$(stat -c %a "$dir/.env")"
            ;;
    esac
}
jwt_case missing '' repaired
jwt_case blank 'RUSTDESK_API_JWT_KEY=' repaired
jwt_case legacy 'RUSTDESK_API_JWT_KEY=your-secret-jwt-key-change-this' repaired
jwt_case quoted 'RUSTDESK_API_JWT_KEY="quotedvalue"' kept

# --- shell JWT does not override .env --------------------------------------
D=$TMP/shelljwt/deskforge
seed_dir "$D" 'RUSTDESK_API_JWT_KEY=keepthis'
before=$(cksum "$D/.env")
: >"$LOG"
export RUSTDESK_API_JWT_KEY=shellvalue
run_installer "$D" >"$TMP/shelljwt.out" 2>&1 && ok shelljwt-run || bad shelljwt-run
unset RUSTDESK_API_JWT_KEY
check_eq shelljwt-env-kept "$before" "$(cksum "$D/.env")"
if awk -F'|' '$3 ~ /^compose / && $3 !~ /^compose version/ && $2 != "<unset>"' "$LOG" | grep -q .; then
    bad shelljwt-not-passed
else
    ok shelljwt-not-passed
fi

# --- existing compose.yaml is preserved ------------------------------------
D=$TMP/compose/deskforge
seed_dir "$D" 'RUSTDESK_API_JWT_KEY=keepthis'
printf '# local customization\n' >>"$D/compose.yaml"
before=$(cksum "$D/compose.yaml")
run_installer "$D" >/dev/null 2>&1 && ok compose-kept-run || bad compose-kept-run
check_eq compose-kept "$before" "$(cksum "$D/compose.yaml")"

# --- pull happens before an existing .env is rewritten ----------------------
D=$TMP/order/deskforge
seed_dir "$D" 'RUSTDESK_API_JWT_KEY=your-secret-jwt-key-change-this'
before=$(cksum "$D/.env" | cut -d' ' -f1,2)
rm -f "$LOG.pull-env"
run_installer "$D" >"$TMP/order.out" 2>&1 && ok order-run || bad order-run
check_eq order-pull-saw-old-env "$before" "$(cut -d' ' -f1,2 "$LOG.pull-env" 2>/dev/null)"
check_grep order-env-repaired '^RUSTDESK_API_JWT_KEY=[0-9a-f]\{64\}$' "$D/.env"
# a failed pull leaves the existing .env untouched
D=$TMP/pullfail/deskforge
seed_dir "$D" 'RUSTDESK_API_JWT_KEY=your-secret-jwt-key-change-this'
before=$(cksum "$D/.env")
if run_installer "$D" DOCKER_STUB_PULL_FAIL=1 >"$TMP/pullfail.out" 2>&1; then
    bad pullfail-exit
else
    ok pullfail-exit
fi
check_eq pullfail-env-unchanged "$before" "$(cksum "$D/.env")"
check_grep pullfail-message 'image pull failed; .env was not modified' "$TMP/pullfail.out"

# --- path validation and symlink refusal -----------------------------------
for p in relative/path /.. /.; do
    if run_installer "$p" >"$TMP/path.out" 2>&1; then
        bad "path-$p"
    else
        check_grep "path-$p" 'must ' "$TMP/path.out"
    fi
done
D=$TMP/symlink/deskforge
mkdir -p "$D"
ln -s "$TMP/elsewhere" "$D/.env"
if run_installer "$D" >"$TMP/symlink.out" 2>&1; then bad symlink-exit; else ok symlink-exit; fi
check_grep symlink-message 'refusing symlinked path' "$TMP/symlink.out"
check symlink-no-write test ! -e "$TMP/elsewhere"

# --- docker access failure -------------------------------------------------
D=$TMP/noaccess/deskforge
if run_installer "$D" DOCKER_STUB_INFO_FAIL=1 >"$TMP/noaccess.out" 2>&1; then
    bad docker-access-exit
else
    ok docker-access-exit
fi
check_grep docker-access-message 'cannot access the Docker daemon' "$TMP/noaccess.out"

# --- existing but inaccessible data/ warns and continues --------------------
D=$TMP/datawarn/deskforge
seed_dir "$D" 'RUSTDESK_API_JWT_KEY=keepthis'
mkdir "$D/data"
chmod 500 "$D/data"
if run_installer "$D" >"$TMP/datawarn.out" 2>&1; then ok datawarn-run; else bad datawarn-run; fi
check_grep datawarn-message 'using existing' "$TMP/datawarn.out"
chmod 700 "$D/data"

# --- replacement retains owner/group access; read-only input is supported ---
D=$TMP/replace/deskforge
seed_dir "$D" 'RUSTDESK_API_JWT_KEY='
chmod 400 "$D/.env"
inode=$(stat -c %i "$D/.env")
run_installer "$D" >"$TMP/replace.out" 2>&1 && ok replace-run || bad replace-run
check_eq replace-mode 600 "$(stat -c %a "$D/.env")"
if [ "$inode" != "$(stat -c %i "$D/.env")" ]; then ok replace-inode; else bad replace-inode; fi
check_grep replace-jwt '^RUSTDESK_API_JWT_KEY=[0-9a-f]\{64\}$' "$D/.env"

# --- existing install directory mode is untouched on rerun -----------------
D=$TMP/dirmode/deskforge
mkdir -p "$D"
chmod 750 "$D"
run_installer "$D" >/dev/null 2>&1 && ok dirmode-run || bad dirmode-run
check_eq dirmode-unchanged 750 "$(stat -c %a "$D")"

# --- fallback without the docker CLI (stub resolves .env directly) ---------
D=$TMP/fallback/deskforge
run_installer "$D" REAL_DOCKER= >"$TMP/fallback.out" 2>&1 && ok fallback-run || bad fallback-run
check_grep fallback-jwt '^RUSTDESK_API_JWT_KEY=[0-9a-f]\{64\}$' "$D/.env"

# --- key generation without openssl ----------------------------------------
NOSSL=$TMP/nossl
mkdir -p "$NOSSL"
for d in /usr/bin /bin; do
    for f in "$d"/*; do
        n=${f##*/}
        [ "$n" = openssl ] && continue
        [ -e "$NOSSL/$n" ] || ln -s "$f" "$NOSSL/$n"
    done
done
D=$TMP/nossl-case/deskforge
( PATH=$NOSSL; run_installer "$D" ) >"$TMP/nossl.out" 2>&1 && ok nossl-run || bad nossl-run
check_grep nossl-jwt '^RUSTDESK_API_JWT_KEY=[0-9a-f]\{64\}$' "$D/.env"

# --- group access survives a JWT repair -------------------------------------
D=$TMP/group/deskforge
seed_dir "$D" 'RUSTDESK_API_JWT_KEY='
chmod 640 "$D/.env"
group=$(stat -c %g "$D/.env")
run_installer "$D" >"$TMP/group.out" 2>&1 && ok group-run || bad group-run
check_eq group-mode 640 "$(stat -c %a "$D/.env")"
check_eq group-gid "$group" "$(stat -c %g "$D/.env")"
check_grep group-jwt '^RUSTDESK_API_JWT_KEY=[0-9a-f]\{64\}$' "$D/.env"

# Preserve an effective named-user ACL, if the platform supports POSIX ACLs.
if command -v setfacl >/dev/null 2>&1 && command -v getfacl >/dev/null 2>&1; then
    D=$TMP/acl/deskforge
    seed_dir "$D" 'RUSTDESK_API_JWT_KEY='
    chmod 640 "$D/.env"
    other_uid=65534
    [ "$(id -u)" != "$other_uid" ] || other_uid=65533
    if setfacl -m "u:$other_uid:r--" "$D/.env" 2>/dev/null; then
        before_acl=$(getfacl -cp "$D/.env")
        run_installer "$D" >"$TMP/acl.out" 2>&1 && ok acl-run || bad acl-run
        check_eq acl-effective "$before_acl" "$(getfacl -cp "$D/.env")"
    else
        printf 'SKIP named ACL check (filesystem does not support ACLs)\n'
    fi
else
    printf 'SKIP named ACL check (ACL tools unavailable)\n'
fi

# --- real Compose: verify the exact service and rollback on invalid candidates
if [ -n "$REAL_DOCKER" ]; then
    D=$TMP/m2/deskforge
    seed_dir "$D" 'RUSTDESK_API_JWT_KEY=keep-this-key'
    cat >"$D/compose.yaml" <<'EOF'
services:
  rustdesk:
    image: ghcr.io/bashrusakh/deskforge:latest
    environment:
      RUSTDESK_API_JWT_KEY: ""
  z-other:
    image: busybox
    environment:
      RUSTDESK_API_JWT_KEY: unrelated
EOF
    before=$(cksum "$D/.env")
    inode=$(stat -c %i "$D/.env")
    if run_installer "$D" >"$TMP/m2.out" 2>&1; then bad m2-exit; else ok m2-exit; fi
    check_eq m2-env "$before" "$(cksum "$D/.env")"
    check_eq m2-inode "$inode" "$(stat -c %i "$D/.env")"

    # A blank JWT in an unrelated service must not cause rotation.
    D=$TMP/other/deskforge
    seed_dir "$D" 'RUSTDESK_API_JWT_KEY=keep-this-key'
    cat >>"$D/compose.yaml" <<'EOF'
  z-other:
    image: busybox
    environment:
      RUSTDESK_API_JWT_KEY: ""
EOF
    before=$(cksum "$D/.env")
    run_installer "$D" >"$TMP/other.out" 2>&1 && ok other-run || bad other-run
    check_eq other-env "$before" "$(cksum "$D/.env")"

    # A candidate cannot repair a hardcoded blank service key. Restore the
    # original inode, content and access mode when final validation fails.
    D=$TMP/rollback/deskforge
    seed_dir "$D" 'RUSTDESK_API_JWT_KEY='
    chmod 640 "$D/.env"
    cat >"$D/compose.yaml" <<'EOF'
services:
  rustdesk:
    image: ghcr.io/bashrusakh/deskforge:latest
    env_file: .env
    environment:
      RUSTDESK_API_JWT_KEY: ""
EOF
    before=$(cksum "$D/.env")
    inode=$(stat -c %i "$D/.env")
    if run_installer "$D" >"$TMP/rollback.out" 2>&1; then bad rollback-exit; else ok rollback-exit; fi
    check_eq rollback-env "$before" "$(cksum "$D/.env")"
    check_eq rollback-inode "$inode" "$(stat -c %i "$D/.env")"
    check_eq rollback-mode 640 "$(stat -c %a "$D/.env")"
    check_grep rollback-message 'does not receive the generated JWT' "$TMP/rollback.out"
else
    printf 'SKIP real Compose environment checks (Docker CLI unavailable)\n'
fi

printf '\n%d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
