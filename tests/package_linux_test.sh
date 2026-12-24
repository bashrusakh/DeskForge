#!/bin/sh
# DeskForge native Linux package checks.
#
# Static checks always run: package contents, metadata, maintainer scripts,
# conffiles/config files and systemd unit verification.
#
# --install additionally installs the package into a private systemd container
# (Docker/Podman), proves all services start, /api/version responds and /admin/
# returns 200, then checks upgrade preservation and uninstall behavior.
#
# Examples:
#   tests/package_linux_test.sh --deb dist/packages/deskforge_1.2.3-1_amd64.deb
#   sudo tests/package_linux_test.sh --deb ... --rpm ... --install
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH= cd -- "$script_dir/.." && pwd)

deb=
rpm=
expected_version=
max_glibc=2.34
do_install=false
runtime=${DESKFORGE_TEST_RUNTIME:-docker}
deb_image=${DESKFORGE_TEST_DEB_IMAGE:-debian:12}
rpm_image=${DESKFORGE_TEST_RPM_IMAGE:-rockylinux:9}

usage() {
    cat <<'EOF'
Usage: package_linux_test.sh [--deb PATH] [--rpm PATH] [options]

Options:
  --deb PATH         .deb to check
  --rpm PATH         .rpm to check
  --version VERSION  Expected package version (without v)
  --max-glibc VER    Fail if a binary needs a newer GLIBC_ symbol (default: 2.34,
                     the oldest documented target, Rocky/AlmaLinux 9; empty disables)
  --install          Also install into systemd containers and smoke-test
  --runtime NAME     Container runtime for --install (default: docker)
  --deb-image IMAGE  Base image for the Debian install test (default: debian:12)
  --rpm-image IMAGE  Base image for the RPM install test (default: rockylinux:9)
  -h, --help         Show this help
EOF
}

die() {
    echo "package_linux_test: $*" >&2
    exit 1
}

note() {
    echo "package_linux_test: $*"
}

while [ $# -gt 0 ]; do
    case "$1" in
        --deb)     deb=${2:-}; shift 2 ;;
        --rpm)     rpm=${2:-}; shift 2 ;;
        --version) expected_version=${2:-}; shift 2 ;;
        --max-glibc) max_glibc=${2:-}; shift 2 ;;
        --install) do_install=true; shift ;;
        --runtime) runtime=${2:-}; shift 2 ;;
        --deb-image) deb_image=${2:-}; shift 2 ;;
        --rpm-image) rpm_image=${2:-}; shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) usage >&2; die "unknown argument: $1" ;;
    esac
done

[ -n "$deb" ] || [ -n "$rpm" ] || die "pass --deb and/or --rpm"
# The RPM payload is extracted from a temporary directory later; resolve
# relative arguments against the caller's directory now.
case "$deb" in ''|/*) ;; *) deb=$(pwd)/$deb ;; esac
case "$rpm" in ''|/*) ;; *) rpm=$(pwd)/$rpm ;; esac
[ -z "$deb" ] || [ -f "$deb" ] || die "no such .deb: $deb"
[ -z "$rpm" ] || [ -f "$rpm" ] || die "no such .rpm: $rpm"
expected_version=${expected_version#v}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/deskforge-pkgtest.XXXXXX")
containers=
images=

cleanup() {
    for container in $containers; do
        "$runtime" rm -f "$container" >/dev/null 2>&1 || true
    done
    for image in $images; do
        "$runtime" rmi -f "$image" >/dev/null 2>&1 || true
    done
    rm -rf "$tmp"
}
trap cleanup EXIT HUP INT TERM

case "$(uname -m)" in
    x86_64) host_arch=amd64 ;;
    aarch64) host_arch=arm64 ;;
    *) host_arch=unknown ;;
esac

# ---------------------------------------------------------------------------
# Extraction
# ---------------------------------------------------------------------------

extract_deb() {
    source=$1
    dest=$2
    mkdir -p "$dest"
    if command -v dpkg-deb >/dev/null 2>&1; then
        dpkg-deb -x "$source" "$dest"
        dpkg-deb -e "$source" "$dest/DEBIAN"
        return 0
    fi
    command -v ar >/dev/null 2>&1 || die "dpkg-deb or ar is required to inspect $source"
    for member in $(ar t "$source"); do
        case "$member" in
            data.tar*)
                ar p "$source" "$member" >"$tmp/$member"
                tar -xf "$tmp/$member" -C "$dest"
                ;;
            control.tar*)
                ar p "$source" "$member" >"$tmp/$member"
                mkdir -p "$dest/DEBIAN"
                tar -xf "$tmp/$member" -C "$dest/DEBIAN"
                ;;
        esac
    done
}

extract_rpm() {
    source=$1
    dest=$2
    mkdir -p "$dest"
    command -v rpm2cpio >/dev/null 2>&1 || die "rpm2cpio is required to inspect $source"
    command -v cpio >/dev/null 2>&1 || die "cpio is required to inspect $source"
    (cd "$dest" && rpm2cpio "$source" | cpio -idm --quiet)
}

# ---------------------------------------------------------------------------
# Static assertions
# ---------------------------------------------------------------------------

required_paths() {
    root=$1
    for path in \
        /usr/bin/hbbs \
        /usr/bin/hbbr \
        /usr/bin/rustdesk-utils \
        /app/apimain \
        /app/conf/config.yaml \
        /app/resources \
        /usr/lib/systemd/system/deskforge.target \
        /usr/lib/systemd/system/deskforge-init.service \
        /usr/lib/systemd/system/deskforge-hbbs.service \
        /usr/lib/systemd/system/deskforge-hbbr.service \
        /usr/lib/systemd/system/deskforge-api.service \
        /usr/libexec/deskforge/init \
        /usr/libexec/deskforge/setup \
        /usr/libexec/deskforge/hbbs \
        /usr/libexec/deskforge/hbbr \
        /usr/libexec/deskforge/api \
        /usr/lib/sysusers.d/deskforge.conf \
        /usr/lib/tmpfiles.d/deskforge.conf \
        /usr/share/deskforge/deskforge.env.example \
        /data \
        /app/data \
        /app/data/acme \
        /app/runtime/log \
        /app/resources/public/upload \
        /rdgen-data
    do
        [ -e "$root$path" ] || die "package is missing $path"
    done
    for path in \
        /usr/libexec/deskforge/init \
        /usr/libexec/deskforge/setup \
        /usr/libexec/deskforge/hbbs \
        /usr/libexec/deskforge/hbbr \
        /usr/libexec/deskforge/api \
        /usr/bin/hbbs \
        /usr/bin/hbbr \
        /usr/bin/rustdesk-utils \
        /app/apimain
    do
        [ -x "$root$path" ] || die "package entry is not executable: $path"
    done
    # State directories must not be world-readable straight from the package:
    # Debian installs them before any tmpfiles run.
    for path in \
        /data /app/data /app/data/acme /app/data/log \
        /app/resources/public/upload /app/runtime /app/runtime/log /rdgen-data
    do
        mode=$(stat -c '%a' "$root$path")
        [ "$mode" = 750 ] || die "package path $path has mode $mode, expected 750"
    done
    # Identity files follow the image contract: v-prefixed version, short SHA.
    [ -f "$root/app/resources/version" ] || die "missing /app/resources/version"
    identity_version=$(cat "$root/app/resources/version")
    case "$identity_version" in
        v*) ;;
        *) die "version identity must be v-prefixed: $identity_version" ;;
    esac
    if [ -n "$expected_version" ]; then
        [ "$identity_version" = "v$expected_version" ] ||
            die "version identity $identity_version does not match v$expected_version"
    fi
    if [ -f "$root/app/resources/commit" ]; then
        identity_commit=$(cat "$root/app/resources/commit")
        case "$identity_commit" in
            ''|*[!0-9a-f]*) die "commit identity is not lowercase hex: $identity_commit" ;;
        esac
        [ "${#identity_commit}" -ge 7 ] && [ "${#identity_commit}" -le 12 ] ||
            die "commit identity is not a short SHA: $identity_commit"
    fi
    # The environment template must never carry a usable default secret.
    if grep -Eq '^(RUSTDESK_API_JWT_KEY|SECRET_ENCRYPTION_KEY)=[^[:space:]]' \
        "$root/usr/share/deskforge/deskforge.env.example"; then
        die "deskforge.env.example ships a non-empty secret"
    fi
    if [ -e "$root/etc/deskforge/deskforge.env" ]; then
        die "package must not ship /etc/deskforge/deskforge.env (generated on first install)"
    fi

    # No development-only trees (web client dependencies, caches, VCS data).
    dev_tree=$(find "$root" -type d \
        \( -name node_modules -o -name .bun -o -name __pycache__ -o -name .git \) \
        -print -quit 2>/dev/null || true)
    [ -z "$dev_tree" ] || die "package contains a development-only tree: $dev_tree"
}

check_unit_contract() {
    root=$1
    unit_dir=$root/usr/lib/systemd/system
    # Go's net.Interfaces() opens an AF_NETLINK socket; without it
    # /admin/config/server_addresses fails on packaged installs.
    grep -Eq '^RestrictAddressFamilies=.*AF_NETLINK' "$unit_dir/deskforge-api.service" ||
        die "deskforge-api.service does not allow AF_NETLINK"
    # hbbs resolves the local address for MASK-based LAN relay selection.
    grep -Eq '^RestrictAddressFamilies=.*AF_NETLINK' "$unit_dir/deskforge-hbbs.service" ||
        die "deskforge-hbbs.service does not allow AF_NETLINK"
    # The bundled gateway forwards from loopback; hbbs must trust it.
    grep -qx 'TRUSTED_PROXIES=127.0.0.1' "$root/usr/share/deskforge/deskforge.env.example" ||
        die "deskforge.env.example does not trust the bundled loopback gateway"
    # The init service may migrate an external MySQL/PostgreSQL database.
    grep -Eq '^Wants=.*network-online.target' "$unit_dir/deskforge-init.service" ||
        die "deskforge-init.service does not want network-online.target"
    grep -Eq '^After=.*network-online.target' "$unit_dir/deskforge-init.service" ||
        die "deskforge-init.service does not order after network-online.target"
    # A shared RuntimeDirectory would let one service stop delete another's
    # runtime state (/run/deskforge is owned by tmpfiles.d).
    if grep -rq '^RuntimeDirectory=' "$unit_dir"; then
        die "units must not declare RuntimeDirectory (tmpfiles.d owns /run/deskforge)"
    fi
    # Docker parity: the default logger path ./runtime/log.txt is under /app.
    grep -Eq '^ReadWritePaths=.*/app/runtime' "$unit_dir/deskforge-api.service" ||
        die "deskforge-api.service cannot write the Docker-default /app/runtime log path"
    # Service-created files inherit this umask, never the 022 default.
    for unit in deskforge-init.service deskforge-hbbs.service deskforge-hbbr.service deskforge-api.service; do
        grep -qx 'UMask=0027' "$unit_dir/$unit" ||
            die "$unit does not set UMask=0027"
    done
}

check_deb() {
    root=$tmp/deb-root
    extract_deb "$deb" "$root"
    required_paths "$root"
    check_glibc_baseline "$root"
    check_unit_contract "$root"

    control=$root/DEBIAN/control
    [ -f "$control" ] || die "missing DEBIAN/control"
    grep -qx 'Package: deskforge' "$control" || die "unexpected Package field"
    grep -q '^Depends: .*systemd' "$control" || die "deb does not depend on systemd"
    grep -Eq '^Depends:.*libc6 \(>= 2\.34\)' "$control" ||
        die "deb does not encode the verified glibc floor (libc6 >= 2.34)"
    version=$(sed -n 's/^Version: //p' "$control")
    [ -n "$version" ] || die "missing deb Version"
    if [ -n "$expected_version" ]; then
        case "$version" in
            "$expected_version"|"$expected_version"-*) ;;
            *) die "deb version $version does not match $expected_version" ;;
        esac
    fi
    arch=$(sed -n 's/^Architecture: //p' "$control")
    case "$arch" in amd64|arm64) ;; *) die "unexpected deb architecture: $arch" ;; esac
    deb_arch=$arch

    [ -f "$root/DEBIAN/conffiles" ] || die "deb has no conffiles"
    grep -qx '/app/conf/config.yaml' "$root/DEBIAN/conffiles" ||
        die "config.yaml is not a conffile"
    for script in postinst prerm postrm; do
        [ -x "$root/DEBIAN/$script" ] || die "deb is missing executable $script"
    done
    grep -q 'deskforge/setup' "$root/DEBIAN/postinst" ||
        die "postinst does not run the shared setup"
    grep -q 'deskforge.target' "$root/DEBIAN/prerm" ||
        die "prerm does not manage deskforge.target"
}

check_rpm() {
    root=$tmp/rpm-root
    extract_rpm "$rpm" "$root"
    required_paths "$root"
    check_glibc_baseline "$root"
    check_unit_contract "$root"

    command -v rpm >/dev/null 2>&1 || die "rpm is required to inspect $rpm"
    name=$(rpm -qp --qf '%{NAME}' "$rpm")
    [ "$name" = deskforge ] || die "unexpected RPM name: $name"
    version=$(rpm -qp --qf '%{VERSION}' "$rpm")
    [ -n "$version" ] || die "missing RPM version"
    if [ -n "$expected_version" ]; then
        [ "$version" = "$expected_version" ] ||
            die "rpm version $version does not match $expected_version"
    fi
    rpm_arch=$(rpm -qp --qf '%{ARCH}' "$rpm")
    case "$rpm_arch" in x86_64) pkg_arch=amd64 ;; aarch64) pkg_arch=arm64 ;; *) die "unexpected RPM arch: $rpm_arch" ;; esac

    rpm -qp --requires "$rpm" | grep -q '^systemd' || die "rpm does not require systemd"
    rpm -qp --requires "$rpm" | grep -q '^glibc >= 2.34' ||
        die "rpm does not encode the verified glibc floor (glibc >= 2.34)"
    rpm -qpc "$rpm" | grep -qx '/app/conf/config.yaml' ||
        die "config.yaml is not an RPM config file"
    scripts=$(rpm -qp --scripts "$rpm")
    printf '%s\n' "$scripts" | grep -q 'deskforge/setup' ||
        die "RPM post script does not run the shared setup"
    printf '%s\n' "$scripts" | grep -q 'deskforge.target' ||
        die "RPM scriptlets do not manage deskforge.target"
    if printf '%s\n' "$scripts" | grep -q '%systemd'; then
        die "RPM scriptlets contain unexpanded systemd macros"
    fi
}

check_glibc_baseline() {
    root=$1
    [ -n "$max_glibc" ] || return 0
    if ! command -v objdump >/dev/null 2>&1; then
        note "objdump unavailable; skipped glibc baseline check"
        return 0
    fi
    for binary in /usr/bin/hbbs /usr/bin/hbbr /usr/bin/rustdesk-utils /app/apimain; do
        highest=$(objdump -T "$root$binary" 2>/dev/null |
            grep -o 'GLIBC_[0-9.]*' | sed 's/^GLIBC_//' | sort -uV | tail -1)
        [ -n "$highest" ] || continue
        if [ "$(printf '%s\n%s\n' "$highest" "$max_glibc" | sort -V | tail -1)" != "$max_glibc" ]; then
            die "$binary requires GLIBC_$highest but the documented baseline is $max_glibc"
        fi
    done
    note "glibc symbol baseline <= $max_glibc: ok"
}

verify_units() {
    root=$1
    units="deskforge.target deskforge-init.service deskforge-hbbs.service deskforge-hbbr.service deskforge-api.service"
    for unit in $units; do
        [ -f "$root/usr/lib/systemd/system/$unit" ] || die "missing unit $unit"
    done
    if ! command -v systemd-analyze >/dev/null 2>&1; then
        note "systemd-analyze unavailable; skipped unit verification"
        return 0
    fi
    # --root resolves ExecStart and unit paths inside the extracted package.
    # Base-OS units (sysinit.target, ...) are outside the package, so missing
    # cross-package dependencies are not errors here; the installed-system
    # check below verifies the full graph.
    if systemd-analyze verify --man=no --recursive-errors=no --root="$root" $units >"$tmp/verify.log" 2>&1; then
        note "systemd-analyze verify: ok"
        return 0
    fi
    cat "$tmp/verify.log" >&2
    die "systemd-analyze verify failed"
}

# ---------------------------------------------------------------------------
# Container install test
# ---------------------------------------------------------------------------

container() {
    "$runtime" exec "$1" sh -c "$2"
}

diagnostics() {
    name=$1
    for cmd in \
        'systemctl --no-pager --failed' \
        'systemctl --no-pager status deskforge-init deskforge-hbbs deskforge-hbbr deskforge-api || true' \
        'journalctl -b --no-pager -u deskforge-init -u deskforge-hbbs -u deskforge-hbbr -u deskforge-api || true'
    do
        echo "--- $cmd" >&2
        "$runtime" exec "$name" sh -c "$cmd" >&2 2>&1 || true
    done
}

build_image() {
    tag=$1
    base=$2
    kind=$3
    dockerfile=$tmp/Dockerfile.$kind
    if [ "$kind" = deb ]; then
        cat >"$dockerfile" <<EOF
FROM $base
ENV container=docker
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends systemd systemd-sysv curl ca-certificates tzdata passwd && rm -rf /var/lib/apt/lists/*
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
EOF
    else
        cat >"$dockerfile" <<EOF
FROM $base
ENV container=docker
RUN dnf install -y systemd ca-certificates tzdata shadow-utils procps-ng && dnf clean all
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
EOF
    fi
    if ! "$runtime" build -q -t "$tag" -f "$dockerfile" "$tmp" >"$tmp/image-$kind.log" 2>&1; then
        cat "$tmp/image-$kind.log" >&2
        die "failed to build install-test image from $base"
    fi
    images="$images $tag"
}

start_container() {
    name=$1
    tag=$2
    "$runtime" run -d --name "$name" --privileged --cgroupns=host \
        -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
        --tmpfs /run --tmpfs /run/lock \
        --stop-signal SIGRTMIN+3 "$tag" >/dev/null
    containers="$containers $name"
    tries=0
    while [ "$tries" -lt 60 ]; do
        state=$("$runtime" exec "$name" systemctl is-system-running 2>/dev/null || true)
        case "$state" in
            running|degraded) return 0 ;;
        esac
        tries=$((tries + 1))
        sleep 1
    done
    "$runtime" logs "$name" | tail -50 >&2
    die "systemd did not reach a usable state in $name"
}

wait_healthy() {
    name=$1
    tries=0
    while [ "$tries" -lt 90 ]; do
        api=$(container "$name" "curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:21114/api/version" 2>/dev/null || true)
        admin=$(container "$name" "curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:21114/admin/" 2>/dev/null || true)
        if [ "$api" = 200 ] && [ "$admin" = 200 ]; then
            note "API healthy: /api/version 200, /admin/ 200"
            return 0
        fi
        tries=$((tries + 1))
        sleep 2
    done
    diagnostics "$name"
    die "API did not become healthy (last /api/version=$api /admin/=$admin)"
}

check_services_active() {
    name=$1
    for service in deskforge-init deskforge-hbbs deskforge-hbbr deskforge-api; do
        container "$name" "systemctl is-active --quiet $service" ||
            { diagnostics "$name"; die "$service is not active"; }
    done
    note "init, hbbs, hbbr and api services are active"
}

check_api_restart_keeps_native_state() {
    name=$1
    # The API restarts routinely (managed apply). The shared runtime directory
    # is owned by tmpfiles, so an API restart must not remove hbbs/hbbr state.
    for state in hbbs hbbr; do
        container "$name" "test -f /run/deskforge/$state-state.json" ||
            die "$state state file is missing before the API restart"
    done
    container "$name" 'systemctl restart deskforge-api'
    container "$name" 'systemctl is-active --quiet deskforge-api' ||
        { diagnostics "$name"; die "API did not restart"; }
    for state in hbbs hbbr; do
        container "$name" "test -f /run/deskforge/$state-state.json" ||
            die "$state state file disappeared after the API restart"
        container "$name" "systemctl is-active --quiet deskforge-$state" ||
            { diagnostics "$name"; die "$state stopped when the API restarted"; }
    done
    wait_healthy "$name"
    note "API restart preserved hbbs/hbbr runtime state"
}

check_admin_password_logged() {
    name=$1
    # The password is generated during database migration, which runs in
    # prepare-native (init). The serving API start skips migration.
    container "$name" 'journalctl -b --no-pager -u deskforge-init | grep -qF "Admin Password Is"' ||
        { diagnostics "$name"; die "deskforge-init did not log the initial admin password"; }
    note "initial admin password is in the deskforge-init journal"
}

check_state_permissions() {
    name=$1
    for dir in \
        /data /app/data /app/data/acme /app/data/log \
        /app/resources/public/upload /rdgen-data /app/runtime /app/runtime/log /run/deskforge
    do
        mode=$(container "$name" "stat -c '%a' $dir")
        [ "$mode" = 750 ] || die "$dir has mode $mode, expected 750"
    done
    for file in /app/data/rustdeskapi.db /data/db_v2.sqlite3; do
        mode=$(container "$name" "stat -c '%a' $file 2>/dev/null || true")
        [ -n "$mode" ] || continue
        # Check the world bits in octal: 0640/0600 pass, 0644 fails.
        [ $((0$mode & 7)) -eq 0 ] || die "$file is world-accessible (mode $mode)"
    done
    note "state directories are 0750 and databases are not world-readable"
}

check_default_logger_path() {
    name=$1
    # Docker parity: the config default ./runtime/log.txt resolves to /app/runtime.
    container "$name" 'sed -i "s|^RUSTDESK_API_LOGGER_PATH=|#RUSTDESK_API_LOGGER_PATH=|" /etc/deskforge/deskforge.env'
    container "$name" 'systemctl restart deskforge-api'
    wait_healthy "$name"
    container "$name" 'test -f /app/runtime/log.txt' ||
        { diagnostics "$name"; die "API did not write the Docker-default /app/runtime/log.txt"; }
    container "$name" 'sed -i "s|^#RUSTDESK_API_LOGGER_PATH=|RUSTDESK_API_LOGGER_PATH=|" /etc/deskforge/deskforge.env'
    container "$name" 'systemctl restart deskforge-api'
    wait_healthy "$name"
    note "Docker-default logger path is writable"
}

outside_state() {
    name=$1
    container "$name" 'stat -c "%a %u %g %s" /etc/deskforge-outside /etc/deskforge-outside/sentinel; cat /etc/deskforge-outside/sentinel'
}

check_symlink_safety() {
    name=$1
    container "$name" 'systemctl stop deskforge.target'
    container "$name" 'rm -rf /etc/deskforge-outside && mkdir -m 0755 /etc/deskforge-outside && printf sentinel > /etc/deskforge-outside/sentinel && chmod 0644 /etc/deskforge-outside/sentinel'
    before=$(outside_state "$name")

    # Service-writable managed directories replaced by symlinks.
    for managed in /app/data/acme /app/data/log; do
        container "$name" "mv '$managed' '$managed.real' && ln -s /etc/deskforge-outside '$managed'"
        if container "$name" '/usr/libexec/deskforge/init'; then
            die "init accepted a symlinked $managed"
        fi
        [ "$before" = "$(outside_state "$name")" ] ||
            die "init changed the symlink target of $managed"
        container "$name" "rm -f '$managed' && mv '$managed.real' '$managed'"
    done

    # Key file replaced by a symlink.
    container "$name" 'mv /data/id_ed25519 /data/id_ed25519.real && ln -s /etc/deskforge-outside/sentinel /data/id_ed25519'
    if container "$name" '/usr/libexec/deskforge/init'; then
        die "init accepted a symlinked key file"
    fi
    [ "$before" = "$(outside_state "$name")" ] ||
        die "init changed the symlink target of the key file"
    container "$name" 'rm -f /data/id_ed25519 && mv /data/id_ed25519.real /data/id_ed25519'

    # Environment file replaced by a symlink (setup path).
    container "$name" 'mv /etc/deskforge/deskforge.env /etc/deskforge/deskforge.env.real && ln -s /etc/deskforge-outside/sentinel /etc/deskforge/deskforge.env'
    if container "$name" '/usr/libexec/deskforge/setup'; then
        die "setup accepted a symlinked environment file"
    fi
    [ "$before" = "$(outside_state "$name")" ] ||
        die "setup changed the symlink target of the environment file"
    container "$name" 'rm -f /etc/deskforge/deskforge.env && mv /etc/deskforge/deskforge.env.real /etc/deskforge/deskforge.env'

    container "$name" 'systemctl start deskforge.target'
    wait_healthy "$name"
    note "symlink guards kept outside targets unchanged"
}

preserve_markers() {
    name=$1
    container "$name" 'printf "\n# upgrade marker\n" >> /etc/deskforge/deskforge.env; echo preserved > /data/upgrade-marker; echo preserved > /app/data/upgrade-marker'
    jwt_before=$(container "$name" "sed -n 's/^RUSTDESK_API_JWT_KEY=//p' /etc/deskforge/deskforge.env")
    [ -n "$jwt_before" ] || die "generated environment has no JWT key"
    printf '%s' "$jwt_before" >"$tmp/jwt-before"
}

assert_preserved() {
    name=$1
    container "$name" 'test -f /data/upgrade-marker' || die "/data was not preserved"
    container "$name" 'test -f /app/data/upgrade-marker' || die "/app/data was not preserved"
    container "$name" 'test -f /etc/deskforge/deskforge.env' || die "deskforge.env was removed"
    jwt_after=$(container "$name" "sed -n 's/^RUSTDESK_API_JWT_KEY=//p' /etc/deskforge/deskforge.env")
    [ "$jwt_after" = "$(cat "$tmp/jwt-before")" ] || die "JWT key changed across upgrade"
    container "$name" 'grep -q "# upgrade marker" /etc/deskforge/deskforge.env' ||
        die "local environment edits were overwritten"
    note "upgrade preserved /etc/deskforge, /data and /app/data"
}

ensure_systemd_stopped() {
    name=$1
    if container "$name" "systemctl is-active --quiet deskforge.target"; then
        diagnostics "$name"
        die "deskforge.target is still active after removal"
    fi
}

install_test_deb() {
    name=deskforge-test-deb-$$
    tag=deskforge-test-deb-image-$$
    build_image "$tag" "$deb_image" deb
    start_container "$name" "$tag"

    "$runtime" cp "$deb" "$name:/tmp/deskforge.deb"
    if ! container "$name" 'DEBIAN_FRONTEND=noninteractive dpkg -i /tmp/deskforge.deb'; then
        container "$name" 'apt-get update && DEBIAN_FRONTEND=noninteractive apt-get -f install -y' ||
            { diagnostics "$name"; die "deb installation failed"; }
    fi
    container "$name" 'systemctl enable --now deskforge.target'
    wait_healthy "$name"
    check_services_active "$name"
    check_state_permissions "$name"
    check_admin_password_logged "$name"
    check_api_restart_keeps_native_state "$name"
    check_default_logger_path "$name"
    check_symlink_safety "$name"
    verify_units_in_container "$name"

    preserve_markers "$name"
    container "$name" 'DEBIAN_FRONTEND=noninteractive dpkg -i /tmp/deskforge.deb'
    assert_preserved "$name"
    wait_healthy "$name"

    container "$name" 'apt-get remove -y deskforge'
    ensure_systemd_stopped "$name"
    assert_preserved "$name"

    # Reinstalling over preserved data must reuse the keys.
    container "$name" 'DEBIAN_FRONTEND=noninteractive dpkg -i /tmp/deskforge.deb'
    assert_preserved "$name"
    container "$name" 'systemctl start deskforge.target'
    wait_healthy "$name"

    # A missing env file over existing data is refused, never regenerated.
    container "$name" 'mv /etc/deskforge/deskforge.env /etc/deskforge/deskforge.env.bak'
    if container "$name" '/usr/libexec/deskforge/setup'; then
        die "setup generated new keys over existing data"
    fi
    container "$name" 'test ! -e /etc/deskforge/deskforge.env' ||
        die "setup created a new env file despite existing data"
    container "$name" 'mv /etc/deskforge/deskforge.env.bak /etc/deskforge/deskforge.env'

    container "$name" 'apt-get purge -y deskforge'
    # Product data remains, so purge must keep the keys that protect it.
    assert_preserved "$name"
    note "deb remove/reinstall/purge behavior verified"
}

install_test_rpm() {
    name=deskforge-test-rpm-$$
    tag=deskforge-test-rpm-image-$$
    build_image "$tag" "$rpm_image" rpm
    start_container "$name" "$tag"

    "$runtime" cp "$rpm" "$name:/tmp/deskforge.rpm"
    # No repository access needed: every declared dependency must already be
    # present in the image. This also keeps the test independent of mirror state.
    container "$name" 'dnf install -y --disablerepo="*" /tmp/deskforge.rpm' ||
        { diagnostics "$name"; die "rpm installation failed"; }
    container "$name" 'systemctl enable --now deskforge.target'
    wait_healthy "$name"
    check_services_active "$name"
    check_state_permissions "$name"
    check_admin_password_logged "$name"
    check_api_restart_keeps_native_state "$name"
    check_default_logger_path "$name"
    check_symlink_safety "$name"
    verify_units_in_container "$name"

    preserve_markers "$name"
    # Force a reinstall through RPM so %post sees upgrade semantics ($1 >= 2).
    container "$name" 'rpm -Uvh --replacepkgs /tmp/deskforge.rpm'
    assert_preserved "$name"
    wait_healthy "$name"

    container "$name" 'rpm -e deskforge'
    ensure_systemd_stopped "$name"
    assert_preserved "$name"
    note "rpm removal behavior verified"
}

verify_units_in_container() {
    name=$1
    container "$name" 'systemd-analyze verify --man=no deskforge.target deskforge-init.service deskforge-hbbs.service deskforge-hbbr.service deskforge-api.service' ||
        { diagnostics "$name"; die "systemd-analyze verify failed in the installed system"; }
    note "systemd-analyze verify in installed system: ok"
}

# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

if [ -n "$deb" ]; then
    note "checking $deb"
    check_deb
    verify_units "$tmp/deb-root"
fi
if [ -n "$rpm" ]; then
    note "checking $rpm"
    check_rpm
    verify_units "$tmp/rpm-root"
fi

if [ "$do_install" = true ]; then
    command -v "$runtime" >/dev/null 2>&1 || die "container runtime not found: $runtime"
    if [ -n "$deb" ]; then
        if [ "$host_arch" != "$deb_arch" ]; then
            note "skipping deb install test: package $deb_arch on $host_arch host"
        else
            install_test_deb
        fi
    fi
    if [ -n "$rpm" ]; then
        if [ "$host_arch" != "$pkg_arch" ]; then
            note "skipping rpm install test: package $pkg_arch on $host_arch host"
        else
            install_test_rpm
        fi
    fi
fi

note "all requested checks passed"
