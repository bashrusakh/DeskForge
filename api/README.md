# DeskForge API

REST API and static UI server for [DeskForge](../README.md), built with Go, Gin
and GORM. Supports SQLite, MySQL and PostgreSQL (`RUSTDESK_API_GORM_TYPE`);
see [Secrets and schema](#secrets-and-schema) for migration coverage.
The production image serves `admin-ui/dist` from `/app/resources/admin`.
See [Deployment](../docs/DEPLOYMENT.md) for listeners and HTTPS.

## Build and test

```bash
cd api
go build -o release/apimain cmd/apimain.go
go vet ./...
go test ./...
```


### Interactive API documentation

For local development, build the shared UI assets from the repository root:

```bash
(cd api/swagger-ui && bun install --frozen-lockfile --ignore-scripts)
(cd api/swagger-ui && bun run build)
```

The official `swagger-ui-dist` distribution is managed by
[`swagger-ui/package.json`](swagger-ui/package.json) and `swagger-ui/bun.lock`.
[`swagger-ui/build.mjs`](swagger-ui/build.mjs) copies the required assets and
license notices to `resources/swagger/`. Docker and the API release build
scripts package them automatically. Bun is required only at build time.

The two documentation pages share these local assets; their respective
`doc.json` routes serve the `api` and `admin` specifications registered with
`swag.ReadDoc`. The client API uses the documented `Authorization` header
and the admin API uses `api-token` for protected operations. External
validation, persisted authorization and query-string configuration overrides
are disabled. The UI provides a built-in tag/path filter for large specifications.

See [Deployment](../docs/DEPLOYMENT.md#interactive-api-documentation) for
activation, URLs and access restrictions. For browser regression tests, see
[Admin UI development](../admin-ui/README.md#development).

## Layout

- `http/controller/`: parse the request, call a service, return the response
- `service/`: business logic and validation
- `model/`: GORM schema
- `lib/`: JWT, ORM, logger, lock

More: [AGENTS.md](../AGENTS.md). Swagger annotations in the controllers are the source of
the generated `api/docs/**`; regenerate it when they change.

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
| `/swagger/*`, `/admin/swagger/*` | Client and admin Swagger docs when the effective `app.show-swagger` setting is 1 (on by default) |
| `/webclient/` | Web client when `RUSTDESK_API_APP_WEB_CLIENT=1` (on by default); redirects to `/webclient/ui/` |
| `/ws/id`, `/ws/relay` | Same-origin gateway to local HBBS/HBBR; see [gateway configuration](../docs/DEPLOYMENT.md#websocket-gateway) |

### Native and web-client compatibility

The native current-user endpoint is `POST /api/currentUser` (Bearer token),
including for RustDesk 1.2.3. The web client uses authenticated
`POST /api/server-config`, which returns `id_server`, `key` and the user's
peer metadata, and `POST /api/shared-peer` for share-token exchange.

The redundant `GET /api/user/info` and `POST /api/server-config-v2` aliases
are no longer supported. Custom integrations must use the corresponding
canonical endpoint above; consumers of server-config-v2 can ignore the
additional peer metadata. Native OIDC start/poll remain
`POST /api/oidc/auth` and `GET /api/oidc/auth-query`.
The provider callback and message paths are `/api/oidc/callback` and
`/api/oidc/msg`; see [deployment guidance](../docs/DEPLOYMENT.md#oauth-redirect-compatibility)
for upgrades. The existing `GET /api/` and `GET /api/version` endpoints remain
available for external integrations and monitoring.

## Request protection

The API bounds request bodies (1 MiB default; 6 MiB for the admin PNG upload),
rate-limits requests per source IP, per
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

The projection sync pages HBBS registrations with
`peer-list-lean <offset> <limit>`. The answer is one JSON object ordered by
GUID:

```json
{"offset":0,"limit":100,"items":[{"guid":"0123456789abcdef0123456789abcdef","id":"123456789","uuid":"0011","status":0,"online":true,"last_seen":1700000042}]}
```

`offset` and `limit` are echoed and must equal the request, `items` has at most
`limit` entries, and a page shorter than `limit` ends the listing. Each item
carries exactly the fields the sync consumes: `guid`, `id`, `uuid`, `status`,
`online` and `last_seen` (no `created_at`). Unlike `peer-list`, the answer has
no `total` and no page-wide `online` count, and HBBS computes presence only for
the returned items. `peer-list` keeps its existing page for other consumers.

## Internal policy channel

HBBS asks the API for registration-continuity policy over a loopback-only
command listener bound to `127.0.0.1:21120`
(`RUSTDESK_API_ADMIN_INTERNAL_PORT`, default `21120`; environment-only, shared
verbatim by the API and HBBS). It is internal to the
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

An allowed `relay` answer additionally carries the bounded commercial context
as flat, optional members after the ACL verdict: `class` (`pro` or `free`),
`scope` (opaque counter id, at most 64 characters from `A-Z a-z 0-9 . _ : -`),
`channels` (1..1000000 concurrent outgoing relay pairs) and `bandwidth_kbps`
(1..1000000000 per-pair cap in kbit/s). With the activation profile off none of
them is present and the answer is byte-identical to the ACL-only form. The
members are advisory caps for HBBR, never an authorization; see
[Relay grants](#relay-grants) and
[Deployment](../docs/DEPLOYMENT.md#relay-commercial-context).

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

Several HBBR nodes may run on that host, each with its own port. HBBS then
splits each scope's channel cap across the configured relay list (shares
summing to the cap, so the nodes enforce one global ceiling together); a node
whose share is zero refuses new pairs for the scope. The shares follow the
configured list, not reachability, so a relay coming back never raises a share.
A share change applies to new grants only; active pairs are never killed, so
the aggregate can stay above the cap until they end. See
[Deployment](../docs/DEPLOYMENT.md#several-hbbr-nodes).

When the admission answer carries commercial context, the same line gains four
bounded fields:

```text
relay-grant <uuid> <guid> <subject-id> <class> <scope> <channels> <bandwidth-kbps>
```

`class` is `free` or `pro`, `scope` is `-` or 1–64 characters from
`A-Z a-z 0-9 . _ : -`, `channels` is `-` or 1–1000000 and `bandwidth-kbps` is
`-` or 1–1000000000 (kbit/s, 1 kbit = 1024 bit). The three-field form is the
legacy line and means "no commercial context". Anything between the two forms,
an out-of-bounds value, a Pro claim without a scope or an unscoped context with
a channel cap is rejected with `ERROR`. HBBR enforces the per-scope concurrent
pair cap at pairing and applies `min(SINGLE_BANDWIDTH, bandwidth-kbps)` to the
pair; with no context it behaves exactly as before.

Grants are create-once and consume-once. A repeated push for the same uuid and
target is a no-op that does not extend the TTL or replace the commercial
context; a push for the same uuid with a different target is refused and
logged, leaving the original grant. HBBR pairs two relay legs only when both
carry the same granted uuid, consumes the grant on pairing, closes a direct
connection without a grant, and denies a second pair with the same uuid. A
grant expires after 30 seconds, and a first leg is parked for at most the
grant's remaining lifetime, so a parked leg cannot outlive its grant.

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

`relay-grant` is HBBS-internal and is never admin-sendable: the admin
`sendCmd` path rejects the command name explicitly for every target, even
though its grammar is mirrored in `api/service/serverCmd.go` for tests and
documentation. Only HBBS may authorize a relay pair.

HBBS and HBBR ship in the same image and must be upgraded together: HBBS
pushes the relay grant HBBR requires before pairing, and the previous release
has no grant push at all. Either mixed direction fails closed and relays stop
working - a newer HBBR with an older HBBS gets no grant and closes both legs,
while a newer HBBS with an older HBBR gets silence (not `ERROR`) instead of
`OK` and refuses the relay. The API may lag: an older API sends no commercial
members, HBBS pushes the legacy grant, and HBBR applies only its protective
caps, so relays keep working without commercial enforcement. Upgrading the API
first is harmless.

Bandwidth is shared fairly between classes on HBBR: Free pairs (including
anonymous ones) pass through an aggregate Free pool and then the hard total
limiter, while Pro pairs use only the total limiter. The Free pool is capped at
`total - reserved`, with `reserved = min(total * RELAY_PRO_RESERVED_SHARE,
pro_pairs * SINGLE_BANDWIDTH)` while Pro pairs are connected (zero otherwise),
so Pro is never starved and Free may use everything when no Pro pair is
connected. The reservation follows connected Pro pairs, not traffic: an idle
Pro pair reserves like a busy one. See
[Deployment](../docs/DEPLOYMENT.md#relay-bandwidth-fair-share).
## Native address books

The native API supports the personal and shared address-book contract (`/api/ab/personal`, `/api/ab/shared/profiles` and per-book peer/tag operations). The legacy `GET /api/ab` and `POST /api/ab` snapshot contract is no longer supported. RustDesk 1.2.3 and other clients requiring that contract must be upgraded; RustDesk 1.2.4 introduced support for the modern API.

The authorized `/api/ab/peers` response returns the original personal `hash`
or shared `password` protocol value according to the requested book. Personal
hashes are reusable authentication material, not account password verifiers.
Ordinary admin and personal directory responses omit both fields. Blank
credentials in administrative edits preserve stored values only while the
device ID, owner and collection remain unchanged; a move clears omitted
credentials. The editor accepts a precomputed hash for personal books and
a device password for shared books.

## Web-share credential contract

New links from the admin UI submit `credential_format: "password"` to
`POST /api/admin/address_book/shareByWebClient` with the exact device password.
The token exchange returns `peer.device_password` only for this format, after
token, expiry and peer checks. The browser uses the normal RustDesk salted
SHA-256 challenge-response login, with the password held in session memory.
Neither the guest credential nor its derived hash is saved in browser storage.
Share links do not bypass the HBBS require-login policy; when enabled, the
browser must already hold a valid account session for the server.

An omitted format (or explicit `"hash"`) retains the legacy Base64
precomputed credential contract: exchange returns the original `peer.tmppwd`.
Schema 294 labels existing links as legacy hash without changing their stored
credential bytes, token or expiry. Previously valid links continue to work.
Older links created with an ordinary password but treated as a hash were
already broken and must be recreated; their format cannot be inferred safely.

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
administrator-only; there is no personal list. They are not commercially
gated: the `audit` feature covers only the centralized client-audit views
(`audit_conn`, `audit_file`), while server-observed audit and login history
remain administrative security surfaces. Deleting rows is the only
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
those values needs confirmation. HBBS advances `last_seen` for online
registrations, so a steady-state tick normally does change presence: roughly a
third of the rows get a new `last_hbbs_seen` every 10 s. Those changes are
written in batched statements (one per 500-row page that has changes, so about
20 per tick at 10k devices), never one UPDATE per device; identity and status
columns are written only when they actually change. `hbbs_status` is NULL
when unknown, 0 when enabled and 1 when disabled: clients must treat NULL or
`hbbs_status_at = 0` as unknown, never as enabled. The status and its confirming instant are written together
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
answer and a working `peer-list-lean` for the projection sync. An older HBBS
that does not send `last_seen` or does not know `peer-list-lean` (an unknown
command answers empty) makes the projection sync fail closed: the answer is
malformed, no row is written, and presence ages to `unknown` within 30 s
(never `offline`). Upgrade HBBS and the API together.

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

Password and OIDC login enforce the same account factor for all clients.

| Flow | Contract |
| --- | --- |
| Admin login | `mfa_required` and short-lived `challenge` instead of a token; complete via `POST /api/admin/login/2fa`. |
| Native login | RustDesk `email_check` / `tfa_check`, then `email_code` with `tfaCode` and opaque `secret`. Challenge includes an empty `access_token` for the Rust decoder. |
| Required admin enrollment | With `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true`, independent password/OIDC login in the admin panel returns `mfa_required`, enrollment-only `challenge` and `enrollment` (QR, manual secret, encrypted proof). Submit `challenge`, `proof` and six-digit `code` to the same endpoint. Only recovery codes are returned; sign in again for a token. |

Unenrolled administrators under mandatory policy cannot use password-only API
sessions or delegated SSO; native login directs them to admin-panel enrollment.
Status returns `required`, disabling required MFA is rejected, and local reset
requires fresh enrollment.

Authenticated setup endpoints: `/api/admin/user/2fa`; recovery-code regeneration:
`POST /api/admin/user/2fa/recovery`.

- TOTP seeds are encrypted with `SECRET_ENCRYPTION_KEY`; recovery codes are
  hashed. Challenges expire in five minutes; successful codes/time steps cannot be reused.
- Factor changes, recovery-code regeneration, provider add/remove and first
  local password setup require a full login within five minutes. Sessions without a recorded login time require
  reauthentication. Delegated SSO and OAuth binding retain source login time;
  revoked source sessions cannot complete delegated login. Independent provider
  login is a new authentication.
- After five failed factor attempts, lockouts escalate through 5 min, 15 min,
  1 h, 6 h and 24 h. Successful verification or local unlock/reset clears escalation.
- Factor changes and recovery-code regeneration revoke API sessions; regeneration
  invalidates old codes. Mandatory enrollment also revokes pending challenges
  and old sessions, without affecting already enrolled accounts.
- Disabling enforcement leaves factors intact; password-only sessions blocked
  solely by policy may become usable until expiry. API session revocation does
  not revoke stateless HBBS JWTs or close active remote-control sessions.

Operational steps: [Deployment](../docs/DEPLOYMENT.md#two-factor-authentication).

## CLI

```bash
./apimain reset-admin-pwd <password>   # reset the admin password
./apimain unlock-2fa <username>         # clear 2FA attempt counter and lockout only
./apimain reset-2fa <username>          # disable 2FA, clear lockout and revoke API sessions
./apimain -h                            # help
```

| Local recovery command | Effect |
| --- | --- |
| `unlock-2fa` | Clears failed-factor counter and lockout only; preserves enrollment, recovery codes, replay protection, pending challenges and API sessions. 2FA remains required at login. |
| `reset-2fa` | Removes factor and recovery codes, clears replay and lockout state, revokes API sessions. Works for any account; password and role stay unchanged. Re-enroll after recovery. |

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
`download-key-ttl` (seven days when unset or invalid). Nonpositive expiry is treated as expired.
On upgrade, historical unbounded build links are retired (HTTP 410); existing bounded
links retain their expiry. Administrators can still download completed, verified builds
by ID and see their history. Intentional unlimited remote-session share links are unchanged.

- `GET /api/admin/custom_build/public/detailByKey/{key}` returns `model.CustomBuildPublic`.
  `409`: build not ready; `410`: key expired.
- `GET /api/admin/custom_build/public/download/{key}` returns the redacted ZIP
  (`application/zip`, with `Content-Length`, attachment `Content-Disposition` and the
  `X-DeskForge-Archive-SHA256` header plus `-Scope`). Errors: `408` cancelled or timed out,
  `409` output unavailable, `410` expired, `500` packaging or validation failure.

### Workflow approval

Provider-backed builds run only from an approved, verified workflow tag.
The [Client workflow lifecycle](../docs/CLIENT-WORKFLOWS.md) is the operator
reference for source tags, offline-assets releases, workflow tags, protection
and validation.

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

Approval does not require a payload key; that key is used later for build dispatch.
Any unknown or malformed ruleset data fails closed. The marker is re-checked at the immutable
SHA before approval, preparation and every secret-bearing dispatch. GitHub's tag-based dispatch
is not atomically bound to that SHA, so the verified tag and the ruleset are compensating controls.

Success returns the secret-free `model.GithubBuildConfigSafe`. Invalid selectors give `400`;
malformed JSON or `confirm != true` keeps the legacy HTTP 200 error envelope.

Workflow-tag listing and explicit approval are available before a tag has been
approved. The version catalog is not: until an eligible tag is explicitly
approved it returns an empty catalog with actionable localized guidance. Empty,
`master`, and other branch selectors are rejected; there is no fallback to a
mutable ref. The resolved workflow SHA must still match the SHA recorded at
approval. The historical `branch` database column is retained for the approved
tag selector, so retiring old branch values requires no schema migration.

Dispatch sends only `ref` and required `inputs`. It uses GitHub API `2026-03-10`
for the HTTP 200 run-details response; other requests use `2022-11-28`.
The dispatch payload uses authenticated DFP1 only; decryption belongs to the
client workflow. There is no server-side payload callback or legacy envelope decoder.
Run identity comes from the response, not list order. Provider dispatch can
succeed while the local `pending → building` write fails; the two are not atomic.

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
| `free-quotas` | `RUSTDESK_API_LICENSE_FREE_QUOTAS_<NAME>` per name | empty | Quotas applied in commercial mode without a valid license (Free tier). 0/unset = no limit (warning). Unknown names are ignored with a startup warning. |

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

The evaluated snapshot is cached per API process and invalidated only in the
process that imports, revokes, changes the profile or resets the clock. A
multi-process API deployment is not supported for commercial mode (another
process keeps serving the old entitlements until it restarts); run one API
process per installation.

Feature gating and quota enforcement live in the same service layer:
`LicenseService.CheckFeature` backs `middleware.RequireFeature`, whose route
policy is the single table `api/http/router/feature_policy.go`, and
`LicenseService.WithQuotas` / `WithQuotasAdditional` wrap creation of users,
managed devices, address-book entries and assignments, serializing
count-check-create. Quotas are checked only on new operations; existing rows
stay manageable after a downgrade. Login entries (local login, LDAP
authentication and the OIDC sign-in exchange) are never gated: an SSO-only or
LDAP-only deployment can always sign in, and only SSO and LDAP
administration are commercial. The `audit` gate covers the centralized
commercial audit views (`/api/admin/audit_conn/*`, `/api/admin/audit_file/*`)
only: `server_audit` and `login_log` are administrative security surfaces that
stay available to administrators, and audit recording is never gated.
Managed-device counting is
the single seam `service.ManagedDeviceCount` (peer rows assigned to an account
or device group - anonymous HBBS registrations never count); match and
assignment state describe how a row was matched and owned, and an actually
assigned row (user or group set) is what counts. Rejections use envelope codes `402`
(feature not included) and `409` (quota exceeded), distinct from auth (`403`)
and ACL (`101`); native client routes keep the legacy `{"error": ...}` shape.

Admin-only routes: `GET /api/admin/license/status`,
`POST /api/admin/license/import` (`{"artifact": "..."}`),
`POST /api/admin/license/profile` (`{"profile": "off|self_hosted|cloud",
"confirm": true}`), `POST /api/admin/license/revoke` (`{"confirm": true}`),
`POST /api/admin/license/reset-clock` (`{"confirm": true}`).
See [Deployment](../docs/DEPLOYMENT.md#commercial-licensing) for the operator
view. Program acceptance status is recorded in
[Licensing and resource governance acceptance](../docs/LICENSING-ACCEPTANCE.md).

## Secrets and schema

New nonempty GitHub, OAuth, address-book and share credentials and secret-bearing
custom-builder writes require `SECRET_ENCRYPTION_KEY`. Before serving requests, the API migrates legacy
credentials once and authenticates existing MFA and product-setting ciphertext;
completion is recorded in the same transaction so later starts skip the scan. Local
recovery commands do not run this migration. Canonical
non-secret custom JSON remains plaintext; legacy JSON that cannot be proven non-secret
is encrypted without rewriting its content. Runtime secret reads reject plaintext.
The safe configuration view does not return secrets. See [Deployment](../docs/DEPLOYMENT.md).

The current schema is **296** (see `DatabaseVersion` in `cmd/apimain.go`).
Migration 296 adds the `licenses` and `license_activations` tables for commercial
mode (profile off by default); it was migration 289 before the Device Management
integration and is renumbered here.
Migration 295 widens `audit_file.info`/`audit_file.path` to `text` so bounded
audit rows fit on MySQL, preserving existing rows; it was migration 288 before the
Device Management integration and is renumbered here.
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
catalog projection may lag HBBS by up to one interval. One tick reads the API
peer table once, in bounded pages, and resolves each row against the single
in-memory HBBS snapshot (no query per registration); changed presence columns
of a page are written as one batched statement per 500 rows. The sync stores
`uuid` in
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
286 adds account 2FA state, short-lived login challenges and an absolute Unix login timestamp. Migration 287 adds delegated-session provenance and unique OAuth identities; duplicate existing identities must be resolved explicitly before migration. Sessions issued before migration require a new login to change 2FA settings.
The migration gate runs on SQLite in the default test suite; MySQL and PostgreSQL
migration and read/write coverage runs opt-in through the DSNs above.

The unauthenticated `/api/sysinfo` and `/api/heartbeat` bodies are limited to
64 KiB. `/api/sysinfo` inventory is rejected, never truncated, when `hostname`,
`username` or `os` exceeds 255 bytes, `cpu` or `memory` 128, or `version` 64, or
when a value contains a NUL/control character.

The upstream main line independently used the same numbers for other migrations:
Schema 294 adds the explicit web-share credential format (legacy hash by default).
Schema 293 widens the address-book password/hash and share-record password
columns for authenticated encryption using the existing installation key. The
separate one-time data migration preserves opaque protocol values exactly and
records completion atomically. Startup samples one value per populated protocol
credential column and, when configured, existing encrypted installation
credentials for key authentication; runtime protocol handoffs authenticate each
returned value. Tokens, expiry durations and identities are unchanged.
Schema 292 removes the unused `github_build_configs.workflow_filename` column.
The migration is idempotent and does not rewrite build history. The historical
`github_build_configs.branch` column stores the approved workflow-tag selector;
retired branch values are not accepted as production selectors, while recorded
build selectors and SHAs remain available for history. The retired `app.api-base`
YAML setting is ignored; branding asset URLs use the public API origin.
Schema 291 adds the durable completion marker for the one-time credential migration.
Schema 290 widens OAuth client secrets for authenticated encryption at rest.
Schema 289 retires historical unbounded custom-build download capabilities.

OAuth provider list and detail responses contain only metadata and remain
available when a stored client secret cannot be decrypted. An empty secret
on update preserves the existing credential only if it can be read; an
explicit new secret can replace a damaged credential using the installation
key. Removing a provider does not require decrypting its secret, but still
requires a successful check that no accounts are linked to it.

The canonical schema version and migration logic are in [cmd/apimain.go](cmd/apimain.go).
Resolve duplicate preset owner/name rows and OAuth identities before migration;
stored branding fields must pass validation. SQLite migration tests exist;
equivalent MySQL/PostgreSQL migration and read/write coverage is not established.

User setup: [Client Builder](../github-build/README.md).


### Product configuration storage

Schema 288 adds `product_settings` for explicitly saved product overrides.
Startup resolves a supported setting as saved override, environment, then
the bundled (or operator-supplied) YAML configuration. No baseline is imported
into the database. Standalone deployment-managed ID, relay and API endpoints
ignore saved overrides. The administrator-only
`GET /api/admin/config/product_settings` reports active and desired values,
their sources, fallback, lock and restart-pending state for the catalog.
Infrastructure and secrets are excluded. Existing endpoints are unchanged.

The catalog includes panel title, web client and API documentation availability, connection
and builder endpoints, registration, administrator MFA policy, CAPTCHA/ban
thresholds and API session lifetime. The catalog also supports the same-origin WebSocket gateway, trusted reverse proxy addresses, and outgoing OAuth HTTP proxy configuration without credentials. Standalone locks the gateway, direct WebSocket endpoint, reverse-proxy trust and deployment-managed API address. Legacy authenticated outbound proxy URLs are deployment-managed and redacted. Native policy, LDAP and OAuth provider editing remain in their separate mechanisms.

Administrators can stage a single override with
`POST /api/admin/config/product_settings/save` (JSON `name`, `value`), or remove
one with `POST /api/admin/config/product_settings/reset` (JSON `name`). Both
require a full login within the existing five-minute re-authentication window.
The current account role and session are checked in the write transaction;
the existing server-command audit table records the actor, action and catalog
key in that same transaction, without values or credentials. A failed audit
rolls back the write. Neither endpoint mutates the running configuration.
In the bundled s6 API service, a fresh admin login can request an API-only restart via `POST /api/admin/config/product_settings/apply`. It validates the complete staged configuration, audits the request and stops accepting new writes while HTTP responses drain. HBBS/HBBR are not restarted. Browser gateway sessions may disconnect. The product settings read response includes `settings`, API `generation`, `restart_available` and configured standalone `domain`; clients can confirm the new generation and active values after reconnecting. For manually supervised APIs, restart through the operator's process manager.

For local recovery, remove an override with
`/app/apimain reset-product-setting app.require-admin-mfa` (or explicitly
`reset-product-setting all`) in the API container working directory, then
restart the API. Reset restores the current deployment fallback; it never
writes or changes deployment secrets. Invalid stored settings prevent API
startup; the recovery command does not apply saved overrides.

The server settings panel presents this catalog in product-oriented sections, saves individual overrides, and applies saved changes together. It distinguishes pending and active values and offers a fresh-login path. The browser check tests same-origin WebSocket handshakes. For standalone HTTPS, the admin-only connection diagnostic resolves the configured domain from the container and performs a verified TLS handshake to the local listener with that domain as SNI, reporting expiry when available. It accepts no request-supplied target. The check can trigger normal ACME issuance if no certificate is cached. These checks do not prove external DNS or reachability; external reverse-proxy certificates remain managed outside DeskForge.


### LDAP product settings

LDAP administration is gated under the commercial `ldap` feature: with the
activation profile on and no `ldap` feature, the `ldap.*` settings are neither
listed nor writable (`402`). LDAP sign-in is a login entry and is never gated;
applied deployment or stored LDAP configuration keeps working at every
profile/license state.

The LDAP integration can be configured through the same staged settings
mechanism, including directory address, bind identity, base DNs, allowed/admin
groups, synchronization and attribute mapping. The bind password is write-only;
the read API returns only whether a password is configured. Saved passwords
are encrypted with the existing SECRET_ENCRYPTION_KEY, including an explicit
empty override; reset removes the stored override and restores deployment
fallback. No deployment passwords are imported. The TLS CA file and
verification policy remain deployment settings.

New UI-managed enabled LDAP configurations require verified LDAPS.
Deployment-only LDAP settings remain supported: when `ldap.tls-skip-verify` is
absent, the deprecated `ldap.tls-verify` value is converted to its inverse
semantics, and an unset policy verifies certificates. See
[retired configuration](../docs/DEPLOYMENT.md#retired-configuration). The LDAP
client does not implement StartTLS. Disable LDAP before staging incompatible
connection changes, configure the endpoint and credentials, then enable it.
A saved change that would make startup configuration invalid is rejected.
Local-password accounts are protected against username collisions during
LDAP account mapping; LDAP authentication falls back to local password
authentication for these accounts. This intentionally disallows implicit
LDAP takeover of a local account, including the recovery administrator.
Use a distinct directory identity for LDAP accounts.

The CLI reset is available even if a stored secret cannot be decrypted.

### Relay settings

The existing native ID server control owns the configured relay list; it is not duplicated in the product settings catalog. The public builder relay prefill remains separately editable. See [deployment relay configuration](../docs/DEPLOYMENT.md#relay-configuration) for the single-endpoint fallback and compatibility behavior.
