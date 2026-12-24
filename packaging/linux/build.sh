#!/bin/sh
# Build DeskForge native Linux packages (.deb and .rpm) with nFPM.
#
# Input is an already-built release tree; this script never compiles code and
# never assumes a developer checkout layout:
#
#   release-tree/
#     bin/hbbs                 native ID/rendezvous server
#     bin/hbbr                 native relay server
#     bin/rustdesk-utils       key generator (genkeypair)
#     app/apimain              Go API
#     app/conf/config.yaml     API configuration (installed as a config file)
#     app/resources/           API resources, admin UI, web client, version data
#
# Example:
#   packaging/linux/build.sh --release-tree /tmp/release --version v1.2.3
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

usage() {
    cat <<'EOF'
Usage: build.sh --release-tree DIR --version VERSION [options]

Options:
  --release-tree DIR   Pre-built runtime tree (see the header of this script)
  --version VERSION    Release version, with or without the leading v (X.Y.Z)
  --arch ARCH          amd64 or arm64 (default: host architecture)
  --release NUM        Package release number (default: 1)
  --out DIR            Output directory (default: <repo>/dist/packages)
  --formats "LIST"     Space-separated subset of "deb rpm" (default: both)
  --commit SHA         Commit recorded in /app/resources/commit as a short SHA
  --beta               Mark the build as beta in /app/resources/beta
  --nfpm PATH          nFPM executable (default: $NFPM or nfpm)
  -h, --help           Show this help
EOF
}

die() {
    echo "build.sh: $*" >&2
    exit 1
}

release_tree=
version=
arch=
release=1
out_dir=
formats="deb rpm"
commit=
beta=false
nfpm=${NFPM:-nfpm}

while [ $# -gt 0 ]; do
    case "$1" in
        --release-tree) release_tree=${2:-}; shift 2 ;;
        --version)      version=${2:-}; shift 2 ;;
        --arch)         arch=${2:-}; shift 2 ;;
        --release)      release=${2:-}; shift 2 ;;
        --out)          out_dir=${2:-}; shift 2 ;;
        --formats)      formats=${2:-}; shift 2 ;;
        --commit)       commit=${2:-}; shift 2 ;;
        --beta)         beta=true; shift ;;
        --nfpm)         nfpm=${2:-}; shift 2 ;;
        -h|--help)      usage; exit 0 ;;
        *)              usage >&2; die "unknown argument: $1" ;;
    esac
done

[ -n "$release_tree" ] || die "--release-tree is required"
[ -d "$release_tree" ] || die "release tree not found: $release_tree"
[ -n "$version" ] || die "--version is required"

version=${version#v}
old_ifs=$IFS
IFS=.
# shellcheck disable=SC2086
set -- $version
IFS=$old_ifs
[ $# -eq 3 ] || die "version must be MAJOR.MINOR.PATCH: $version"
for part in "$@"; do
    case "$part" in
        ''|*[!0-9]*) die "version must be MAJOR.MINOR.PATCH: $version" ;;
    esac
    [ "$part" = 0 ] || [ "${part#0}" = "$part" ] || die "version parts must not have leading zeros: $version"
done
case "$release" in
    ''|*[!0-9]*) die "release must be a positive integer: $release" ;;
esac

if [ -z "$arch" ]; then
    case "$(uname -m)" in
        x86_64)  arch=amd64 ;;
        aarch64) arch=arm64 ;;
        *) die "unsupported host architecture: $(uname -m); pass --arch" ;;
    esac
fi
case "$arch" in
    amd64) deb_arch=amd64; rpm_arch=x86_64 ;;
    arm64) deb_arch=arm64; rpm_arch=aarch64 ;;
    *) die "unsupported --arch: $arch (expected amd64 or arm64)" ;;
esac

for entry in \
    bin/hbbs \
    bin/hbbr \
    bin/rustdesk-utils \
    app/apimain \
    app/conf/config.yaml \
    app/resources
do
    [ -e "$release_tree/$entry" ] || die "release tree is missing $entry"
done

[ -n "$formats" ] || die "--formats must not be empty"
for format in $formats; do
    [ "$format" = deb ] || [ "$format" = rpm ] || die "unsupported format: $format"
done

# Dev dependency trees are not runtime resources. Refuse them here as well as
# in CI so a local assembly cannot silently produce a huge package.
for dev_tree in node_modules .bun; do
    if [ -n "$(find "$release_tree/app/resources" -type d -name "$dev_tree" -print -quit 2>/dev/null)" ]; then
        die "release tree contains $dev_tree under app/resources; remove dev dependency trees before packaging"
    fi
done

command -v "$nfpm" >/dev/null 2>&1 || die "nFPM not found: $nfpm (install nfpm or pass --nfpm)"

# Resolve paths now: packaging changes directory to this script's directory.
if [ -z "$out_dir" ]; then
    repo_root=$(CDPATH= cd -- "$script_dir/../.." && pwd)
    out_dir=$repo_root/dist/packages
else
    case "$out_dir" in
        /*) ;;
        *) out_dir=$(pwd)/$out_dir ;;
    esac
fi
nfpm_path=$(command -v "$nfpm")
case "$nfpm_path" in
    /*) nfpm=$nfpm_path ;;
    *) nfpm=$(pwd)/$nfpm_path ;;
esac

# Build identity follows the image contract: the version file keeps the
# v-prefixed tag, the commit file keeps the short SHA, package metadata does not.
short_commit=
if [ -n "$commit" ]; then
    case "$commit" in
        *[!0-9a-f]*) die "--commit must be a lowercase hexadecimal Git SHA: $commit" ;;
    esac
    [ "${#commit}" -ge 7 ] && [ "${#commit}" -le 40 ] ||
        die "--commit must be 7 to 40 hexadecimal characters: $commit"
    short_commit=$commit
    if [ "${#short_commit}" -gt 12 ]; then
        short_commit=$(printf '%s' "$commit" | cut -c1-7)
    fi
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/deskforge-pkg.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

stage=$work/stage
mkdir -p "$stage/root" "$stage/config"

# Packaged runtime: units, launchers, tmpfiles/sysusers, environment template.
cp -a "$script_dir/root/." "$stage/root/"

# Release binaries at their runtime locations.
install -D -m 0755 "$release_tree/bin/hbbs" "$stage/root/usr/bin/hbbs"
install -D -m 0755 "$release_tree/bin/hbbr" "$stage/root/usr/bin/hbbr"
install -D -m 0755 "$release_tree/bin/rustdesk-utils" "$stage/root/usr/bin/rustdesk-utils"

# /app is the API working directory, exactly as in the Docker layout.
mkdir -p "$stage/root/app"
cp -a "$release_tree/app/." "$stage/root/app/"
install -m 0755 "$release_tree/app/apimain" "$stage/root/app/apimain"

# Configuration files are staged separately so nFPM registers them as
# dpkg conffiles / %config(noreplace).
mkdir -p "$stage/config/app/conf"
mv "$stage/root/app/conf/config.yaml" "$stage/config/app/conf/config.yaml"

# State directories. Ownership is applied by tmpfiles.d and the init service;
# the package records the directory layout only.
for dir in \
    data \
    app/data \
    app/data/acme \
    app/data/log \
    app/resources/public/upload \
    app/runtime \
    app/runtime/log \
    rdgen-data
do
    mkdir -p "$stage/root/$dir"
    # CI's umask is commonly 022; state directories must not be world-readable
    # in the package itself (Debian installs them before any tmpfiles run).
    chmod 0750 "$stage/root/$dir"
done

# Package identity comes from the release input, not from whatever a local
# build left in the release tree.
mkdir -p "$stage/root/app/resources"
printf 'v%s' "$version" >"$stage/root/app/resources/version"
if [ -n "$short_commit" ]; then
    printf '%s' "$short_commit" >"$stage/root/app/resources/commit"
else
    rm -f "$stage/root/app/resources/commit"
fi
if [ "$beta" = true ]; then
    printf '1' >"$stage/root/app/resources/beta"
else
    rm -f "$stage/root/app/resources/beta"
fi

# Executable bits and readable metadata.
find "$stage/root/usr/libexec/deskforge" -type f -exec chmod 0755 {} +
find "$stage/root/usr/lib/systemd/system" -type f -exec chmod 0644 {} +
chmod 0644 \
    "$stage/root/usr/lib/sysusers.d/deskforge.conf" \
    "$stage/root/usr/lib/tmpfiles.d/deskforge.conf" \
    "$stage/root/usr/share/deskforge/deskforge.env.example" \
    "$stage/config/app/conf/config.yaml"

cd "$script_dir"
STAGE_ROOT=$stage/root
STAGE_CONFIG=$stage/config
PKG_ARCH=$arch
PKG_VERSION=$version
PKG_RELEASE=$release
export STAGE_ROOT STAGE_CONFIG PKG_ARCH PKG_VERSION PKG_RELEASE

mkdir -p "$out_dir"
for format in $formats; do
    case "$format" in
        deb)
            target=$out_dir/deskforge_${version}-${release}_${deb_arch}.deb
            "$nfpm" package -f nfpm.yaml -p deb -t "$target"
            ;;
        rpm)
            target=$out_dir/deskforge-${version}-${release}.${rpm_arch}.rpm
            "$nfpm" package -f nfpm.yaml -p rpm -t "$target"
            ;;
    esac
    printf 'built %s\n' "$target"
done
