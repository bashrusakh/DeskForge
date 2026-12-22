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
`doc.json` routes serve the OpenAPI 3.0.3 documents embedded from
[`docs/api`](docs/api) and [`docs/admin`](docs/admin). The client API uses the
documented `Authorization` header and the admin API uses `api-token` for
protected operations. External validation, persisted authorization and
query-string configuration overrides are disabled. The UI provides a built-in
tag/path filter for large specifications.

The checked-in documents are generated from the Swagger annotations in the
controllers. Run the generator from the `api` directory after changing them:

```bash
go run ./cmd/openapigen
```

It parses both instances with the `swag` version pinned in `go.mod`, converts
the result to OpenAPI 3.0.3, validates it, and rewrites the JSON and YAML
artifacts. CI regenerates into a temporary directory and fails when the
checked-in files differ, so commit the regenerated documents with annotation
changes.

See [Deployment](../docs/DEPLOYMENT.md#interactive-api-documentation) for
activation, URLs and access restrictions. For browser regression tests, see
[Admin UI development](../admin-ui/README.md#development).

## Layout

- `http/controller/`: parse the request, call a service, return the response
- `service/`: business logic and validation
- `model/`: GORM schema
- `lib/`: JWT, ORM, logger, lock

More: [AGENTS.md](../AGENTS.md). The OpenAPI documents under `docs/` are
generated from the annotations in the controllers; regenerate them with
`go run ./cmd/openapigen` when they change.

## Endpoints

| Path | Description |
| --- | --- |
| `/admin/` | Admin UI (SPA) |
| `/api/admin/*` | Admin UI REST API; public login/config/capability routes, authenticated user routes, and privileged console routes |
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

## Roles and console access

Every account has one stored role (`users.role`), and it is the only source of
privilege: the middleware reads it from the authenticated account, never from a
token claim, and an empty or unknown value is treated as `self-service`.

| Role | Can use |
| --- | --- |
| `admin` | Everything: account and group administration, access policy, OAuth provider administration, user tokens, product settings, custom builds and all audit/share/login-log deletes. |
| `operator` | Peer management, device groups, tags, global address books and collections, device tokens, the read-only user/group directory, login history, dashboard and metrics, plus every self-service route. |
| `auditor` | Read-only login history, connection/file/server audit, share records, the account directory, dashboard and metrics, plus every self-service route. |
| `self-service` | Personal address book, tags, devices, share records, profile and own login history only. |

The REST guards under `/api/admin` implement this matrix: `admin` is required
for account and policy administration and every account mutation, `admin` or
`operator` for peer and device-resource management and the group/user picker,
all three privileged roles for the read-only account directory, login-history
reads and the dashboard and metrics, and `admin` or `auditor` for the remaining
audit and share-record reads. The account directory read is available to every
privileged role while every account mutation stays admin-only. Native `/api`
routes and the personal `/my/*` routes are unchanged. The admin UI menu is
projected from the same role model the API guards (`route_names` in the login
payload), not a literal copy of its route list: some API-only surfaces have no
page (server audit, for example), and the account directory read backs shared
components rather than a page of its own.

Upgrading from the single `is_admin` flag (schema 309) keeps former admins as
`admin` and makes every other account `self-service`; the legacy column is
dropped, so role is the only stored source. The native client's `is_admin`
field remains in the current-user payload as a read-only compatibility
projection of `role = 'admin'`; it is never written back.

## Local server commands

The API sends commands to the HBBS/HBBR loopback control ports. Responses are
plain text terminated by connection closure. A successful empty response is
valid; timeouts, read failures and responses larger than 1 MiB are errors and
must not be treated as partial successes. IPv4 fallback is connection-only:
once connected, the API does not replay a failed exchange because a mutation
may already have been applied. Inspect the current server state before retrying
an operation with an unknown outcome.

## Native address books

The native API supports the personal and shared address-book contract (`/api/ab/personal`, `/api/ab/shared/profiles` and per-book peer/tag operations). The legacy `GET /api/ab` and `POST /api/ab` snapshot contract is no longer supported. RustDesk 1.2.3 and other clients requiring that contract must be upgraded; RustDesk 1.2.4 introduced support for the modern API.

An address-book row is identified by `(user_id, collection_id, peer id)`:
`POST /api/ab/peer/add` upserts that row (the stock client keys the book by peer
id and keeps the last duplicate), a unique index enforces it, and a blank
`hash`/`password` keeps the stored credential. Upgrading collapses pre-existing
duplicate rows to the newest one per identity.

The authorized `/api/ab/peers` response returns the original personal `hash`
or shared `password` protocol value according to the requested book. Personal
hashes are reusable authentication material, not account password verifiers.
Ordinary admin and personal directory responses omit both fields. Blank
credentials in administrative edits preserve stored values only while the
device ID, owner and collection remain unchanged; a move clears omitted
credentials. The editor accepts a precomputed hash for personal books and
a device password for shared books.

`POST /api/ab/peers` accepts `current` (1-based page) and `pageSize` query
parameters. Both default to the first page and 1000 peers when omitted or zero,
and `pageSize` is capped at 1000; `total` is the full filtered count on every
page.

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

## Request protection

The API bounds request bodies (1 MiB default; 6 MiB for the admin PNG upload),
rate-limits requests per source IP, per authenticated account and process-wide
by endpoint class (public, user, admin, sensitive), caps list pages at 10000
rows (the admin UI warns when an export is truncated) and batch ID operations
at 1000 IDs, and trusts no reverse proxy unless `RUSTDESK_API_GIN_TRUST_PROXY`
is set. Audit fields are bounded per field and the audit-file columns are
sized (`text`) to hold those bounds. Audit/login retention is opt-in via
`RUSTDESK_API_AUDIT_RETENTION_DAYS` (0 keeps history forever). These are
protective infrastructure bounds, not commercial quotas. See
[Deployment](../docs/DEPLOYMENT.md#api-request-protection) for every setting,
default and rationale.

Infrastructure and diagnostics administration is deliberately never feature
gated: `/api/admin/server_audit/*`, `/api/admin/metrics` and
`/api/admin/device_token/*` stay available at every activation profile. They
remain role-guarded and rate limited: server-audit reads are
administrator/auditor, metrics is open to all privileged roles, server-audit
deletes stay admin-only, and device tokens are admin/operator.

## Internal policy channel

HBBS asks the API for `peer-policy` (registration continuity), `admission` and
`deploy-policy` decisions over a loopback-only command listener bound to
`127.0.0.1:21120` (`RUSTDESK_API_ADMIN_INTERNAL_PORT`, default `21120`). It is
internal to the same container/host: never publish it, add a Compose port
mapping, or proxy it. The port is deployment-env-only for both processes, with
one representation and no config-file setting: an unset or empty value means
the default, a malformed or out-of-range value stops the API at startup, and
HBBS treats the same value as unavailable and fails closed.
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

The same listener accepts
`admission <guid> <operator-id> <route> <token> <switch-code>`:
the same GUID form, a decimal operator id in `0..4294967295`, a reserved route
(`punch`, `relay`, `local` or `switch`), a session token of 1–256 printable
ASCII non-space characters (or `-` for none) and a switch code of 1–128
standard base64 characters (or `-` for none). The answer is exactly
`{"allow":true,"reason":"<code>"}` or `{"allow":false,"reason":"<code>"}` with
the ACL reason codes, or `ERROR` when the decision is unavailable (database
failure or the 2-second deadline; HBBS fails closed). A presented token must
name an existing unexpired session of exactly the claimed operator; any failure
denies with `session_invalid` and never falls back to anonymous. A claimed
operator without a token and a token without a claimed operator are also
denied. The route is reserved: it does not change the current matrix.
Admission validates the session row (exists, owner, expiry) and the account
status through the ACL service. It does not apply the web-admin MFA-enrollment
policy: the adopted TZ separates the administrative role from remote-access
permission, so a pending administrator enrollment blocks a new admin-console
login, not device admission, and an established session is not terminated.

For an allowed `relay` decision the answer may carry the bounded commercial
context as flat, optional members after the ACL verdict: `class` (`pro` or
`free`), `scope` (opaque counter id, at most 64 characters from
`A-Z a-z 0-9 . _ : -`), `channels` (1..1000000 concurrent outgoing relay pairs)
and `bandwidth_kbps` (1..1000000000 per-pair cap in kbit/s). With the
activation profile off none of them is present and the answer is byte-identical
to the ACL-only form. The members are advisory caps for HBBR, never an
authorization; see [Relay grants](#relay-grants) and
[Deployment](../docs/DEPLOYMENT.md#commercial-relay-context).

The same listener accepts
`deploy-policy <id> <uuid-hex> <pk-hex>`: a peer id of 1–128 characters from
`A-Z a-z 0-9 . _ -`, a UUID of 1–128 lower-case hex characters in whole bytes
(or `-` for none) and a 64-character lower-case hex Ed25519 public key. The
answer is exactly `{"allow":true}` or `{"allow":false}`, or `ERROR` when the
decision is unavailable (database failure or the 2-second deadline; HBBS
fails closed). With `AccessPolicy.RequireDeployment` off the answer is always
allow (Auto mode) and nothing is written. With it on, one unconsumed
unexpired deployment row for the id must match both the UUID and the public
key; a single guarded update consumes it and only that update allows the
registration. A mismatching, missing, expired or already consumed row denies,
and concurrent queries for one row yield exactly one allow. A consumed row
followed by a failed HBBS registration is gone: re-run
`POST /api/devices/deploy` before retrying.

HBBS verifies a presented session token with `RUSTDESK_API_JWT_KEY`. If that
key is empty, no presented token can be verified and every one is refused (fail
closed; the stock server accepted any token when the key was empty). A request
with no token is unaffected and keeps the `MUST_LOGIN` behavior. A JWT that
passes that signature/expiry check is still denied by admission when its API
session row is missing, expired or revoked: admission validates the row, so
logout or 2FA invalidation blocks new punch/relay while an established
remote-control session is not terminated.

## Switch grants

The stock client's switch path registers a short-lived grant with
`POST /api/switch-grant` (public, no bearer token: the request proves itself
with a signature):

```json
{"id":"<device id>","switch_code_verifier":"<standard base64>","timestamp":"<unix seconds>","signature":"<standard base64>"}
```

`id` is the local device id, `switch_code_verifier` is the standard padded
base64 SHA-256 (32 bytes) of `"switch-grant-verifier\0" + switch_code`,
`timestamp` is bounded decimal Unix seconds as a JSON string, and `signature`
is the standard padded base64 Ed25519 signature (64 bytes) over the UTF-8 bytes
`"switch-grant\0" + id + "\0" + verifier + "\0" + timestamp` with the device
key whose public half HBBS registered for `id`. Peer-get answers carry that
public key as `pk`, lower-case hex: it is public material, never a private key.

The answer is exactly `{"accepted":true}`, `{"accepted":false}` (unknown id,
unusable key, bad signature or malformed field), or
`{"accepted":false,"server_time":<now seconds>}` when the timestamp is more
than 300 s from the server clock; the client retries once with the new time.
An accepted verifier is kept in memory for 10 minutes (bounded to 4096
entries, purged on access) together with its registration GUID; nothing is
persisted and neither the signature nor the verifier is logged. Because the
route is public and resolves `id` through a loopback HBBS lookup before it can
verify the signature, it runs under its own bounded per-IP token bucket
(`RUSTDESK_API_APP_SWITCH_GRANT_RATE_PER_MINUTE`, default 60/min): a limited
request answers HTTP 429 with `Retry-After` and never reaches the lookup or the
handler.

Admission can use the grant only through `AccessPolicy.SwitchBypass`: with the
flag off (the default) a presented switch code changes nothing. With it on, a
live verifier may convert a pure permission denial (`no_grant`,
`anonymous_assigned`, `unassigned_login_required`,
`unassigned_admin_required`) into an allow with reason `switch_bypass`; it
never overrides a validity denial (invalid, disabled, unknown or missing
registration, quarantined/gone registration, blocked or unverified assignment,
invalid session, evaluation error). The access admin API edits only the
unassigned mode and the rule/grant rows; `SwitchBypass` stays read-only and no
endpoint changes it (see [Access control administration](#access-control-administration)).

The grant proves possession of a registered device key, not that the switch
code was agreed with the target device: the requester's device identity is not
present in the stock wire, so a per-target binding is not possible without a
protocol change. `SwitchBypass` is therefore a broad exception that stays
disabled pending a future design, and no admin surface can set it. Without the
bypass, a switch connection is an ordinary ACL-checked connection: the
presented switch code changes nothing and the normal access matrix decides.

The verifier store is bounded (4096 entries, 10-minute lifetime, expired
entries purged on every access). Evicting a live verifier can only deny a
bypass that would otherwise apply - a denial-only DoS - and can never create
an allow, so it is not a bypass. The six-token admission line requires
matching HBBS and API versions: an old HBBS with a new API, or the reverse, is
rejected by the grammar and answered with `ERROR`, so a mixed deployment fails
closed.

## Access control administration

The ACL is enforced as committed. The administrative surface only edits its
policy and rules; there is no runtime "report-only" or "enforced" switch, and
the pre-activation report plus the review procedure below is the activation
gate.

**MUST_LOGIN and the unassigned policy.** HBBS applies `MUST_LOGIN` as its
outer anonymous gate before it asks the API for admission: with `MUST_LOGIN=Y`
a connection without a valid token is refused by HBBS and never reaches the
ACL. The ACL unassigned mode is evaluated afterwards and can only be stricter,
never looser: it can deny an anonymous device HBBS would admit, but it cannot
admit one HBBS refused. Startup initialization mirrors `MUST_LOGIN` one-way (a
stored valid mode is never overwritten), and the mirror is what carries
`MUST_LOGIN` into admission for paths that do not re-check it directly. In
steady state the stored mode is that mirror, so the ACL can only narrow the
`MUST_LOGIN` result; a deliberately stored divergent mode is an administrator
override outside steady state, and `POST /policy/reset` is the explicit
reset-to-inheritance path that re-derives the mode from the current value.

**Policy initialization.** After migrations, while the singleton policy row is
absent or its unassigned mode is empty/unknown, the API reads the actual HBBS
`MUST_LOGIN` switch over the loopback command port. `MUST_LOGIN=Y` stores
`logged_in`; `MUST_LOGIN=N` stores `any`, so anonymous access stays allowed
exactly when HBBS allows it (never login-required by default). A stored valid
mode is never overwritten. The first read waits (bounded) for the startup replay
of persisted server commands to finish, because that replay re-applies a saved
`MUST_LOGIN`; reading earlier could mirror a stale value permanently. If HBBS is
unreachable the mode stays uninitialized (unassigned devices are denied,
fail-closed), a fixed message is logged, and the read is retried on the next
projection sync tick (every 10 s while uninitialized).

Endpoints under `/api/admin/access` (all administrator-only):

| Method and path | Behavior |
| --- | --- |
| `GET /policy` | `{unassigned, switch_bypass, require_deployment, configured}`; `configured=false` while the stored mode is empty/unknown |
| `POST /policy` | `{unassigned, require_deployment?}` updates the unassigned mode after validating `any`, `logged_in` or `admin_only`, and the deployment gate when the optional boolean is present; an omitted `require_deployment` keeps its stored value. `switch_bypass` stays read-only (disabled by decision) |
| `POST /policy/reset` | re-derives the unassigned mode from the CURRENT HBBS `MUST_LOGIN` (`Y` -> `logged_in`, `N` -> `any`), audits it like `POST /policy`, and returns the updated policy view; `503` when HBBS is unavailable |
| `GET /user_group_rule/list` | page of directional rules; filters `from_group_id`, `to_group_id` |
| `POST /user_group_rule/create` | `{from_group_id,to_group_id}`; both groups must exist and the pair must be unique; a self pair is the intra-group rule |
| `POST /user_group_rule/delete` | `{id}` |
| `GET /device_group_grant/list` | page of grants; filters `device_group_id`, `grantee_type`, `grantee_id` |
| `POST /device_group_grant/create` | `{device_group_id,grantee_type,grantee_id}`; the device group and the user or group grantee must exist and the triple must be unique |
| `POST /device_group_grant/delete` | `{id}` |
| `GET /report` | pre-activation report; `page`/`page_size` page its unverified list (hard cap 100) |

List and report page sizes are capped at 100, and the echoed `page`/`page_size`
are the effective values (`page=0` is served and echoed as page 1).

Every mutation writes a server-observed audit entry (`access_policy_update`,
`user_group_rule_create`/`_delete`, `device_group_grant_create`/`_delete`) with
the actual operator, the observed result and bounded id context, in the same
transaction as the mutation. A policy update records every changed field's
transition (`unassigned=old->new`, with an empty old mode when the row did not
exist, and `require_deployment=old->new` for a boolean change). A rejected
request (unknown group, duplicate pair/triple) writes nothing.

`require_deployment` gates only **new** registrations: when on, HBBS must
present a matching deployment record for a peer id it is about to register
(see [Device deployment](#device-deployment)). Enabling it does not cancel,
rewrite or re-check existing registrations; they keep working. Turning it off
returns registration to the unconditional path.

Lifecycle cleanup runs in the deletion transaction: deleting a user group
removes its `user_group_rules` in both directions and its grants as the `group`
grantee, deleting a device group removes its `device_group_grants`, and deleting
a user removes the grants where it is the `user` grantee.

**Pre-activation report.** `GET /api/admin/access/report` returns the actual
HBBS `MUST_LOGIN` value, the stored unassigned mode (or the mode
initialization would write when none is stored), and the matched-device counts
`total`, `assigned_verified`, `assigned_unverified`, `group_assigned`,
`unassigned` and `hbbs_disabled` (independent predicates, not a partition).
It also lists, with an explicit total, the assigned-unverified devices
(`row_id`, `id`, `guid`, `user_id`): each carries
`before=pre-ACL: login-derived owner could connect` and
`after=denied until an administrator reviews and verifies the assignment`. An
unverified owner is not a permission: the report never presents it as one, and
the ACL denies it. HBBS unreachable is an error (503), never a zero-filled
report.

**Activation review.** An administrator resolves each assigned-unverified
device through `POST /api/admin/peer/assign` (an explicit `user_id` verifies
the owner) or clears the stale owner, then re-reads the report. Unverified
assignments are intentionally not activated.

## Relay grants

HBBS authorizes a relay attempt and pushes `relay-grant <uuid> <guid>
<subject-id>` to the local HBBR command port, which is the HBBR listener itself
(loopback-gated; that interface already trusts local processes). `HBBR_PORT` is
the single owner of that local port (default 21117): the push always dials
`127.0.0.1:HBBR_PORT`, and the API resolves its relay command/WebSocket port
from the same value (over `admin.relay-server-port`). The advertised relay
entry is only what clients are told: its hostname and port are never used for
local delivery, it is not resolved, and it does not need to be loopback. An
invalid `HBBR_PORT` is never silently defaulted: HBBS refuses the grant (fail
closed, fixed log line), and the API logs it and keeps the configured/default
relay port.

Several HBBR nodes may serve the deployment (the relay list may name several
entries). HBBS then splits each scope's channel cap across the configured
relay list (shares summing to the cap, so the nodes enforce one global ceiling
together); a node whose share is zero refuses new pairs for the scope. The shares follow the
configured list, not reachability, so a relay coming back never raises a
share. A share change applies to new grants only; active pairs are never
killed, so the aggregate can stay above the cap until they end. See
[Deployment](../docs/DEPLOYMENT.md#several-relay-nodes).

When the admission answer carries commercial context, the same line gains four
bounded fields:

```text
relay-grant <uuid> <guid> <subject-id> <class> <scope> <channels> <bandwidth-kbps>
```

`class` is `free` or `pro`, `scope` is `-` or 1-64 characters from
`A-Z a-z 0-9 . _ : -`, `channels` is `-` or 1-1000000 and `bandwidth-kbps` is
`-` or 1-1000000000 (kbit/s, 1 kbit = 1024 bit). The three-field form is the
legacy line and means "no commercial context". Anything between the two forms,
an out-of-bounds value, a Pro claim without a scope or an unscoped context with
a channel cap is rejected with `ERROR`. HBBR enforces the per-scope concurrent
pair cap at pairing and applies `min(SINGLE_BANDWIDTH, bandwidth-kbps)` to the
pair; with no context it behaves exactly as before. A repeated push never
replaces the commercial context of an existing grant.

Grants are create-once and consume-once. A repeated push for the same uuid and
target is a no-op that does not extend the TTL; a push for the same uuid with a
different target is refused and logged, leaving the original grant. HBBR pairs
two relay legs only when both carry the same granted uuid, consumes the grant
on pairing, and denies a second pair with the same uuid. A first leg that
arrives before its grant is pushed waits up to 5 seconds for it, holding
bounded handshake and session permits and relaying no traffic before
authorization; without a grant it closes after that wait. Sustained
unauthenticated first legs can therefore occupy those permits for up to 5
seconds each and throttle legitimate relays within the existing connection
caps: the wait is deliberate and bounded. A grant expires after 30 seconds, and
a first leg is parked for at most the grant's remaining lifetime, so a parked
leg cannot outlive its grant.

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
dedup key `<guid>:<conn_id>:<nonce>` (the connection id is always part of the
key, `0` included, so a nonce that itself contains `:` cannot collide with a
different connection), so a retry
inserts once and is an idempotent success. Without a nonce there is no dedup key
and a retry can insert another row.

`close` and update events match only open rows (`close_time = 0`) with the same
registration GUID and `conn_id`, comparing the payload UUID by decoded bytes so
a different client representation of the same UUID still matches. When the
payload carries a session id, open rows carrying that exact session id are
candidates first; when none does, open rows with an empty stored session id are
candidates, because the stock client posts `new` before login is parsed (with
`session_id` 0). Rows carrying a different non-empty session id are never
matched, and an exact session row takes precedence over an empty-session row.
Without a session id every open row with the same UUID is a candidate. Exactly
one candidate is required: no candidate is 404; an ambiguous candidate set
(including several empty-session rows) is a logged no-op answered with 409. A
guarded update that loses to a concurrent close or different session claim is
also 404, never a confirmed success. A closed row whose `conn_id` was reused is
never rewritten. Rows with a NULL GUID (created before schema 290) are never
matched, so no GUID is attributed retroactively.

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
`GET /api/admin/server_audit/list` is available to administrators and the
read-only auditor role; the `delete`/`batchDelete` routes are administrator-only.
There is no personal list. Deleting rows is the only
retention mechanism, and it is not an immutability guarantee: an administrator
can delete audit rows, including the rows of their own actions, and the
deletion itself is not audited. Treat the table as tamper-evident only where
the database itself enforces that, not by policy of this API.


## Device API tokens

Device management endpoints use a device API token: a credential separate from
a user session (`api-token`/JWT). Administration is under
`/api/admin/device_token` and is available to administrators and operators:

| Method and path | Behavior |
| --- | --- |
| `GET /list` | page of token metadata (`name`, canonical `scopes`, creator, expiry, revocation and last use); never the secret or hash |
| `POST /create` | `{name, scopes, expires_at?}`; returns the row plus the plaintext `secret` exactly once |
| `POST /revoke` | `{id}`; marks the token revoked (an already revoked token is an idempotent success) and removes its unconsumed deployment rows in the same transaction |

A secret is `dfd_` followed by 32 random bytes in unpadded base64url. Only its
SHA-256 hex hash is stored: the plaintext is returned once and is never
persisted, logged or listed. Scopes are canonical comma-separated sorted
values: `devices:read` and `devices:write`. The device-token middleware accepts
exactly `Authorization: Bearer <secret>`; it never accepts a user session
token, and the user-session middlewares never accept a device token. Unknown,
revoked or expired tokens are rejected, and a token without the required scope
is denied. `last_used_at` is refreshed at most once per five minutes. Create
and revoke write `device_token_create` / `device_token_revoke` server-observed
audit entries; the secret and hash are never part of an audit row.

### Device deployment

`POST /api/devices/deploy` (device token with `devices:write`) is the stock
client's deployment handshake, sent before registration:

```json
{"id":"<device id>","uuid":"<uuid>","pk":"<base64 public key>"}
```

`id` must be a peer id (1–128 characters from `A-Z a-z 0-9 . _ -`), `uuid` is
normalized from its bounded hex or base64 form to canonical lower-case hex, and
`pk` must be standard base64 of exactly 32 bytes (stored as lower-case hex). The
answer is exactly `{"result":"<CODE>"}`:

| Code | Meaning |
| --- | --- |
| `OK` | The identity is deployed: HBBS already has a matching registration, or the deployment row now carries this tuple. |
| `NOT_ENABLED` | `require_deployment` is off; no deployment row is needed or written. |
| `INVALID_INPUT` | The id, UUID or public key is malformed; nothing is written. |
| `ID_TAKEN` | The id is bound to another identity: an HBBS registration with a different UUID or key, or a different unconsumed deployment. |
| `SERVER_ERROR` | The answer could not be decided: an HBBS transport failure or a database failure. |

When HBBS answers `RegisterPkResponse::NOT_DEPLOYED`, the client deploys and
retries registration. Deployment never creates or changes an HBBS
registration; it only records the pending identity. One row per peer id is
kept: the same tuple is idempotent, a different unconsumed tuple is
`ID_TAKEN`, and a consumed or expired row is replaced with a fresh 24-hour
expiry. A consumed record followed by a failed HBBS registration is gone, so
the client re-runs deploy before retrying. Each answer writes a
`device_deploy` server-observed audit entry with the token id and the result
code; a successful deploy-policy consumption writes a
`device_deploy_consume` entry in the same transaction, naming the peer id and
the announcing token id. The UUID, public key and token secret are never part
of an audit row.

Known limits of the P1 deployment check:

- **Consume-once depends on HBBS asking only for a genuinely new
  registration.** deploy-policy must be consulted only when HBBS is about to
  register a peer id it does not already have; a re-registration of an existing
  identity must not consume a record. The Rust integration pins this.
- **A failed registration after a consume needs a new deploy.** Once
  deploy-policy has consumed a record and the following HBBS registration
  fails, the record is gone: re-run `POST /api/devices/deploy` before retrying.
- **Old clients cannot deploy.** A client that cannot call deploy is denied
  while `require_deployment` is on and keeps retrying registration; an
  administrator must turn the mode off or use a supported client.
- **Bearer trust, not key possession.** A `devices:write` token is bearer
  authority: deploy proves that such a token announced this UUID/public-key
  tuple, not that the client owns the private key. The later `RegisterPk`
  presents the same public key without proof of possession either, so a token
  holder can announce any key pair it generated.
- **No per-token rate limit.** Device API requests are not rate-limited per
  token: every deploy request can create or replace one `device_deployments`
  row and writes one `server_audits` row, so a token holder can grow both
  tables. Revocation is the containment for a leaked token; it also removes
  the token's unconsumed deployments.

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
answer and `pk` (exactly 64 lower-case hex characters, one 32-byte Ed25519
key) in every `peer-get` answer. HBBS caps the field at the same 32 bytes, so
one stored oversized key cannot exceed the command response limit. An older
HBBS that does not send them makes the projection sync fail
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

`POST /api/admin/peer/assign` (administrator or operator) sets or clears one matched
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

`POST /api/admin/peer/import` (administrator or operator) applies at most 1000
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
require one of the privileged console roles (`admin`, `operator` or
`auditor`).

- `total_peers`, `online_peers`, `offline_peers`, `unknown_peers`: the catalog
  scope above at one snapshot instant, using the presence contract. They equal
  the corresponding admin peer list filter totals, and `total_peers` is their
  sum.
- `active_connections` in health: HBBR usage entries, not all remote sessions.
  Direct P2P connections do not traverse HBBR.

The shared server public key does not identify a user or organization.

## Account 2FA

Password and OIDC login enforce the same account factor for all clients.

| Flow | Contract |
| --- | --- |
| Admin login | `mfa_required` and short-lived `challenge` instead of a token; complete via `POST /api/admin/login/2fa`. |
| Native login | RustDesk `email_check` / `tfa_check`, then `email_code` with `tfaCode` and opaque `secret`. Challenge includes an empty `access_token` for the Rust decoder. |
| Required admin enrollment | With `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true`, independent password/OIDC login in the admin panel returns `mfa_required`, enrollment-only `challenge` and `enrollment` (QR, manual secret, encrypted proof). Submit `challenge`, `proof` and six-digit `code` to the same endpoint. Only recovery codes are returned; sign in again for a token. |

Unenrolled administrators under mandatory policy cannot use password-only API
sessions or delegated SSO; native login directs them to admin-panel enrollment.
The policy covers the `admin` role only: operator and auditor accounts are not
subject to it, and extending it is a separate product decision. Status returns
`required`, disabling required MFA is rejected, and local reset requires fresh
enrollment.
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

All routes are under `/api`. Swagger annotations use `/admin/...` paths; the
generated OpenAPI document adds `/api` through its `servers` entry. Responses use the
`response.Response` envelope. For unknown records or keys the controllers keep a legacy
HTTP 200 error envelope.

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

## Secrets and schema

New nonempty GitHub, OAuth, address-book and share credentials and secret-bearing
custom-builder writes require `SECRET_ENCRYPTION_KEY`. Before serving requests, the API migrates legacy
credentials once and authenticates existing MFA and product-setting ciphertext;
completion is recorded in the same transaction so later starts skip the scan. Local
recovery commands do not run this migration. Canonical
non-secret custom JSON remains plaintext; legacy JSON that cannot be proven non-secret
is encrypted without rewriting its content. Runtime secret reads reject plaintext.
The safe configuration view does not return secrets. See [Deployment](../docs/DEPLOYMENT.md).

Schema 309 replaces `users.is_admin` with `users.role` (`admin`, `operator`, `auditor` or `self-service`). Existing admins keep `admin`, every other account becomes `self-service`, and the legacy column is dropped; see [Roles and console access](#roles-and-console-access). The 308 migration below is not rerun by it.

Schema 308 makes an address-book peer row unique per `(user_id, collection_id, peer id)` with the `idx_address_books_user_id_collection_id_id` unique index; before the index is created, existing duplicates are collapsed to the highest `row_id` of each group. `POST /api/ab/peer/add` upserts that row instead of appending a shadow copy. The 305 migration below is not rerun by it.

Schema 305 adds `device_deployments` (one pending identity deployment per peer id: UUID and public key as hex, the requesting token id, a bounded expiry and a consumption instant) and `access_policies.require_deployment` (false by default; it gates only new registrations and enabling it does not cancel existing ones). The 304 migration below is not rerun by it.

Schema 304 adds the `device_api_tokens` table for the separate device API credential (`devices:read`/`devices:write` scopes; only the SHA-256 hash of a `dfd_` secret is stored, never the secret); it is a table addition only with no data transform. The 303 migration below is not rerun by it.

Schema 303 adds `peers.note`, the administrator-owned free-form device note; it is a column addition only with no data transform, and the 295 projection below is not rerun by it.

Schema 302 adds `access_policies.switch_bypass` (false by default; the admin API keeps it read-only); the 301 migration below is not rerun by it.

Schema 301 adds the access-policy tables `access_policies` (singleton row id 1; `unassigned` is `any`, `logged_in` or `admin_only`), `user_group_rules` (directional `from_group_id` -> `to_group_id` grant, unique per pair; the row's existence grants and there is no allow/deny flag) and `device_group_grants` (a `user` or `group` grantee of one device group, unique per group/type/id). It is a table addition only with no data transform, and it does not create the singleton row: an absent or empty `unassigned` value means uninitialized and fails closed (unassigned devices are denied) until a later package initializes it from the actual MUST_LOGIN value. Deleting a user group, device group or user does not cascade to its rules or grants; grant cleanup is owned by the later grant-management package. The 300 and 299 migrations below are not rerun by it.

Schema 299 adds the HBBS registration status projection `peers.hbbs_status` (NULL unknown, 0 enabled, 1 disabled) and `peers.hbbs_status_at` (the unix second it was confirmed), plus the derived HBBS presence fields and the presence snapshot singleton table; it is an addition only with no data transform, and old rows stay unknown until the next projection sync. The 298 migration below is not rerun by it.

Schema 298 adds the `server_audits` table for server-observed audit; it is a new table only with no data transform (see [Server-observed audit](#server-observed-audit)). The 297, 296 and 295 migrations below are not rerun by it.

Schema 297 adds audit correlation and deduplication columns to `audit_conns` and `audit_files` (`registration_guid`, `source`, `nonce`, `conn_audit_ref`, `conn_id` on `audit_files`, and a unique `dedup_key`); it is a column addition only with no data transform, old rows keep a NULL `registration_guid` and are never rewritten or backfilled. The `source` column default labels those legacy rows as client reports, which is truthful because these tables were written only by the client audit endpoints. The 296 and 295 migrations below are not rerun by it.

Schema 296 adds `peers.last_sysinfo_at`, the unix seconds of the last accepted `/api/sysinfo` inventory report; it is a column addition only with no data transform, and the 295 projection below is not rerun by it.

Schema 295 derives the peer GUID projection from HBBS registrations and records each row's match/assignment state. It runs once: the schema migration records a pending marker in `data_migrations` whenever an install crosses 295, without contacting HBBS (so `config-init`/`prepare-native` succeeds before HBBS starts). The API startup gate then waits for HBBS with a bounded timeout, applies the projection when peer rows exist, and records completion in the same transaction before serving; an empty peer table completes trivially. A projection that cannot complete stops API startup and keeps the pending marker, so the next start retries it; an install that crossed 295 under the old versioned preflight is never rerun (its completion is recorded without contacting HBBS), while a pending projection left by a failed startup gate is retried on the next start. It never automatically merges or deletes ambiguous rows. HBBS paging is not a snapshot: the reported total is compared across pages and a change aborts the migration retryably, but a concurrent delete+insert with an unchanged total can still shift a window; affected rows are only quarantined, never falsely matched. `assignment_state` is 0 = none (no assigned user), 1 = unverified legacy assignment (not a permission), 2 = verified (only an explicit authoritative action sets it). Unverified assignments are not permissions: ACL must also require a matched registration (`guid` non-NULL, `match_state` matched) before considering any assignment state, so a quarantined row is denied regardless. The admin peer list accepts `match_state` and `assignment_state` filters for reviewing affected rows; the pre-ACL activation review is a later gated stage. After startup the projection is synchronized from HBBS every 10 seconds, so the
Migration 292 adds the derived HBBS presence fields `peers.hbbs_online` and
`peers.last_hbbs_seen` plus the singleton `presence_snapshots` table
(`synced_at`); it is an addition only with no data transform, and old rows stay
unknown until the next projection sync. Migration
291 adds the `server_audits` table for server-observed audit; it is a new table
only with no data transform (see [Server-observed audit](#server-observed-audit)).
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

OAuth provider list and detail responses contain only metadata and remain
available when a stored client secret cannot be decrypted. An empty secret
on update preserves the existing credential only if it can be read; an
explicit new secret can replace a damaged credential using the installation
key. Removing a provider does not require decrypting its secret, but still
requires a successful check that no accounts are linked to it.

Schema 294 adds the explicit web-share credential format (legacy hash by default).

Schema 293 widens the address-book password/hash and share-record password
columns for authenticated encryption using the existing installation key. The
separate one-time data migration preserves opaque protocol values exactly and
records completion atomically. Startup samples one value per populated protocol credential column and, when
configured, existing encrypted installation credentials for key authentication;
runtime protocol handoffs authenticate each returned value. Tokens, expiry durations and identities are unchanged.

Schema 292 removes the unused `github_build_configs.workflow_filename` column.
The migration is idempotent and does not rewrite build history. The historical
`github_build_configs.branch` column stores the approved workflow-tag selector;
retired branch values are not accepted as production selectors, while recorded
build selectors and SHAs remain available for history. The retired `app.api-base`
YAML setting is ignored; branding asset URLs use the public API origin.

The canonical schema version and migration logic are in [cmd/apimain.go](cmd/apimain.go).
Schema 291 adds the durable completion marker for the one-time credential migration.
Resolve duplicate preset owner/name rows and OAuth identities before migration;
stored branding fields must pass validation. SQLite migration tests exist;
equivalent MySQL/PostgreSQL migration and read/write coverage is not established.

The unauthenticated `/api/sysinfo` and `/api/heartbeat` bodies are limited to
64 KiB. `/api/sysinfo` inventory is rejected, never truncated, when `hostname`,
`username` or `os` exceeds 255 bytes, `cpu` or `memory` 128, or `version` 64, or
when a value contains a NUL/control character. `alias` (the administrative
display name) and `note` (administrator-owned metadata) are not client
inventory: sysinfo, heartbeat and audit correlation never write them. `note` is
written only by the administrator peer update (`POST /api/admin/peer/update`);
CSV import has no note field. Spoofing residual: anyone who knows a device's
`id` and `uuid` can send sysinfo or heartbeat for it and overwrite its inventory
and presence diagnostics (`hostname`, `cpu`, `memory`, `os`, `username`,
`version`, `last_sysinfo_at`, `last_online_time`, `last_online_ip`). Identity,
owner, alias and note are never written by these endpoints: identity comes from
the HBBS registration, owner from assignment, and alias/note are
administrator-owned.

Heartbeat is a memory-first diagnostic. `POST /api/heartbeat` validates the
claimed id/UUID shape and records `(id, normalized UUID, client IP, server
time)` in a bounded in-process plane (16 shards, 32768 entries); the request
path performs no HBBS lookup and no database I/O, and it always answers the
stock empty `200 {}` (the shared 64 KiB body limit aside). The plane is
authoritative for the live value: the admin device list, device detail and the
personal device list overlay `last_online_time` and `last_online_ip` from the
plane by device id, and only when the plane entry's normalized UUID equals the
row's normalized UUID and its time is newer. A UUID mismatch, an older
observation, an evicted entry or an API restart keeps the persisted row as
history, and the plane is per API process: with
several replicas a request sees only the heartbeats that reached that replica.
Opening one device detail lazily persists
that single overlaid row with guards on row id, stored UUID, GUID and a
monotonic 60-second window; the list path never writes. A heartbeat never
inserts a row and never writes identity, owner, group, alias, note,
match/assignment state, HBBS status or presence. `PeerPresenceAt` and
authorization never read these diagnostics.

Two limits follow from that model. Sorting, filtering (including `time_ago`
and the IP filter) and paging run in SQL against the persisted values, so a
device whose live value has not been persisted is ordered or filtered by its
history until an administrator opens its detail. And the plane is bounded: at
100k-1M devices only the most recent 32768 observations are live, while older
rows show their last persisted history. There is no per-IP heartbeat budget:
the bounded plane bounds memory, while network-level flooding remains an
edge/reverse-proxy concern.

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
