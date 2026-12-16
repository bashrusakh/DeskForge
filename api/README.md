# DeskForge API

Go REST API server of [DeskForge](../README.md). Gin + GORM; serves the admin UI and
web client as static files. The default HTTP listener is on port 21114; standalone HTTPS
uses Go ACME on ports 80/443 when `DESKFORGE_DOMAIN` is set (see [Deployment](../docs/DEPLOYMENT.md#standalone-https)). The production image copies the Vue build
from `admin-ui/dist` into `/app/resources/admin`; Gin serves it at `/admin/`.

**Stack:** Go 1.25 · Gin 1.9 · GORM 1.25 · JWT · LDAP · OIDC · Swagger.
**Databases:** SQLite, MySQL, PostgreSQL (`RUSTDESK_API_GORM_TYPE`). Migrations are only
tested on SQLite.

## Build and test

```bash
cd api
go build -o release/apimain cmd/apimain.go
GOWORK=off go vet ./...
GOWORK=off go test ./...
```

Redis integration tests and benchmarks run only when `DESKFORGE_TEST_REDIS_ADDR` is set.

## Endpoints

| Path | Description |
| --- | --- |
| `/admin/` | Admin UI (SPA) |
| `/api/admin/*` | Admin UI REST API; public login/config/capability routes, authenticated user routes, and privileged administrator routes |
| `/api/*` | PC client API (login, address book, peers) |
| `/admin/swagger/*` | Swagger docs when `RUSTDESK_API_APP_SHOW_SWAGGER=1` (off by default) |
| `/webclient/` | Web client when `RUSTDESK_API_APP_WEB_CLIENT=1` (on by default); redirects to `/webclient/ui/` |
| `/ws/id`, `/ws/relay` | Same-origin WebSocket gateway to local HBBS/HBBR when the web client is enabled; `DESKFORGE_WS_PROXY=1` in fresh installs, off if unset outside standalone HTTPS |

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
Challenges expire after five minutes; successful time steps/codes cannot be reused.
Factor configuration changes require a full login within five minutes. Sessions
issued before the login-time migration require reauthentication. Delegated SSO and
OAuth binding preserve the source session's login time; revoked source sessions
cannot complete delegated login. Independent provider logins are new authentications.
Adding/removing providers and setting the first local password also require a recent full login.

Five failed factor attempts trigger escalating lockouts (5 min, 15 min, 1 h, 6 h,
24 h); successful verification or local unlock/reset clears escalation.
Recovery-code regeneration invalidates previous codes and revokes API sessions.
Successful mandatory enrollment revokes old API sessions and pending challenges;
existing enrolled accounts are unaffected. Disabling enforcement leaves factors
intact and may restore password-only sessions blocked solely by policy until expiry.
Enabling or disabling a factor revokes API session records, not stateless HBBS JWTs
or active remote-control sessions. Operational steps: [Deployment](../docs/DEPLOYMENT.md#two-factor-authentication).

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

DeskForge dispatches the approved workflow, polls the exact run, downloads and
validates its artifact, then publishes locally. Build settings travel in an
encrypted payload; the exported configuration excludes private settings and secrets.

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

## Secrets and schema

New secret writes require `SECRET_ENCRYPTION_KEY`; legacy plaintext rows remain readable.
The safe configuration view does not return secrets. See [Deployment](../docs/DEPLOYMENT.md).

The canonical schema version and migration logic are in [cmd/apimain.go](cmd/apimain.go).
Resolve duplicate preset owner/name rows and OAuth identities before migration;
stored branding fields must pass validation. SQLite migration tests exist;
equivalent MySQL/PostgreSQL migration and read/write coverage is not established.

User setup: [Client Builder](../github-build/README.md).
