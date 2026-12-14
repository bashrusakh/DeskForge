# DeskForge - Unified RustDesk-compatible server + API
# Multi-stage build: Rust server + Go API + Web Admin + s6-overlay

# Stage 1: Build Rust server (hbbs, hbbr) with musl for Alpine compatibility
# Rust 1.92 is the local pinned toolchain used for the committed lockfile;
# its locked transitive dependencies declare MSRVs through Rust 1.88.
FROM rust:1.92.0-bookworm@sha256:e90e846de4124376164ddfbaab4b0774c7bdeef5e738866295e5a90a34a307a2 AS rust-builder

# Map Docker TARGETARCH to the musl Rust target so arm64 builds produce aarch64 binaries
# (s6-overlay stage already uses this mapping for its own arch selection).
ARG TARGETARCH
# Optional reproducible image timestamp; CI uses a stable value for layer reuse.
ARG SOURCE_DATE_EPOCH

RUN apt-get update && apt-get install -y --no-install-recommends musl-tools sqlite3 perl && rm -rf /var/lib/apt/lists/*

# cc-rs otherwise infers the target-prefixed archiver (aarch64-linux-musl-ar),
# which is not provided by musl-tools. The host ar can archive ARM object files.
ENV AR_aarch64_unknown_linux_musl=ar

WORKDIR /build/server

# Copy the manifest and committed lockfile for reproducible dependency resolution.
COPY server/Cargo.toml ./
COPY server/Cargo.lock ./
COPY server/build.rs ./
COPY libs/hbb_common /build/libs/hbb_common

# Create dummy src files for dependency caching
RUN mkdir -p src && \
    echo 'fn main() {}' > src/main.rs && \
    echo 'fn main() {}' > src/hbbr.rs && \
    echo 'fn main() {}' > src/utils.rs

# Build dependencies only (musl target matching TARGETARCH)
RUN case "${TARGETARCH}" in \
      amd64) RUST_TARGET=x86_64-unknown-linux-musl ;; \
      arm64) RUST_TARGET=aarch64-unknown-linux-musl ;; \
      *) echo "Unsupported TARGETARCH: ${TARGETARCH}" && exit 1 ;; \
    esac && \
    rustup target add ${RUST_TARGET} && \
    if [ -n "${SOURCE_DATE_EPOCH:-}" ]; then export SOURCE_DATE_EPOCH; else unset SOURCE_DATE_EPOCH; fi && \
      cargo build --locked --release --target ${RUST_TARGET}

# Create dummy SQLite DB for sqlx compile-time query checks
RUN rm -f /tmp/dummy.db && \
    sqlite3 /tmp/dummy.db "CREATE TABLE IF NOT EXISTS peer (guid blob primary key not null, id varchar(100) not null, uuid blob not null, pk blob not null, created_at datetime not null default(current_timestamp), user blob, status tinyint, note varchar(300), info text not null);"

# Copy actual source
COPY server/src ./src

# Keep Rust-specific metadata out of the expensive dependency layer. Local builds
# may still supply SOURCE_DATE_EPOCH directly; without either argument the date is unknown.
ARG RUST_BUILD_EPOCH
# Build the server binaries for the selected musl target (including rustdesk-utils for key generation)
ENV DATABASE_URL=sqlite:///tmp/dummy.db
RUN case "${TARGETARCH}" in \
      amd64) RUST_TARGET=x86_64-unknown-linux-musl ;; \
      arm64) RUST_TARGET=aarch64-unknown-linux-musl ;; \
      *) echo "Unsupported TARGETARCH: ${TARGETARCH}" && exit 1 ;; \
     esac && \
     if [ -n "${RUST_BUILD_EPOCH:-}" ]; then export SOURCE_DATE_EPOCH="$RUST_BUILD_EPOCH"; \
     elif [ -n "${SOURCE_DATE_EPOCH:-}" ]; then export SOURCE_DATE_EPOCH; else unset SOURCE_DATE_EPOCH; fi && \
     # Copied sources can be older than cached dummy targets: force Cargo to see real source changes.
     find src -type f -exec touch {} + && \
     cargo build --locked --release --target ${RUST_TARGET} --bin hbbs --bin hbbr --bin rustdesk-utils && \
    # Stage the binaries at arch-independent paths so the final stage can COPY them
    # without re-deriving the musl target. Mirrors what `cargo install` does.
    mkdir -p /build/server/release && \
    cp /build/server/target/${RUST_TARGET}/release/hbbs          /build/server/release/hbbs && \
    cp /build/server/target/${RUST_TARGET}/release/hbbr          /build/server/release/hbbr && \
    cp /build/server/target/${RUST_TARGET}/release/rustdesk-utils /build/server/release/rustdesk-utils

# Stage 2: Build Go API
FROM golang:1.25.14-alpine@sha256:1ae0735f00daffa3aaf1363a5184c0d2dc55c78e3db4ec70241cdac97bf84b59 AS go-builder

ENV GOTOOLCHAIN=local

RUN apk add --no-cache gcc musl-dev

WORKDIR /build/api

# Cache dependency downloads independently of API source changes.
COPY api/go.mod api/go.sum ./
RUN go mod download
COPY api ./

# Build the API binary
RUN CGO_ENABLED=1 GOOS=linux go build -ldflags "-s -w" -o apimain ./cmd/apimain.go

# Stage 3: Web Admin (Vue 3 + Element Plus) — build from source inside Docker
FROM node:26.15.0-bookworm@sha256:b355f0cc26c413eda7a4e04be3d14a992b5aa37ee2a5d772f626f01f77c47255 AS admin-ui-builder
WORKDIR /build/admin-ui
COPY admin-ui/package*.json ./
RUN npm ci
COPY admin-ui/ ./
RUN npm run build

# Stage 4: Install s6-overlay from official GitHub release (no upstream dependency)
FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS s6-stage

ARG S6_OVERLAY_VERSION=3.2.3.0
# s6-overlay arch differs from Docker TARGETARCH naming (x86_64 vs amd64)
# Map TARGETARCH to s6-overlay arch: amd64->x86_64, arm64->aarch64
ARG TARGETARCH

# SHA256 checksums for s6-overlay v3.2.3.0 (from just-containers/s6-overlay releases)
# noarch is platform-independent
ARG S6_NOARCH_SHA256=b720f9d9340efc8bb07528b9743813c836e4b02f8693d90241f047998b4c53cf
# x86_64 checksum
ARG S6_X86_64_SHA256=a93f02882c6ed46b21e7adb5c0add86154f01236c93cd82c7d682722e8840563
# aarch64 checksum (for arm64 builds)
ARG S6_AARCH64_SHA256=0952056ff913482163cc30e35b2e944b507ba1025d78f5becbb89367bf344581

# Download and extract s6-overlay from just-containers/s6-overlay with checksum verification
# Switch shell to /bin/ash with pipefail so a curl failure in the middle of a
# pipe (e.g. `curl ... | sha256sum -c -`) correctly aborts the RUN instead
# of being masked by sha256sum's exit code.
SHELL ["/bin/ash", "-o", "pipefail", "-c"]
RUN case "${TARGETARCH}" in \
    amd64) S6_OVERLAY_ARCH=x86_64 ; S6_ARCH_SHA256="${S6_X86_64_SHA256}" ;; \
    arm64) S6_OVERLAY_ARCH=aarch64 ; S6_ARCH_SHA256="${S6_AARCH64_SHA256}" ;; \
    *) echo "Unsupported TARGETARCH: ${TARGETARCH}" && exit 1 ;; \
  esac && \
  apk add --no-cache curl xz && \
  curl -fsSL -o /tmp/s6-overlay-noarch.tar.xz https://github.com/just-containers/s6-overlay/releases/download/v${S6_OVERLAY_VERSION}/s6-overlay-noarch.tar.xz && \
  echo "${S6_NOARCH_SHA256}  /tmp/s6-overlay-noarch.tar.xz" | sha256sum -c - && \
  curl -fsSL -o /tmp/s6-overlay-${S6_OVERLAY_ARCH}.tar.xz https://github.com/just-containers/s6-overlay/releases/download/v${S6_OVERLAY_VERSION}/s6-overlay-${S6_OVERLAY_ARCH}.tar.xz && \
  echo "${S6_ARCH_SHA256}  /tmp/s6-overlay-${S6_OVERLAY_ARCH}.tar.xz" | sha256sum -c - && \
  tar -C / -Jxpf /tmp/s6-overlay-noarch.tar.xz && \
  tar -C / -Jxpf /tmp/s6-overlay-${S6_OVERLAY_ARCH}.tar.xz && \
  rm -f /tmp/s6-overlay-*.tar.xz
# Reset shell to default after the pipelined RUN; subsequent stages inherit
# the previous SHELL unless re-declared.
SHELL ["/bin/sh", "-c"]

# Stage 5: Final image
FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

ARG BUILDARCH
ARG VERSION=dev

WORKDIR /app

# Install dependencies
RUN apk add --no-cache tzdata curl

# Copy Rust server binaries (rust-builder stages them at arch-independent paths
# after building for the musl target matching TARGETARCH).
COPY --from=rust-builder /build/server/release/hbbs /usr/bin/hbbs
COPY --from=rust-builder /build/server/release/hbbr /usr/bin/hbbr
COPY --from=rust-builder /build/server/release/rustdesk-utils /usr/bin/rustdesk-utils

# Copy Go API binary
COPY --from=go-builder /build/api/apimain /app/apimain

# Copy API resources first (templates, i18n, public, version)
COPY api/resources /app/resources

# Copy Web Admin files LAST so they always overwrite any stale admin files from api/resources
COPY --from=admin-ui-builder /build/admin-ui/dist /app/resources/admin/


# Copy s6-overlay from GitHub release (no upstream docker.io/rustdesk)
COPY --from=s6-stage /init /init
COPY --from=s6-stage /etc/s6-overlay /etc/s6-overlay
COPY --from=s6-stage /package /package
COPY --from=s6-stage /command /command

# Create our own healthcheck.sh (replaces upstream version).
# Sourced from docker/scripts/healthcheck.sh so the logic is lintable and
# version-controlled separately from the Dockerfile.
COPY docker/scripts/healthcheck.sh /usr/bin/healthcheck.sh

# Copy API configuration
COPY api/conf /app/conf

# Create s6 services (key-secret + hbbs + hbbr + api).
# Previously inherited from the upstream rustdesk/rustdesk-server-s6 image;
# now defined locally so multi-arch builds don't depend on that image.
#
# Dependency graph:
#   key-secret (oneshot)  →  generates /data/id_ed25519[.pub] if missing
#      ├── hbbs (longrun) → RustDesk ID/Rendezvous server
#      └── hbbr (longrun) → RustDesk Relay server
#            └── api (longrun) → Go REST API

# --- key-secret: oneshot, generates Ed25519 keypair on first boot ---
# In s6-overlay v3 the `up` file of a oneshot is parsed by execlineb as a SINGLE
# COMMAND LINE (no shebang, no multi-line shell). To run a multi-step shell
# script we follow the upstream pattern: put the script at a stable path and
# call it from `up` (mirrors upstream `fix-attrs` → /etc/s6-rc/scripts/fix-attrs).
# The script itself is sourced from docker/scripts/key-secret.sh so it stays
# lintable and outside the Dockerfile heredoc.
COPY docker/scripts/key-secret.sh /etc/s6-overlay/scripts/key-secret
RUN mkdir -p /etc/s6-overlay/s6-rc.d/key-secret && \
    printf 'oneshot\n' > /etc/s6-overlay/s6-rc.d/key-secret/type && \
    printf '%s\n' '/etc/s6-overlay/scripts/key-secret' \
        > /etc/s6-overlay/s6-rc.d/key-secret/up && \
    chmod +x /etc/s6-overlay/scripts/key-secret && \
    touch /etc/s6-overlay/s6-rc.d/user/contents.d/key-secret

# --- hbbs: longrun, ID / rendezvous server ---
COPY docker/scripts/hbbs-run.sh /etc/s6-overlay/s6-rc.d/hbbs/run
RUN mkdir -p /etc/s6-overlay/s6-rc.d/hbbs && \
    printf 'key-secret\n' > /etc/s6-overlay/s6-rc.d/hbbs/dependencies && \
    printf 'longrun\n' > /etc/s6-overlay/s6-rc.d/hbbs/type && \
    chmod +x /etc/s6-overlay/s6-rc.d/hbbs/run && \
    touch /etc/s6-overlay/s6-rc.d/user/contents.d/hbbs

# --- hbbr: longrun, relay server ---
COPY docker/scripts/hbbr-run.sh /etc/s6-overlay/s6-rc.d/hbbr/run
RUN mkdir -p /etc/s6-overlay/s6-rc.d/hbbr && \
    printf 'key-secret\n' > /etc/s6-overlay/s6-rc.d/hbbr/dependencies && \
    printf 'longrun\n' > /etc/s6-overlay/s6-rc.d/hbbr/type && \
    chmod +x /etc/s6-overlay/s6-rc.d/hbbr/run && \
    touch /etc/s6-overlay/s6-rc.d/user/contents.d/hbbr

# --- api: longrun, Go REST API ---
COPY docker/scripts/api-run.sh /etc/s6-overlay/s6-rc.d/api/run
RUN mkdir -p /etc/s6-overlay/s6-rc.d/api && \
    printf 'key-secret\nhbbs\n' > /etc/s6-overlay/s6-rc.d/api/dependencies && \
    printf 'longrun\n' > /etc/s6-overlay/s6-rc.d/api/type && \
    chmod +x /etc/s6-overlay/s6-rc.d/api/run && \
    touch /etc/s6-overlay/s6-rc.d/user/contents.d/api && \
    ln -s /run /var/run

# Create data directories
RUN mkdir -p /data /app/data /app/runtime/log

# Set environment variables
ENV RELAY=relay.example.com
ENV ENCRYPTED_ONLY=0
ENV MUST_LOGIN=N
ENV TZ=UTC

# Expose all necessary ports
# 21114: API server
# 21115: NAT type test
# 21116: ID server (TCP/UDP)
# 21117: Relay server
# 21118: HBBS WebSocket
# 21119: HBBR WebSocket
EXPOSE 80 443 21114 21115 21116 21116/udp 21117 21118 21119

# Volumes for persistent data
VOLUME /data
VOLUME /app/data

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD /usr/bin/healthcheck.sh

# Entry point
ENTRYPOINT ["/init"]
