# DeskForge API

Go REST API server of [DeskForge](../README.md). Gin + GORM; serves the admin UI and
web client as static files. The default HTTP listener is on port 21114; standalone HTTPS
uses Go ACME on ports 80/443 when `DESKFORGE_DOMAIN` is set (see [Deployment](../docs/DEPLOYMENT.md#standalone-https)). The production image copies the Vue build
from `admin-ui/dist` into `/app/resources/admin`; Gin serves it at `/admin/`.

**Stack:** Go 1.25 · Gin 1.9 · GORM 1.25 · JWT · LDAP · OIDC · Swagger.
**Databases:** SQLite, MySQL, PostgreSQL (`RUSTDESK_API_GORM_TYPE`). The Go test
suite runs against SQLite by default; MySQL and PostgreSQL runs are opt-in (see
[Cross-engine database tests](#cross-engine-database-tests)).

## Build and test

```bash
cd api
go build -o release/apimain cmd/apimain.go
GOWORK=off go vet ./...
GOWORK=off go test ./...
```

Redis integration tests and benchmarks run only when `DESKFORGE_TEST_REDIS_ADDR` is set.

### Cross-engine database tests

The startup migration gate and the bounded query paths also run against real
MySQL and PostgreSQL servers when their DSNs are supplied; each engine is
skipped when its variable is unset. Docker example (use any disposable
servers, not a real database):

```bash
docker run -d --name deskforge-test-mysql -e MYSQL_ROOT_PASSWORD=deskforge \
  -e MYSQL_DATABASE=deskforge_test -p 33306:3306 mysql:8
docker run -d --name deskforge-test-postgres -e POSTGRES_PASSWORD=deskforge \
  -e POSTGRES_DB=deskforge_test -p 35432:5432 postgres:16

cd api
DESKFORGE_TEST_MYSQL_DSN='root:deskforge@tcp(127.0.0.1:33306)/deskforge_test?charset=utf8mb4&parseTime=True&loc=Local' \
DESKFORGE_TEST_POSTGRES_DSN='host=127.0.0.1 port=35432 user=postgres password=deskforge dbname=deskforge_test sslmode=disable TimeZone=UTC' \
GOWORK=off go test ./cmd -run TestDatabaseEngines -v

docker rm -f deskforge-test-mysql deskforge-test-postgres
```

The DSNs must name **disposable databases**: the tests drop the tables this
API creates before each run. They run the production model migration
(`migrateSchemaAndRecordVersion`) and assert that every model migrates, that
`DatabaseVersion` is recorded, that a pre-288 `audit_files` table with
`varchar(256)` columns and an existing row is widened to `text` with the row
preserved, and that a 4096-byte info / 1024-byte path row round-trips. They
also exercise bounded pagination, batch delete by id list and the retention
purge's select-then-delete.

## Endpoints

| Path | Description |
| --- | --- |
| `/admin/` | Admin UI (SPA) |
| `/api/admin/*` | Admin UI REST API; public login/config/capability routes, authenticated user routes, and privileged administrator routes |
| `/api/*` | PC client API (login, address book, peers) |
| `/admin/swagger/*` | Swagger docs when `RUSTDESK_API_APP_SHOW_SWAGGER=1` (off by default) |
| `/webclient/` | Web client when `RUSTDESK_API_APP_WEB_CLIENT=1` (on by default); redirects to `/webclient/ui/` |
| `/ws/id`, `/ws/relay` | Same-origin WebSocket gateway to local HBBS/HBBR; enabled by standalone HTTPS or `DESKFORGE_WS_PROXY=1` |

## Request protection

The API bounds request bodies (1 MiB default; 6 MiB for the admin PNG upload;
8 MiB for native address-book sync), rate-limits requests per source IP, per
authenticated account and process-wide by endpoint class (public, user, admin,
sensitive), caps list pages at 10000 rows (the admin UI warns when an export is
truncated) and batch ID operations at 1000 IDs, and trusts no reverse proxy
unless `RUSTDESK_API_GIN_TRUST_PROXY` is set. Audit fields are bounded per
field and the audit-file columns are sized (`text`) to hold those bounds.
Audit/login retention is opt-in via `RUSTDESK_API_AUDIT_RETENTION_DAYS` (0
keeps history forever). These are protective infrastructure bounds, not
commercial quotas. See
[Deployment](../docs/DEPLOYMENT.md#api-request-protection) for every setting,
default and rationale.

## Local server commands

The API sends commands to the HBBS/HBBR loopback control ports. Responses are
plain text terminated by connection closure. A successful empty response is
valid; timeouts, read failures and responses larger than 1 MiB are errors and
must not be treated as partial successes. IPv4 fallback is connection-only:
once connected, the API does not replay a failed exchange because a mutation
may already have been applied. Inspect the current server state before retrying
an operation with an unknown outcome.

## Shared-session lists

The admin and personal share-record list endpoints accept `sort_by=expires_at`
with `sort_order=asc` or `desc`. Expiry is the stored creation time plus the
duration `expire` (seconds); it is returned as `expires_at` (Unix seconds).
Unlimited links (`expire=0`) and unavailable expiry values have a null timestamp
and sort last in either direction. New shares accept only nonnegative durations
representable by Go's time.Duration (up to 9223372036 seconds). Existing finite
shares with an invalid duration or missing creation time are rejected at access;
unlimited shares retain their existing behavior. Equal expiry seconds are ordered by ID.
The default remains newest creation first, and ownership filters apply before
sorting and pagination. The response never includes share tokens or passwords.

## Dashboard statistics

Both `GET /api/admin/dashboard/stats` and `GET /api/admin/dashboard/health`
require server-administrator privileges.

- `registered_ids` and `online_ids`: HBBS database registrations and live
  registrations (30-second timeout), including devices without an API account.
  These aggregate counts are `null` if HBBS statistics are unavailable.
- `total_peers` and `online_peers`: API inventory and API heartbeat within five
  minutes, not all HBBS registrations.
- `active_connections` in health: HBBR usage entries, not all remote sessions.
  Direct P2P connections do not traverse HBBR.

The shared server public key does not identify a user or organization.

## Metrics endpoint

`GET /api/admin/metrics` is the single observability surface for the protective
limits. It requires server-administrator privileges, like the dashboard routes.

The default JSON response contains `timestamp`, `api`, `id_server` and
`relay_server`:

- `api`: `version` (omitted when the version resource cannot be read),
  `uptime_seconds` (omitted when the process start time is unknown, never a
  measured zero), `rate_limit_denials` (the complete
  `class` x `scope` matrix: public/user/admin/sensitive x ip/user/global,
  counters since process start), `body_limit_rejections`, `banned_sources`
  (login-limiter ban count, omitted when no limiter exists) and `database`
  pool statistics (`max_open_connections`, `open_connections`, `in_use`,
  `idle`, `wait_count`, `wait_duration_ms`, and the closed-connection
  counters).
- `id_server` / `relay_server`: `available` and `port`, plus the parsed
  HBBS/HBBR `metrics` document (see
  [Server metrics](../docs/DEPLOYMENT.md#server-metrics-admin-cli)); when the
  command fails, the JSON is invalid or the response exceeds 1 MiB, they are
  `{"available": false, "port": ..., "error": "..."}`. An unavailable server is
  unknown, never a measured zero.

`GET /api/admin/metrics?format=prometheus` returns the same snapshot as
Prometheus text exposition (`text/plain; version=0.0.4`) instead of the JSON
envelope. Metric names:

| Metric | Type | Labels | Unit |
| --- | --- | --- | --- |
| `deskforge_api_info` | gauge | `version` | 1 |
| `deskforge_api_uptime_seconds` | gauge | | seconds |
| `deskforge_api_rate_limit_denials_total` | counter | `class`, `scope` | requests |
| `deskforge_api_body_limit_rejections_total` | counter | | requests |
| `deskforge_api_banned_sources` | gauge | | sources |
| `deskforge_api_db_connections` | gauge | `state` (open/in_use/idle) | connections |
| `deskforge_api_db_max_open_connections` | gauge | | connections |
| `deskforge_api_db_wait_total` | counter | | waits |
| `deskforge_api_db_wait_duration_seconds_total` | counter | | seconds |
| `deskforge_api_db_max_idle_closed_total` | counter | | connections |
| `deskforge_api_db_max_idle_time_closed_total` | counter | | connections |
| `deskforge_api_db_max_lifetime_closed_total` | counter | | connections |
| `deskforge_server_metric` | gauge | `server` (id/relay), `field` | per field |

Labels are bounded: no peer id, IP address, user id or free-form value is
exported. Only numeric and boolean server fields become
`deskforge_server_metric` (booleans as 1/0); string fields such as `version`
remain in the JSON document. Unknown values are omitted rather than zeroed: an
unavailable server contributes no `deskforge_server_metric` series,
`deskforge_api_info` is absent when the version cannot be read and
`deskforge_api_uptime_seconds` is absent when the uptime is unknown. The server
family is declared once (one `HELP`/`TYPE` pair) before the samples of every
available server, so the text parses with a strict Prometheus parser. The
server payload is bounded at 1 MiB and the command channel keeps its 2-second
deadline, so the endpoint cannot block the admin request indefinitely.

## Account 2FA

The same account factor is checked before issuing sessions from password and OIDC
login, regardless of UI/client. Admin login returns `mfa_required` and a short-lived
`challenge` instead of a token; complete it with `POST /api/admin/login/2fa`.
Native login uses the existing RustDesk `email_check` / `tfa_check` response and
`email_code` request with `tfaCode` and opaque `secret`. The native challenge
includes an empty `access_token` string for the Rust client decoder.

When `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true`, an administrator without an
enrolled factor receives `mfa_required`, an enrollment-only `challenge`, and
`enrollment` (QR, manual secret, encrypted proof) after password or independent
OIDC authentication in the admin panel. Submit `challenge`, `proof` and the
six-digit authenticator `code` to `POST /api/admin/login/2fa`; success returns
only recovery codes, not a session. Sign in again to obtain an API token.
Existing password-only API sessions of unenrolled administrators and delegated
SSO are blocked; native login instructs enrollment through the admin panel.
The status endpoint returns `required`; disabling required MFA is rejected.
Local operator reset requires fresh enrollment, not a password-only bypass.

Authenticated setup endpoints are under `/api/admin/user/2fa`;
`POST /api/admin/user/2fa/recovery` replaces backup codes after recent full login.
TOTP seeds are encrypted using `SECRET_ENCRYPTION_KEY`; recovery codes are hashed.
Challenges expire after five minutes, and successful time steps/codes cannot be
reused. Enabling or disabling the factor revokes all API session records; the
stateless HBBS JWT connection check is unchanged (see [Deployment](../docs/DEPLOYMENT.md#two-factor-authentication)).

## CLI

```bash
./apimain reset-admin-pwd <password>   # reset the admin password
./apimain unlock-2fa <username>         # clear 2FA attempt counter and lockout only
./apimain reset-2fa <username>          # disable 2FA, clear lockout and revoke API sessions
./apimain -h                            # help
```

`unlock-2fa` is a local operator command that clears only the account's failed-factor counter and lockout, preserving 2FA enrollment, recovery codes, replay protection, pending challenges and existing API sessions. The user must still pass 2FA when signing in.

`reset-2fa` is a local operator recovery command for any account, including the main administrator. It removes the TOTP secret and recovery codes, clears the replay state and failed-attempt lockout, and revokes existing API sessions. It does not change the password or account role. Re-enroll 2FA after recovery.

## Layout

- `http/controller/`: parse the request, call a service, return the response
- `service/`: business logic and validation
- `model/`: GORM schema
- `lib/`: cache, JWT, ORM, logger, lock, upload

More: [AGENTS.md](../AGENTS.md). Swagger annotations in the controllers are the source of
the generated `api/docs/**`; regenerate it when they change.

## Custom-build API

All routes are under `/api`. Swagger annotations use `/admin/...` paths and add `/api`
through the Swagger `basePath`. Responses use the `response.Response` envelope. For unknown
records or keys the controllers keep a legacy HTTP 200 error envelope.

### Digests

Three different SHA-256 values exist. None of them is a signature.

| Digest | Covers |
| --- | --- |
| `X-DeskForge-Manifest-SHA256` | exact bytes of the manifest response body, envelope included |
| `X-DeskForge-Archive-SHA256` | exact bytes of the public ZIP served by that response |
| stored `published_digest` | canonical published output, including the private `custom_.txt` (metadata only; the file is never exported) |

### Handoff manifest

`GET /api/admin/custom_build/manifest/{id}` (token required) returns the redacted
`service.BuildHandoffManifest`. Errors: `400` invalid ID, `409` no completed verified
handoff, `500` internal failure.

### Public capability routes

No admin token: possessing the opaque `key` is the capability. New keys expire after
`download-key-ttl` (seven days when unset or invalid); legacy rows with expiry `0` never expire.

- `GET /api/admin/custom_build/public/detailByKey/{key}` returns `model.CustomBuildPublic`.
  `409`: build not ready; `410`: key expired.
- `GET /api/admin/custom_build/public/download/{key}` returns the redacted ZIP
  (`application/zip`, with `Content-Length`, attachment `Content-Disposition` and the
  `X-DeskForge-Archive-SHA256` header plus `-Scope`). Errors: `408` cancelled or timed out,
  `409` output unavailable, `410` expired, `500` packaging or validation failure.

### Workflow approval

Provider-backed builds run only from an approved, verified workflow tag.

`GET /api/admin/github_build_config/workflow_tags` (token required) returns safe
`service.WorkflowTagOption` values (`data.tags`); raw refs, SHAs and secrets are never
returned. Provider or configuration failures give `500`, `502` or `503`.

`POST /api/admin/github_build_config/approve_workflow_ref` (token required):

```json
{"confirm": true, "workflow_tag": "<label selected from workflow_tags>"}
```

Approval requires all of:

- an annotated tag that the provider reports as `verified=true` with an accepted reason;
- active repository tag rulesets providing effective update and deletion protection, with `bypass_actors: []`,
  `current_user_can_bypass: "never"` and no tag/branch name collision;
- the mapped workflow present at the tag's immutable commit, declaring `workflow_dispatch`
  and containing the marker `# deskforge-workflow-identity-guard: v1` (legacy tags without
  it are rejected).

Any unknown or malformed ruleset data fails closed. The marker is re-checked at the immutable
SHA before approval, preparation and every secret-bearing dispatch. GitHub's tag-based dispatch
is not atomically bound to that SHA, so the verified tag and the ruleset are compensating controls.

Success returns the secret-free `model.GithubBuildConfigSafe`. Invalid selectors give `400`;
malformed JSON or `confirm != true` keeps the legacy HTTP 200 error envelope.

Dispatch sends only `ref` and the required `inputs`, uses GitHub API version
`2026-03-10` for the HTTP 200 run-details contract, and does not infer a run from
list order. Other GitHub requests use `2022-11-28`. Known limitation: a provider dispatch can succeed while
the local `pending → building` write fails, because there is no outbox or distributed lease.

### GitHub fine-grained PAT permissions

See the [Client Builder setup](../github-build/README.md#1-prepare-github-once) for the
required fine-grained PAT permissions.

## Commercial license API

Commercial mode is opt-in and **off by default**: with the activation profile
`off` every feature is available and no quota applies. The profile and the
applied license are persisted per installation; evaluation is
`service.AllService.LicenseService.Entitlements()`, a pure function of the
stored license, the activation profile and the clock, safe for concurrent use
and free of per-request database writes.

Settings (`api/conf/config.yaml`, `license:` section):

| Setting | Env | Default | Meaning |
| --- | --- | --- | --- |
| `public-keys` | `RUSTDESK_API_LICENSE_PUBLIC_KEYS` | empty | Comma-separated standard base64 Ed25519 **public** keys (32 bytes). Multiple keys support rotation. No default key; a 64-byte private key is rejected, but a 32-byte seed cannot be distinguished from a public key - only configure public keys. The issuance key never ships with the server. Empty disables import. |
| `clock-skew` | `RUSTDESK_API_LICENSE_CLOCK_SKEW` | `5m` | Tolerance before the system clock is considered rolled back relative to the persisted watermark. |
| `free-quotas` | (config file only; map value) | empty | Quotas applied in commercial mode without a valid license (Free tier). 0/unset = no limit (warning). |

Artifact (at most 64 KiB):

```json
{"payload": {"version": 1, "license_id": "...", "scope": {"type": "self_hosted", "identifier": "..."},
             "features": ["sso"], "quotas": {"users": 10}, "issued_at": 0, "not_before": 0,
             "expires_at": 0, "policy_version": "..."},
 "signature": "<base64 Ed25519>"}
```

The signature covers the **exact payload bytes as they appear in the file**;
the verifier never re-canonicalizes. Issuers serialize deterministically
(sorted keys, no insignificant whitespace, no duplicate keys). Duplicate keys
and excessive nesting are rejected before verification. `version` must be `1`.
Features and quota names must belong to the bounded v1 vocabulary; a zero quota
is unset (never a limit). Only payload fields and the payload SHA-256 are
stored - never the file or signature.

States (`not_activated`, `valid`, `grace`, `expired`, `invalid`, `revoked`,
`clock_rollback`): Pro is granted only in `valid` and in the 14-day `grace`
window after expiry. The stored state is a snapshot; evaluation recomputes it
and never trusts it. A clock behind `watermark - skew` yields
`clock_rollback` (never Pro, even in grace) until time catches up. This is
drift detection, **not absolute protection from the machine owner**.

Feature gating and quota enforcement live in the same service layer:
`LicenseService.CheckFeature` backs `middleware.RequireFeature`, whose route
policy is the single table `api/http/router/feature_policy.go`, and
`LicenseService.WithQuotas` / `WithQuotasAdditional` wrap creation of users,
managed devices, address-book entries and assignments, serializing
count-check-create. Quotas are checked only on new operations; existing rows
stay manageable after a downgrade. Login entries (local login, LDAP
authentication and the OIDC sign-in exchange) are never gated: an SSO-only or
LDAP-only deployment can always sign in, and only SSO administration is
commercial. Managed-device counting is
the single seam `service.ManagedDeviceCount` (peer rows assigned to an account
or device group - anonymous HBBS registrations never count), which the Device
Management v1.4 refactor replaces. Rejections use envelope codes `402`
(feature not included) and `409` (quota exceeded), distinct from auth (`403`)
and ACL (`101`); native client routes keep the legacy `{"error": ...}` shape.

Admin-only routes: `GET /api/admin/license/status`,
`POST /api/admin/license/import` (`{"artifact": "..."}`),
`POST /api/admin/license/profile` (`{"profile": "off|self_hosted|cloud",
"confirm": true}`), `POST /api/admin/license/revoke` (`{"confirm": true}`),
`POST /api/admin/license/reset-clock` (`{"confirm": true}`).
See [Deployment](../docs/DEPLOYMENT.md#commercial-licensing) for the operator
view.

## Secrets and schema

New secret writes require `SECRET_ENCRYPTION_KEY`; legacy plaintext rows remain readable.
The safe configuration view does not return secrets. See [Deployment](../docs/DEPLOYMENT.md).

The current schema is **289** (see `DatabaseVersion` in `cmd/apimain.go`). Migration
283 rejects duplicate preset owner/name rows before adding a unique index; 284 adds
preset provenance snapshots; 285 validates existing branding fields before migration;
286 adds account 2FA state, short-lived login challenges and an absolute Unix login timestamp. Migration 287 adds delegated-session provenance and unique OAuth identities; duplicate existing identities must be resolved explicitly before migration. Migration 288 widens `audit_file.info`/`audit_file.path` to `text` so bounded audit rows fit on MySQL, preserving existing rows. Migration 289 adds the `licenses` and `license_activations` tables for commercial mode (profile off by default); it must be renumbered if it is integrated alongside another branch's migration.
Sessions issued before migration require a new login to change 2FA settings.
The migration gate runs on SQLite in the default test suite; MySQL and PostgreSQL
migration and read/write coverage runs opt-in through the DSNs above.

User setup: [Client Builder](../github-build/README.md).
