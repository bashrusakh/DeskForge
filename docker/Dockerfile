# DeskForge - Unified RustDesk-compatible server + API
# Multi-stage build: Rust server + Go API + Web Admin + s6-overlay

# Stage 1: Cache Rust dependencies separately from both local crates.
FROM rust:1.100.1-bookworm@sha256:ee8a3230f0354f37138a93947f3e75893448215e160623e125340aa2da114b1d AS rust-chef
ARG TARGETARCH
RUN apt-get update && apt-get install -y --no-install-recommends musl-tools perl && rm -rf /var/lib/apt/lists/*
ENV AR_aarch64_unknown_linux_musl=ar
# Keep the existing pinned Rust toolchain; cargo-chef is a build-only tool.
RUN cargo install cargo-chef --version 0.1.73 --locked
RUN case "${TARGETARCH}" in \
      amd64) RUST_TARGET=x86_64-unknown-linux-musl ;; \
      arm64) RUST_TARGET=aarch64-unknown-linux-musl ;; \
      *) echo "Unsupported TARGETARCH: ${TARGETARCH}" && exit 1 ;; \
    esac && rustup target add "$RUST_TARGET"
WORKDIR /build/server

# hbb_common is an external path dependency, not a workspace member. Chef's
# recipe does not include it. Keep its exact manifest but stub its library and
# protobuf build script until the real source is copied in the final build.
COPY libs/hbb_common/Cargo.toml /build/libs/hbb_common/Cargo.toml
RUN mkdir -p /build/libs/hbb_common/src && \
    touch /build/libs/hbb_common/src/lib.rs && \
    printf 'fn main() {}\n' > /build/libs/hbb_common/build.rs

# Export the local compiler cache from the active builder, outside image layers.
FROM rust-chef AS sccache-collect
ARG SCCACHE_EXPORT_ID
RUN --mount=type=cache,target=/var/cache/sccache \
    test -n "$SCCACHE_EXPORT_ID" && \
    test -n "$(find /var/cache/sccache -type f -size +0c -print -quit)" && \
    tar -cf /sccache.tar -C /var/cache/sccache .

FROM scratch AS sccache-export
COPY --from=sccache-collect /sccache.tar /sccache.tar

FROM rust-chef AS rust-planner
COPY server/Cargo.toml server/Cargo.lock server/build.rs ./
COPY server/src ./src
RUN cargo chef prepare --recipe-path recipe.json

FROM rust-chef AS rust-builder
ARG SOURCE_DATE_EPOCH
ARG SCCACHE_ENABLED=false
COPY docker/scripts/rust-sccache.sh /usr/local/bin/rust-sccache.sh
COPY --from=rust-planner /build/server/recipe.json ./recipe.json
RUN --mount=type=cache,target=/var/cache/sccache \
    case "${TARGETARCH}" in \
      amd64) RUST_TARGET=x86_64-unknown-linux-musl ;; \
      arm64) RUST_TARGET=aarch64-unknown-linux-musl ;; \
      *) exit 1 ;; \
    esac && \
    sh /usr/local/bin/rust-sccache.sh "$TARGETARCH" "$SCCACHE_ENABLED" \
      cargo chef cook --locked --release --target "$RUST_TARGET" --bins --recipe-path recipe.json

# Remove skeleton sources, then restore the actual manifests and source.
# The real build uses the committed lockfile, protobuf and canonical schema.
RUN rm -rf src tests /build/libs/hbb_common
COPY server/Cargo.toml server/Cargo.lock server/build.rs ./
COPY server/src ./src
COPY libs/hbb_common /build/libs/hbb_common
COPY server/schema.sql ./
ARG RUST_BUILD_EPOCH
RUN case "${TARGETARCH}" in \
      amd64) RUST_TARGET=x86_64-unknown-linux-musl ;; \
      arm64) RUST_TARGET=aarch64-unknown-linux-musl ;; \
      *) exit 1 ;; \
    esac && \
    if [ -n "${RUST_BUILD_EPOCH:-}" ]; then export SOURCE_DATE_EPOCH="$RUST_BUILD_EPOCH"; \
    elif [ -n "${SOURCE_DATE_EPOCH:-}" ]; then export SOURCE_DATE_EPOCH; else unset SOURCE_DATE_EPOCH; fi && \
    # Clean local skeleton packages using Cargo, including host build-dependencies.
    # Keep third-party dependency artifacts without relying on Cargo's internal layout.
    cargo clean --release --locked -p hbb_common -p hbbs && \
    cargo clean --release --locked --target "$RUST_TARGET" -p hbb_common -p hbbs && \
    cargo build --locked --release --target "$RUST_TARGET" --bin hbbs --bin hbbr --bin rustdesk-utils && \
    mkdir -p /build/server/release && \
    cp "/build/server/target/$RUST_TARGET/release/hbbs" /build/server/release/hbbs && \
    cp "/build/server/target/$RUST_TARGET/release/hbbr" /build/server/release/hbbr && \
    cp "/build/server/target/$RUST_TARGET/release/rustdesk-utils" /build/server/release/rustdesk-utils

# Stage 2: Build Go API
FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS go-toolchain

ENV GOTOOLCHAIN=local
RUN apk add --no-cache gcc musl-dev
# Hash the actual toolchain, including the complete installed apk inventory.
RUN set -eu; \
    go version > /tmp/go-toolchain; \
    apk info -v >> /tmp/go-toolchain; \
    sort /tmp/go-toolchain | sha256sum | cut -d ' ' -f 1 > /go-cache-toolchain; \
    rm /tmp/go-toolchain

FROM scratch AS go-cache-identity
COPY --from=go-toolchain /go-cache-toolchain /toolchain

FROM go-toolchain AS go-builder
WORKDIR /build/api
COPY api/go.mod api/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY api ./

# A fresh seed forces this RUN on an empty/invalid mount cache, even if a
# registry layer is available. Warm runs reuse the seed that populated the cache.
ARG GO_CACHE_SEED
ARG GO_CACHE_TOOLCHAIN
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    cgo_key="$(cat /go-cache-toolchain)"; \
    if [ -n "${GO_CACHE_TOOLCHAIN:-}" ]; then test "$GO_CACHE_TOOLCHAIN" = "$cgo_key"; fi; \
    : "${GO_CACHE_SEED:-}"; \
    CGO_ENABLED=1 GOOS=linux GOCACHE="/root/.cache/go-build/$cgo_key" \
      go build -mod=readonly -tags timberjack_nozstd -ldflags "-s -w" -o apimain ./cmd/apimain.go

# Export the populated mounts only when CI needs a new archive. This target is
# not part of the production image; no compiler cache is shipped to users.
FROM go-toolchain AS go-cache-collect
ARG GO_CACHE_SEED
ARG GO_CACHE_TOOLCHAIN
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    cgo_key="$(cat /go-cache-toolchain)"; \
    test "$GO_CACHE_TOOLCHAIN" = "$cgo_key"; \
    test -n "$GO_CACHE_SEED"; \
    mkdir -p /export/go-mod "/export/go-build/$cgo_key"; \
    cp -a /go/pkg/mod/. /export/go-mod/; \
    cp -a "/root/.cache/go-build/$cgo_key/." "/export/go-build/$cgo_key/"

FROM scratch AS go-cache-export
COPY --from=go-cache-collect /export/ /

# Shared Bun build toolchain for the JavaScript packages. Node.js is not
# installed: Bun runs the package scripts and the Vite/Swagger builds.
FROM oven/bun:1.5.0-debian@sha256:5093ee12bc622d7a9bff71ead39a6f248e68d4161646ed6a208daa9464464709 AS js-toolchain
COPY .bun-version /tmp/.bun-version
RUN test "$(bun --version)" = "$(cat /tmp/.bun-version)"

# Stage 3: Web Admin (Vue 3 + Element Plus) — build from source inside Docker
FROM js-toolchain AS admin-ui-builder
WORKDIR /build/admin-ui
COPY admin-ui/package.json admin-ui/bun.lock ./
RUN bun install --frozen-lockfile --ignore-scripts
# The Admin UI client wiring (#627, vite.config.js) aliases @deskforge/api-client to
# packages/api-client/src, so that package's dependencies (openapi-fetch) must
# resolve from its own checkout too. Installed here ahead of that merge.
COPY packages/api-client/package.json packages/api-client/bun.lock /build/packages/api-client/
RUN cd /build/packages/api-client && bun install --frozen-lockfile --ignore-scripts
COPY admin-ui/.env.development admin-ui/.env.production admin-ui/index.html admin-ui/vite.config.js ./
COPY admin-ui/src ./src
COPY admin-ui/public ./public
COPY packages/api-client/src /build/packages/api-client/src
RUN bun run build

# Official Swagger UI assets, shared by both API documentation pages.
# Keep dependency installation independent from the build scripts and assets.
FROM js-toolchain AS swagger-ui-builder
WORKDIR /build/api/swagger-ui
COPY api/swagger-ui/package.json api/swagger-ui/bun.lock ./
RUN bun install --frozen-lockfile --ignore-scripts
COPY api/swagger-ui/build.mjs api/swagger-ui/swagger-initializer.js ./
RUN bun run build

# Stage 3b: Web Client UI (Vue 3 + Element Plus on-demand subset) - build from source inside Docker
FROM js-toolchain AS web-client-ui-builder
WORKDIR /build/web-client-ui
COPY web-client-ui/package.json web-client-ui/bun.lock ./
RUN bun install --frozen-lockfile --ignore-scripts
# vite.config.ts aliases @core to <repo>/api/resources/web/js/src. Mirror the
# checkout layout there so the shared sources resolve their own dependencies
# from api/resources/web/js/node_modules instead of duplicating them here.
# Install shared dependencies before copying Web Client sources to retain the
# dependency layer cache when only Web Client source files change.
COPY api/resources/web/js/package.json api/resources/web/js/bun.lock /build/api/resources/web/js/
RUN cd /build/api/resources/web/js && bun install --frozen-lockfile --ignore-scripts
# vite.config.ts and tsconfig.json alias @deskforge/api-client to
# packages/api-client/src, so that package's dependencies (openapi-fetch) must
# resolve from its own checkout too.
COPY packages/api-client/package.json packages/api-client/bun.lock /build/packages/api-client/
RUN cd /build/packages/api-client && bun install --frozen-lockfile --ignore-scripts
COPY web-client-ui/index.html web-client-ui/vite.config.ts web-client-ui/tsconfig.json ./
COPY web-client-ui/src ./src
COPY api/resources/web/js/src /build/api/resources/web/js/src
COPY packages/api-client/src /build/packages/api-client/src
RUN bun run build

# Stage 4: Install s6-overlay from official GitHub release (no upstream dependency)
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS s6-stage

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
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG BUILDARCH

WORKDIR /app

# Install dependencies
RUN apk add --no-cache tzdata curl mariadb-client mariadb-connector-c postgresql-client

# Copy Rust server binaries (rust-builder stages them at arch-independent paths
# after building for the musl target matching TARGETARCH).
COPY --from=rust-builder /build/server/release/hbbs /usr/bin/hbbs
COPY --from=rust-builder /build/server/release/hbbr /usr/bin/hbbr
COPY --from=rust-builder /build/server/release/rustdesk-utils /usr/bin/rustdesk-utils

# Copy Go API binary
COPY --from=go-builder /build/api/apimain /app/apimain

# Copy API resources first (templates, i18n, public, version)
COPY api/resources /app/resources
COPY --from=swagger-ui-builder /build/api/resources/swagger /app/resources/swagger/

# Copy Web Admin files LAST so they always overwrite any stale admin files from api/resources
COPY --from=admin-ui-builder /build/admin-ui/dist /app/resources/admin/

# Copy Web Client UI files after api/resources so they overwrite any stale local build output
COPY --from=web-client-ui-builder /build/api/resources/web/ui /app/resources/web/ui/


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

# Create s6 services (key-secret + config-init + hbbs + hbbr + api).
# Previously inherited from the upstream rustdesk/rustdesk-server-s6 image;
# now defined locally so multi-arch builds don't depend on that image.
#
# Dependency graph:
#   key-secret (oneshot)  →  generates /data/id_ed25519[.pub] if missing
#      └── config-init (oneshot) → prepares API schema for native policies
#           ├── hbbs (longrun) → RustDesk ID/Rendezvous server
#           │    └── api (longrun) → Go REST API
#           └── hbbr (longrun) → RustDesk Relay server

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

# --- config-init: validate deployment configuration and prepare the shared policy database before native listeners ---
COPY docker/scripts/config-init.sh /etc/s6-overlay/scripts/config-init
RUN mkdir -p /etc/s6-overlay/s6-rc.d/config-init && \
    printf 'oneshot\n' > /etc/s6-overlay/s6-rc.d/config-init/type && \
    printf 'key-secret\n' > /etc/s6-overlay/s6-rc.d/config-init/dependencies && \
    printf '%s\n' '/etc/s6-overlay/scripts/config-init' \
        > /etc/s6-overlay/s6-rc.d/config-init/up && \
    chmod +x /etc/s6-overlay/scripts/config-init && \
    touch /etc/s6-overlay/s6-rc.d/user/contents.d/config-init

# --- hbbs: longrun, ID / rendezvous server ---
COPY docker/scripts/hbbs-run.sh /etc/s6-overlay/s6-rc.d/hbbs/run
RUN mkdir -p /etc/s6-overlay/s6-rc.d/hbbs && \
    printf 'config-init\n' > /etc/s6-overlay/s6-rc.d/hbbs/dependencies && \
    printf 'longrun\n' > /etc/s6-overlay/s6-rc.d/hbbs/type && \
    chmod +x /etc/s6-overlay/s6-rc.d/hbbs/run && \
    touch /etc/s6-overlay/s6-rc.d/user/contents.d/hbbs

# --- hbbr: longrun, relay server ---
COPY docker/scripts/hbbr-run.sh /etc/s6-overlay/s6-rc.d/hbbr/run
RUN mkdir -p /etc/s6-overlay/s6-rc.d/hbbr && \
    printf 'config-init\n' > /etc/s6-overlay/s6-rc.d/hbbr/dependencies && \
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
ENV MUST_LOGIN=N
ENV TZ=UTC

# Halt on stage-2 failure (e.g. failed config-init oneshot) so Docker's restart
# policy retries with backoff; no in-container retry loop is needed.
ENV S6_BEHAVIOUR_IF_STAGE2_FAILS=2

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

# Bake the application identity resolved from git metadata by the build
# workflow. Local source builds pass none and keep the checked-in
# api/resources/version with no commit or beta marker.
ARG VERSION
ARG COMMIT
ARG BETA
RUN set -eu; \
    if [ -n "${VERSION:-}" ]; then printf '%s' "$VERSION" > /app/resources/version; fi; \
    if [ -n "${COMMIT:-}" ]; then printf '%s' "$COMMIT" > /app/resources/commit; fi; \
    if [ "${BETA:-}" = "true" ]; then printf '1' > /app/resources/beta; fi

# Entry point
ENTRYPOINT ["/init"]
