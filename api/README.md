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
| `/api/admin/*` | Admin UI REST API; public login/config/capability routes, personal/self-service routes, privileged console routes, and flag-gated organization routes |
| `/api/admin/organization/*` | Global organization administration (6 flag-gated routes: list, create, detail, update, disable, delete; global administrator only, requires `RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=true`) |
| `/api/admin/org/*` | Organization portal (25 flag-gated routes): portal roles (`org_admin`, `org_operator`, `org_auditor`) for their own organization or global administrator selected `org_id`; per-route permission checks; reads, user management, devices/device groups and read-only audit history |
| `/api/*` | PC client API (login, address book, peers) |
| `/swagger/*`, `/admin/swagger/*` | Client and admin Swagger docs when the effective `app.show-swagger` setting is 1 (on by default) |
| `/webclient/` | Web client when `RUSTDESK_API_APP_WEB_CLIENT=1` (on by default); redirects to `/webclient/ui/` |
| `/ws/id`, `/ws/relay` | Same-origin gateway to local HBBS/HBBR; see [gateway configuration](../docs/DEPLOYMENT.md#websocket-gateway) |

### Timestamps

Timestamps serialized from the API models (`created_at` and `updated_at`) use
strict RFC3339 UTC with a `Z` suffix, for example `2026-12-23T10:15:30Z`.
Unix-second fields (such as `expires_at`, `close_time`, `created_at_unix` and
token expiry values) remain numbers. Storage and query conventions are UTC on
every database engine, and the checked-in OpenAPI documents declare the
contract as `type: string, format: date-time`. The backend's UTC storage is the
single source of truth for stored time; see
[Database support](../docs/DATABASE-SUPPORT.md#time-zones) for the storage
rules and for the legacy timestamp procedure that normalizes rows written
before the UTC standardization.

### Software update API

Only an administrator-approved release is advertised. An approval is
revalidated on every public request against its build row and committed
publication marker, so revoking it makes the version answer 404 on the very
next request. There is no cache that can outlive a revoke, and every response
sets `Cache-Control: no-store`.

The update channel is an **opaque capability key**, not an operator-visible
name: 16-64 characters of `[A-Za-z0-9_-]`, generated by the server (32 random
characters) when `POST /api/admin/custom_build/release/approve` is called with
an empty `channel`. Keys are canonicalized to lowercase and compared
case-insensitively, which also matches MySQL's default collation. A supplied
key is accepted only as an existing channel or a valid token the administrator
chose deliberately. The approval and list responses return the key and its
relative `update_url`; the key is shown only to administrators and should be
treated like a password.

| Route | Contract |
| --- | --- |
| `POST /api/software/version/latest?channel=<key>&platform=<platform>` | Update probe. The body is ignored. Answers `{"url": "<absolute tag URL>"}`, or `{"url": ""}` when nothing is active. The absolute origin is `public-api-server`, then `api-server`, then the validated request host. |
| `GET /api/software/releases/latest?channel=<key>&platform=<platform>` | Permanent update URL. 302 with a relative `Location` to `/api/software/releases/tag/<version>?channel=...&platform=...` so the last path segment is the version; 404 when nothing is active. |
| `GET /api/software/releases/tag/<version>?channel=<key>&platform=<platform>` | Release description built from the approved snapshot. JSON by default: `tag_name`, `name`, `published_at`, and `assets` with `name`, `size`, `sha256`, `browser_download_url`, `private`. `Accept: text/html` renders a minimal link page instead. A malformed version answers 400; a version not active for the channel answers 404; an artifact-store outage answers 503. `custom_.txt` is listed as a derived public asset (`private: true`) with the transformed size/SHA-256 and a download URL; every other private entry keeps no digest and no download URL. `browser_download_url` is relative to the API origin (the update probe's `url` is the absolute form). |
| `GET /api/software/download/<channel>/<platform>/<name>` | Downloads one approved asset. The local backend streams the exact stored bytes (Range and HEAD supported, attachment disposition, allowlisted content type); the S3 backend answers 302 to a short-lived signed URL. `custom_.txt` is the derived exception: both backends serve its public-transformed settings content instead of the raw private bytes. Unknown names, other private entries and traversing names answer 404; a store outage answers 503. Carries the sensitive rate class on top of the public class. |

The update URL is permanent while the approval is active; the asset links it
describes are not. On S3 a download redirects to a presigned URL bounded by
`storage.signed-url-ttl` (default one hour), so clients must resolve it again
rather than cache it. The raw private artifact and its raw digest, size and URL
are never exposed; only the transformed public settings file (`custom_.txt`) is
served, and other private entries remain unavailable. How the native client
applies or merges the delivered settings is the client fork's contract and is
not proven in this repository.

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
for global account and policy administration and every global account mutation,
`admin` or `operator` for peer and device-resource management and the
group/user picker, all three privileged roles for the read-only account
directory, login-history reads and the dashboard and metrics, and `admin` or
`auditor` for the remaining audit and share-record reads. The account directory
read is available to every privileged role while every global account mutation
stays admin-only; the organization-scoped portal routes below have their own
guards. Native `/api` routes and the personal `/my/*` routes are unchanged. The
admin UI menu is projected from the same role model the API guards
(`route_names` in the login payload), not a literal copy of its route list:
some API-only surfaces have no page (server audit, for example), and the account
directory read backs shared components rather than a page of its own. With
organizations enabled, valid organization roles are `org_admin`, `org_operator`,
`org_auditor` and `org_member` (stored in `users.org_role`). All four are
ordinary self-service accounts with the normal personal/native capabilities;
organization roles grant portal permissions only (see
[Organization portal](#organization-portal)). A persisted `org_admin` of its
own enabled organization also gets read-only access to that organization's
login history, connection/file audit and server audit lists (organization > 0
rows only) through the organization portal `/api/admin/org/*` routes below,
plus the legacy own-organization reads and peer/device-group/device-token
mutations described here; log deletion and ACL administration remain
global-staff administrator actions. The portal also exposes own-organization
user detail, a read-only user group directory, peer
list/detail/status/assign/delete and device-group
list/detail/create/update/delete; injected `org_id` query values are ignored for
organization principals. The legacy peer routes (`GET /api/admin/peer/list`,
`GET /api/admin/peer/detail/{id}`,
`POST /api/admin/peer/update|assign|status|delete|batchDelete`), device groups
(`/api/admin/device_group/*`) and device API tokens
(`/api/admin/device_token/*`) keep their stage-4 dual-role behavior for
`org_admin` and global staff only; the new delegated roles (`org_operator`,
`org_auditor`) are portal-only and receive `403`, while `peer/create` and
`peer/import` remain global-staff-only. User groups (`/api/admin/group/*`)
remain on the existing administrator-only global-staff guard: every
organization principal (including `org_admin`) is denied, and no mutation
routes are exposed under `/api/admin/org/group/*`; the portal's
`GET /api/admin/org/group/list` is a read-only own-organization directory only.
Admin address books/collections/rules, tags, share records, user tokens, access
policy, global user administration, license mutations, backup and device-token
UI surface are not opened in the organization portal; the share-picker
organization directory remains `org_admin`-only. Global staff must supply
the validated `org_id` query parameter when creating a user group, device group
or device API token (missing, malformed, unknown or disabled selections return
the bounded `101` Params error). With organizations enabled, a created user
group stores that validated `organization_id` transactionally and no
organization-0 user group is created; user-group update writes only the form's
`name` and `type` fields, never `organization_id`, and update/delete of a
missing or out-of-scope target returns the not-found envelope without mutating
the target. Global administrators and operators keep the legacy `GlobalScope`
for device groups and device tokens, and global administrators keep it for user
groups. `org_member` and accounts lacking the route permission are denied on
these admin routes, and flag-off keeps the original guard and organization-0
user-group behavior.

Upgrading from the single `is_admin` flag (schema 309) keeps former admins as
`admin` and makes every other account `self-service`; the legacy column is
dropped, so role is the only stored source. The native client's `is_admin`
field remains in the current-user payload as a read-only compatibility
projection of `role = 'admin'`; it is never written back.

## Organization portal

The organization portal lives on the schema-313 `organizations` root table,
`users.organization_id` and `users.org_role`; schema 314 adds the organization
data-plane columns, indexes, canonical identity keys and startup attribution
described under [Secrets and schema](#secrets-and-schema). It is controlled by
`app.organizations-enabled` (`RUSTDESK_API_APP_ORGANIZATIONS_ENABLED`, default
`false`). With the flag off, none of the organization routes below are
registered, existing routes and single-tenant behavior are unchanged, and
authenticated requests, including device-token routes observed by route class,
record only throttled, bounded shadow counters: route class, bounded scope kind
(`global`, `org`, `none` for non-user device-token credentials, or `invalid`),
rows that would be filtered, routes without scope and unexpected divergences.
Shadow logs use fixed route templates and never contain usernames, organization
names, email, tokens, IPs, request bodies, query strings or raw URLs; the
default single-tenant baseline has zero unexpected divergences.

With the flag on, the 25 `/api/admin/org/*` routes and the 6 global
`/api/admin/organization/*` routes are additive and existing routes keep their
guards.

### Role and permission contract

Organization roles are stored in `users.org_role`; the single mapping is
`api/model/organization_permissions.go`. Unknown or empty roles hold no
permissions and fail closed.

| Role | Implemented portal permissions |
| --- | --- |
| `org_admin` | All 15: `org.read`, `org.license.read`, `org.users.read`, `org.users.create`, `org.users.update`, `org.users.delete`, `org.users.password_reset`, `org.roles.assign`, `org.devices.read`, `org.devices.update`, `org.devices.assign`, `org.devices.delete`, `org.groups.read`, `org.groups.manage`, `org.audit.read` |
| `org_operator` | `org.read`, `org.license.read`, `org.users.read`, `org.devices.read`, `org.devices.update`, `org.devices.assign`, `org.devices.delete`, `org.groups.read`, `org.groups.manage` |
| `org_auditor` | `org.read`, `org.license.read`, `org.users.read`, `org.devices.read`, `org.groups.read`, `org.audit.read` |
| `org_member` | None; personal surface only; denied all `/api/admin/org/*` routes |

Reserved names (`org.address_book.manage`, `org.settings.manage`) are not
implemented and appear in no role or payload.

Every `/api/admin/org/*` route maps to exactly one permission:

| Route(s) under `/api/admin/org/` | Required permission |
| --- | --- |
| `GET current`, `GET dashboard` | `org.read` |
| `GET license` | `org.license.read` |
| `GET users`, `GET users/detail/{id}` | `org.users.read` |
| `POST users/create` | `org.users.create` |
| `POST users/update`, `POST users/status` | `org.users.update` |
| `POST users/delete` | `org.users.delete` |
| `POST users/changePwd` | `org.users.password_reset` |
| `GET peer/list`, `GET peer/detail/{id}` | `org.devices.read` |
| `POST peer/status` | `org.devices.update` |
| `POST peer/assign` | `org.devices.assign` |
| `POST peer/delete` | `org.devices.delete` |
| `GET group/list`, `GET device_group/list`, `GET device_group/detail/{id}` | `org.groups.read` |
| `POST device_group/create`, `POST device_group/update`, `POST device_group/delete` | `org.groups.manage` |
| `GET login_log/list`, `GET audit_conn/list`, `GET audit_file/list`, `GET server_audit/list` | `org.audit.read` |

**Guard model.** `OrgGuard` runs first on every `/api/admin/org/*` request: it
resolves the persisted principal and organization context (global administrator
with a validated enabled `org_id`, or a self-service account with a valid
organization role and at least one permission for its own enabled
organization). Missing/invalid/disabled selections, `org_member`, unknown
roles, disabled accounts/organizations and anonymous requests return HTTP 200
envelope `403 NoAccess`. `RequireOrgPermission` then checks the
mapped permission (global administrators hold every permission implicitly) and
returns the same `403 NoAccess`. After the permission check, expired-license and
feature gates run in the documented order. Write paths revalidate the actor's persisted
role and permission inside the existing locked transaction
(`ErrOrgPermissionDenied` maps to `403 NoAccess`, with no mutation and no audit
row): user mutations under the organization UPDATE lock, and device-group
create/update/delete plus peer assignment under their existing organization
locks. The shared controllers map this denial for both portal and legacy
routes: `/api/admin/org/device_group/{create,update,delete}` and
`/api/admin/device_group/{create,update,delete}`; `/api/admin/org/peer/assign`
and `/api/admin/peer/assign`. Peer status/delete do not add a new lock: their
permission is enforced from the persisted role at request start through
`OrgGuard` + `RequireOrgPermission`, preserving the stage-4 HBBS lifecycle
fencing.

**Role assignment and target privilege.** A newly created organization user
defaults to `org_member`; explicitly requesting any other role, or changing an
existing user's `org_role`, requires `org.roles.assign` (held only by
`org_admin`; global administrator implicit) and the new role must be in
`AssignableOrgRoles(actor)` (the actor holds every permission of the target
role). Updating, changing status of, deleting or resetting the password of
another organization account also requires the actor's permission set to cover
the target role's permissions; otherwise the request returns `403 NoAccess`
with no mutation or audit row. Self role/status/delete changes and
last-active-`org_admin` protections are unchanged; role changes revoke the
target's tokens in the same transaction.

### Route contract

| Route | Access and behavior |
| --- | --- |
| `GET /api/admin/organization/list` | Global administrator only; paginated organizations without secrets |
| `POST /api/admin/organization/create` | Global administrator only; trims name (1–128 characters), validates `seat_limit >= 0`, creates organization plus default/share groups transactionally and writes a server-observed audit entry |
| `GET /api/admin/organization/detail/{id}` | Global administrator only; absent and invalid ids use the same not-found response |
| `POST /api/admin/organization/update` | Global administrator only; optional `name`, `seat_limit` and `status` (`0` disabled with the same revocation as `/disable`, `1` enabled/re-enabled); audited |
| `POST /api/admin/organization/disable` | Global administrator only; in one audited transaction disables the organization, deletes non-global member sessions/tokens and MFA challenges, revokes active device API tokens and deletes unconsumed device deployments (consumed deployments stay); re-enabling restores none of the revoked credentials or deployments |
| `POST /api/admin/organization/delete` | Global administrator only; permanently deletes one disabled, unused, non-default organization (`{"id": <uint>}`); see [Organization deletion](#organization-deletion) for preconditions, cleanup, audit and history retention |
| `GET /api/admin/org/current` | Read-only selected/own organization metadata |
| `GET /api/admin/org/license` | Read-only license projection: state, expiry, complete known granted and denied license features, quotas and only this organization's usage/seats; device quotas count peers owned by the organization (`peers.organization_id`) with the same managed/assignment predicates as global usage; excludes artifact, hash, scope, license id, public keys and other organizations' usage |
| `GET /api/admin/org/users` | Read-only paginated organization members; excludes global staff accounts and organization 0; not gated by the `multi_user` feature |
| `GET /api/admin/org/users/detail/{id}` | Read-only one organization member; global staff, organization 0, foreign-organization, missing and invalid ids return the indistinguishable not-found result |
| `GET /api/admin/org/group/list` | Read-only directory of user groups belonging to the selected organization only; excludes foreign-organization and organization-0 groups; requires the `device_groups` feature like `/api/admin/group/*`; no user-group mutations are exposed under `/api/admin/org/group/*` |
| `GET /api/admin/org/dashboard` | Organization-only counters: users/statuses, groups, device groups and catalog devices owned by the organization (`peers.organization_id`) |
| `GET /api/admin/org/peer/list` | Read-only paginated organization devices with the shared presence overlay, snapshot time and presence window |
| `GET /api/admin/org/peer/detail/{id}` | Read-only one organization device row with presence; foreign, organization-0, missing and invalid ids use the same not-found result |
| `POST /api/admin/org/peer/status` | Enable/disable one matched organization device through HBBS with read-back and `peer_status` audit; foreign and missing rows are rejected before HBBS |
| `POST /api/admin/org/peer/assign` | Assign/clear owner and/or device group on one organization device; target user must be an enabled self-service member and device group must belong to the same organization; `peer_assign` audit |
| `POST /api/admin/org/peer/delete` | Delete one organization device registration through HBBS and reconcile the projection row as history; failure audit is organization 0, success `peer_delete` audit belongs to the peer organization |
| `GET /api/admin/org/device_group/list` | Read-only paginated organization device groups; requires `device_groups` |
| `GET /api/admin/org/device_group/detail/{id}` | Read-only one organization device group; foreign/missing ids return the not-found result; requires `device_groups` |
| `POST /api/admin/org/device_group/create` | Creates a device group in the organization selected by scope (injected org fields ignored); rejects enforced expired licenses before the `device_groups` feature check |
| `POST /api/admin/org/device_group/update` | Renames one organization device group; organization ownership is fenced; requires `device_groups` |
| `POST /api/admin/org/device_group/delete` | Deletes one organization device group, clears scoped peers' `group_id`, removes its grants and audits `device_group_delete`; requires `device_groups` |
| `GET /api/admin/org/login_log/list` | Read-only paginated organization login history (`organization_id > 0` only, soft-deleted rows hidden); not feature-gated |
| `GET /api/admin/org/audit_conn/list` | Read-only paginated organization connection audit history (`organization_id > 0` only) with `created_at_unix`; requires `audit` |
| `GET /api/admin/org/audit_file/list` | Read-only paginated organization file audit history (`organization_id > 0` only); requires `audit` |
| `GET /api/admin/org/server_audit/list` | Read-only paginated organization server-observed audit history (`organization_id > 0` only); not feature-gated; no delete or export under `/org/` |
| `POST /api/admin/org/users/create` | Portal actor with `org.users.create` for its own organization or global administrator validated `org_id`; creates a self-service member with a valid org role (default `org_member`; non-default role requires `org.roles.assign` and an assignable role), an organization-owned group or the organization default group, optional bcrypt password, optional status `1`/`2`; requires `multi_user` unless the activation profile is `off`, rejects enforced expired licenses, enforces seat and global user quotas, audited |
| `POST /api/admin/org/users/update` | Optional `username`, `email`, `nickname`, `remark`, `group_id` and `org_role` pointers; status, global role and `organization_id` are not writable; self organization-role changes and last-active-`org_admin` demotion are refused; organization-role changes revoke target tokens in the same transaction; audited |
| `POST /api/admin/org/users/status` | Sets status `1` enabled or `2` disabled/blocked; self status changes and disabling the last active `org_admin` are refused; disabling revokes all target sessions/tokens in the same transaction; audited |
| `POST /api/admin/org/users/delete` | Default disables the member and revokes target sessions/tokens while keeping the row and owned data; `permanent: true` refuses verified device assignments, rechecks under locking, otherwise deletes tokens, MFA challenges, third-party bindings, address books, collections, collection rules, user grants and the account and clears non-verified peer owners preserving `assignment_state`; audited |
| `POST /api/admin/org/users/changePwd` | Sets a 4–32 character bcrypt password hash and revokes all target sessions/tokens in the same transaction; audited |

### Organization deletion

`POST /api/admin/organization/delete` (`ClassGlobalAdmin`, flag-on only)
accepts JSON `{"id": <uint>}`. Missing/zero id returns bounded `101`
`organization id is required`; a missing organization returns `101` Item not
found; non-global callers receive `403 NoAccess`; flag-off returns HTTP 404.
Under the organization UPDATE lock it requires the organization to be disabled
(`101 organization must be disabled before deletion`), rejects the lowest-id
(default) organization (`101 default organization cannot be deleted`), and
requires the organization to be empty (`101 organization is not empty`):
no user accounts of any role or status referencing the organization, no peers
of any match state, no device groups, no device API tokens (including revoked)
and no device deployments, and
its user groups must consist of exactly one provisioned default group and one
share group (extra, missing or retyped groups reject). In the same transaction
it clears every `users.group_id` referencing either group to `0` (regardless of
role or organization; unrelated group references are preserved), deletes
`user_group_rules` referencing those groups as source or target and
group-grantee `device_group_grants`, deletes the two groups and the
organization row, and writes one server-observed audit entry action
`organization_delete` at organization `0`, `ObjectId` = deleted id, context
`cleared_users=<n> deleted_groups=<n> removed_rules=<n> removed_grants=<n>`.
Success returns the
standard envelope with `"code": 0` and `"data": null`. Rejected
preconditions write no audit; an audit failure rolls back everything. No
cascade delete is offered. Historical `login_logs`, `audit_conns`, `audit_files`
and `server_audits` rows keep their original `organization_id` and remain
visible to global staff under existing legacy log/audit permissions (global
administrator; global operator for login logs; global auditor for
login/audit/server audit), never through an organization portal because the
organization is gone. See
[organization portal operations](../docs/runbooks/organization-portal.md#disable-re-enable-or-delete).

Organization scope is derived from the persisted principal on every request
(`users.organization_id`, `users.org_role`, global `users.role`), never from
JWTs, headers, bodies, query values or path values, and the actor is revalidated
from the persisted database row inside the locked transaction. A self-service
portal principal addresses only its own organization and any injected `org_id`
is ignored. A global administrator must select an existing enabled organization
through the validated `org_id` query parameter; missing, malformed, unknown or
disabled selections are denied and there is no all-organizations mode. Global
operators/auditors, `org_member` accounts, accounts lacking the route permission
and anonymous requests are denied with `403 NoAccess`.
Disabled organizations reject their members and sessions until re-enabled by a
global administrator through update status `1`; re-enabling does not restore
revoked tokens. Global staff accounts (`admin`, `operator`, `auditor`) are
excluded from organization lists, seats and attribution and are unreachable
through every organization user route with the same not-found response as a
missing or foreign account. While organizations are enabled, global staff
accounts are never organization members: `admin`/`operator`/`auditor` rows keep
`organization_id = 0` and `org_role = ''`, flag-on startup clears non-canonical
legacy values (preserving `group_id`), and promoting a self-service member to a
global role clears those fields in the same transaction. Hidden `role`
injection is rejected, injected
`organization_id`/`org_id` values are ignored, groups must belong to the
organization, and members cannot change their own organization role, status or
delete themselves. At least one active `org_admin` per organization is
preserved under concurrent demotion, disable and deletion. These self- and
last-admin protections, together with the seat rules below, apply to the
organization administration routes (`/api/admin/org/users/*`) and
organization-mode provisioning paths. The legacy global-administrator account
routes (`POST /api/admin/user/update`, `/status`, `/delete`) remain admin-only
and outside the organization portal; a global administrator acting through
`/api/admin/org/users/*` is covered. `/api/admin/user/update` validates a
submitted `group_id` before writing any field: the group must exist (a missing
group returns not-found), and while organizations are enabled a group submitted
for an organization-bound account must belong to that account's organization
(foreign and organization-0 groups are rejected with the existing
`group must belong to the organization` error). Global-staff rows are not
organization-bound and may reference any existing group, including a group from
an organization retained across promotion and cleared by organization hard
delete; service callers pass `group_id = 0` to omit a group change. With
organizations disabled, existing groups remain assignable and nonexistent
groups are rejected. Group validation, organization UPDATE lock(s), the target
group row lock and the user write execute in one transaction in the fixed order
global mutation guard (when needed) -> organization row(s) ascending id ->
target group row -> target user row, so a concurrent group or organization
delete cannot leave a dangling `group_id`. Existing account invariant and
last-admin errors retain precedence over group validation. While
organizations are enabled, a global staff account at organization 0 cannot be
demoted to self-service through those legacy update paths: the request is
refused with a bounded error and no row change, while flag-off preserves the
legacy demotion behavior. The shared
service scope requires a non-zero `OrgId` (or explicit global scope) and rejects
zero/invalid scope instead of matching all rows; direct object reads and batch
helpers return not-found for foreign ids and reject a mixed batch as a whole.

Organization portal feature policy mirrors the existing route table:
`GET /api/admin/org/group/list` and `/api/admin/org/device_group/*` require
`device_groups`; `/api/admin/org/users/*` mutations require `multi_user` (with
the enforced-expiry check before the feature check); `/api/admin/org/audit_conn/list`
and `/api/admin/org/audit_file/list` require `audit`; `GET /api/admin/org/current`,
`/license`, `/dashboard`, `/users`, `/users/detail/{id}`, `/peer/*`,
`/login_log/list` and `/server_audit/list` remain ungated. With the activation
profile `off` every feature gate is a no-op. Audit reads are GET-only and
organization-scoped: foreign-organization and organization-0 rows are excluded,
and there are no delete, batchDelete or detail routes under `/api/admin/org/`
for audit tables; existing `/api/admin/{login_log,audit_conn,audit_file,server_audit}/delete|batchDelete`
routes remain global-administrator-only (organization principals receive `403`). Admin
address books/collections/rules, tags, share records, user-token administration,
access control, global user administration, license mutations, backup and
device-token UI are not opened by the organization portal; the legacy
device-token routes keep their existing dual-role behavior. No new batch
mutation endpoint is added; the existing mixed-organization batch behavior on
legacy peer/log routes is preserved.

The login and current-user payloads add optional `organizations_enabled`,
`organization_id`, `org_role`, `org_permissions` and `org_assignable_roles`
fields only while the flag is on; flag-off JSON stays byte-identical and omits
all of them. While the flag is on:

- Every self-service account with a valid organization role receives
  `organizations_enabled: true`, `organization_id` and `org_role`.
- `org_permissions` lists the role's canonical permission strings when the set
  is non-empty (`org_admin`, `org_operator`, `org_auditor`); it is omitted for
  `org_member`, unknown roles, global staff and flag-off.
- `org_assignable_roles` is present only when the actor may assign roles:
  `org_admin` and global administrators receive all valid roles in canonical
  order; `org_operator`, `org_auditor`, `org_member` and global
  operator/auditor omit it. Global administrators receive no `org_permissions`
  field; the Admin UI treats global administrators as holding every permission.
- `route_names` adds the organization portal route names allowed by the
  persisted role's permissions (`OrgHome` = `org.read`, `OrgUsers` =
  `org.users.read`, `OrgUserAdd` = `org.users.create`, `OrgUserEdit` =
  `org.users.update`, `OrgLicense` = `org.license.read`, `OrgAudit` =
  `org.audit.read`, `OrgDevices` = `org.devices.read`, `OrgDeviceGroups` =
  `org.groups.read`) to the self-service projection. `org_member` and roles
  with no portal permission stay on the personal surface; global `admin` stays
  `["*"]`; global operator/auditor projections are unchanged.

The console landing/deep-link contract uses this projection: an organization
principal lands on `OrgHome` when present (otherwise its first permitted org
route, otherwise the personal surface), `org_member` on the personal surface
and global roles on the dashboard. Unauthenticated redirects preserve the full
intended path including query, and organization principal URLs never carry
`org_id`; only global administrators send `org_id`.

For those organization routes and provisioning paths, seats count every enabled
self-service member whose `org_role` is valid (`org_admin`, `org_operator`,
`org_auditor`, `org_member`; `OrgRoleOccupiesSeat` / `OrgSeatRoles` are kept
separate from member-list filters); disabled accounts and global staff do not
occupy seats. A positive organization `seat_limit` is a hard ceiling (`0` means
no organization-specific limit). The global license `users` quota counts every
user row, including disabled accounts and global staff, and remains the
authoritative ceiling even when `seat_limit` allows. New users through those
routes or provisioning and enabled transitions are checked inside the locked
transaction with a transaction-aware count; lowering `seat_limit` blocks only
new seats/enables and never prevents disabling/deleting a member.
Mutation routes require the `multi_user` feature unless the activation profile
is `off`; reads stay available. Rejected organization user mutations write no
mutation, user or token changes and no `organization_user_*` audit rows; a
global administrator's validated organization selection is still recorded by
the existing stage-2 `organization_select` audit before the mutation guards
run. A failed `organization_user_*` audit write rolls back the mutation and
token changes. Errors use the admin envelope: context, permission,
target-privilege and role-assignment denial `403 NoAccess`, missing/foreign/
global-staff target and bounded validation fixed messages `101`, seat/global
quota `409` with bounded messages that disclose no usage counts or
other-organization data, entitlement/expiry `402`, and database failures a
generic `500` with server-side logging only. Server-observed audit actions are
`organization_user_create`, `organization_user_update`,
`organization_user_status`, `organization_user_delete` and
`organization_user_password_reset`; contexts carry only typed transitions,
field-change markers, counts and modes, never usernames, email, passwords,
tokens, IPs or request payloads.

### License expiry matrix

The Q10-A scope is preserved; the server evaluates the effective license state
on every mutation and is authoritative. Reads, login, existing sessions/tokens
and `/org/license` remain available under an expired license, and expiry never
revokes sessions/tokens. `grace` is treated as within expiry; the profile `off`
ignores a stored expired license (`enforced=false`); renewal restores
mutations without revoking sessions. A disabled organization returns
`403 NoAccess` before expiry and feature checks.

| Condition | Behavior |
| --- | --- |
| `expired` after grace, enforced | `/api/admin/org/users/{create,update,status,delete,changePwd}`, `/api/admin/org/device_group/create` and `/api/admin/org/peer/assign` reject atomically with bounded `402 license_expired` (`license expired`) before feature checks; default-organization provisioning (OAuth/LDAP), peer/device creation, device API token creation and the shared expired-license mutation guard also reject without partial state or `organization_user_*` audit. A rejected device CLI assignment reports the `device: license expired` line, changes no device and records one bounded `device_cli` rejection audit with `cause=license_expired`. |
| `expired` after grace, enforced, feature-gated routes | Because the expired state carries the Free-tier feature set, `GET /org/group/list`, `/org/device_group/{list,detail,update,delete}`, `/org/audit_conn/list` and `/org/audit_file/list` return bounded `402 feature_not_included` (`feature not included in the current license`), not `license_expired`. `/org/device_group/create` keeps the expiry check before the feature check. |
| `expired` after grace, enforced, allowed remediation | `/org/peer/status`, `/org/peer/delete`, all reads, login/current, license projection and global `/api/admin/organization/*` create/update/disable/delete remain available. |
| `valid` or `grace` | Normal feature and quota checks apply; a missing `multi_user`/`device_groups`/`audit` feature returns `402 feature_not_included`. |
| `expired` with profile `off` | Stored expired license ignored; all routes behave as before with `enforced=false`. |

Rejected mutations write no user/device rows or token changes and no
`organization_user_*` audit (except the bounded device CLI rejection audit
above). See
[License expiry and organization operations](../docs/DEPLOYMENT.md#license-expiry-and-organization-operations)
and the [runbook](../docs/runbooks/organization-portal.md#verify-and-remediate-license-expiry).

With `App.OrganizationsEnabled=true`, public self-service registration
(`POST /api/admin/user/register`) is closed with the existing `RegisterClosed`
response (`Register closed.`) and creates no account. `UserService.RegistrationAvailable()`
is the single helper used by `POST /api/admin/user/register`,
`GET /api/admin/login-options` and `GET /api/admin/config/all`: it returns
`false` while organizations are enabled regardless of `app.register`, and
returns `app.register` while the flag is off. Thus
`/api/admin/login-options` and `GET /api/admin/config/all` report
`register: false` flag-on even when `app.register` is true; `app.register`
remains relevant only flag-off.
New LDAP and OAuth users are provisioned into the lowest-id (default)
organization as self-service `org_member` accounts with that organization's
`DefaultGroupIdFor` group through one shared locked provisioning helper covering
expiry, seats and the global user quota; the default organization must exist
and be enabled (if it is disabled, or the organization or its default group is
missing, provisioning fails without falling back to another enabled
organization). OAuth creates its `UserThird` row in the same transaction, and
LDAP admin-group membership never creates a global administrator or
organization administrator while the flag is on. LDAP synchronization of an
existing account refreshes only directory profile fields and preserves the
stored role, status and organization membership; it cannot lift a local block
or bypass organization seat limits.
With the flag off, registration, LDAP and OAuth provisioning keep their legacy
single-tenant behavior.

### Disabled-organization login

After a valid username/password for an enabled account in a disabled
organization, `POST /api/admin/login` returns HTTP 200 envelope
`{"code":101,"message":"organization is disabled","data":null}` with no
organization or user detail. Wrong password keeps `UsernameOrPasswordError`
(code `110` while CAPTCHA is required, otherwise `101`), a disabled user keeps
`UserDisabled`, and flag-off ignores organization status. OIDC completion
(admin and native) and native `/api/login` keep the generic login failure, and
2FA flows are unchanged. The login UI recognizes only this bounded message and
shows a localized inline alert that clears on edited resubmit.

Stage 5/6 add the additive organization portal reads, including
`GET /api/admin/org/users/detail/{id}`, the read-only own-organization group
directory, devices/device groups and read-only audit history; no batch user
mutation endpoint is added. The existing `AllByIDsInScope` mixed-organization
batch helper tests and IDOR tests cover foreign/absent targets and the preserved
legacy route batch behavior. The exhaustive route matrix classifies every
registered route template into exactly one of `public`, `personal`,
`global-admin`, `org`, `device-token` or `capability`; an unlisted route fails
the router test rather than falling into a default class. Stage 4 data-plane
isolation (ACL evaluation and administration, log visibility and audit
attribution, peer organization lifecycle and peer admin org_admin scoping,
device groups, device API tokens, the device deploy/deploy-policy/CLI APIs, and
device attribution on `peers.organization_id`) remains organization-isolated
while the flag is on. Under the flag, OAuth existing-account email matching is
limited to eligible self-service accounts in the lowest-id (default)
organization: verified-email linking, provider binding and existing
provider-identity validation never search or link another organization, and an
existing provider link to a non-default-organization account fails closed at
both callback and OIDC completion; eligible default-organization accounts can
still be linked across providers (intentional). Legacy flag-off
OAuth/LDAP provisioning keeps its single-tenant global matching and lookup, and
legacy organization-0/first-default-group assignment (`DefaultGroupId()`) remains
flag-off-only; flag-on provisioning and organization user create/update use the
organization-scoped `DefaultGroupIdFor`/group validation with no
cross-organization fallback; the legacy `/api/admin/user/*` account mutations
remain global-administrator only and outside the organization portal, except
`/api/admin/user/update` validates its submitted `group_id` as described under
the organization invariants above (existence always, organization ownership
while organizations are enabled, with global-staff rows allowed any existing
group). Public registration is closed while
organizations are enabled. Organization
administrator MFA policy (`app.require-org-admin-mfa`) is described under
[Account 2FA](#account-2fa); operations are in
[Organization portal operations](../docs/runbooks/organization-portal.md) and
verification evidence in
[Organization portal stage 6 evidence](../docs/evidence/org-portal-stage6/README.md).

## Peer organization and lifecycle (stage 4)

`peers.organization_id` is the single authoritative device owner (`0` means
unassigned/server-level and is visible only to global staff). The column is
hidden from JSON and no peer request form accepts `organization_id`.

- **Set once.** A new peer row receives an organization from a **consumed**
  `device_deployments` reservation only when `id`, canonical lower-case
  `uuid_hex` and canonical lower-case `pk_hex` match exactly, the reservation's
  organization is positive and enabled, and the row is created by the peer
  claim path or import (both read the public key through `peer-get`). Projection
  sync inserts unseen rows from the lean snapshot without a public key: when a
  consumed reservation matches `id + uuid_hex`, it performs a bounded
  `peer-get` point read **before** the short insert transaction to confirm
  `pk_hex`; an unavailable, unmatched or empty public key leaves the row at
  organization 0 so it can be claimed later. A public key is never fetched
  inside a database transaction and no point read is made without a matching
  consumed reservation. `AssignDevice` sets organization 0 -> O from the
  target self-service owner or device-group organization O: the owner must be
  an enabled self-service account with a valid organization role in O (global
  staff can never be assigned as an owner), the device group must belong to O,
  both organizations must match, and global staff assignments keep the same
  ownership checks. An existing organization 0 row may be claimed only while
  its existing owner/group are absent or belong to O; a downgrade-state row
  whose owner/group belong elsewhere is refused and concurrent claim losers are
  refused by the row lock and conditional `organization_id = 0` update.
- **Never changed afterward.** API operations do not transfer devices between
  organizations; clearing the owner/group and `peer_delete` preserve the
  organization. Projection sync and claim resolution update only HBBS fields
  (identity, match state, presence, status) and never overwrite organization,
  owner, group, assignment, alias or note; `PeerService.Update`, `UpdateAdmin`
  and import use explicit column allowlists without `organization_id`.
- **Lifecycle fencing and audit.** All HBBS loopback commands (`peer_status`,
  `peer_delete`, read-back `peer-get`) run before the short database
  transaction; the transaction fences the row by `guid`/match state, applies
  the transition and writes the success audit entry atomically. An unavailable
  or ambiguous HBBS answer leaves the projection unchanged and records only a
  best-effort failure/unknown audit entry. Repeated status/delete/assign
  requests at the already reached state are idempotent successes without a new
  success audit, and delete reconcile accepts `guid` with `match_state IN
  (matched, registration_gone)`. `peer/batchDelete` with organizations enabled
  pre-validates that every requested row exists inside the caller's scope
  before the first HBBS call; a mixed, foreign or missing batch is rejected as
  a whole with no HBBS calls and no changes, while flag-off keeps the legacy
  per-row partial behavior. All `peer_*` server audit entries (including
  failure/unknown entries) carry the peer's organization at event time,
  `0` when unassigned; contexts remain typed counts/state/reason/id transitions
  only.
- **Admin scope.** With organizations enabled, peer list/detail/update/assign/
  status/delete/batchDelete admit an `org_admin` for its own enabled
  organization (query/body `org_id` values are ignored) or global staff with
  the legacy `GlobalScope`; foreign and absent rows return the same not-found
  envelope with no side effect. `peer/create` and `peer/import` remain
  global-staff-only, and a legacy-created peer row is unassigned
  (`organization_id = 0`). Flag-off keeps the original operator guard.
- **Stage 3 device attribution.** Organization dashboard, license usage and
  quota counts read `peers.organization_id` directly (no owner/group join-CASE):
  dashboard counts catalog peers owned by the organization; organization
  `managed_devices` uses the global predicate `(user_id > 0 OR group_id > 0)
  AND match_state <> registration_gone`; organization `assignments` uses
  `user_id > 0 AND match_state <> registration_gone`. Registration-gone,
  organization-0 and foreign peers are excluded. The historical schema-313
  backfill remains historical; no retroactive reattribution is performed.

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
page. Each returned row carries `online`, computed at read time from the
[device presence contract](#device-presence-and-catalog): it is `true` only
when the peer id has exactly one matched registration and that registration is
online at the current snapshot. The field is a boolean, so unknown and offline
are both `false`; the stored address-book value is not used.

Admin and My address-book lists and `POST /api/ab/peers` rows carry
`deleted: true` only when the device id has a registration-gone peer record
and no matched registration; entries without a peer record stay live and the
field is omitted when false. `POST /api/ab/peers` omits `hash` and `password`
for deleted rows.

## Web-share credential contract

New links from the admin UI submit `credential_format: "password"` to
`POST /api/admin/address_book/shareByWebClient` with the exact device password.
The token exchange returns `peer.device_password` only for this format, after
token, expiry and peer checks. The browser uses the normal RustDesk salted
SHA-256 challenge-response login, with the password held in session memory.
Neither the guest credential nor its derived hash is saved in browser storage.
Share links do not bypass the HBBS require-login policy; when enabled, the
browser must already hold a valid account session for the server. While
organizations are enabled, `POST /api/shared-peer` also rejects a share whose
owner account is disabled or whose owner organization (when positive) is
missing or disabled, as well as a cross-organization peer. The share record is
kept, so an unexpired link becomes valid again once the owner and organization
are re-enabled.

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
sized (`text`) to hold those bounds. Audit/login retention defaults to 90
days via `audit.retention-days` (`RUSTDESK_API_AUDIT_RETENTION_DAYS`; 0 keeps
history forever); the maintenance pass also removes expired user tokens, MFA
challenges and device deployments. These are protective infrastructure bounds,
not commercial quotas. See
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
never overrides a validity, organization or state denial (invalid, disabled,
unknown or missing registration, quarantined/gone registration, blocked or
unverified assignment, `organization_mismatch`, invalid session, evaluation
error). The access admin API edits only the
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

**Organizations enabled.** A tenant (`self-service`) admission decision requires
the persisted principal's valid `org_role`, an existing enabled organization,
and a target peer whose `peers.organization_id` equals that organization;
another organization, organization 0 or a disabled organization denies with
`organization_mismatch`, which `SwitchBypass` never overrides. A verified owner
must be a self-service account of the same enabled organization: a missing
owner remains `assigned_user_blocked`, a foreign or global-staff owner is
`organization_mismatch`, and a disabled same-organization owner stays
`assigned_user_blocked`. User-group rules and device-group grants are loaded for
a tenant only when both groups, the device group and the non-global-staff
grantee belong to the same organization > 0; legacy cross-organization and
organization-0 rows stay stored but are inert. Global staff, anonymous requests
and flag-off installs keep the legacy matrix and global unassigned policy.

Endpoints under `/api/admin/access` (all administrator-only):

| Method and path | Behavior |
| --- | --- |
| `GET /policy` | `{unassigned, switch_bypass, require_deployment, configured}`; `configured=false` while the stored mode is empty/unknown |
| `POST /policy` | `{unassigned, require_deployment?}` updates the unassigned mode after validating `any`, `logged_in` or `admin_only`, and the deployment gate when the optional boolean is present; an omitted `require_deployment` keeps its stored value. `switch_bypass` stays read-only (disabled by decision) |
| `POST /policy/reset` | re-derives the unassigned mode from the CURRENT HBBS `MUST_LOGIN` (`Y` -> `logged_in`, `N` -> `any`), audits it like `POST /policy`, and returns the updated policy view; `503` when HBBS is unavailable |
| `GET /user_group_rule/list` | page of directional rules; filters `from_group_id`, `to_group_id` |
| `POST /user_group_rule/create` | `{from_group_id,to_group_id}`; both groups must exist and the pair must be unique; a self pair is the intra-group rule; with organizations enabled both groups must belong to the same organization > 0 (cross-organization/organization-0 creation is rejected) |
| `POST /user_group_rule/delete` | `{id}` |
| `GET /device_group_grant/list` | page of grants; filters `device_group_id`, `grantee_type`, `grantee_id` |
| `POST /device_group_grant/create` | `{device_group_id,grantee_type,grantee_id}`; the device group and the user or group grantee must exist and the triple must be unique; with organizations enabled both must belong to the same organization > 0 and a user grantee must not be global staff |
| `POST /device_group_grant/delete` | `{id}` |
| `GET /report` | pre-activation report; `page`/`page_size` page its unverified list (hard cap 100) |

List and report page sizes are capped at 100, and the echoed `page`/`page_size`
are the effective values (`page=0` is served and echoed as page 1).

Every mutation writes a server-observed audit entry (`access_policy_update`,
`user_group_rule_create`/`_delete`, `device_group_grant_create`/`_delete`) with
the actual operator, the observed result and bounded id context, in the same
transaction as the mutation. `server_audits.organization_id` is the shared
organization of the rule or grant target (0 for organization-0 or legacy
conflicting rows), and failure/unknown best-effort entries use the same known
organization context. A policy update records every changed field's
transition (`unassigned=old->new`, with an empty old mode when the row did not
exist, and `require_deployment=old->new` for a boolean change). A rejected
request (unknown group, duplicate pair/triple, flag-on cross-organization or
organization-0 reference) writes nothing.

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

With organizations enabled, a newly inserted client audit row takes
`organization_id` from the peer resolved for its `registration_guid` through the
indexed peer lookup (organization 0 when the GUID is null/unknown or the peer is
unassigned); update, close, deduplication and historical rows keep their stored
organization and are never re-attributed. `login_logs.organization_id` is
written at session issuance from the account's organization (0 for global
staff). The admin audit lists are readable by global staff with their existing
guards and, while the flag is on, read-only by an `org_admin` for its own
enabled organization's organization > 0 rows only; organization-0 rows and
foreign organizations stay invisible to it, and log deletion remains
administrator-only. With organizations enabled a batch delete validates every
id inside scope first and rejects a mixed or unknown batch with no changes;
flag-off keeps the legacy partial delete.

These rows are untrusted historical client claims, not verified session facts:
`source=client` marks the reporter. The admin audit lists are the only
visibility surface; administrators can delete rows and the maintenance pass
purges rows older than the configured retention window. There is no personal
audit list or export. The admin lists accept exact `guid` and
`source` filters. A delayed report for a reused ID/UUID cannot be distinguished
from a new registration; it is stored as a claimed client report under the GUID
resolved at write time and never rewrites existing rows.

### Server-observed audit

`server_audits` (schema 298) is the trusted counterpart: what a server process
actually did, not what a client claimed. Each row snapshots the operator
(`operator_user_id`, 0 for system, and the username at event time), the action,
the object as it was at event time (`object_guid` is the device registration
GUID when the object is a device; `object_id` is the device id, account id or
requested row number), the observed `result` (`success`, `failure`, `unknown`,
`partial`) and a bounded key=value `context`. Context is assembled only from
typed server values (counts, state names, reason classes): it never contains
tokens, keys, passwords, client IPs or raw request payloads.

Each row records `organization_id` of the audited object when the action has one
(`organization_*`, `organization_user_*`, access-group/device-group delete and
access rule/grant mutations, `device_token_create`/`device_token_revoke`,
`device_deploy`/`device_deploy_consume`/`device_cli` token or deployment
organization, `my_session_revoke` peer organization, legacy `user_delete`
target organization), and 0 for global/legacy rows and actions without an
organization (`access_policy_update`, `backup_export`, server commands);
failure/unknown best-effort entries use the same known organization context
(0 when unknown).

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
read-only auditor role, and while organizations are enabled read-only to an
`org_admin` for its own enabled organization's organization > 0 rows; the
`delete`/`batchDelete` routes are administrator-only (an `org_admin` receives
403). There is no personal list. Administrators can delete rows explicitly, and the
maintenance pass purges rows older than the configured audit retention window
(default 90 days; 0 keeps them). Neither is an immutability guarantee: an
administrator can delete audit rows, including the rows of their own actions,
and the deletion itself is not audited. Treat the table as tamper-evident only
where the database itself enforces that, not by policy of this API.


## Device API tokens

Device management endpoints use a device API token: a credential separate from
a user session (`api-token`/JWT). Administration is under
`/api/admin/device_token` and is available to administrators and operators;
with organizations enabled, an `org_admin` may list, create and revoke tokens
of its own enabled organization only and any `org_id` query value is ignored.
Global staff keep the legacy unfiltered list/revoke and must supply the
validated `org_id` query parameter on create (the selected organization must
exist and be enabled; missing, malformed, unknown or disabled values return the
bounded `101` Params error). The response JSON is unchanged and does not expose
`organization_id`.

| Method and path | Behavior |
| --- | --- |
| `GET /list` | page of token metadata (`name`, canonical `scopes`, creator, expiry, revocation and last use); never the secret or hash; flag-on `org_admin` sees only its own organization's rows |
| `POST /create` | `{name, scopes, expires_at?}`; returns the row plus the plaintext `secret` exactly once; flag-on creates in the caller's organization (or global staff validated `org_id`), never organization 0, and rejects an enforced expired license with bounded `402 license_expired` without writing a row or audit |
| `POST /revoke` | `{id}`; marks the token revoked (an already revoked token is an idempotent success) and removes its unconsumed deployment rows in the same transaction; flag-on revokes only a token of the caller's scope and a foreign, absent or organization-0 token is the same not-found response with no change |

A secret is `dfd_` followed by 32 random bytes in unpadded base64url. Only its
SHA-256 hex hash is stored: the plaintext is returned once and is never
persisted, logged or listed. Scopes are canonical comma-separated sorted
values: `devices:read` and `devices:write`. The device-token middleware accepts
exactly `Authorization: Bearer <secret>`; it never accepts a user session
token, and the user-session middlewares never accept a device token. A token
without the required scope is denied. With organizations enabled, the token
principal's scope is its own organization (`Scope.OrgId = token.organization_id`):
authentication requires a positive `organization_id` and an existing enabled
organization, and otherwise fails with the same `401`/`403` shape without
details as an unknown, revoked or expired token; organization-0 tokens are
never created and are denied fail-closed. Flag-off keeps the legacy org-0
behavior. `last_used_at` is refreshed at most once per five minutes (rejected
credentials never update it). Create and revoke write
`device_token_create` / `device_token_revoke` server-observed audit entries
attributed to the token's organization (`0` flag-off or unknown); failure and
unknown best-effort entries use the same known organization context, and the
secret and hash are never part of an audit row.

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
the client re-runs deploy before retrying.

With organizations enabled the token's organization O is the deployment
organization. A matching existing HBBS registration answers `OK` only while
the peer projection is absent, unassigned (organization 0) or owned by O, and
answers `ID_TAKEN` when the projection belongs to another organization; this
check never binds or changes the peer organization. A missing registration
with `require_deployment` off stays `NOT_ENABLED` without a write. Otherwise a
short transaction takes organization SHARE, re-reads the presenting token
SHARE (unrevoked, unexpired, same organization O, enabled organization) and
then loads the deployment row: a row owned by another organization or
organization 0 is `ID_TAKEN`; a live own-organization row answers `OK` for the
same tuple and `ID_TAKEN` for a different tuple; a consumed or expired row is
replaced preserving O; a new row is created with organization O. A token
revoked, expired, foreign or belonging to a disabled organization in flight
fails closed with `SERVER_ERROR` and no deployment write. The loopback
deploy-policy check requires an enabled deployment organization > 0 and the
announcing token active in the same organization, and consumes only one
matching unconsumed unexpired row through a guarded update; invalid,
organization-0, disabled-organization, foreign-token or mismatched states deny
and database failures return `ERROR` so HBBS fails closed. Each answer writes
a `device_deploy` server-observed audit entry attributed to the token's
organization (`0` flag-off or unknown) with the token id and the result code; a
successful deploy-policy consumption writes a `device_deploy_consume` entry
in the same transaction and organization, naming the peer id and the
announcing token id. The UUID, public key and token secret are never part of
an audit row. Legacy organization-0 deployments are denied fail-closed while
the flag is on (a conflicting legacy row whose id matches a peer of another
organization stays organization 0 until revoked or recreated).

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
  tables within the retention window. The maintenance pass bounds them over
  time (audit retention defaults to 90 days; expired deployments are always
  purged). Revocation is the containment for a leaked token; it also removes
  the token's unconsumed deployments.

### Device CLI

`POST /api/devices/cli` (device token with `devices:write`) resolves the
claimed id/uuid against HBBS without creating a projection row and applies the
supported assignment fields in one transaction. With organizations enabled the
transaction takes organization SHARE, re-checks the presenting token SHARE
(active, same enabled organization O), resolves `user_name` by
`username_key = CanonicalIdentityKey(name)` among self-service accounts of O
with any valid organization role (missing or ambiguous
aborts the whole request) and `device_group_name` by exact name among device
groups of O (missing or ambiguous aborts), then locks the peer row. An
organization-0 peer is claimed into O only when its existing owner and device
group are absent or belong to O; a foreign-organization peer or ownership
conflict rejects the request. Only `user_id`, `group_id`, `assignment_state`,
`alias`, `note` and `username` are writable; `organization_id`, identity,
GUID and match state are preserved/fenced. Errors, ambiguity, quota rejection
and an enforced expired license roll back every field, and an in-flight
revoked/expired token or disabled organization rejects the whole request with
no write. One `device_cli` audit entry is written in the assignment
transaction with the token's organization, token id, result class, applied
field names and sanitized unsupported names only; failure and unknown
best-effort entries use the same known organization. Flag-off keeps the legacy
organization-0 behavior.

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
| Required org-admin enrollment | While organizations are enabled and `RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA=true` (`app.require-org-admin-mfa`), the same enrollment challenge applies to persisted self-service `org_admin` accounts on web password and web OIDC login. Native password/OIDC login fails with the enrollment-required message until the account enrolls in the admin panel. `org_member`, `org_operator` and `org_auditor` remain voluntary. |

Unenrolled administrators under mandatory policy cannot use password-only API
sessions or delegated SSO; native login directs them to admin-panel enrollment.
There are two independent policies: `app.require-admin-mfa` covers the global
`admin` role only (global operator/auditor are not subject), while
`app.require-org-admin-mfa` covers persisted self-service `org_admin` only while
organizations are enabled. Both use `SECRET_ENCRYPTION_KEY`; the org policy is
a product setting exposed only flag-on, defaults to `false`, requires a recent
full global-admin session and audit for mutation, and cannot be enabled without
the key. `MandatoryMFARequired` is the single predicate; status
(`GET /api/admin/user/2fa`) returns `required` from it, disabling required MFA
is rejected (`ErrMFARequiredByPolicy`), pre-policy sessions/tokens are blocked
by `InfoByAccessTokenChecked`, and local operator reset (`apimain reset-2fa`)
remains the break-glass path. Config doctor reports the effective org policy
source and warns when it is disabled or the key is missing.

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

Operational steps: [Deployment](../docs/DEPLOYMENT.md#two-factor-authentication)
and [Enable organization administrator MFA](../docs/runbooks/organization-portal.md#enable-organization-administrator-mfa).

## Backup export and restore

Administrator backup export and offline restore are documented operationally in
[Server backup and restore](../docs/DEPLOYMENT.md#server-backup-and-restore).
The export is off by default; set `RUSTDESK_API_BACKUP_ENABLED=true`
(`backup.enabled`) to enable it.

| Method and path | Behavior |
| --- | --- |
| `GET /api/admin/backup` | Streams a plain ZIP archive as an attachment. Admin-only, sensitive rate class, and requires a recent full login (not a 2FA challenge step). A disabled export returns `404`; another export in progress returns `409`. |
| `POST /api/admin/backup` | Body `{"password":"..."}`; an empty password returns the same plain ZIP, while a non-empty password (valid UTF-8, at least 12 Unicode code points and at most 1024 bytes, age scrypt) encrypts the whole archive as `.zip.age` (`application/octet-stream`, `X-DeskForge-Backup-Encrypted: true`). An invalid password returns `400` before an export starts. |

The complete archive is generated into a private temporary file before any HTTP
header or body byte is sent, then streamed with `Content-Length`,
`Cache-Control: no-store` and no range or conditional-response support; failures
return the JSON envelope with a non-2xx status instead of a partial archive. It
contains the process environment, configuration, consistent database snapshots
or logical dumps, the server key pair including its private key, local data
volumes, deployment `.env`/Compose files when `/deployment` is mounted,
`RESTORE.md`, and a trailing `manifest.json` with entry sizes, SHA-256 digests
and exclusions. Every export attempt that passes the guards is audited; guards
that reject before export (disabled, stale login, invalid password, rate limit)
write no audit row. The password is never stored, logged or echoed.

The archive covers the configured local artifact root (`storage.local.root` /
`RUSTDESK_API_STORAGE_LOCAL_ROOT`, default `/rdgen-data`), including a custom
path. The `files/rdgen-data/...` entries keep that historical prefix and restore
to the target host's configured local root. S3 is external storage: bucket
contents and client update payloads are **not** included, and the local S3
scratch root is excluded explicitly (`artifact_storage: "s3"` and an
`external_storage` exclusion in `manifest.json`, plus `RESTORE.md` text). Back
up S3 bucket contents and client update payloads separately.

`apimain backup --out PATH [--password-file PATH|--password-stdin]` (or
`--out -` to stream to standard output) is the local backup command. It creates
the same validated complete archive without an administrator session or
enabling the HTTP export, writes a new mode-0600 file without replacing an
existing path, never prints secret values, and uses the same coverage limits
(including the S3 external-storage exclusion).

`apimain restore <archive> [--password-file PATH] [--password-stdin] [--dry-run] [--force] [--work-dir DIR]`
is the offline restore command. Run it while the services are stopped; the
password is accepted only from a file or stdin. It validates the archive,
keeps safety copies under `data/api/restore/safety-<stamp>/` and overlays
files. Archived build artifacts restore to the operator-configured local
artifact root (`RUSTDESK_API_STORAGE_LOCAL_ROOT` / `storage.local.root`), which
must come from the current environment or configuration file, never from the
archived `.env`; equivalent root forms are normalized and the root is validated
as an absolute non-root path without parent traversal, symlink or
non-directory components and without overlap with any other restore
destination. See
[Server backup and restore](../docs/DEPLOYMENT.md#server-backup-and-restore)
for the full procedure, compatibility rules and external-database semantics.

## Upgrade discovery

Upgrade discovery is **read-only**. It reports what a deployment looks like
and what a newer release would change; it never rewrites a file, never
changes the configuration and never contacts the network on its own.

| Method and path | Behavior |
| --- | --- |
| `GET /api/admin/config/doctor` | The doctor report. Admin-only, `no-store`. Returns `build`, `schema`, `environment`, `features`, `deployment` and `summary`. |
| `POST /api/admin/config/update_check` | The explicit update check. Admin-only, sensitive rate class, `no-store`. Reads the published release manifest and compares it with the running version and commit. |

The Admin UI exposes the same report and explicit update check at **Server >
Upgrade** (`/admin/server/upgrade`); the page never checks for updates on load.

### The doctor report

The report is derived from the running configuration, the build resources, the
operator environment and the recorded schema version. It never changes any of
them.

| Section | Content |
| --- | --- |
| `build` | `version`, `commit`, `beta` and the uptime of the running process. |
| `schema` | `expected` (the schema version this build migrates to) and `current` with `current_known` (the version the database records). |
| `environment` | One entry per tracked operator setting: `name`, `purpose` and `set`. **A value is never reported**, not for a secret and not for any other setting. |
| `features` | The optional features that are disabled and the settings that need an operator decision, including the artifact storage mode and its backup coverage (local roots are included; S3 is external), the administrator MFA policy, and while organizations are enabled the organization administrator MFA policy (including missing `SECRET_ENCRYPTION_KEY` and the effective setting source). |
| `deployment` | The deployment checks that affect an upgrade: the deployment mount, listener ports (invalid settings and metrics ports that reuse one) and the schema state. |
| `summary` | The finding counts by severity. |

Every finding has a stable `id`, a `severity` (`info`, `warning` or `error`) and a
`title`. An `id` names its subject - the setting or port it is about - so it is
unique within one report. A finding carries a `hint` naming the setting to
change only where an operator action exists; a purely informational finding may
have none. A finding that describes one effective setting also carries its
`source` (`deployment`, `env`, `override` or `default`), so a saved product
override is never reported as a deployment value.

The environment section lists presence only. A secret setting such as
`SECRET_ENCRYPTION_KEY` is listed like any other setting, because an operator
needs to know that it is missing - never what it contains.

### The release manifest

The published release manifest describes one release: its identity, the
schema version it expects, the operator environment surface, the Compose
baseline and the release notes. It is generated from the repository itself by
`.github/scripts/release-manifest.mjs`, so it cannot claim a version, an
environment setting or a Compose baseline the tree does not have.

| Field | Content |
| --- | --- |
| `manifest_version` | The manifest contract version. A reader refuses a version it does not know. |
| `release` | `tag`, `version`, `commit`, `channel`, the tag-pinned `release_notes_url` and the tag-pinned `manifest_url`. |
| `image` | `repository` and, for a published release, the `tag` and the multi-platform `digest`. |
| `database` | `schema_version` and the `irreversible_migrations` of the release, each with its `version` and `summary`. |
| `env_schema` | One entry per operator setting: `name`, `description`, `scope`, `sensitivity` (`secret` or `non-secret`), `active` and, for a non-secret setting, a safe `example`. A secret setting never carries a value. |
| `compose` | The SHA-256 of `compose.yaml` and `compose.standalone.yaml`, so an operator can detect a changed Compose baseline between two releases. |
| `advisories` | The published advisory entries of the release. |

For a stable `vMAJOR.MINOR.PATCH` tag the manifest is published as an asset of
that tag's GitHub Release:

```text
https://github.com/bashrusakh/DeskForge/releases/download/vMAJOR.MINOR.PATCH/release-manifest.json
https://github.com/bashrusakh/DeskForge/releases/download/vMAJOR.MINOR.PATCH/release-manifest.meta
```

`release-manifest.meta` is the shell-readable companion generated from the same
manifest object for `install.sh --upgrade` (the host needs no `jq` or JSON
reader). It uses a strict `key=value` format with `format=deskforge-release-metadata`
and `format_version=1`, carries the identity, image, schema/irreversible
migration, Compose baseline and advisory fields, and contains no environment
values. Readers refuse an unknown format or version.

The tag-pinned copy is the authoritative record of that release. The update
check reads the newest stable copy from a fixed location,
`https://github.com/bashrusakh/DeskForge/releases/latest/download/release-manifest.json`,
and only from that location: the request follows no operator-supplied URL, so
it cannot be pointed at an internal service. Redirects are followed only to
GitHub-owned hosts: `github.com` and the release-asset host
`release-assets.githubusercontent.com`.

### The explicit update check

`POST /api/admin/config/update_check` is the only outbound request of the
upgrade discovery surface. It runs when an administrator asks for it and never
otherwise: no startup path, no page load and no background task performs it.

The response reports `status` (`up_to_date`, `update_available` or
`unavailable`), `available`, the running `current` identity, the published
`latest` identity, the release notes link, the published advisories and the
schema version of the release. Availability depends only on the version
ordering: a greater published version is an update, an equal one is up to
date (a beta build included) and a commit difference never claims one. When
the running schema version is known, only the irreversible migrations newer
than it are listed; otherwise all of them are listed and `message` says so.
An unreachable or unreadable manifest is reported as `unavailable` with a
message; the server stays on the running release and the request still
succeeds. A beta build is never told to move to a stable release of the same
version: the beta already contains it.

## CLI

```bash
./apimain reset-admin-pwd <password>   # reset the admin password
./apimain unlock-2fa <username>         # clear 2FA attempt counter and lockout only
./apimain reset-2fa <username>          # disable 2FA, clear lockout and revoke API sessions
./apimain backup --out <path|-> [--password-file PATH] [--password-stdin]
./apimain restore <archive> [--password-file PATH] [--password-stdin] [--dry-run] [--force] [--work-dir DIR]
./apimain config-doctor [--json] [--check-update]
./apimain -h                            # help
```

| Local command | Effect |
| --- | --- |
| `unlock-2fa` | Clears failed-factor counter and lockout only; preserves enrollment, recovery codes, replay protection, pending challenges and API sessions. 2FA remains required at login. |
| `reset-2fa` | Removes factor and recovery codes, clears replay and lockout state, revokes API sessions. Works for any account; password and role stay unchanged. Re-enroll after recovery. |
| `backup` | Creates the complete validated backup archive locally without an admin session or enabling the HTTP export. `--out PATH` writes a new mode-0600 file and refuses an existing path; `--out -` streams the archive to stdout for a caller to capture. The optional password is read only from `--password-file` or `--password-stdin`; secret values are never printed. See [Server backup and restore](../docs/DEPLOYMENT.md#server-backup-and-restore). |
| `restore` | Offline backup restore; stop the services first. Validates the archive and destination roots, keeps safety copies and overlays restored files. See [Server backup and restore](../docs/DEPLOYMENT.md#server-backup-and-restore). |
| `config-doctor` | Prints the doctor report of this deployment. Read-only: it never writes a file, never changes the configuration and never opens the database. It respects the root `--config` flag, reports environment presence only and prints no secret value. It runs in the bundled container and on a host checkout: it inspects `/deployment` when present, otherwise the current directory (or `--deployment-dir`), and reads presence from the deployment `.env` file with the process environment taking precedence. Outside the API process it cannot read the database schema or the commercial licensing state: the schema is reported as not read and no licensing finding is emitted. `--json` prints the machine-readable report; `--check-update` prints only the release check instead of the report, reading the published release manifest. Without `--check-update` the command makes no outbound request. |

The exit status of `config-doctor` is 0 when the report was produced without an
error-level finding and 1 when the report contains one or when the
configuration could not be read. With `--check-update` it is 0 when the release
check result was printed (an unreachable manifest is reported as unavailable)
and 1 when the check could not run or the configuration could not be read. A
warning never fails the command.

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

### Administrator release lifecycle

Release management is an API-only operator workflow; there is no Admin UI page
yet. The routes live under the authenticated `/api/admin/custom_build` group,
require an administrator session (`api-token`) and are gated by the
`custom_client_builder` license feature when commercial mode is on. Requests
and responses use the standard envelope.

| Method and path | Request / response contract |
| --- | --- |
| `GET /api/admin/custom_build/releases?page=&page_size=` | Paginated `SoftwareReleaseSafeList` (`list`, `page`, `page_size`, `total`), ordered by channel, platform and id. Each safe release carries `id`, `channel`, relative `update_url`, `platform`, `app_name`, `preset_id`, `settings_fingerprint`, `build_id`, `version`, `published_digest`, `assets`, `state` (`active` or `revoked`) and approval/revocation metadata. Private asset entries keep `name` and `size` but omit `sha256`. The view never contains `custom_json`, secrets, download keys or store paths. |
| `POST /api/admin/custom_build/release/approve` | Body `{"build_id":<uint>,"channel":"<optional>","replace":<bool>}` (sensitive rate class). Approves one completed build and returns `{"release": <SoftwareReleaseSafe>, "settings_diff": [{"field","old","new","not_delivered"}]}`. The build must be `done`, have canonical published output and a committed publication marker matching its published digest; a missing build is `404`, a non-releasable build is `409` and an unavailable artifact store is `503`. An empty or omitted `channel` allocates a fresh 32-character lowercase opaque capability key; a supplied key is trimmed, lowercased and must be 16-64 characters of `[A-Za-z0-9_-]`. One release exists per `(channel, platform)` (the platform comes from the build). Re-approving an active row requires the same client template (app name, preset, settings fingerprint and private asset digests) and `replace: true`; a different template or omitted `replace` is `409`. A revoked channel can be re-approved, including with a different template. Approval supersedes the row's snapshot and clears revocation metadata. `settings_diff` compares redacted settings with the previous release (empty for a first approval) and marks undeliverable fields such as `password` as `not_delivered: true`. |
| `POST /api/admin/custom_build/release/revoke` | Body `{"channel":"<required>","platform":"<required>","reason":"<optional>"}`. Revokes the release for one `(channel, platform)`, recording the operator, revocation time and trimmed reason (at most 255 bytes) while preserving the approval snapshot; a missing release is `404`. Repeating a revoke of an already revoked release returns its stored safe view without mutating it. The version stops being advertised immediately and the public update routes revalidate it on each request. |

The channel value is an opaque capability key shown only to administrators;
treat it like a password. Service-level invalid input returns HTTP `400`,
unknown records `404`, conflicts `409`, artifact-store unavailability `503` and
unexpected failures `500`; malformed JSON or binding-field validation keeps the
legacy HTTP 200 error envelope (`code: 101`). See
[Software update API](#software-update-api) for the public update contract.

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

Schema 314 adds the organization data-plane schema and canonical identity keys. DDL runs outside the transaction through `AutoMigrate` because MySQL implicitly commits DDL: `peers` gains `organization_id` (uint, not null default 0, hidden from JSON) and indexes `idx_peers_org_match(organization_id, match_state, row_id)` and `idx_peers_org_id(organization_id, id)`; `users` gains nullable `username_key` and `email_key` (`varchar(72)`, hidden from JSON), `email_link_eligible` (bool not null default false, hidden from JSON), unique `idx_users_username_key`, non-unique `idx_users_org_email_key(organization_id, email_key)` and `idx_users_org_role_status(organization_id, org_role, status)` while the existing unique `users.username` index stays; `groups` gains `idx_groups_org_type(organization_id, type)`, `device_groups` gains `idx_device_groups_org_name(organization_id, name)` and `device_api_tokens` gains `idx_device_api_tokens_org_revoked(organization_id, revoked_at)`; `mutation_guards` (`name varchar(32)` primary key) is created and the `global` row is seeded idempotently. Canonical keys are `v1:` plus the lower-case hex SHA-256 of the input after `TrimSpace`, Unicode NFC and Unicode case folding; empty input yields NULL and is never hashed. `EnsureIdentityKeys` runs on every startup outside the version gate in bounded keyset pages: stale keys (NULL, wrong value or wrong version prefix) are cleared and `email_key` repaired in short per-page transactions, then missing username keys are claimed and duplicate holders cleared in one transaction, so canonical username collisions leave every row of the colliding group with NULL, swaps cannot violate the unique index, and no colliding holder is committed; `email_key` applies only to `email_link_eligible = true` rows with a non-empty trimmed email (duplicate emails in one organization keep the same key). A single-transaction, marker-gated (`organization_data_backfill_v314`) backfill runs with the markers and version row and attributes only `organization_id = 0` rows: peers by ordered rules (verified global-staff owner to 0; verified non-global owner with a group in another organization to 0 before any fallback; verified non-global owner with organization > 0 and no group or a group in the same organization to the owner organization; otherwise group organization; otherwise 0), legacy groups and device groups to the default organization, org-0 self-service users whose group is 0 or in the default organization (assigning the default group when group is 0 and `org_role = 'org_member'` only when empty or invalid; a user whose group belongs to another organization stays at 0), login logs to the user's organization, client audit rows by unique peer `registration_guid`, org-0 device tokens to the default organization, org-0 deployments to the default organization except a deployment whose `id` matches a peer in another organization (left at 0 and denied while flag-on), and `email_link_eligible = true` for historical non-empty emails; `server_audits` and personal tables stay unchanged. Any failure rolls back data, markers and version; retries are idempotent and the marker skips on rerun. Fresh installs get the default organization, its default/share groups, the global admin (`organization_id = 0`, `org_role = ''`, username key computed) and the guard row. Flag-off startup runs `EnsureIdentityKeys` best-effort (error logged, legacy writes unchanged) and leaves legacy `organization_id = 0` writes and JSON forms unchanged. Flag-on startup repeats the idempotent default-organization attribution for groups, device groups, self-service users, device tokens and deployments created after 314 (never peers), normalizes non-canonical global-staff membership (`admin`/`operator`/`auditor` rows with a non-zero `organization_id` or non-empty `org_role`, preserving `group_id`) to `organization_id = 0, org_role = ''`, logs conflicting deployments left at 0 and the normalized global-staff count, and fails closed if the guard row is missing, self-service accounts remain at organization 0, or non-empty usernames lack a `username_key`; duplicate emails do not fail startup and are treated as ambiguous. Downgrade is additive: an older binary ignores the new columns/tables and writes NULL keys, `email_link_eligible = false` and peer `organization_id = 0`; re-upgrade repairs username keys via `EnsureIdentityKeys`, keeps historical eligibility, and does not auto-derive peer organization from owner/group (peers stay 0 until claimed or assigned). A flag-on downgrade is unsafe: downgrade only with the flag off or restore a backup first. See [Database support](../docs/DATABASE-SUPPORT.md#migration-mechanism).

Schema 313 adds the `organizations` root table (`id`, `name` varchar 128 not null default '', `status` int default 1, `seat_limit` int default 0, timestamps; non-unique name, index on `status`) and additive `organization_id` columns with short indexes on `groups`, `device_groups`, `users` (plus `org_role` varchar 32 default ''), `login_logs`, `audit_conns`, `audit_files`, `server_audits`, `device_api_tokens` and `device_deployments`. Schema 313 derived a peer's organization from its verified owner or device group; schema 314 adds `peers.organization_id` with ordered attribution rules (see above). Schema DDL runs outside the transaction because MySQL implicitly commits DDL. A single-transaction, marker-gated (`organization_backfill_v313`) backfill inserts the default organization without an explicit id (LastInsertId) and attributes existing groups/device_groups, non-global self-service users (`org_role = 'org_member'`), login logs by user, and client audit rows whose `registration_guid` unambiguously maps to one matched peer with one verified organization; global staff (`admin`/`operator`/`auditor`) keep `organization_id = 0, org_role = ''`, and `server_audits` stays at 0. User-owned rows without an org column derive their organization from their user. A failure inside the gate rolls back both data and the marker. Fresh installs get the default organization, its default/share groups and the global admin with `organization_id = 0, org_role = ''`; `DefaultGroupIdFor` never falls back to org 1. The 313 marker means the 313 backfill never retroactively re-attributes rows created after it; the schema-314 backfill and the flag-on startup attribution are separate documented exceptions. Downgrade is additive: an older binary ignores the new columns/tables, and rows it creates remain `organization_id = 0` on re-upgrade because the marker exists (subject to the schema-314 rules above), until explicitly assigned by a global admin (or a backup is restored). See [Database support](../docs/DATABASE-SUPPORT.md#migration-mechanism).

Schema 312 enforces existing uniqueness invariants in the database: `address_book_collection_rules` is unique on `(type, collection_id, to_id)` through `idx_ab_rules_type_coll_to`, and `user_tokens.token` / `share_records.share_token` use unique indexes with their existing names. Duplicate rules, access tokens or share tokens fail closed during preflight with an error naming the duplicate count before any DDL, preserving existing rows and schema and not recording the version; after preflight passes, legacy non-unique indexes are dropped only when still non-unique and recreated as unique by `AutoMigrate`. `server_cmd_states` gains a nullable `identity_key` (SHA-256 hex of the canonical row identity, unique index): relay-list add/remove rows include the canonical list, direction and exact option; generic add/remove rows include exact command case and option; replace rows are unique per `(target, canonical command)` ignoring option (with id-server `rs`/`relay-servers` canonicalized together). The new column is added before `AutoMigrate`, existing rows are backfilled in Go with exact-case classification, exact duplicates are deduplicated in one DML transaction keeping the highest id (the last replay value for replace rows), and the removed count is logged. Fresh installs get the column and unique index from `AutoMigrate`; retries are idempotent. The 311 migration below is not rerun as a new migration, while `ensureHotPathIndexes` still runs idempotently during migration.

Schema 311 adds indexes only, with no data transform: `login_logs` retention/range and list indexes (`created_at`, `(is_deleted, created_at)`, `(user_id, is_deleted, created_at)`), `created_at` on `audit_conns`, `audit_files` and `server_cmd_audits`, the `audit_conns` open-report match `(registration_guid, conn_id, close_time)`, `user_tokens.expired_at`, `mfa_challenges.expires_at`, address-book collection-rule ACL/list indexes (`(type, to_id, rule)`, `(type, collection_id, to_id)`, `(user_id, collection_id)`), and low-churn peer indexes `(user_id, assignment_state)` and `last_online_time`. There are no new tables, columns, constraints or row changes. The 310 migration below is not rerun by it.

Schema 310 adds the `software_releases` table: the administrator-approved client version per `(channel, platform)`, with a unique `(channel, platform)` index and the immutable approval snapshot (`app_name`, `preset_id`, `settings_fingerprint`, `build_id`, `version`, `published_digest`, `assets_json`, state and approval/revocation metadata). `assets_json` is `LONGTEXT` on MySQL (its accepted bound is 4 MiB, above MySQL `TEXT`) and `TEXT` elsewhere. It is a table addition only with no data transform; no successful build is advertised until an administrator approves it. The 309 migration below is not rerun by it.

Schema 309 replaces `users.is_admin` with `users.role` (`admin`, `operator`, `auditor` or `self-service`). Existing admins keep `admin`, every other account becomes `self-service`, and the legacy column is dropped; see [Roles and console access](#roles-and-console-access). The 308 migration below is not rerun by it.

Schema 308 makes an address-book peer row unique per `(user_id, collection_id, peer id)` with the `idx_address_books_user_id_collection_id_id` unique index; before the index is created, existing duplicates are collapsed to the highest `row_id` of each group. `POST /api/ab/peer/add` upserts that row instead of appending a shadow copy. The 307 migration below is not rerun by it.

Schema 307 widens the stored audit file columns (`audit_files.path`, `audit_files.info`) to `text` so MySQL holds the bounded request-side values (path up to 1024 bytes, info up to 4096 bytes) that strict mode rejects on `varchar(256)`. It is a column-type widening only with no data transform; existing rows are kept. The 306 migration below is not rerun by it.

Schema 306 adds the offline license and activation-profile tables: `licenses` (the single applied license row with its evaluated state snapshot and clock watermark) and `license_activations` (the explicit activation profile). It is a new-table addition only with no data transform; the default profile is `off`, so an existing installation keeps its behavior. The 305 migration below is not rerun by it.

Schema 305 adds `device_deployments` (one pending identity deployment per peer id: UUID and public key as hex, the requesting token id, a bounded expiry and a consumption instant) and `access_policies.require_deployment` (false by default; it gates only new registrations and enabling it does not cancel existing ones). The 304 migration below is not rerun by it.

Schema 304 adds the `device_api_tokens` table for the separate device API credential (`devices:read`/`devices:write` scopes; only the SHA-256 hash of a `dfd_` secret is stored, never the secret); it is a table addition only with no data transform. The 303 migration below is not rerun by it.

Schema 303 adds `peers.note`, the administrator-owned free-form device note; it is a column addition only with no data transform, and the 295 projection below is not rerun by it.

Schema 302 adds `access_policies.switch_bypass` (false by default; the admin API keeps it read-only); the 301 migration below is not rerun by it.

Schema 301 adds the access-policy tables `access_policies` (singleton row id 1; `unassigned` is `any`, `logged_in` or `admin_only`), `user_group_rules` (directional `from_group_id` -> `to_group_id` grant, unique per pair; the row's existence grants and there is no allow/deny flag) and `device_group_grants` (a `user` or `group` grantee of one device group, unique per group/type/id). It is a table addition only with no data transform, and it does not create the singleton row: an absent or empty `unassigned` value means uninitialized and fails closed (unassigned devices are denied) until the API initializes it from the actual HBBS `MUST_LOGIN` value (see [Access control administration](#access-control-administration)). Deleting a user group, device group or user removes its affected rules and grants in the deletion transaction. The 300 and 299 migrations below are not rerun by it.

Schema 300 adds the HBBS registration status projection `peers.hbbs_status` (NULL unknown, 0 enabled, 1 disabled) and `peers.hbbs_status_at` (the unix second it was confirmed); it is a column addition only with no data transform, and old rows stay unknown until the next projection sync. The 299 migration below is not rerun by it.

Schema 299 adds the derived HBBS presence fields `peers.hbbs_online` and `peers.last_hbbs_seen` plus the singleton `presence_snapshots` table (`synced_at`). They are written only by the projection sync from one registration snapshot instant; 0 means unknown. It is a column and table addition only with no data transform, and old rows stay unknown until the next projection sync. The 298 migration below is not rerun by it.

Schema 298 adds the `server_audits` table for server-observed audit; it is a new table only with no data transform (see [Server-observed audit](#server-observed-audit)). The 297, 296 and 295 migrations below are not rerun by it.

Schema 297 adds audit correlation and deduplication columns to `audit_conns` and `audit_files` (`registration_guid`, `source`, `nonce`, `conn_audit_ref`, `conn_id` on `audit_files`, and a unique `dedup_key`); it is a column addition only with no data transform, old rows keep a NULL `registration_guid` and are never rewritten or backfilled. The `source` column default labels those legacy rows as client reports, which is truthful because these tables were written only by the client audit endpoints. The 296 and 295 migrations below are not rerun by it.

Schema 296 adds `peers.last_sysinfo_at`, the unix seconds of the last accepted `/api/sysinfo` inventory report; it is a column addition only with no data transform, and the 295 projection below is not rerun by it.

Schema 295 derives the peer GUID projection from HBBS registrations and records each row's match/assignment state. It runs once: the schema migration records a pending marker in `data_migrations` whenever an install crosses 295, without contacting HBBS (so `config-init`/`prepare-native` succeeds before HBBS starts). The API startup gate then waits for HBBS with a bounded timeout, applies the projection when peer rows exist, and records completion in the same transaction before serving; an empty peer table completes trivially. A projection that cannot complete stops API startup and keeps the pending marker, so the next start retries it; an install that crossed 295 under the old versioned preflight is never rerun (its completion is recorded without contacting HBBS), while a pending projection left by a failed startup gate is retried on the next start. It never automatically merges or deletes ambiguous rows. HBBS paging is not a snapshot: the reported total is compared across pages and a change aborts the migration retryably, but a concurrent delete+insert with an unchanged total can still shift a window; affected rows are only quarantined, never falsely matched. `assignment_state` is 0 = none (no assigned user), 1 = unverified legacy assignment (not a permission), 2 = verified (only an explicit authoritative action sets it). Unverified assignments are not permissions: ACL must also require a matched registration (`guid` non-NULL, `match_state` matched) before considering any assignment state, so a quarantined row is denied regardless. The admin peer list accepts `match_state` and `assignment_state` filters for reviewing affected rows; the pre-ACL activation review uses the admin access report (see [Access control administration](#access-control-administration)). After startup the projection is synchronized from HBBS every 10 seconds, so the catalog projection may lag HBBS by up to one interval. The sync stores `uuid` in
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
requires a successful check that no accounts are linked to it. `webauth` is
reserved for the Web SSO handoff op and is not an OAuth provider type; creating
or updating a provider with `oauth_type: "webauth"` or an `op` equal to
`webauth` (trimmed, case-insensitive) is rejected with a bounded `101` error.
Stored provider rows with an invalid `oauth_type` or a reserved `webauth` op
remain visible in admin provider management for cleanup but are excluded from
login options and selectable sign-in method lists.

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
stored branding fields must pass validation. SQLite migration tests exist; CI
also runs targeted MySQL/PostgreSQL migration and login suites described in
[Database support](../docs/DATABASE-SUPPORT.md).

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
and builder endpoints, registration, global administrator MFA policy, the
organization administrator MFA policy (`app.require-org-admin-mfa`, catalogued
and mutable only while organizations are enabled), CAPTCHA/ban thresholds and
API session lifetime. Enabling either MFA policy requires `SECRET_ENCRYPTION_KEY`.
The catalog also supports the same-origin WebSocket gateway, trusted reverse proxy addresses, and outgoing OAuth HTTP proxy configuration without credentials. Standalone locks the gateway, direct WebSocket endpoint, reverse-proxy trust and deployment-managed API address. Legacy authenticated outbound proxy URLs are deployment-managed and redacted. Native policy, LDAP and OAuth provider editing remain in their separate mechanisms.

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
`/app/apimain reset-product-setting app.require-admin-mfa` or
`/app/apimain reset-product-setting app.require-org-admin-mfa` (or explicitly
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
