# Architecture

This document describes the components in the current tree and the contracts
between them. Every claim below is traceable to a file in this repository;
anything that could not be established from the code at the time of writing
is marked **unverified** rather than inferred.

## Component map

| Component | Language / runtime | Entrypoint | Role |
| --- | --- | --- | --- |
| `hbbs` (ID / rendezvous server) | Rust (`server` crate, default-run binary) | [`server/src/main.rs`](../server/src/main.rs); listeners in [`server/src/rendezvous_server.rs`](../server/src/rendezvous_server.rs) (`RendezvousServer::start`) | Peer registration and hole punching. Listens on TCP/UDP `:21116`, a NAT-test/command listener on `:21115` (`port - 1`), and WebSocket on `:21118` (`port + 2`), given the default port. |
| `hbbr` (relay server) | Rust (`server` crate, `hbbr` binary) | [`server/src/hbbr.rs`](../server/src/hbbr.rs); loop in [`server/src/relay_server.rs`](../server/src/relay_server.rs) (`io_loop`) | Relays traffic when direct connection fails. Listens on TCP `:21117` and WebSocket `:21119` (`port + 2`) by default. |
| `rustdesk-utils` | Rust (`server` crate, `rustdesk-utils` binary) | [`server/src/utils.rs`](../server/src/utils.rs) | Operational utility binary; among other things its `genkeypair` output seeds the server Ed25519 keypair (see [Key file sharing](#ed25519-public-key-file)). |
| `apimain` (Go API) | Go 1.27 (`api` module, Gin) | [`api/cmd/apimain.go`](../api/cmd/apimain.go) (`rootCmd`); HTTP wiring in [`api/http/http.go`](../api/http/http.go) | Serves the native-client API (`/api/`), the admin API (`/api/admin/`), the admin UI (`/admin/`), the optional web client (`/webclient/`), and the WebSocket reverse proxy (`/ws/id`, `/ws/relay`). Also owns account/session/audit storage and the Client Builder. |
| Admin UI | Vue 3 / Element Plus (built with Vite) | [`admin-ui/`](../admin-ui/) | Browser admin panel. Built in the image (`admin-ui-builder` stage in [`docker/Dockerfile`](../docker/Dockerfile)) and served by `apimain` as static files, not by a separate server. |
| Client Builder | Go API + external GitHub Actions | Controller [`api/http/controller/admin/custom_build.go`](../api/http/controller/admin/custom_build.go); services in [`api/service/custom_build.go`](../api/service/custom_build.go) and [`api/service/github_build_config.go`](../api/service/github_build_config.go) | Not a binary in this repo: the API validates a build request, dispatches a workflow in the operator's RustDesk client fork, polls it, and downloads the artifact. See [Client Builder flow](#client-builder-flow). |
| s6-overlay (supervisor) | s6-rc services defined in [`docker/Dockerfile`](../docker/Dockerfile) | `key-secret` and `config-init` oneshots, then `hbbs`, `hbbr`, `api` longruns; run scripts in [`docker/scripts/`](../docker/scripts/) | Single production image: `key-secret` generates the keypair on first boot, `config-init` prepares the shared policy database and validates the key, `hbbs`/`hbbr` export native policy snapshots and start the Rust servers, `api` starts after `hbbs`. See [s6 startup and native policy export](#s6-startup-and-native-policy-export). |

Shared Rust code lives in the tracked library copy
[`libs/hbb_common/`](../libs/hbb_common/) (pin/patch record:
[`libs/hbb_common/UPSTREAM.md`](../libs/hbb_common/UPSTREAM.md)); the server
consumes it with `default-features = false`, so the client-only `websocket`
module and Linux `x11`/`users` deps are excluded from the server build (see
[Maintaining the forks](FORKS-AND-PINS.md#git-sourced-dependencies-server-build)).

## API internal boundaries

`apimain` starts Gin in [`api/http/http.go`](../api/http/http.go)
(`ApiInit`), which installs global logger/limiter/recovery middleware and
then registers three router groups. The layering inside the API is
router → middleware → controller (`api/http/controller/...`) → service
(`api/service/`, one aggregated `AllService` wired in
[`api/service/service.go`](../api/service/service.go)) → storage (GORM models
in `api/model/`, backed by the API database via `service.DB`).

### Web / static routes — `router.WebInit`

[`api/http/router/router.go`](../api/http/router/router.go) registers `/`
(the web index), `/admin` (built admin UI, static), and — only when
`app.web-client = 1` — `/webclient` static files, `/webclient-config/index.js`,
and the `/ws/id` / `/ws/relay` WebSocket proxies described below.

Optional API documentation is registered by
[`api/http/router/swagger.go`](../api/http/router/swagger.go) on the same
HTTP listener. The reserved admin Swagger prefix is handled before the
admin static-file handler to avoid overlapping Gin wildcard routes.
See the [API documentation contract](../api/README.md#interactive-api-documentation)
and [deployment controls](DEPLOYMENT.md#interactive-api-documentation).

### Admin routes — `/api/admin` (`router.Init`)

[`api/http/router/admin.go`](../api/http/router/admin.go) first registers the
public login/OIDC/mfa endpoints (`LoginBind`) and `POST /user/register`, then
applies `NoCache` + `BackendUserAuth` (valid `api-token` access-token lookup,
see below) to the group and binds the authenticated resources. Privileged
sub-groups additionally use `RequireRoles`
([`api/http/middleware/admin_privilege.go`](../api/http/middleware/admin_privilege.go)),
which reads the account's stored role: `admin` alone for account, user-group
and policy administration, OAuth provider administration, server config and
product settings, user tokens, custom builds/presets, GitHub build config,
license and the `/rustdesk` server-command endpoints (which also carry
`ServerCmdAudit` on mutating calls); `admin` or `operator` for peer,
device-group, tag, address-book, collection/rule and device-token
administration plus the group/user picker; `admin` or `auditor` for the
audit, share-record and server-observed-audit reads; and all three privileged
roles for the dashboard, metrics, login-log reads and the account directory.
Two `custom_build/public/*` download routes are deliberately registered
outside the authenticated group and authorized by a download key (capability
URL). Personal (`/my/...`) and self-service (`/user/current`, `/user/2fa*`,
...) routes sit under the authenticated group without a role guard.

### Native client routes — `/api` (`router.ApiInit`)

[`api/http/router/api.go`](../api/http/router/api.go) registers
version/heartbeat, login and OIDC callbacks, `POST /sysinfo` /
`/sysinfo_ver` peer reports, audit ingestion (`/audit/conn`, `/audit/file`),
and — when the web client is enabled — `POST /shared-peer` plus the
`RustAuth`-gated `/server-config` route. From `frg.Use(RustAuth())`
onwards (`/currentUser`, `/logout`, `/users`, `/peers`,
`/device-group/accessible`, `/ab*` address-book sync) every route requires
the native-client credential checked by
[`api/http/middleware/rustauth.go`](../api/http/middleware/rustauth.go).

## Go ↔ Rust contracts

### HS256 JWT

Both sides sign and verify HS256 tokens:

- **Go issuer/verifier:** [`api/lib/jwt/jwt.go`](../api/lib/jwt/jwt.go)
  (`UserClaims`: `user_id` plus `jwt.RegisteredClaims`). `GenerateToken`
  sets exactly `user_id`, `exp` (`ExpiresAt`, from the configured token
  expiry), and `jti` (random UUID); it sets no `iss`, `sub`, or `iat`.
  Signing is `SigningMethodHS256` with the configured jwt key
  (`global.Config.Jwt.Key`, from `RUSTDESK_API_JWT_KEY` in deployment).
  `UserService.GenerateToken` falls back to a random 32-byte opaque token
  when the jwt key is empty, so HS256 is conditional on configuration
  ([`api/service/user.go`](../api/service/user.go)).
- **Rust verifier:** [`server/src/jwt.rs`](../server/src/jwt.rs) (`Claims`:
  `user_id: u32`, `exp: usize`; `Validation::new(Algorithm::HS256)`, secret
  from env `RUSTDESK_API_JWT_KEY`). The Rust struct has no `jti` field, yet
  it accepts Go-issued tokens carrying one (serde ignores the extra claim).
  Both test suites pin the same deterministic shared fixture
  (`user_id=42`, fixed `exp`/`jti`, token
  `eyJhbGciOiJIUzI1NiIs…`) in `api/lib/jwt/jwt_test.go` and
  `server/src/jwt.rs`, which is the executable interop contract.
- **Where it is enforced:** `hbbs` verifies the punch-hole token only when
  must-login is on and the secret is non-empty; an empty token is rejected
  with a "please login" failure
  ([`server/src/rendezvous_server.rs`](../server/src/rendezvous_server.rs),
  punch-hole handler). In the Go API, `RustAuth` verifies the JWT via
  `UserService.VerifyJWT` only when a jwt key is configured **and** then
  still requires a matching, unexpired `user_tokens` access-token row
  (`InfoByAccessTokenChecked`), returning 503 `AuthDatabaseUnavailable` if
  the token lookup fails on a database error; `BackendUserAuth` (admin UI)
  checks only that access-token row, not the JWT. `RustAuth` is the only
  native-client auth path in the Go API; the previously unused `JwtAuth`
  middleware was removed.

### Ed25519 public key file

- `hbbs` signing key comes from `id_ed25519` in its working directory
  (`/data` in the image): `gen_sk` in
  [`server/src/common.rs`](../server/src/common.rs) reads the base64 secret
  key and derives the public key, or generates and writes the pair. In the
  production image the s6 `key-secret` oneshot
  ([`docker/scripts/key-secret.sh`](../docker/scripts/key-secret.sh)) runs
  `rustdesk-utils genkeypair` on first boot and writes both files to `/data`
  (refusing to rotate a partial pair).
- The API reads only the public half: `rustdesk.key-file` defaults to
  `/data/id_ed25519.pub` ([`api/conf/config.yaml`](../api/conf/config.yaml),
  `RUSTDESK_API_RUSTDESK_KEY_FILE` in `.env.example`), loaded by
  `LoadKeyFile` in [`api/config/rustdesk.go`](../api/config/rustdesk.go)
  (strips only trailing CR/LF and validates canonical base64 for 32 bytes
  before exposing the key). A legacy raw input is checked for continuity but
  cannot replace the file; see [retired configuration](DEPLOYMENT.md#retired-configuration). The API needs this file, which is why `api` depends on `hbbs` (and through `hbbs`/`config-init` on `key-secret`) in s6; see [s6 startup and native policy export](#s6-startup-and-native-policy-export). The loaded key is what the API hands to clients and embeds in custom-client builds as the server identity key.

### s6 startup and native policy export

The production image defines five s6-rc services in [`docker/Dockerfile`](../docker/Dockerfile):

1. `key-secret` (oneshot, [`docker/scripts/key-secret.sh`](../docker/scripts/key-secret.sh)) runs `rustdesk-utils genkeypair` on first boot when both `/data/id_ed25519` and `/data/id_ed25519.pub` are missing. A partial pair or a legacy configured key that prevents fresh generation stops the container instead of rotating the identity.
2. `config-init` (oneshot, depends on `key-secret`, [`docker/scripts/config-init.sh`](../docker/scripts/config-init.sh)) runs `apimain prepare-native` with the container environment. The command initializes/migrates the API database and validates the configured public-key file, so schema setup and key validation complete before any native listener opens; failure halts the container (`S6_BEHAVIOUR_IF_STAGE2_FAILS=2`).
3. `hbbs` and `hbbr` (longruns, both depend on `config-init`, [`hbbs-run.sh`](../docker/scripts/hbbs-run.sh), [`hbbr-run.sh`](../docker/scripts/hbbr-run.sh)) first run `apimain export-native-state <target> <path>` to write the saved native policy snapshot (`/run/deskforge-hbbs-state.json` for target `21115`, `/run/deskforge-hbbr-state.json` for target `21117`), then start the Rust binary with `DESKFORGE_NATIVE_STATE_FILE` pointing at that snapshot. An unreadable or malformed snapshot stops the affected service before listeners open.
4. `api` (longrun, depends on `key-secret` and `hbbs`, [`docker/scripts/api-run.sh`](../docker/scripts/api-run.sh)) starts `apimain` with `DESKFORGE_NATIVE_STARTUP=1` and `DESKFORGE_MANAGED_API=1`: the bundled native services restore their own policies, so legacy server-command replay is disabled, and product-setting apply uses the supervised API-only restart path.

### Local control path: API → hbbs/hbbr

There is no HTTP/RPC channel; the API talks to the Rust servers over a
**loopback TCP command socket** with a one-line text protocol:

- Client side: `ServerCmdService.SendCmd` in
  [`api/service/serverCmd.go`](../api/service/serverCmd.go) dials `[::1]:port`
  (TCP6, falling back to `127.0.0.1`) with a 2 s deadline, writes
  `"<cmd> <arg>"`, and reads an EOF-terminated response capped at 1 MiB.
  The admin controller
  ([`api/http/controller/admin/rustdesk.go`](../api/http/controller/admin/rustdesk.go))
  maps target `idserver` → `IdServerPort - 1` and `relayserver` →
  `RelayServerPort`, and persists applied set-commands
  (`server_cmd_states`) so `ReplayServerCmds` can re-apply them after a
  restart.
- Server side: `hbbs` handles connections on its extra listener
  (`port - 1`, i.e. 21115) in `handle_listener2`
  ([`server/src/rendezvous_server.rs`](../server/src/rendezvous_server.rs)):
  loopback peers get `check_cmd` text commands, while non-loopback peers on
  the same listener are treated as NAT-test requests. `hbbr` intercepts
  loopback connections on its main listener the same way in
  `handle_connection` ([`server/src/relay_server.rs`](../server/src/relay_server.rs),
  `check_cmd`). Loopback restriction is enforced server-side by source IP,
  so the command channel is only reachable from inside the container/host.

### HBBS → API loopback policy channel

HBBS also opens short-lived loopback TCP connections to the API policy listener
on `127.0.0.1:21120` (`RUSTDESK_API_ADMIN_INTERNAL_PORT`, default `21120`;
[`api/internalcmd`](../api/internalcmd/)). One request per connection uses
`peer-policy` (registration continuity for a device GUID/UUID), `admission`
(per-connection ACL decision for punch/relay/local/switch, optional session
token and switch code, and optional commercial relay context on an allowed
relay), `deploy-policy` (legacy consume-once registration gate) or
`deploy-consume` (versioned consume command that can issue the deployment
grant/receipt); the API reads organization-claim receipt proof with
`peer-deploy-receipt` over the HBBS command port. The listener binds
loopback only, is deployment-env-only for both processes with no config-file
setting, and must never be published, port-mapped or proxied. A malformed or
out-of-range port stops the API at startup; HBBS treats the same value as
unavailable and fails closed. If binding fails, the API keeps running and
HBBS policy queries fail closed. Unknown commands get an empty response;
malformed recognized requests, handler failures and deadlines answer `ERROR`.
See [Environment notes](DEPLOYMENT.md#environment-notes) and the
[API README](../api/README.md#internal-policy-channel).

### WSS reverse proxy (`/ws/id`, `/ws/relay`)

When the web client is enabled **and** the resolved `Rustdesk.GatewayEnabled()`
([`api/config/rustdesk.go`](../api/config/rustdesk.go)) is true, the API registers
`GET /ws/id` and `GET /ws/relay` in
[`api/http/router/router.go`](../api/http/router/router.go), proxying to
`127.0.0.1:<IdServerPort+2>` and `127.0.0.1:<RelayServerPort+2>`
respectively. The proxy itself is
[`api/http/router/websocket.go`](../api/http/router/websocket.go): fixed
loopback targets only, requires `Upgrade: websocket`, validates same-host
http/https `Origin` when present, strips `Cookie`/`Authorization`/`api-token`,
and forwards a sanitized `X-Real-IP` (client IP only when proxy trust is
explicitly configured). Authentication is deliberately left to the RustDesk
protocol on the far side, exactly as on the direct WebSocket ports.

### Rust WebSocket transport

Both Rust listeners use the registry `tokio-tungstenite` dependency and its
re-exported protocol types. The shared accept function in
[`server/src/common.rs`](../server/src/common.rs) bounds the WebSocket upgrade
to 30 seconds; this is a handshake deadline, not a session lifetime.

| Transport parameter | HBBS (control traffic) | HBBR (relay traffic) |
| --- | ---: | ---: |
| Read buffer | 8 KiB | 64 KiB |
| Write buffer target | 8 KiB | 64 KiB |
| Maximum frame size | `min(MAX_MESSAGE_KB, 16 MiB)`; default 64 KiB | 16 MiB |
| Maximum message size | `MAX_MESSAGE_KB`; default 64 KiB, range 1..65536 KiB | 64 MiB |

The buffer sizes are internal constants at the accept call sites, not
operator settings. The write target is a buffering threshold, not a memory
reservation or a hard limit on queued output. HBBR's frame and message caps
are fixed for the connection. HBBS applies its configured `MAX_MESSAGE_KB`
(see [Message and relay limits](DEPLOYMENT.md#message-and-relay-limits)) to
TCP, WebSocket and NAT-helper control payloads; the WebSocket frame cap is
`min(MAX_MESSAGE_KB, 16 MiB)`. The server does not use a fork-specific dynamic
configuration API. Native TCP/UDP framing is independent.

## Two databases (no duplication)

| | Rust server DB | Go API DB |
| --- | --- | --- |
| File / engine | SQLite `db_v2.sqlite3` (`DB_URL` env override), sqlx pool | GORM; SQLite `./data/rustdeskapi.db` by default, MySQL/PostgreSQL selectable ([`api/config/gorm.go`](../api/config/gorm.go), [`api/lib/orm/`](../api/lib/orm/)) |
| Owner | `hbbs` only ([`server/src/peer.rs`](../server/src/peer.rs) `PeerMap::new`, [`server/src/database.rs`](../server/src/database.rs)) | `apimain` only (schema/migrations in [`api/cmd/apimain.go`](../api/cmd/apimain.go), `DatabaseVersion`/`AutoMigrate`) |
| Content | Single `peer` table: guid, id, uuid, pk, user blob, status, info — the rendezvous peer registry | Accounts and roles, sessions/tokens, MFA state/challenges, user groups, tags, address books/collections/rules, peers-as-directory entries, presence snapshots (`presence_snapshots`), login logs, client audit conn/file (`audit_conns`, `audit_files`), server-observed audit (`server_audits`), share records, server commands/state/audit, access policies (`access_policies`, `user_group_rules`, `device_group_grants`), device groups, device API tokens (`device_api_tokens`), device deployments (`device_deployments`), licenses and activation profile (`licenses`, `license_activations`), product settings, data migrations, custom builds/presets, approved software releases (`software_releases`), GitHub build config |

The two stores hold overlapping *concepts* (a peer/device appears in both)
but are not replicas: they have different owners, schemas, and lifetimes
(sqlx runtime queries vs. GORM `AutoMigrate`), and nothing in the tree
synchronizes them row-by-row. The API learns about devices through the
client-facing `/api/sysinfo` reports and the loopback command channel, not
by reading `db_v2.sqlite3`. Treat cross-database consistency questions as
**unverified** beyond this structural separation.

## Client Builder flow

1. An admin submits a build via `POST /api/admin/custom_build/create`
   (controller [`api/http/controller/admin/custom_build.go`](../api/http/controller/admin/custom_build.go),
   guarded by the admin role (`adminGuard`) in [`api/http/router/admin.go`](../api/http/router/admin.go)).
 2. The controller normalizes the specification
    (`api/service/custom_build_spec.go`), resolves the immutable
    version/workflow identity, persists a `custom_builds` row with status,
    and calls `tryGithubDispatch`.
 3. `GithubBuildConfigService.DispatchBuild`
   ([`api/service/github_build_config.go`](../api/service/github_build_config.go))
   dispatches the fixed per-platform workflow (`rustqs-windows.yml` /
   `rustqs-linux.yml`) in the operator-configured client fork
   ([`github-build/README.md`](../github-build/README.md)) using the stored
   GitHub provider config. The dispatch `ref` is the approved workflow tag; the
   resolved SHA is only passed as the `workflow_sha` input. GitHub does not
   bind the tag to that SHA atomically, so the verified tag check and the tag
   ruleset are compensating controls. DeskForge never builds the client
   itself. The [Client workflow lifecycle](CLIENT-WORKFLOWS.md) owns the
   operator-facing ref and release roles.
4. The controller polls the GitHub run (`pollAndDownloadWithClock`, 30 s
   interval, 90 min deadline), downloads the artifact, validates it and
   publishes the output into the configured artifact store
   ([`api/lib/artifactstore`](../api/lib/artifactstore/), selected by
   `service.ArtifactStoreFor` in
   [`api/service/output_source.go`](../api/service/output_source.go)).
   `service.BuildOutputDir` in
   [`api/service/custom_build.go`](../api/service/custom_build.go) derives
   the local build path from `storage.local.root` (default `/rdgen-data`,
   the Compose named volume `rdgen-data`), producing
   `<local-root>/output/<buildID>/`. With the S3 backend, canonical output
   and its publication marker are written to the bucket (under the optional
   S3 prefix) and the local output directory is scratch/staging removed
   after a successful publication; see
   [Artifact storage](DEPLOYMENT.md#artifact-storage). Downloads are served
   back through the admin routes and public download-key capability URLs,
   and update payloads are served by the administrator-approved release
   update endpoints (`custom_.txt` is derived from the published output).
5. On restart, `ResumePendingPolls` (from
   [`api/cmd/apimain.go`](../api/cmd/apimain.go)) resumes polling in-flight
   builds from their persisted `github_run_id`.
