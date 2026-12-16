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
| `/ws/id`, `/ws/relay` | Same-origin WebSocket gateway to local HBBS/HBBR; enabled by standalone HTTPS or `DESKFORGE_WS_PROXY=1` |

## Local server commands

The API sends commands to the HBBS/HBBR loopback control ports. Responses are
plain text terminated by connection closure. A successful empty response is
valid; timeouts, read failures and responses larger than 1 MiB are errors and
must not be treated as partial successes. IPv4 fallback is connection-only:
once connected, the API does not replay a failed exchange because a mutation
may already have been applied. Inspect the current server state before retrying
an operation with an unknown outcome.

## Internal policy channel

HBBS asks the API for registration-continuity policy over a loopback-only
command listener bound to `127.0.0.1:21120`
(`RUSTDESK_API_ADMIN_INTERNAL_PORT`, default `21120`). It is internal to the
same container/host: never publish it, add a Compose port mapping, or proxy it.
One request per connection is `peer-policy <guid> <uuid>`: a 32-character
lower-case hex GUID and a UUID of 1–128 lower-case hex characters, or `-` for
an empty UUID. Framing: the client writes the request line and either
half-closes its write side or appends exactly one `\n`, and sends nothing after
the terminator; the server reads in a bounded loop up to 1024 bytes, requires
the complete line, and rejects overlong input or bytes received after the
terminator. The answer is exactly
`{"managed":true}`, `{"managed":false}`, `ERROR` when policy is unavailable or
the lookup exceeds its 2-second deadline (HBBS fails closed), `ERROR` for a
recognized `peer-policy` request with malformed identifiers, or nothing for an
unknown command or invalid framing.

`{"managed":false}` for a matched row with no assignment and no group means the
device is unassigned: there is no owner whose registration continuity must be
protected. It does not mean continuity may be reset for an owned device; an
assigned or grouped matched row answers `{"managed":true}`.

The same listener accepts `admission <guid> <operator-id> <route> <token>`:
the same GUID form, a decimal operator id in `0..4294967295`, a reserved route
(`punch`, `relay`, `local` or `switch`) and a session token of 1–256 printable
ASCII non-space characters, or `-` for none. The answer is exactly
`{"allow":true,"reason":"<code>"}` or `{"allow":false,"reason":"<code>"}` with
the ACL reason codes, or `ERROR` when the decision is unavailable (database
failure or the 2-second deadline; HBBS fails closed). A presented token must
name an existing unexpired session of exactly the claimed operator; any failure
denies with `session_invalid` and never falls back to anonymous. A claimed
operator without a token and a token without a claimed operator are also
denied. The route is reserved: it does not change the current matrix.

HBBS verifies a presented session token with `RUSTDESK_API_JWT_KEY`. If that
key is empty, no presented token can be verified and every one is refused (fail
closed; the stock server accepted any token when the key was empty). A request
with no token is unaffected and keeps the `MUST_LOGIN` behavior.

## Relay grants

HBBS authorizes a relay attempt and pushes `relay-grant <uuid> <guid>
<subject-id>` to the local HBBR command port, which is the HBBR listener itself
(loopback-gated; that interface already trusts local processes). The push
always dials `127.0.0.1`, using the port of the chosen relay entry
(`host:port`), or `HBBR_PORT` / 21117 when the entry has no port. The advertised
relay hostname is only what clients are told: it is not resolved and does not
need to be loopback.

Grants are create-once and consume-once. A repeated push for the same uuid and
target is a no-op that does not extend the TTL; a push for the same uuid with a
different target is refused and logged, leaving the original grant. HBBR pairs
two relay legs only when both carry the same granted uuid, consumes the grant
on pairing, closes a direct connection without a grant, and denies a second
pair with the same uuid. A grant expires after 30 seconds, and a first leg is
parked for at most the grant's remaining lifetime, so a parked leg cannot
outlive its grant.

HBBR cannot verify the target or subject against the legs: the stock relay
wire carries no verifiable identifier for them, so the guid and subject-id are
audit context only. The enforceable binding is the high-entropy attempt uuid
plus create-once/consume-once. A client that learns another session's uuid
before its legs pair could race it, so the uuid is the value to keep secret.

Admission correlation requires HBBS and HBBR to share a host/loopback
namespace, as in the shipped single-image deployment. In a split relay
deployment HBBS's grant reaches only the local command port, so the remote HBBR
has no grant and denies the pair (or HBBS refuses the attempt when no local
command port is reachable). That is a proven boundary of the current
wire/contract, not a silently broken configuration: correlating a remote HBBR
would need a wire/contract change.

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

## Audit history

`POST /api/audit/conn` and `POST /api/audit/file` are unauthenticated client
reports. Each report is correlated with HBBS by its claimed `id`/`uuid` pair: the
API stores the resolved 32-hex registration GUID and marks the row `source=client`.
Correlating a report can create the API peer projection row for an existing HBBS
registration (exactly as the projection sync does), but it never creates or
changes an HBBS registration. `source=client` is a trust marker for a client
claim, not proof that the reported session happened: the rows are untrusted
history, not server-observed session facts.

The response follows the stock client's retry contract (success is a 2xx status
with an empty body; 5xx, 408 and 429 are retried; any other 4xx is final):

| Outcome | Status |
| --- | --- |
| event stored, or an already-recorded duplicate | 200, empty body |
| malformed claim, UUID mismatch, malformed reference, negative `conn_id` | 400 |
| close/update matched no open row | 404 |
| close/update matched more than one open row (nothing written) | 409 |
| local store failure | 500 |
| unknown registration, or HBBS/transport unavailable | 503 (retryable) |

An unknown registration is 503 rather than a silent success: it can be the
registration race, and a report dropped there could never be recovered. No
audit row is written in any failure case (correlation can create the API peer
projection row before a later store failure).

`nonce` and `conn_audit_ref` are optional printable ASCII references of at most
128 bytes each; NUL, control characters and non-ASCII bytes are rejected with
400. A non-empty `nonce` gives a `new` connection event (or a file event) a unique
dedup key (`<guid>:<conn_id>:<nonce>` for connections; `<guid>:<conn_id>:<nonce>`
for files, or `<guid>:<nonce>` when the client sent no `conn_id`), so a retry
inserts once and is an idempotent success. Without a nonce there is no dedup key
and a retry can insert another row.

`close` and update events match only open rows (`close_time = 0`) with the same
registration GUID, `conn_id` and payload UUID. When the payload carries a
session id, a single open row matching it is preferred; otherwise exactly one
candidate is required. No candidate is 404; an ambiguous match is a logged
no-op answered with 409. A closed row whose `conn_id` was reused is never
rewritten. Rows with a NULL GUID (created before schema 290) are never matched,
so no GUID is attributed retroactively.

These rows are untrusted historical client claims, not verified session facts:
`source=client` marks the reporter. The admin audit lists are the only
visibility surface and deleting records is the only retention mechanism; there
is no personal audit list or export. The admin lists accept exact `guid` and
`source` filters. A delayed report for a reused ID/UUID cannot be distinguished
from a new registration; it is stored as a claimed client report under the GUID
resolved at write time and never rewrites existing rows.

### Server-observed audit

`server_audits` (schema 291) is the trusted counterpart: what a server process
actually did, not what a client claimed. Each row snapshots the operator
(`operator_user_id`, 0 for system, and the username at event time), the action,
the object as it was at event time (`object_guid` is the device registration
GUID when the object is a device; `object_id` is the device id, account id or
requested row number), the observed `result` (`success`, `failure`, `unknown`,
`partial`) and a bounded key=value `context`. Context is assembled only from
typed server values (counts, state names, reason classes): it never contains
tokens, keys, passwords, client IPs or raw request payloads.

Recorded actions:

| Action | Object | Context |
| --- | --- | --- |
| `peer_delete` | one entry per requested admin peer row | `reason=<class>` unless success; `reason=already_absent` when a NOT_FOUND answer was confirmed by read-back |
| `peer_status` | one entry per requested admin peer row | `status=<0\|1>` on success, `reason=<class>` otherwise |
| `peer_assign` | one entry per changed admin peer row assignment | `user_id=<before>-><after>` and/or `group_id=<before>-><after>` on success, `reason=<class>` otherwise; a no-op request writes no entry |
| `my_session_revoke` | one entry per requested My Devices row | `revoked=<n>` on success, `reason=<class>` otherwise |
| `user_delete` | the deleted account id | `cleared_assignments=<n>` on success, `reason=<class>` otherwise |

Entries are written in the same database transaction as the audited mutation,
so a failed audit write rolls the mutation back. A row's `result` states what
is actually known, not what was hoped:

- `success`: the mutation and its entry committed together.
- `failure`: either a requested object did not exist (recorded inside the
  transaction with `reason=not_found`), or the mutation verifiably did not
  commit after a rollback (`reason=not_found`, `mutation_failed` or
  `audit_failed`).
- `unknown`: the transaction outcome is ambiguous and the in-transaction row
  may have committed. A commit can be applied even though `DB.Transaction`
  returns its error, and GORM ignores rollback errors. The best-effort entry
  outside the transaction says `reason=commit_unconfirmed` when the closure
  succeeded but the commit returned an error (the acknowledgement may have
  been lost), and `reason=rollback_unconfirmed` when the closure failed and a
  cheap post-state check could not verify that the mutation was rolled back.
- `partial`: reserved for a multi-object operation that only partly took
  effect; no current action emits it.

A second row never contradicts a row the transaction may have committed: an
ambiguous outcome is always recorded as `unknown`. The post-transaction entry
is best effort and never changes the operation's returned error.
`GET /api/admin/server_audit/list` and the `delete`/`batchDelete` routes are
administrator-only; there is no personal list. Deleting rows is the only
retention mechanism, and it is not an immutability guarantee: an administrator
can delete audit rows, including the rows of their own actions, and the
deletion itself is not audited. Treat the table as tamper-evident only where
the database itself enforces that, not by policy of this API.


## Device presence and catalog

Presence has one contract, derived from the HBBS registration snapshot and
never from API HTTP activity:

- `online`: the registration was reported online by the last complete HBBS
  snapshot and that snapshot is younger than the HBBS registration timeout
  (30 s).
- `offline`: the snapshot is fresh and the registration was not online in it.
- `unknown`: no snapshot exists yet, or the last snapshot is at least 30 s old
  (including when HBBS is unavailable). It is never reported as offline or
  zero.

The projection sync keeps one singleton snapshot record (`presence_snapshots`
row 1, `synced_at`) and only `hbbs_online`, `last_hbbs_seen` and the registration
status projection (`hbbs_status`, `hbbs_status_at`) on each peer row. It updates
the singleton once per complete run and writes a peer row only when one of
those values needs confirmation, so a steady-state tick writes zero peer rows
and one singleton update. `hbbs_status` is NULL when unknown, 0 when enabled and
1 when disabled: clients must treat NULL or `hbbs_status_at = 0` as unknown,
never as enabled. The status and its confirming instant are written together
when the marker was unknown or changed, and never over a status confirmed at or
after the snapshot instant (`hbbs_status_at > snapshot`). Every row's staleness
follows the singleton, not the row: one old snapshot makes the whole catalog
unknown. A registration confirmed gone clears `hbbs_online`, `last_hbbs_seen`
and the status projection. `last_online_time` /
`last_online_ip` (API requests) and `last_sysinfo_at` (inventory reports) stay
separate diagnostics and do not determine transport presence. `snapshot_at` in
the peer list and dashboard is the singleton snapshot time actually used for
classification (absent or 0 before the first complete run), and
`presence_window_seconds` is 30.

Residual bounded extension: HBBS exposes only a boolean `online`, not the exact
instant a registration expires. The API therefore treats a registration as
online for up to the 30 s HBBS registration timeout after the snapshot, and
the next snapshot can arrive up to one 10 s sync interval later, so a device
that stopped just after a snapshot can be reported online for at most one sync
interval plus 30 s beyond HBBS's exact freshness. This is a residual of the
snapshot model: it is never a second transport `online` source and is never
derived from HTTP activity, a local clock, or the UI. The error is
one-directional (a stale online, never an invented one), and without a new
snapshot the state becomes `unknown`, not `offline`.

Mixed versions: the API requires `last_seen` in every `peer-get`/`peer-list`
answer. An older HBBS that does not send it makes the projection sync fail
closed: the answer is malformed, no row is written, and presence ages to
`unknown` within 30 s (never `offline`). Upgrade HBBS and the API together.

The admin All Devices list is the device catalog: without an explicit
`match_state` filter it lists only matched registrations (`match_state=1`).
Quarantined, unreconciled and registration_gone rows are reachable only through
an explicit `match_state` filter, for operator resolution, and never count as
catalog devices. List rows carry the computed `presence` state; the single-row
detail endpoint returns the same `presence` plus `presence_snapshot_at`, the
singleton snapshot time used to classify it.

## Administrative assignment and registration import

`POST /api/admin/peer/assign` (administrator) sets or clears one matched
device's owner and device group. `user_id` and `group_id` are optional: an
explicit `0` clears, an omitted field keeps the stored value. A non-zero owner
must be an existing account and a non-zero group an existing device group.
`assignment_state` is stored state, not derived from the owner: it changes only
when `user_id` is explicit. An omitted `user_id` preserves it exactly (a
group-only or empty request never promotes a legacy `unverified` owner), an
explicit non-zero `user_id` sets `verified` even when it names the current
owner, and an explicit `0` unassigns (`none`). `group_id` never changes it.
Only `user_id`, `group_id` and `assignment_state` change - identity,
presence, HBBS status and sessions are never touched. The row read, the update
and one `peer_assign` success audit entry share a transaction, so a failed audit
write changes nothing; a request that changes nothing is an idempotent success
without a second audit entry. The response returns the updated assignment
fields.

`POST /api/admin/peer/import` (administrator) applies at most 1000
registration-bound metadata rows. Every row's `id` is resolved against HBBS
before the first write, within one 30 s request deadline: an unknown id is a
per-row `not_found`, while unreachable or unusable HBBS (or an expired
deadline) is a request-level 503 with no writes at all. An answer whose
registration id differs from the requested id is a per-row `error` and is never
projected. Import never creates an HBBS registration or a device identity, but
it may create the derived projection row of a known registration, exactly as
the claim resolver does. A row carries `alias`, `hostname`, `username`, `cpu`,
`memory`, `os`, `version` and a `uuid` and `group_id` that are accepted for
legacy CSV payloads and ignored (`uuid` is never written; device-group
assignment goes through the audited `/peer/assign` only). Text fields are
bounded like `/api/sysinfo` (`alias`, `hostname`, `username`, `os`
255 bytes; `cpu`, `memory` 128; `version` 64) and are rejected, never truncated,
when over the cap or containing a control character. The projection is located
by GUID and created from the registration when absent; only metadata columns
are written - never `id`, `uuid`, `guid`, `match_state`, `assignment_state`,
`user_id`, `group_id` or the HBBS status/presence projection - and the update
is conditioned on the matched projection, so a concurrently quarantined or
removed row is reported as an error. Rows with a duplicate id in one payload
are all rejected. The response is one
`{index, id, result: updated|not_found|invalid|error, reason}` per row, in
request order.

`POST /api/admin/peer/create` is deprecated and kept for the legacy admin UI CSV
flow: it is the update-only single-row alias of the import. It resolves one
existing HBBS registration and updates its metadata; it never creates an HBBS
registration or a device identity (the derived projection of that known
registration may be created), and an unknown id returns the legacy error
envelope. `row_id`, `uuid` and `group_id` in its payload are ignored; the
legacy form has no "omitted" state, so every other field is applied as sent and
an empty value clears that column.

## Dashboard statistics

Both `GET /api/admin/dashboard/stats` and `GET /api/admin/dashboard/health`
require server-administrator privileges.

- `total_peers`, `online_peers`, `offline_peers`, `unknown_peers`: the catalog
  scope above at one snapshot instant, using the presence contract. They equal
  the corresponding admin peer list filter totals, and `total_peers` is their
  sum.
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

## Secrets and schema

New secret writes require `SECRET_ENCRYPTION_KEY`; legacy plaintext rows remain readable.
The safe configuration view does not return secrets. See [Deployment](../docs/DEPLOYMENT.md).

The current schema is **294** (see `DatabaseVersion` in `cmd/apimain.go`).
Migration 294 adds the access-policy tables `access_policies` (singleton row id 1;
`unassigned` is `any`, `logged_in` or `admin_only`), `user_group_rules`
(directional `from_group_id` -> `to_group_id` grant, unique per pair; the row's
existence grants and there is no allow/deny flag) and
`device_group_grants` (a `user` or `group` grantee of one device group, unique per
group/type/id). It is a table addition only with no data transform, and it does not
create the singleton row: an absent or empty `unassigned` value means uninitialized
and fails closed (unassigned devices are denied) until a later package initializes it
from the actual MUST_LOGIN value. Deleting a user group, device group or user does
not cascade to its rules or grants; grant cleanup is owned by the later
grant-management package.
Migration 293 adds the HBBS registration status projection `peers.hbbs_status`
(NULL unknown, 0 enabled, 1 disabled) and `peers.hbbs_status_at` (the unix
second it was confirmed); it is an addition only with no data transform, and old
rows stay unknown until the next projection sync.
Migration 292 adds the derived HBBS presence fields `peers.hbbs_online` and
`peers.last_hbbs_seen` plus the singleton `presence_snapshots` table
(`synced_at`); it is an addition only with no data transform, and old rows stay
unknown until the next projection sync. Migration
291 adds the `server_audits` table for server-observed audit; it is a new table
only with no data transform (see [Server-observed audit](#server-observed-audit)).
Migration
290 adds audit correlation and deduplication columns to `audit_conns` and
`audit_files` (`registration_guid`, `source`, `nonce`, `conn_audit_ref`, `conn_id`
on `audit_files`, and a unique `dedup_key`); it is a column addition only with no
data transform, old rows keep a NULL `registration_guid` and are never rewritten
or backfilled. The `source` column default labels those legacy rows as client
reports, which is truthful because these tables were written only by the client
audit endpoints. Migration
289 adds `peers.last_sysinfo_at`, the unix seconds of the last accepted
`/api/sysinfo` inventory report; it is a column addition only with no data
transform, and the 288 projection below is not rerun by it. Migration
288 derives the peer GUID projection from HBBS registrations and records each row's
match/assignment state; it runs once, only on the upgrade that crosses 288, after
AutoMigrate and before the version row is recorded, requires HBBS to be reachable when
peer rows exist, and never automatically merges or deletes ambiguous rows. HBBS paging
is not a snapshot: the reported total is compared across pages and a change aborts the
migration retryably, but a concurrent delete+insert with an unchanged total can still
shift a window; affected rows are only quarantined, never falsely matched.
`assignment_state` is 0 = none (no assigned user), 1 = unverified legacy assignment
(not a permission), 2 = verified (only an explicit authoritative action sets it).
After startup the projection is synchronized from HBBS every 10 seconds, so the
catalog projection may lag HBBS by up to one interval. The sync stores `uuid` in
the client JSON representation (standard padded base64 of the UUID bytes, the
same form `/api/sysinfo` and login store in `device_uuid`): HBBS hex is normalized
only for comparison, an existing value whose bytes already agree is left
untouched (legacy hex rows included), and only differing bytes are rewritten as
standard base64. A registration HBBS no longer has is marked
`registration_gone` (3) only after a point read confirms it is really absent:
the row keeps its metadata and history but is not a catalog device, and a later
complete snapshot containing the same GUID restores it to matched. A failed
snapshot read writes nothing; a failed point-read confirmation marks nothing
gone and leaves rows matched. HBBS paging is not a snapshot, so a shifted window
can omit a live registration; point-read confirmation keeps such a row matched
instead of marking it gone. Writes run in short bounded transactions, so a
failed run can leave partial progress; every update is idempotent and the next
run converges. The admin peer delete goes through the HBBS registration
lifecycle: it removes the registration and reconciles the projection row to
`registration_gone` instead of deleting it, keeping metadata and history. A
retry on an already reconciled row is an idempotent success (`already_gone`,
no command and no duplicate audit entry). A `NOT_FOUND` answer is reconciled as
`already_absent` only after a read-back confirms the registration is absent;
if the read-back still finds it, the outcome is unknown and the row is kept.
Quarantined legacy rows with a NULL `guid` stay
outside the sync until an operator resolves them, so a new projection row for
the same device id can coexist with one.
Unverified assignments are not permissions: ACL must also require a matched
registration (`guid` non-NULL, `match_state` matched) before considering any assignment
state, so a quarantined row is denied regardless. Admission reloads the requester
account and denies a missing or non-enabled one (`operator_missing`,
`operator_disabled`), and denies a registration whose HBBS status projection is
unknown (`target_status_unknown`): a fresh registration has a known status from its
HBBS read, so only never-confirmed rows are affected and unknown is never read as
enabled. The admin peer list accepts
`match_state` and `assignment_state` filters for reviewing affected rows; the pre-ACL
activation review is a later gated stage. Migration
283 rejects duplicate preset owner/name rows before adding a unique index; 284 adds
preset provenance snapshots; 285 validates existing branding fields before migration;
286 adds account 2FA state, short-lived login challenges and an absolute Unix login timestamp. Migration 287 adds delegated-session provenance and unique OAuth identities; duplicate existing identities must be resolved explicitly before migration.
Sessions issued before migration require a new login to change 2FA settings.
SQLite migration tests exist; equivalent MySQL/PostgreSQL migration and read/write
coverage is not established by those tests.

The unauthenticated `/api/sysinfo` and `/api/heartbeat` bodies are limited to
64 KiB. `/api/sysinfo` inventory is rejected, never truncated, when `hostname`,
`username` or `os` exceeds 255 bytes, `cpu` or `memory` 128, or `version` 64, or
when a value contains a NUL/control character.

User setup: [Client Builder](../github-build/README.md).
