# Changelog

Notable project changes, not release notes. The complete earlier history remains in Git.

## 2026-12-24

- The server backup and restore now cover the configured local artifact root
  (`storage.local.root` / `RUSTDESK_API_STORAGE_LOCAL_ROOT`, default
  `/rdgen-data`), including a custom path, while keeping the historical
  `files/rdgen-data` entry prefix. S3 is explicit external storage: the bucket
  contents and local scratch root are excluded, recorded in `manifest.json`
  (`artifact_storage`, `artifact_root`, `external_storage` exclusion) and
  `RESTORE.md`, and reported by the doctor. Restore normalizes equivalent local
  root forms and validates the root as an absolute non-root path without parent
  traversal, symlink or non-directory components and without overlap with any
  other destination. The restore artifact root must come from the current
  environment or configuration file, never from the archived `.env`; an
  archive with artifact entries and a conflicting archived root fails before
  writing and asks for explicit operator input. Older archives without the new
  manifest fields remain restorable. See
  [Server backup and restore](docs/DEPLOYMENT.md#server-backup-and-restore).
- Added the explicit host upgrade flow for standard Compose deployments:
  `install.sh --upgrade [--version vX.Y.Z] [--dry-run] [--apply] [--skip-backup]`.
  The default plan is read-only and prints current/target identity, the Compose
  decision and unified diff, inactive `.env` additions (key names only),
  migration risk and the required backup destination. Apply requires a
  pre-upgrade backup archive under `data/backups/` (checked for a non-empty ZIP
  header before changes), never silently overwrites a
  customized Compose file, appends only inactive `.env` comments, pulls the
  exact target image digest, verifies health/version/commit and prints manual
  rollback steps (no automatic rollback). See
  [Explicit host upgrade](docs/DEPLOYMENT.md#explicit-host-upgrade).
- Added `apimain backup --out PATH|- [--password-file PATH|--password-stdin]`,
  a local CLI that produces the same validated complete server backup archive
  as the admin export without an administrator session; file output is mode
  0600 and refuses an existing path. See
  [Server backup and restore](docs/DEPLOYMENT.md#server-backup-and-restore).
- Stable releases now also publish the shell-readable `release-manifest.meta`
  companion generated from the same release manifest object, so the host
  installer needs no `jq` or JSON reader. See
  [The release manifest](docs/DEPLOYMENT.md#the-release-manifest).

## 2026-12-22

- Replaced the single `users.is_admin` flag with explicit account roles
  (`admin`, `operator`, `auditor`, `self-service`; schema 309). Former admins
  keep full access and all other accounts become self-service.
- Added administrator server backup export and offline `apimain restore`:
  one archive with environment, configuration, consistent database snapshots
  or logical dumps, keys and local data volumes, optionally age-encrypted. The
  archive covers local `/rdgen-data` only; S3 and custom artifact roots are
  excluded. See [Server backup and restore](docs/DEPLOYMENT.md#server-backup-and-restore).
- Added S3-compatible artifact storage for client builds and update payloads,
  plus administrator-approved software releases and public update
  probe/metadata/download endpoints with opaque channel capability keys. See
  [Software update API](api/README.md#software-update-api) and
  [Administrator release lifecycle](api/README.md#administrator-release-lifecycle).
- Added generated TypeScript API clients for the OpenAPI 3.0.3 contract and
  migrated the Admin UI to the shared typed client and TypeScript sources; CI
  checks schema and client drift. See [API client](packages/api-client/README.md).

## 2026-12-21

- Added unified device management and access control: device catalog and
  presence projection, administrator assignment/import, device API tokens and
  deployment records, access policies/rules/grants, and switch grants. See
  [Access control administration](api/README.md#access-control-administration).
- Added opt-in commercial licensing and resource governance: offline Ed25519
  license verification, activation profiles, feature gates, Free/Pro quotas,
  and relay commercial context and fair share. See
  [Commercial licensing](docs/DEPLOYMENT.md#commercial-licensing) and
  [Licensing acceptance](docs/LICENSING-ACCEPTANCE.md).
- Added native server observability and hardening controls: Prometheus
  metrics/health endpoints, STUN responder, Unix-socket WebSocket listener and
  WS-only mode, trusted-proxy WebSocket address handling, IP-blocker limits,
  bounded connection and registration limits, and `REQUIRE_KX_V1` key-exchange
  v1. See [Native runtime policies](docs/DEPLOYMENT.md#native-runtime-policies).
- Documented and bounded the browser WebRTC direct transport rollout, route
  reporting, reconnect limits and acceptance matrix; see
  [WebRTC acceptance](docs/WEBRTC-ACCEPTANCE.md).
- Restructured deployment documentation and documented manual TLS/ACME setup
  in an existing `compose.yaml`; see
  [Enable TLS/ACME](docs/DEPLOYMENT.md#enable-tlsacme-in-an-existing-composeyaml).

## 2026-12-20

- Checked in the native and administration API documentation as OpenAPI 3.0.3
  JSON and YAML generated from the existing Swagger annotations. The
  documentation URLs are unchanged; the server embeds the documents instead of
  registering generated Swagger 2.0 specs at runtime, and CI now fails when the
  checked-in documents drift from the annotations.

## 2026-12-19

- Added buildin client options to the Custom Client Builder for interface,
  settings access, session data and access control, including hiding client
  settings for organization-managed clients.

## 2026-12-17

- Retired redundant native current-user, OAuth callback/message and web-client
  server configuration aliases. The supported native and bundled web-client
  contracts are unchanged; custom integrations and external identity providers
  should follow the [upgrade guidance](api/README.md#native-and-web-client-compatibility).

- Removed obsolete Client Builder configuration and server-side payload decoding
  contracts. Schema 292 drops the unused `workflow_filename` column while
  preserving workflow approval and build provenance. The DFP1 dispatch format
  remains unchanged.

- Replaced the Go Swagger UI wrappers with the official self-hosted Swagger UI
  distribution. Both existing documentation URLs remain available when enabled;
  administrators can open them from the admin header. API documentation is
  enabled by default and managed through the staged server settings editor;
  explicit disabled fallbacks remain supported. Added an operation filter
  and browser coverage for both API specifications.

## 2026-12-15

- Replaced the legacy Flutter/Dart web client (prebuilt `main.dart.js` 1.1.10)
  with DeskForge's own Vue 3 + TypeScript web client (`web-client-ui`), served
  at `/webclient/ui/` with `/webclient/` redirecting there. Removed the Dart
  bundle, Flutter assets, old JS bridge and their dependencies; the retired
  Flutter service worker was removed.
- Added multi-codec WebCodecs video (AV1/VP9/H.264/HEVC/VP8 probe) with
  `supported_decoding` advertisement and OGV VP9 fallback, a typed
  `SessionSink` core seam, and clipboard/chat/worker repairs.
- Re-vendored the browser protobuf schema from RustDesk `hbb_common` `6e556f7`
  with a documented wire-compatibility audit; both generated trees were
  regenerated via `ts_proto.py`.
- Added a Docker builder stage and CI job for `web-client-ui`.

## 2026-12-14

- Removed obsolete local client builders and legacy API Docker/Debian/systemd
  packaging. Retained the active artifact volume and provider-backed build flow.

## 2026-12-13

- Removed the frozen reference directories `rdgen/`, `win-builder/` and `offline-kit/`;
  see [the fork guide](docs/FORKS-AND-PINS.md) for where to find them in history.

## 2026-12-12

- Added the published-image installer and root Compose deployment. GHCR publishes native
  Linux amd64 and arm64 images, with `latest` and commit-specific SHA tags.
- Separated local source builds from the published-image deployment.
- Simplified documentation and moved current findings to GitHub Issues.

## 2026-11-24

- Re-pinned the tracked shared library and retained its local patches; see
  [the pin record](libs/hbb_common/UPSTREAM.md).

## 2026-10-13

- Added schema 284 preset provenance snapshots and schema 285 branding migration preflight.

## 2026-09-16

- Enabled Linux x64 custom client builds alongside Windows x64 in the API and UI.
  [Implementation](https://github.com/bashrusakh/DeskForge/commit/9fd3ac5284f6ce1c4b9a743153492add2fb6e489).

## 2026-08-20

- Hardened client-build provenance, publication, workflow approval and artifact validation.

## 2026-06-28

- Removed the production image's dependency on the upstream RustDesk s6 base image;
  DeskForge builds its own utilities and uses pinned s6-overlay assets.

[Earlier detailed changelog](https://github.com/bashrusakh/DeskForge/blob/8b7e4cdc91e5478dd1a513c5cb876b85cbf5b51e/CHANGELOG.md).
