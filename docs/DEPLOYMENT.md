# Deployment and environment

DeskForge runs the ID server (HBBS), relay (HBBR), API and admin panel in one container.

**Requirements:** Linux (amd64/arm64), Docker Engine, Docker Compose v2 and curl (installer).

- **Get started:** [Install](#fresh-install) · [Network](#configuration-and-network) · [HTTPS](#standalone-https) · [Connect clients](#connect-clients)
- **Maintain:** [Updates and backups](#updates-and-backups) · [Migration](#moving-an-existing-installation) · [Troubleshooting](#troubleshooting)
- **Configure:** [WebSocket gateway](#websocket-gateway) · [2FA](#two-factor-authentication) · [Native settings](#native-runtime-policies) · [Environment reference](#environment-notes)

## Fresh install

| Deployment | Compose file | Admin URL |
| --- | --- | --- |
| Standard HTTP / external reverse proxy | [`compose.yaml`](../compose.yaml) | `http://<host>:21114/admin/` or the proxy's HTTPS URL |
| Built-in HTTPS + Let's Encrypt | [`compose.standalone.yaml`](../compose.standalone.yaml) | `https://<domain>/admin/` |

**Standard / external proxy**

```sh
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh
```

**Built-in HTTPS** (public DNS and TCP 80/443 required)

```sh
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh -s -- --domain desk.example.org
```

The installer creates missing files in `/opt/stacks/deskforge` (override: `DESKFORGE_INSTALL_DIR`), generates independent JWT/encryption keys and starts the published image.

1. Configure [client-reachable endpoints and HTTPS](#configuration-and-network).
2. Retrieve the initial admin password using the command printed by the installer.
3. Sign in as `admin` and enroll in [2FA](#two-factor-authentication). Fresh installs enable the gateway and mandatory administrator 2FA.

> [!IMPORTANT]
> Configure HTTPS before entering credentials or enrolling 2FA remotely. Back up the generated keys; never replace an existing installation's keys.

### Manual setup

1. Download [`compose.yaml`](../compose.yaml) and [`.env.example`](../.env.example) into a private directory. Use [`compose.standalone.yaml`](../compose.standalone.yaml) for built-in HTTPS.
2. Copy the template and generate separate random keys:

   ```sh
   cp .env.example .env
   chmod 600 .env
   openssl rand -hex 32
   openssl rand -hex 32
   ```

3. Set `RUSTDESK_API_JWT_KEY` and `SECRET_ENCRYPTION_KEY` to the two different values. Configure client-reachable endpoints. For HTTPS or migration, complete the corresponding setup before the first start.
4. Start and retrieve the initial admin password:

   ```sh
   docker compose up -d
   docker compose logs | grep "Admin Password"
   ```

Use sudo if required. For the standalone template, add `-f compose.standalone.yaml` to **every** Compose command. In custom deployments keep the actual Compose files and project name.

Restoring an existing installation? Restore its original `.env` and keys. The installer refuses to start when existing data/container lacks `.env` or when an existing `.env` lacks a nonblank `SECRET_ENCRYPTION_KEY`. Generate an encryption key only if the installation has never used one.

### Configuration and network

The full variable reference is [`.env.example`](../.env.example). Replace the template's localhost addresses with client-reachable endpoints. Example for standard HTTP:

```dotenv
RUSTDESK_API_RUSTDESK_ID_SERVER=desk.example.org:21116
RELAY=desk.example.org:21117
RUSTDESK_API_RUSTDESK_API_SERVER=http://desk.example.org:21114
```

For an external proxy use its public HTTPS API origin. The standalone template sets its public endpoints from the configured domain automatically.

| Port | Protocol | Purpose | Standard | Built-in HTTPS |
| --- | --- | --- | --- | --- |
| 21114 | TCP | HTTP API, admin, browser gateway | Published | — |
| 80 | TCP | ACME and redirect | — | Published |
| 443 | TCP | HTTPS API, admin, browser gateway | — | Published |
| 21115 | TCP | NAT test | Published | Published |
| 21116 | TCP/UDP | ID server | Published | Published |
| 21117 | TCP | Relay | Published | Published |
| 21118 / 21119 | TCP | Direct WebSocket endpoints | Internal | Internal |

Open required ports at the host and upstream firewall. The same-origin gateway does not require public 21118/21119. Optional [metrics](#metrics-and-health-endpoint) use operator-selected ports.

**Apply changes to `.env` or Compose:**

```sh
docker compose up -d
```

A container restart alone does not reload environment changes. Keep the same Compose files and project name.

| Persistent path / volume | Contents |
| --- | --- |
| `data/server` | Native keypair and data |
| `data/api` | API data, logs and ACME certificates |
| `data/uploads` | Persistent uploads |
| `rdgen-data` (named volume) | Default local artifact root; set `RUSTDESK_API_STORAGE_LOCAL_ROOT` for a custom path (mount it persistently) |

Keep the directory, keys and Docker access private. The installer creates new directories with mode 770, Compose files with 640 and `.env` with 600; when using sudo, new files belong to the invoking user/group.

### Artifact storage

Server data (database, configuration, logs and keys) stays on the local `data/` volumes. Client-build artifacts and update payloads live in the configured artifact store: the local `rdgen-data` directory by default, or an S3-compatible bucket when one is configured. Setting `RUSTDESK_API_STORAGE_S3_BUCKET` (or `storage.s3.bucket`) switches an unset storage type to S3; `RUSTDESK_API_STORAGE_TYPE=local|s3` selects explicitly. Local storage is the fallback only when no S3 bucket is configured.

`.env.example` documents the endpoint, region, prefix, credentials, path-style and presigned-URL settings. An endpoint is required for S3; static credentials are optional when the default AWS credential chain is available. Invalid storage values stop API startup rather than falling back silently. Startup validates configuration syntax: the endpoint and public-endpoint URL shape (an optional http/https scheme, and a host), the key prefix and the signed-URL TTL. Endpoint reachability, credentials and bucket access are validated at first use by the artifact store.

The official AWS SDK stack is always compiled into the API. S3 is selected when an S3 bucket is configured with an empty `storage.type`, or explicitly with `storage.type: s3`; `local` remains an explicitly selectable backend. A default deployment without S3 configuration stays on local storage under `rdgen-data`.

With S3, `storage.local.root` is scratch/staging space rather than the durable artifact location: the canonical output, marker and database proof are written to S3 first, and the local output directory is then removed. It is retained only while a failure leaves the publication recoverable.

The [server backup archive](#server-backup-and-restore) covers the configured local artifact root (`storage.local.root` / `RUSTDESK_API_STORAGE_LOCAL_ROOT`, default `/rdgen-data`), including a custom path. S3 is external storage: the bucket contents and client update payloads are not in the archive, the S3 local scratch root is excluded explicitly in the manifest and `RESTORE.md`, and the operator must back up the bucket separately. A custom local root must be a persistent mount available to both the backup and restore containers at the same path; restore normalizes equivalent root forms such as a trailing slash and rejects non-absolute paths, parent traversal, the filesystem root, symlink or non-directory components, and overlap with any other restore destination.

### Server address formats

ID and relay addresses (`RUSTDESK_API_RUSTDESK_ID_SERVER`,
`RUSTDESK_API_RUSTDESK_RELAY_SERVER`, `RELAY` and the public builder prefills)
accept `host` or `host:port`. Omit the port when it is the default: 21116 for
the ID server and 21117 for the relay; write `host:port` only for a
non-default port. IPv6 is accepted bare, and the client appends the default
port. When a port is given, prefer `[addr]:port`: the browser/WebSocket client
requires the brackets. An unbracketed `IPv6:port` is accepted for native
compatibility, except values matching the native client's loose IPv6-literal
shape (1-4 hex digits per colon-separated group) that are not a valid IPv6
address, such as `2001:db8:0:0:0:0:0:1:8080` or the hex-only host:port
`dead:8080`, because the native client brackets those values whole. For
stored ID or relay product overrides, a bracketed address without a port, an
empty port (`host:`), a non-IPv6 value in the loose IPv6-literal shape, and
zone identifiers (`%eth0`) are rejected; environment values are not
re-validated at startup.

Upgrade note: a stored ID or relay product override in a now-rejected form
(`host:`, `[v6]` without a port, a zoned IPv6 address, or a non-IPv6 value in
the loose IPv6-literal shape) fails API startup validation. Reset it with
`reset-product-setting` as described under
[Product configuration storage](../api/README.md#product-configuration-storage).
Existing Custom Client Builder presets or builds that store such values fail
validation when saved or built; update their ID/relay server fields to a valid
canonical form (`[addr]:port` or `host:port`).

The API server is a URL. Use `http://host:21114` for plain HTTP or
`https://host` for HTTPS. The shipped client drops a trailing `:21114` from
HTTPS URLs unless it is built with the HTTPS-on-21114 option, so do not
advertise `https://host:21114`. Other non-default ports are kept.

## Standalone HTTPS

Built-in HTTPS requires a bare public DNS hostname pointing at the server. TCP 80/443 must be free and reachable on the internet in addition to the native client ports.

### Using the standalone Compose template

For a fresh deployment use [the installer with `--domain`](#fresh-install). If only the standalone file was downloaded before an interrupted fresh install, retry the same command.

For manual setup or a switch from HTTP:
1. Download [`compose.standalone.yaml`](../compose.standalone.yaml).
2. Set `DESKFORGE_DOMAIN=desk.example.org` in `.env`.
3. If switching modes, back up and stop the old deployment; retain the directory, keys, data and Compose project name.
4. Start:

   ```sh
   docker compose -f compose.standalone.yaml up -d
   ```

### Enable TLS/ACME in an existing compose.yaml

Alternatively, enable built-in HTTPS directly in the existing standard deployment without changing the Compose project, directory or data.

1. Back up `.env` and `compose.yaml`. Set the public hostname and advertised endpoints in `.env` (replace the example domain):

   ```dotenv
   DESKFORGE_DOMAIN=desk.example.org
   RELAY=desk.example.org:21117
   RUSTDESK_API_RUSTDESK_ID_SERVER=desk.example.org:21116
   RUSTDESK_API_RUSTDESK_RELAY_SERVER=desk.example.org:21117
   RUSTDESK_API_RUSTDESK_API_SERVER=https://desk.example.org
   RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER=https://desk.example.org
   ```

2. In the existing `rustdesk` service's `ports` section, **remove `21114:21114` and add `80:80` and `443:443`**. Keep the native client ports:

   ```yaml
   ports:
     - 80:80
     - 443:443
     - 21115:21115
     - 21116:21116
     - 21116:21116/udp
     - 21117:21117
   ```

3. Confirm public DNS and firewall/NAT rules for TCP 80/443, then recreate the container from its existing deployment directory:

   ```sh
   docker compose up -d
   docker compose ps
   ```

4. Open `https://desk.example.org/admin/` and verify native and browser client connections.

> [!WARNING]
> Setting only `DESKFORGE_DOMAIN` is not enough. The API switches to ports 80/443 **inside** the container, but Docker does not publish them automatically. The container can be `healthy` with neither port reachable externally.

### Certificate lifecycle and returning to HTTP

- The first TLS connection obtains the Let's Encrypt certificate; renewal is automatic. Certificates persist in `data/api/acme/`.
- Port 80 handles challenges and redirects. Port 21114 is not served in built-in HTTPS mode.
- HTTPS mode and hostname are deployment settings (not GUI-editable). Built-in HTTPS forces the gateway and locks deployment-managed connection settings.
- For updates, retain the active configuration and run the installer without `--domain` (fresh installs only).
- To return to HTTP, stop the deployment, unset `DESKFORGE_DOMAIN`, restore the standard Compose file/port mappings and client-reachable endpoints, then start with the same project and data. Previously saved overrides can take precedence again; verify effective endpoints.

## Connect clients

| Native client field | Example (HTTPS) |
| --- | --- |
| ID server | `desk.example.org:21116` |
| Relay server | `desk.example.org:21117` |
| API server | `https://desk.example.org` |
| Key | Contents of `data/server/id_ed25519.pub` |

The personal/shared address-book API is always enabled (existing entries and tags are retained). See [native address books](../api/README.md#native-address-books) for compatibility.

## Web client

Open `/webclient/` on the public API origin. Enabled by default; change under **Server settings → General**, save and apply (fallback: `RUSTDESK_API_APP_WEB_CLIENT=1` or `0`). Disabling removes browser sessions and gateway routes, not native access.

When the peer offers a WebRTC answer, the browser first tries a verified direct
path with a bounded deadline and falls back to the WSS relay when the ID server
offers one. HBBS answers STUN on its UDP port when `STUN=Y`, which the browser
uses for ICE (it never contacts public STUN servers). In the same-origin WS
gateway deployment, `STUN=Y` also configures `stun:<public-origin-host>:<HBBS
UDP port>`; the public origin host must serve and forward the ID server UDP
port (the standalone Compose file publishes `21116/udp`). With `STUN=N` or
unset, gateway mode configures no STUN server, so ICE gathers no
server-reflexive candidates and relay remains the fallback. When the web client
is reached through a TLS reverse proxy without the same-origin WS gateway
marker, the derived STUN port may not answer; ICE then has no server-reflexive
candidates and the WSS relay remains the fallback. Only the browser's ICE uses
this HBBS STUN endpoint in gateway mode; a native RustDesk host keeps its own
ICE/STUN configuration.

Acceptance evidence, the live-peer matrix and the rollout/rollback steps are
in [WebRTC acceptance](WEBRTC-ACCEPTANCE.md).

## Organization portal

Organization administration is **disabled by default**
(`app.organizations-enabled`; environment fallback
`RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=false`). The schema stays at version
313 and enabling the flag adds no migration, OpenAPI change or new environment
setting. With the flag off, the organization routes are not registered,
existing routes and single-tenant behavior for valid flows are unchanged (the
flag-independent collection/tag ownership and preload guards apply), and
authenticated requests record only bounded, throttled shadow counters with
fixed route templates (never usernames, organization names, email, tokens, IPs,
request bodies, query strings or raw URLs); `rows_would_filter` stays `0`
because the flag-off shadow is an observation control that does not traverse
converted scoped handlers and is not used as Stage 4 isolation proof. See the
authoritative
[organization portal contract](../api/README.md#organization-portal) and
[data-plane isolation and attribution](../api/README.md#data-plane-isolation-and-attribution)
for the route list, scope model and shadow counters.

### Before enabling the flag on an existing installation

Back up the database before changing the flag. An organization-zero non-global
self-service account (`organization_id = 0`, empty or invalid `org_role`) is a
server-level legacy account, not a member of any organization: while the flag is
off it keeps legacy behavior; with the flag on, organization-scoped native and
admin middleware reject it fail-closed until the account is re-provisioned or
recreated in an organization. Global staff with `organization_id = 0` remain
global and allowed. Stage 4 has no in-product organization assignment for
organization-zero accounts. Before enabling
`RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=true` on an installation that ran with
the flag off (or after a downgrade or an older binary), identify
organization-zero self-service accounts through the legacy global-admin
directory or a backup, then delete and recreate them as organization members
(with the flag on, a new account created through the legacy global-admin route
takes its membership from its selected organization-owned group), or plan a
data migration with a backup. Public self-service registration
stays closed while the flag is on. Schema 313 is additive: an older binary
ignores the new tables and columns, and rows it creates remain
`organization_id = 0` on re-upgrade.

When `RUSTDESK_API_APP_ORGANIZATIONS_ENABLED=true`:

- **Organization CRUD and lifecycle:** a global administrator can list, create,
  inspect, update and disable organizations through the
  `/api/admin/organization/*` routes. Names are trimmed and must be 1–128
  characters; `seat_limit` must be non-negative; creation provisions the
  organization's default and share groups transactionally and starts empty.
  Updates change name, `seat_limit` and/or status (`0` disabled, `1`
  enabled/re-enabled). Disabling revokes non-global member sessions/tokens and
  the organization's device API tokens and deletes unconsumed deployments in
  the same audited transaction, serializing with concurrent login, deploy and
  CLI requests; its member-token cleanup locks global administrators, then
  organization administrators, then all organization-associated rows in
  ascending id order so role changes leave no scan gap; re-enabling uses
  update with status `1` and restores neither revoked tokens nor deleted
  deployments. Disabled organizations reject new
  sign-in and existing access until re-enabled, and organization-owned share
  capabilities fail closed; global staff are never treated as organization
  members and are not revoked. Every mutation writes a bounded server-observed
  audit entry with no organization or request names and no credentials,
  including the acting account's operator name snapshot. See the
  [organization portal contract](../api/README.md#organization-portal) for the
  routes, guards, error envelopes and audit rules.
- **Data-plane isolation and attribution:** with the flag on, native `/api`,
  personal `/my/*`, address-book, ACL, device-token, share-capability,
  login-log and audit surfaces apply the persisted-principal organization
  scope; global staff keep the global legacy view. Organization scope requires
  an enabled organization; foreign and missing objects share each operation's
  response (the admin not-found/invalid denial, or the shared `Operation failed`
  on personal peer session revocation), flag-on personal batches containing any
  foreign or missing id are rejected whole before mutation, mixed-organization
  service batches are rejected whole, and organization-zero non-global
  self-service accounts are denied on scoped surfaces. The documented
  scope-resolution failure responses apply to the scope middleware; after it
  passes, handlers and services reuse the stored request principal. With the
  flag on, the personal mutation handlers listed in the
  [data-plane contract](../api/README.md#data-plane-isolation-and-attribution)
  return bounded `503` `AuthDatabaseUnavailable` admin envelopes for
  request-path database failures without raw driver or SQL text, except that
  the address-book batch-from-peers quota pre-check keeps its pre-existing
  bounded `500` internal entitlement-check response; other list and legacy
  handlers retain their handler-specific responses, and there is no universal
  bounded-5xx mapping for request-path database failures.
  The authoritative scope, attribution, availability, collection/ACL, login-log,
  client-audit and share-capability contract is
  [data-plane isolation and attribution](../api/README.md#data-plane-isolation-and-attribution).
  Address-book creation and update collection-owner validation (creation locks
  referenced collections in ascending primary-key order after owner locks and
  rolls back a rejected batch), collection ownership
  immutability/owner-scoped child deletes, the personal-tag collection-ownership
  rule and caller-owned collection preloads for personal tag and address-book
  lists apply regardless of the flag (valid flag-off single-tenant flows are
  unchanged). Admin/my address-book create handlers return bounded `Item not
  found` for a missing or removed non-zero owner, `Params error` for invalid
  data or invalid collection ownership, and `Item exists` for duplicates;
  flag-on batch creates roll back atomically, my flag-off `batchCreateFromPeers`
  stops at the first mapped failure, admin flag-off batch handlers keep per-row
  failed counts, and genuine database failures retain the flag-on `503` and
  flag-off legacy mappings; see
  [native address books](../api/README.md#native-address-books).
  Personal My Devices session revoke routes
  (`/api/admin/my/peer/delete` and `/batchDelete`) address only caller-owned
  peer rows regardless of the flag; foreign and missing rows share the bounded
  `101` `Operation failed` response (not a distinct not-found response), mixed
  batches roll back as a whole, and audit entries carry no foreign peer GUID.
  A failed batch writes one failure entry per unique requested row; when peer
  attribution or snapshot lookup is unavailable, the fallback entry uses the
  requested row number as `object_id`, organization 0 and no GUID.
- **Device tokens and deployments after upgrade:** existing device API tokens
  and deployments stay `organization_id = 0` after upgrade and are legacy
  server-scoped credentials, not wildcards: they cannot operate on an
  organization-owned peer, user or group. With the flag on, every device token
  creation path validates and locks the persisted enabled operator inside the
  write transaction and uses that locked row for `CreatedByUserId` and audit
  attribution; caller-supplied role, status, username, organization and
  organization-role fields are never trusted. Global-scope creation
  (`CreateForScope(Global)` and legacy `Create` for global staff) requires an
  enabled global administrator or operator and creates an organization-zero
  token; legacy `Create` for a non-global organization administrator creates a
  token bound to its enabled organization. Organization-scoped `CreateForScope`
  requires an enabled target organization and either an enabled global
  administrator or that organization's enabled self-service `org_admin`;
  auditors, organization members, global operators on organization scope,
  foreign-organization, disabled, missing, demoted, deleted and invalid-role
  accounts reject before any token row or creation audit. Organization-bound
  creation locks the organization row before the operator account row and
  revalidates both; global creation locks only the operator row. These locks
  serialize with organization disable (which locks the organization row before
  its device-token and member rows) and with account disable, demotion and
  deletion on the target account row; a create that commits first is revoked by
  disable, while a disable or account mutation that commits first makes the
  create reject. Flag-off behavior, including legacy nil/unpersisted operator
  attribution, is unchanged. Organization-bound deployments carry the token
  organization. Deployments keep one row per peer
  id: consumed or expired rows are unusable and retained until the next
  deployment of that id replaces the row with a fresh tuple and 24-hour TTL
  (expired rows are also removed by the retention maintenance pass); token
  revoke or organization disable deletes
  unconsumed rows. With the flag on, deploy locks and re-checks the persisted
  token row inside its transaction, serializing with token revoke and
  organization disable cleanup; a missing, unreadable, revoked/expired or
  non-nil token with id `0`, a token of a disabled organization, or a
  caller-supplied non-zero token organization disagreeing with the persisted
  row, fails closed as `SERVER_ERROR` with no deployment write. Pre-transaction
  failures write a `result=failure` audit entry; a deployment transaction
  failure (including the in-transaction token re-check) writes an ambiguous
  best-effort entry (`result=unknown` with `reason=rollback_unconfirmed`, or
  `reason=commit_unconfirmed` when only the commit acknowledgement was lost),
  following server-audit failure-result semantics, and the persisted
  organization is authoritative. With the flag on, loopback `deploy-policy` and
  v1 `deploy-consume` share consume rules and token locking: consumption
  validates and locks the deployment row's persisted token before locking the
  deployment row (serialized with token revoke and organization disable); a
  missing/deleted, revoked/expired, organization-mismatched or
  disabled-organization token, or an organization-owned row with `token_id = 0`,
  denies without consuming the row, writing a consume audit or issuing a
  receipt; legacy organization-zero `token_id = 0` rows and flag-off behavior
  are unchanged. Only `deploy-consume` may issue a grant (16-byte GUID plus v1
  receipt) after a confirmed committed consume of an organization-bound row
  (`organization_id > 0`, not Auto mode, flag-off or organization-zero); no
  receipt is issued on denial, rollback or an unconfirmed commit. The updated
  HBBS stores the receipt in `peer.info` JSON field `deploy_receipt` with the
  exact grant GUID on a new registration and serves it through
  `peer-deploy-receipt 1 <guid>`; no schema 313 change and no public
  HTTP/native/`peer-get`/`peer-list` wire change. Deploying an existing unowned
  registration with an organization-bound token or claiming an unowned peer by
  CLI requires a valid receipt whose GUID matches the captured registration,
  whose organization matches the token's nonzero organization and whose
  projection row has the same GUID and `match_state=matched`; missing, invalid,
  mismatched or old-HBBS proof fails closed (`ID_TAKEN`, or CLI
  `device: registration not found` with a rejected `registration_not_found`
  audit and NULL `object_guid`). Owned/group-attributed peers and existing
  assignments/access remain valid; legacy organization-zero tokens retain CLI
  access without a receipt only to explicitly organization-zero owned or
  device-group-attributed peers but cannot claim or assign unowned peers by
  deployment or CLI; old consumed rows without a receipt grant no claim right
  (a new deployment/receipt or an administrator is needed). The receipt lives
  while its registration GUID lives (surviving rename, key change, deployment
  row replacement/deletion) and disappears on
  registration deletion or field loss (downgrade/corruption). Organization
  claim/assignment by deployment requires HBBS and API updated together: old
  HBBS handles legacy `deploy-policy` byte-compatibly but issues no receipt;
  new HBBS calls `deploy-consume` for every genuinely new registration, so new
  HBBS with old API leaves it unanswered and fails closed as `NOT_DEPLOYED` for
  all new registrations, including Auto mode (`require_deployment` off) and
  flag-off, until both sides are updated; new API reading old HBBS receipts
  fails closed. Ordinary registration and flag-off behavior on the updated pair
  are unchanged, with no consumed-row fallback. See the
  [device deployment](../api/README.md#device-deployment) and
  [Internal policy channel](../api/README.md#internal-policy-channel)
  contracts.
  Cross-organization deploy and CLI actions write no peer or deployment row;
  deploy answers `ID_TAKEN` or `SERVER_ERROR` as specified in the API contract,
  and organization-boundary
  CLI peer denial renders as a missing projection (`device: registration not
  found` with a rejected `registration_not_found` audit). CLI username lookup
  follows database equality/collation on the locked account (MySQL
  case-insensitive; SQLite/PostgreSQL exact). With organizations enabled and
  commercial enforcement active, an enforced `expired` license after grace
  blocks new and replacing organization-bound deployments (`SERVER_ERROR`
  without writing a row or a successful `device_deploy` audit; a live
  same-tuple repeat and a matching HBBS registration still answer `OK`, and
  Auto mode with `require_deployment` off answers `NOT_ENABLED` without
  writing), organization-owned deployment consumption (`deploy-policy` /
  `deploy-consume`; denied without consuming, writing a `device_deploy_consume`
  audit or issuing a receipt; Auto mode with `require_deployment` off stays
  allow and writes nothing), and CLI changes
  that add `managed_devices` or `assignments` (rejected without changing the
  peer or writing a success audit, the failure audit carrying
  `cause=license_expired`). Metadata-only CLI changes, clears/unassigns and
  repeats with no positive delta stay allowed; active, grace, profile-off,
  flag-off and organization-zero legacy cases are unchanged, and existing
  devices, assignments and sessions are not revoked. The CLI is bound to the
  token organization and does not consult `require_deployment`. To enable a
  second organization, a
  global administrator creates it, provisions its members, and issues
  organization-bound device tokens through the service-level `CreateForScope`
  path using an enabled global administrator or that organization's enabled
  `org_admin`; no HTTP route exposes `CreateForScope` yet. Full token creation,
  deployment, loopback consume, CLI and serialization behavior is in
  [device credentials and assignments](../api/README.md#data-plane-isolation-and-attribution),
  [Device deployment](../api/README.md#device-deployment) and
  [Internal policy channel](../api/README.md#internal-policy-channel).
- **OAuth, LDAP and default groups:** public registration
  (`POST /api/admin/user/register`) is closed with the existing
  `RegisterClosed` response and creates no user. New OAuth/LDAP accounts go to
  the lowest-id (default) organization as self-service `org_member` with that
  organization's `DefaultGroupIdFor` group; the default organization and its
  default group must exist and be enabled, with no fallback to group 1 or
  another organization. In the flag-on OAuth path, the provider email is used
  for LDAP lookup and existing-account linking only when verified; an unverified
  or empty email creates a new OAuth-identity account without directory lookup
  or linking and is not stored on the new account or its `UserThird` row (empty
  email is valid). A verified provider email is stored and used as before, and
  the LDAP directory email remains trusted when provisioning from the directory
  profile. Historical accounts whose `users.email` was stored without
  verification by older versions (legacy OAuth or self-service before the
  verified-email and self-service hardening) remain valid targets for
  verified-email OAuth account linking. Under the current flag-on behavior, no
  new unverified email sources exist: self-service cannot change email,
  unverified OAuth provisioning stores no provider email, and account email
  writes are limited to administrator routes, trusted LDAP provisioning/sync
  and flag-on verified OAuth provisioning as already documented. Before or when
  enabling organizations, review and clean existing account emails as a flag-on
  rollout check; no automatic migration or cleanup is performed.
  With a verified email and a matching LDAP directory user but no
  local candidate, the directory profile is provisioned under the directory
  username when it is valid under the organization 2-32 rune rules and
  canonicalization changes case only (for example `Alice` to `alice`), with
  `UserThird` in the same transaction and normal expiry/seat/global quota
  rules. A directory username that requires non-case formatting (for example
  ASCII-space removal, so `al ice` differs from `alice`) is not canonicalized:
  new-account OAuth LDAP provisioning rejects it with `OAuth account link
  rejected`, and LDAP login uses the raw directory username. The case-only rule
  is shared with OAuth candidate resolution, directory profile refresh and LDAP
  login: lookups use indexable `username = ?`/`IN ?` candidate queries followed
  by exact Go matching on the stored username; case-folding names always run a
  bounded keyset fallback scan (`id > ? ORDER BY id ASC LIMIT 128`,
  deduplicated, stopping early on a second exact match) on every dialect and
  collation, including MySQL `_ci` collations (which do not equate every case
  pair Go folds, such as `ß` and `ẞ` in `utf8mb4_general_ci`), and raw-only
  exact lookups stay candidate-query-only. Canonical case-only names match
  Unicode-lower exact without accent or space folding (reusing and refreshing a
  legacy raw-cased local account instead of duplicating it; matching two
  different accounts or a local-password account fails closed); raw-only names
  require exact byte equality (for example `é va` vs `e va`), flag-off legacy
  formatted/raw reuse uses exact Go matching for the formatted and raw names,
  and the locked account recheck locks only the target primary key before
  applying the matcher. Case-folding lookup cost is an O(N) batched scan of
  `users` on every dialect and collation, including MySQL `_ci` (no schema or
  functional index guarantees every accepted case variant). This model works
  with MySQL legacy latin1 storage. For username-based LDAP login/sync, an exact
  raw-named local account is reused
  and refreshed even when a separate stripped-canonical account exists (normal
  local-password conflict still applies); only when no exact raw account exists
  does the stripped-canonical
  conflict fail closed (`LDAP username conflicts with an existing local
  account`), using a Unicode-aware keyset-batched scan in Go with early exit
  across engines. Account creation uses a process-local mutex for
  exact-candidate lookup and insert serialization and rechecks the stripped
  conflict in the transaction/quota section immediately before insert (shared
  by strict LDAP login and flag-off OAuth+LDAP legacy mapping; not a
  cross-process database creation lock); both distinct accounts may coexist
  safely through exact raw reuse. Verified-email OAuth linking does not
  apply the stripped-canonical conflict to a candidate matched only by the
  verified OAuth email: an existing eligible local candidate matched by the
  verified email is resolved and linked even when the directory has a colliding
  stripped-canonical username, without LDAP profile refresh or canonical
  username matching. For a raw-only directory name, LDAP username lookup
  matches only the exact raw-named account, so a separate stripped-canonical
  account enters resolution only when
  it also matches the verified email; if the verified email or LDAP username
  lookup matches more than one local candidate, resolution remains ambiguous
  and is rejected with `OAuth account link rejected`. Only the
  new-account LDAP-profile provisioning path (verified email, matching
  directory user, no local candidate) rejects a missing, empty, invalid or non-case-formatted directory
  username with `OAuth account link rejected` without creating an account or
  `UserThird` row; an existing eligible local candidate matched by the verified
  OAuth email or LDAP username is resolved and linked before the case-only
  canonical-username check under the existing-account linking rules.
  New-account OAuth provisioning creates the user and its
  `UserThird` row in one transaction; linking an existing account is separate,
  accepted only for a single valid default-organization self-service
  candidate, and resolved read-only before the link transaction. The link
  transaction's primary-key candidate locks enforce removal and eligibility of
  the locked candidates but do not gap-lock new matching rows: a concurrently
  committed new matching candidate inserted after the transaction snapshot (for
  example a MySQL `REPEATABLE READ` account in another organization with the
  same verified email, or the narrower PostgreSQL `READ COMMITTED` window) is
  not seen, so single-candidate rejection is not a general serialization
  guarantee against new matching inserts. LDAP-mapped candidate
  classification uses the exact Go identity matcher across engines;
  the link transaction revalidates exact identity, stripped-canonical username
  conflict and local-password conflict under lock, and when LDAP profile sync
  applies it refreshes the directory profile and inserts `UserThird` atomically
  in that same transaction, so any rejection leaves the profile unchanged with
  no `UserThird` write. A stripped-canonical conflict returns bounded
  `OAuth account link rejected`; candidates matched only by the verified email
  are not LDAP-mapped and remain unaffected. With the
  flag on, `POST /api/admin/user/updateCurrent` cannot change the account email:
  only a non-empty trimmed email that differs from the trimmed stored email is
  rejected with a bounded `email change requires administrator` failure without
  changing the nickname or email; an empty or omitted email, or one matching
  the trimmed stored email, updates only the nickname and leaves the stored
  email unchanged (self-service cannot clear or change the email). Flag-on
  skips email format and length validation (echoing a stored invalid or
  oversized email does not block a nickname update) while nickname validation
  is unchanged. Flag-off retains full validation, uniqueness checking and
  nickname and email editing. Account email writes are limited to administrator
  account creation/update routes (`POST /api/admin/user/create`,
  `POST /api/admin/user/update` and the organization user create/update
  routes), trusted LDAP directory provisioning/sync, and flag-on verified OAuth
  new-account provisioning (verified provider email only; LDAP directory email
  when provisioning from the directory profile).
  Expected bounded rejections (link rejection, disabled organization, username
  conflict, LDAP local-account conflict, and seat, global user quota, feature
  and license-expiry entitlement limits) render their safe public message; a
  license quota entitlement rejection renders the fixed `quota exceeded` without
  the quota name or usage/limit values. Unexpected failures render
  `OauthRegisterFailed` with causes logged server-side only. LDAP admin-group
  membership never creates administrators
  while enabled. LDAP sync updates only directory
  profile fields on a locked user row
  (last-writer-wins for concurrent profile edits), propagates update errors,
  preserves role/status/organization membership and tokens, and cannot lift a
  local block or bypass seats. LDAP case-only canonical-username lookup and
  profile refresh apply in both flag modes: case-only canonical names query
  candidates indexably for canonical and raw directory usernames, plus the
  fallback scan described above, with exact Go matching
  (Unicode-lower exact, no accent or space folding), while for username-based
  LDAP login/sync a directory username needing non-case formatting matches
  only exact raw equality and reuses an existing exact raw-named account even
  when a stripped-canonical account exists; it fails closed when only a
  stripped-canonical local account exists. Flag-off OAuth+LDAP email-based
  existing-account lookup, linking and profile refresh keep the legacy
  formatted canonical lookup and target names (including non-case formatting
  such as space removal), using the formatted/raw candidate query plus the
  fallback scan and exact Go matching for the formatted and raw names, so a
  matched directory user such as `Alice LDAP` or `al ice` finds, reuses and
  refreshes the existing legacy canonical local account; new-account creation
  uses the legacy formatted target (falling back to raw when invalid) and
  shares the process-local create mutex and the quota-section stripped-canonical
  conflict recheck with strict LDAP creation, so a stripped-canonical conflict
  fails closed instead of provisioning that username. When the existing
  local account is exactly the raw directory-named account for a raw-only
  name, flag-off email sync preserves that raw username instead of renaming it
  to the stripped legacy canonical target (legacy canonical reuse/refresh and
  legacy provisioning unchanged). Flag-on
  verified-email OAuth linking remains unchanged as described above and new
  flag-on OAuth LDAP provisioning still rejects non-case-formatted directory
  usernames with `OAuth account link rejected`. Flag-off legacy simple/case
  behavior still finds and refreshes an existing raw-cased/local account
  instead of duplicating it. Flag-off registration, LDAP and OAuth keep
  legacy single-tenant behavior, including directory role/status
  synchronization, unverified-email storage and unverified-email account
  linking; `POST /api/admin/user/updateCurrent` retains full validation,
  uniqueness checking and self-service nickname and email editing.
  Exact provisioning, rejection and transaction rules are in the
  [organization portal contract](../api/README.md#organization-portal).
- **Legacy global-admin user creation:** with the flag on,
  `POST /api/admin/user/create` (and `UserService.Create` for self-service
  accounts) derives membership from the selected group. The group must exist
  and belong to an existing enabled organization; the account keeps `group_id`
  and submitted profile fields, is stored with `organization_id` from the
  group, `org_role = org_member` and `role = self-service`, and ignores injected
  `organization_id`/`org_role` values. The quota-locked transaction locks the
  organization row, revalidates the group and checks the enabled status,
  enforced license expiry (grace and profile `off` allowed), seat limit and
  global `users` quota before insert. An enforced expired license causes the
  HTTP `multi_user` feature guard on `/api/admin/user/create` to reject earlier
  with bounded `402 feature_not_included`; a direct service call or a request
  that reaches provisioning is rejected by the transaction with
  `402 license_expired`. In both cases no account is created. Any rejection
  uses bounded responses (`402`/`409` entitlement envelopes for
  license/quota, validation code `101` for invalid groups or fields). Global
  staff roles (`admin`, `operator`,
  `auditor`) created through the legacy route remain global
  (`organization_id = 0`, empty `org_role`), keep `group_id`, are not subject to
  seat or organization-expiry limits and keep the existing global `users` quota
  path. With the flag off, legacy creation including absent organization fields
  is unchanged. Schema 313 and OpenAPI are unchanged.
- **Organization portal reads and user administration:**
  `GET /api/admin/org/current`, `/api/admin/org/license`,
  `/api/admin/org/users` and `/api/admin/org/dashboard` provide read-only
  organization views; `POST /api/admin/org/users/create`, `/update`, `/status`,
  `/delete` and `/changePwd` manage organization members. An `org_admin`
  addresses only the organization stored on its own account; a global
  administrator selects an existing enabled organization through the validated
  `org_id` query parameter (missing, invalid or disabled selections are denied;
  there is no all-organizations mode). Global operators/auditors, `org_member`
  accounts and anonymous requests are denied. The user mutations require the
  `multi_user` feature unless the activation profile is `off`; `/org/users`
  reads are not gated. Seats count only enabled self-service organization
  members (`org_admin` and `org_member`), while the global license `users`
  quota counts every user row and remains authoritative. Disabling a member,
  default delete, permanent delete, password reset and organization role
  changes revoke target sessions/tokens in the same transaction; default delete
  keeps the account and owned data disabled, while `permanent: true` refuses
  verified device assignments, rechecks under locking and deletes the member's
  owned rows, tokens, MFA and third-party bindings. With commercial enforcement
  active, an enforced expired license rejects all five mutations with
  `license_expired` before the feature check, a missing feature remains
  `feature_not_included`, `grace` stays allowed, and profile `off` ignores a
  stored expired license. See the
  [organization portal contract](../api/README.md#organization-portal) for the
  full route, guard, error, license and audit rules.
- **Stage 5 boundary:** scoped service helpers for login logs and client/server
  audit history are the Stage 5 wiring contract; no organization UI or
  organization-scoped log/audit routes are exposed yet. Existing global-admin
  and personal routes retain their guards and response shapes; scoped behavior
  and fail-closed organization-zero denial are described above. No new
  environment variable or schema migration is added.

## WebSocket gateway

The same-origin gateway proxies `/ws/id` and `/ws/relay` to local HBBS/HBBR. HTTP uses WS, HTTPS uses WSS. Native client ports are unchanged.

In standard mode, select the WebSocket mode, direct endpoint and trusted proxies in **Server settings → Connection**, save and apply (API-only restart). Saved settings override deployment fallbacks; Reset restores inheritance. Built-in HTTPS forces the gateway and locks these settings. The settings page offers local TLS/DNS and gateway checks where applicable; verify public reachability separately. See [product configuration storage](../api/README.md#product-configuration-storage).

### External reverse proxy

Leave `DESKFORGE_DOMAIN` unset.

- Terminate TLS at the proxy and forward the entire host to HTTP 21114, preserving Host and WebSocket upgrades.
- Configure actual trusted proxy IPs/CIDRs (fallback: `RUSTDESK_API_GIN_TRUST_PROXY`); without trust, clients behind it share the proxy's IP for security limits.
- Restrict backend access and keep interactive web-login middleware off protocol WebSocket routes.
- Configure trust before upgrading deployments that relied on implicit trust.

### Direct WebSocket endpoints

For distributed HBBS/HBBR or dedicated endpoints, select Direct in the GUI (fallback: `DESKFORGE_WS_PROXY=0` or unset). Publish TCP 21118/21119 if clients reach local listeners directly. HTTPS requires TLS on both endpoints; configure the reachable direct WebSocket endpoint (fallback: `RUSTDESK_API_RUSTDESK_WS_HOST`).

### Existing deployments

To migrate from direct endpoints to the gateway, configure the proxy first, select Gateway (or set `DESKFORGE_WS_PROXY=1` before upgrading a legacy deployment without saved overrides), then verify browser connectivity before removing direct WS port mappings. Keep mappings if still using direct mode.

## Updates and backups

**Before updating**, make a consistent backup (stop the service or use a consistent database backup):

- `.env` and Compose files, including original JWT and encryption keys.
- `data/server`, `data/api` (including ACME certificates), `data/uploads`.
- The Compose project's local artifact root (`rdgen-data` named volume or the volume mounted at the configured `RUSTDESK_API_STORAGE_LOCAL_ROOT`).
- Any external database.
- When artifact storage uses an S3-compatible bucket, back up that bucket and its client update payloads separately. The server backup archive and the local artifact root do not include S3 contents; the local scratch root is excluded explicitly. See [Artifact storage](#artifact-storage).

The default API SQLite database `data/api/rustdeskapi.db` uses WAL mode, so
`data/api/rustdeskapi.db-wal` and `data/api/rustdeskapi.db-shm` are part of
its live state. Stop the service before copying `data/api` (for example
`docker compose stop`), or use a SQLite-aware online backup that includes the
WAL contents. A direct file copy while the API is running can miss committed
transactions still in `-wal`. When copying the files after stopping the
service, copy the `.db` and both sidecars together; when restoring, restore the
set together and remove stale sidecars if you replace the database from a
single-file backup.

Keep backups private. Check [credential migration](#credential-migration), [retired configuration](#retired-configuration) and schema compatibility.

From the existing directory with the current project name and files:

```sh
docker compose pull
docker compose up -d
docker compose ps
docker compose logs --tail=100
```

Use the same Compose file selection for every command. Check health, admin access and client connectivity. Review upstream Compose changes separately. Alternatively, rerun the installer **without** `--domain`.

<details>
<summary>How the installer preserves existing deployments</summary>

- Existing container labels identify the Compose project, directory and ordered files. Without a container, explicit `COMPOSE_FILE` (shell before `.env`) wins over default discovery, including overrides. A lone standalone file is selected automatically; conflicting configurations require explicit selection or recovery.
- New template options are appended as comments only after a successful update, without replacing existing active/commented keys. A private mode-600 `.env.bak.*` is created only when options are added.
- Failed template downloads or unsafe updates leave existing values unchanged; symlinked/hardlinked `.env` files are skipped.
- Existing Compose files, data, keys and permissions are preserved. Restore missing original configuration rather than starting a new project.

</details>

**Rollback:** pin the previous image version or digest. If the upgrade migrated the database, stop the new deployment and restore matching pre-upgrade data, config and named-volume backups before starting the previous image. Do not assume older binaries can read a newer schema.

### Explicit host upgrade

For a standard Compose deployment (the shipped `compose.yaml` or `compose.standalone.yaml` and service `rustdesk`), `install.sh --upgrade` is the explicit host upgrade flow. Nothing runs automatically: there is no background check, no scheduled update and no telemetry. The installer reuses its existing deployment discovery for the Compose project, directory and ordered files.

```sh
# Read the plan (dry run; default without --apply). Nothing is written or restarted.
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | \
  sudo sh -s -- --upgrade --version v1.2.3

# Apply explicitly after reviewing the plan, release notes and advisories.
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | \
  sudo sh -s -- --upgrade --version v1.2.3 --apply
```

`--version vMAJOR.MINOR.PATCH` selects the target release tag (a canonical stable tag); omit it to resolve the newest stable release through the published `latest` metadata URL, then pin every subsequent request to the resolved tag. `--dry-run` is accepted as an explicit alias for the default read-only plan. The plan and apply are non-interactive.

**The plan is read-only.** It never writes a deployment file, pulls an image or starts/stops a container. Its only network reads are the tag-pinned release metadata, `.env.example` and Compose template from GitHub, plus the previous release's metadata when the running version is known so an unmodified older Compose template can be recognised. It prints:

- the target tag, version, commit, repository, image tag and digest, release notes link and advisories;
- current deployment project, directory, ordered Compose files, current image/digest and version if determinable (otherwise unknown);
- the Compose decision and unified diff (see below);
- target `.env.example` keys absent from the local `.env` (presence uses the installer's existing counting rules, including commented/exported keys and Compose's colon form — values are never printed);
- target `database.schema_version` and irreversible migrations, with the warning that migrations run automatically at API startup. The live database schema is not read and is reported as unknown;
- the required pre-upgrade backup and its destination, the apply steps, and the rollback steps that will be printed.

**Compose decision matrix.** The managed file is the deployment's standard Compose file; additional files such as operator overrides are left untouched.

| Local managed file | Plan decision | `--apply` |
| --- | --- | --- |
| Matches the target tag template exactly | No change | No write |
| Matches the previous release's template | Safe to update; shows old → target diff | Replaces it with the target template after backup and a last-moment unchanged check |
| Customized or unknown | Shows unified diff against the target template; never overwrites | Keeps it unchanged only when the target template is proven identical to the previous release template and the image reference is compatible; otherwise refuses before any change and asks you to merge manually |

A symlinked, hard-linked, missing or ambiguous managed Compose file, or a non-standard custom Compose file, is treated as customized/unknown and never overwritten; apply stops before changes for those cases. The target template may add mounts, ports or trust changes only through this explicit reviewed replacement; customized files are never changed silently.

**Environment additions.** Keys present in the target tag `.env.example` but absent from local `.env` are listed in the plan. Apply appends them as inactive `#` comments only, with the same private `.env.bak.*` backup and unchanged active values as the installer. Values, secrets and feature toggles are never activated. A hard-linked `.env` is not modified (the plan and apply report it as skipped); a symlinked `.env` is refused before planning.

**Backup is required before changes.** Apply runs the deployed image's `apimain backup --out -` through the existing server backup service, before stopping, recreating or pulling anything. The backup service produces the complete archive; the host checks that the command succeeded, the captured file is non-empty and it starts with a ZIP local-file header, failing closed otherwise. The archive is written to:

```text
<install dir>/data/backups/upgrade-<target-tag>-<UTC timestamp>/server-backup.zip   (mode 0600)
```

alongside private mode-0600 copies of `.env` and the Compose files in `files/` and `rollback.txt` metadata. `--skip-backup` is the explicit override; it skips only the archive and is reported in the warning, the final report and the rollback instructions. If the backup command, archive or copy cannot be produced, apply fails closed before any other change. A release older than the local `apimain backup` command cannot produce the archive and therefore fails closed; create a backup with the existing procedure first and use `--skip-backup` explicitly if you choose to proceed without the automatic archive. The archive covers the same data as the admin export: the environment, configuration, database snapshots/logical dumps, server keys, local data volumes including the configured local artifact root and deployment files when `/deployment` is mounted. S3 artifact storage is not included and must be backed up separately; the S3 local scratch root is excluded explicitly.

**Image, verification and rollback.** Apply validates `.env` prerequisites and Compose configuration before any change, then pulls the exact target `repository@sha256:<digest>` (or exact tag when a digest is absent), verifies the pulled image and tags it to the image reference the deployment's Compose file uses (`:latest` and `:stable` are floating; a matching target tag is accepted). A local Compose image pinned to a different tag, digest or repository refuses before changes. The existing Compose project identity and recorded file set are preserved. After `compose up --no-build -d`, apply polls container health and the served `/api/version`; when available it also verifies the public commit/stable marker from `/api/admin/config/admin`. It bounds the wait (180 s), fails with diagnostics instead of rolling back automatically, and reports the target schema expectation honestly (verify the live schema with `apimain config-doctor` or the Admin UI).

Apply prints concrete manual rollback instructions: the previous image reference/ID/digest, the backup archive path and restore commands, the `.env`/Compose copies, and the target schema. If a schema migration ran, restore the pre-upgrade backup before starting the previous image; re-pinning the previous tag alone is not sufficient because older binaries may not read the newer schema.

**Limits.** Standard Compose deployments only (service `rustdesk`); custom Compose files are never rewritten. Verification assumes the standard published ports for the service: `21114` for HTTP mode and `443` for built-in HTTPS, discovered with `docker compose port`; a custom service name or unpublished/renamed port makes verification fail closed with diagnostics. A host SHA-256 utility (`sha256sum`, `shasum` or `openssl`) is required to verify tag-pinned templates against the release manifest; if none is available the command fails closed. External databases are included in the backup archive as logical dumps using the clients in the image, and the target must keep its connection settings. S3 buckets and client update payloads stored there need separate backup; the configured local artifact root is included when it is mounted in the container. No automatic rollback is performed. A customized Compose file that lacks an upstream template change can be kept unchanged, but its image reference must still be compatible.

### Upgrade discovery

DeskForge can tell an operator what a newer release would change **without touching the deployment**. Discovery is read-only: it never rewrites a file, never changes the configuration and never sends telemetry. There is no automatic update, no background request and no call home.

#### The doctor report

`GET /api/admin/config/doctor` (administrator only) returns the report of the running deployment. The same report is available locally, without a database and without the console:

```sh
apimain config-doctor            # human-readable report
apimain config-doctor --json     # machine-readable report
```

The same report and explicit update check are available in the Admin UI at **Server > Upgrade** (`/admin/server/upgrade`). The page never checks for updates on load; it shows the build and schema identity, environment presence (never values) and the findings. The server-generated report text is English only: localizing diagnostics is an accepted limitation, and the Admin UI adds its own presentation.

The report covers:

- **Build identity** - the version, commit and channel marker of the running image, and the schema version this build expects next to the version the database records.
- **Environment presence** - whether each tracked operator setting is set. Only presence is reported: a value is never returned, and no secret value appears in the response, the logs or the command output.
- **Disabled optional features** - the backup export, the artifact storage mode (local storage including a custom root is covered by the server backup archive; S3 is external and reported as excluded), the commercial licensing state, the native metrics and STUN endpoints, the browser client, the WebSocket gateway and the administrator two-factor policy. A finding carries a `hint` naming the environment setting to change only when an operator action exists; a purely informational finding may have none. A finding that describes one effective setting names where that value came from (`deployment`, `env`, `override` or `default`), so a saved product override is never reported as a deployment value.
- **Deployment checks** - the read-only deployment mount (without it the backup archive contains neither `.env` nor the Compose files), listener ports (an invalid port setting, or a metrics port that reuses the API HTTP port, HBBS or HBBR with their derived NAT-test and WebSocket ports, or the internal policy port `21120` by default), and the schema state (pending, ahead of this build, or unknown).

`apimain config-doctor` exits 0 when the report was produced without an error-level finding and 1 when it contains one or the configuration could not be read. With `--check-update` it exits 0 when the check result was printed and 1 when the check could not run. A warning never fails the command.

#### The release manifest

Every stable `vMAJOR.MINOR.PATCH` tag publishes a release manifest as an asset of that tag's GitHub Release. The tag-pinned copy is the authoritative record of that release:

```text
https://github.com/bashrusakh/DeskForge/releases/download/vMAJOR.MINOR.PATCH/release-manifest.json
```

The manifest is generated from the repository itself, so it cannot claim a version, an environment setting or a Compose baseline the tree does not have. It carries the release identity, the published image digest, the expected schema version with the migrations that cannot be undone, the operator environment surface (names, descriptions, scope and sensitivity, never a secret value), the SHA-256 of `compose.yaml` and `compose.standalone.yaml`, and the release notes link. The schema version and the irreversible migrations come from the migration owner in `api/cmd/apimain.go`; schema `309` is irreversible because it drops the legacy `users.is_admin` column after copying the data into `users.role`.

The same release also publishes a shell-readable companion asset, `release-manifest.meta`, generated from the same manifest object. It is a strictly validated `key=value` format (`format=deskforge-release-metadata`, version 1) carrying the identity, image, schema/irreversible-migration, Compose baseline and advisory fields the host installer needs without requiring `jq` or a JSON reader on the host. A reader refuses an unknown format/version; the companion carries no environment values or secrets.

```text
https://github.com/bashrusakh/DeskForge/releases/download/vMAJOR.MINOR.PATCH/release-manifest.meta
```

#### Checking for a newer release

`POST /api/admin/config/update_check` (administrator only) is the **explicit** update check. It reads the newest stable manifest from a fixed location and compares it with the running version and commit, then answers whether a newer release exists, its release notes link and the published advisories.

The check runs only when an administrator asks for it. No startup path, no page load and no background task performs it, and the request follows no operator-supplied URL, so it cannot be turned into a request against an internal service. An unreachable or unreadable manifest is reported as an unavailable check with a message; the server stays on the running release.

`apimain config-doctor --check-update` runs the same check from the host; it prints only the release check instead of the report.

> [!IMPORTANT]
> Discovery reports; it never acts. It does not pull an image, rewrite `.env` or the Compose files, change the schema or restart a service. The separate explicit host upgrade command under [Explicit host upgrade](#explicit-host-upgrade) performs a planned, backed-up upgrade only when you pass `--apply`; otherwise use the manual steps above after reading the release notes and making a backup.

### Server backup and restore

The admin backup export is the consistent, complete alternative to copying the directories above: one archive with the environment, configuration, databases, keys, local data volumes and the configured local artifact root (`storage.local.root` / `RUSTDESK_API_STORAGE_LOCAL_ROOT`, default `/rdgen-data`). S3 artifact storage is external: the bucket contents and client update payloads are **not** included, and the local S3 scratch root is excluded explicitly in the manifest and `RESTORE.md`. Back up S3 bucket contents and client update payloads separately (see [Artifact storage](#artifact-storage)).

#### Enable and download the export

```dotenv
RUSTDESK_API_BACKUP_ENABLED=true
```

The export is disabled by default. An administrator can download it from the Admin UI **Server > Backup** page, or from `GET /api/admin/backup` (plain ZIP) or `POST /api/admin/backup` with an optional password (age-encrypted, file suffix `.zip.age`). Both routes are admin-only and require a recent full login (not a 2FA challenge step). An attempt that passes those guards is audited, including one that fails or is aborted; a disabled export, a rejected password, a stale login or a rate-limited request is answered without reaching the export and writes no audit row.

The optional password must be valid UTF-8, at least 12 characters (Unicode code points) and at most 1024 bytes, and encrypts the whole archive with age scrypt; an empty password returns a plain ZIP. The password is never stored in the archive, logged or echoed, and cannot be recovered: keep it separately from the archive.

An operator with host/container access can produce the same complete archive locally without an administrator session or enabling the HTTP export:

```sh
apimain backup --out PATH [--password-file PATH|--password-stdin]
```

`--out -` streams the archive to standard output (for example when captured by the host installer); diagnostics go to standard error. A file output is created with mode `0600`, refuses an existing path and is published only after the complete archive is written. The password is accepted only from the two sources shown, never as an argument, and is never printed. The command reuses the same backup service, validation and coverage limits as the admin export, including the external-database dump clients and the S3 external-storage exclusion.

The archive contains **all** server secrets:

- the process environment (`config/env.snapshot`, lossless `config/env.json`),
- the API configuration file and the API database: a consistent SQLite snapshot, or a logical dump for MySQL/PostgreSQL,
- the native hbbs/hbbr database (always SQLite),
- the server key pair, **including the private key** (`keys/id_ed25519`),
- `files/data`, `files/app-data`, `files/uploads` and `files/rdgen-data` (the local artifact root `storage.local.root` / `RUSTDESK_API_STORAGE_LOCAL_ROOT`, default `/rdgen-data`; `files/rdgen-data` is the historical archive prefix and restores to the configured local root. With S3 storage the bucket contents and local scratch root are excluded, and `manifest.json` records `artifact_storage: "s3"` plus an `external_storage` exclusion),
- `.env` and the Compose files from `/deployment`, when the deployment directory is mounted,
- `manifest.json` with entry sizes, SHA-256 digests, the effective `artifact_storage` type, `artifact_root` and exclusions.

Logs, runtime caches and live database sidecars (`-journal`, `-wal`, `-shm`) are not archived; the manifest lists them as exclusions. Without the `/deployment` mount, Compose files and `.env` are not included either.

The `/deployment` mount is what puts `.env` and the Compose files into the archive: a deployment created before it existed must add `- ./:/deployment:ro` to the API service (as in the current `compose.yaml`) and recreate the container. The mount exposes the whole Compose project directory to the API container read-only, including any archive or password file kept there; the export archives only the whitelisted `.env` and Compose file names. A deployment that sets `COMPOSE_FILE` to a custom file name outside that set is not backed up by this export - keep those files in the project's standard names or back them up separately.

> [!IMPORTANT]
> Download over HTTPS and keep every archive and its password in private storage. Anyone holding the archive holds the server's private key and every secret in `.env`; a leaked archive is a leaked server identity.

#### Restore

A restore replaces the key pair and databases (and stages the configuration), so stop the services first. The command validates the whole archive (entry names, sizes, SHA-256 digests and the trailing manifest) before writing anything. The non-artifact destinations are checked against the mounted roots (`/data`, `/app/data`, `/app/resources/public/upload`, `/rdgen-data`) before the first write. The local artifact root restores to the operator-configured root (`storage.local.root` / `RUSTDESK_API_STORAGE_LOCAL_ROOT`, default `/rdgen-data`): it is normalized to a clean absolute path, validated as non-root with no parent references, symlink or non-directory components, and rejected if it overlaps any other restore destination. Its value may come only from the current environment or current configuration file, never from the archived deployment `.env`. When the archive contains `files/rdgen-data/...` artifact entries and its archived `.env` declares a different root than the operator-trusted effective root, the restore fails before any write and shows the archived root with the explicit `RUSTDESK_API_STORAGE_LOCAL_ROOT=<path>` or `storage.local.root` instruction. On a fresh host the operator therefore mounts the custom root at the same path and supplies it explicitly (for example with `docker compose run -e RUSTDESK_API_STORAGE_LOCAL_ROOT=/custom/artifacts ... restore`). The archive already contains the server private key and every secret, so the operator runs restore on the chosen deployment host; these path checks keep an archived path from redirecting writes outside its owning root. An S3 bucket is not restored from the archive; old archives created before local-root coverage remain restorable, and the manifest's artifact storage fields are optional. Existing files are copied to `data/api/restore/safety-<stamp>/` first; deployment files and `config/config.yaml` are staged there too because `/deployment` is read-only and the running configuration path is baked into the image. Symlinked path components are checked per entry during the write phase and refused; a restore is not transactional, so a refusal part-way can leave some files already restored, with the safety directory holding the originals.

A restore **overlays**: it writes the archived files and merges them into the destinations, but it never deletes files that are absent from the archive. Empty directories and file ownership are not restored either (files get the archived permission bits, stripped of setuid/setgid). To return to a clean state, restore into empty volumes or clean them first.

The restore reads the archived `deployment/.env` to resolve destinations such as the key and database paths: the current environment wins, and the archived file only fills variables it does not set. This is what makes a full loss work: the keys and databases are written where the restarted server will look after you install the staged `.env`. The archived `.env` is untrusted for write destinations and never supplies the local artifact root; pass `RUSTDESK_API_STORAGE_LOCAL_ROOT` or configure `storage.local.root` explicitly. A custom local artifact root must be mounted persistently at the same path in both the backup and restore containers; the restore cannot recreate a host mount.

```sh
apimain restore <archive> [--password-file PATH] [--password-stdin] [--dry-run] [--force] [--work-dir DIR]
```

Run it in the image. The password is accepted only from a file or stdin, never as an argument (arguments appear in the process list and shell history), and it is never printed. Ctrl-C stops the restore and kills a running database client (and its process group) instead of orphaning it.

Every failure (unreadable key, database snapshot failure, missing dump client, or too little temporary disk space) returns the normal JSON error envelope with a non-2xx status: the complete archive is generated into a private temporary file under the API data directory before any header or body byte is sent, so no partial archive is ever delivered. A file that vanishes during the walk is recorded as an exclusion and the export continues. A second export started while one is generating gets `409` instead of waiting. Generating the archive needs temporary free space on the API data volume for the database snapshots **plus** roughly one complete archive - the snapshots and the staged archive coexist while it is written, and all are removed afterwards. The export checks that space before snapshotting and fails early with a clear error rather than filling the volume shared with the live database and logs, and a large SQLite `VACUUM INTO` snapshot can briefly block database writes, so run exports at low traffic. A password-protected export additionally derives its age scrypt key with about 256 MiB of memory.

A MySQL source blocked on a metadata lock can keep an export running until the client disconnects or cancels: there is deliberately no arbitrary export deadline, because a legitimate huge dump could exceed it. Client cancellation kills the dump client and its process group; the PostgreSQL dump also waits at most 30 seconds for a table lock.

**Same host** (the deployment files are still in place):

```sh
cd /opt/stacks/deskforge
docker compose down

# 1. Validate only: prints the plan and writes nothing.
docker compose run --rm --no-deps --entrypoint /app/apimain rustdesk \
  restore /deployment/deskforge-backup-<stamp>.zip.age \
  --password-file /deployment/backup-password.txt --dry-run

# 2. Apply.
docker compose run --rm --no-deps --entrypoint /app/apimain rustdesk \
  restore /deployment/deskforge-backup-<stamp>.zip.age \
  --password-file /deployment/backup-password.txt

docker compose up -d
```

`./` is mounted read-only at `/deployment`, so an archive and password file placed in the project directory are visible inside the container. To pipe the password instead:

```sh
read -rs BACKUP_PASSWORD
printf '%s' "$BACKUP_PASSWORD" | docker compose run --rm -T --no-deps \
  --entrypoint /app/apimain rustdesk restore /deployment/<archive> --password-stdin
unset BACKUP_PASSWORD
```

**Full loss on a new host** (only the archive survives):

1. Recreate the project directory with this release's `compose.yaml` and a placeholder `.env` so Compose can start the one-shot container:

   ```sh
   mkdir -p /opt/stacks/deskforge && cd /opt/stacks/deskforge
   curl -fsSLO https://raw.githubusercontent.com/bashrusakh/DeskForge/main/compose.yaml
   : > .env   # placeholder; the archive's .env replaces it
   chmod 600 .env
   ```

   For a plain ZIP you may instead extract the original deployment files first: `unzip -d recovered <archive> 'deployment/*'` and copy them into the directory.

   If the archive uses a custom local artifact root (`RUSTDESK_API_STORAGE_LOCAL_ROOT` / `storage.local.root`), mount the same persistent volume at that path before restoring and pass it explicitly to the restore command (for example `-e RUSTDESK_API_STORAGE_LOCAL_ROOT=/custom/artifacts` on `docker compose run`, or in the current configuration file). The archived `deployment/.env` does not choose the artifact destination root; if it declares a different root than the operator-supplied effective root, the restore fails before writing and names the archived root.
2. Put the archive and password file in the directory, then run the dry run and the restore as above.
3. Copy the staged deployment files over the placeholders, and install the staged configuration if this deployment uses a file configuration. The restore prints the exact commands, for example:

   ```sh
   install -m 0600 'data/api/restore/safety-<stamp>/deployment/.env' '.env'
   install -m 0644 'data/api/restore/safety-<stamp>/deployment/compose.yaml' 'compose.yaml'
   install -m 0600 'data/api/restore/safety-<stamp>/config/config.yaml' 'conf/config.yaml'
   ```

   The last line applies only to a non-container deployment whose configuration directory is durable; in the container flow `conf/config.yaml` is baked into the image, so the restore stages it instead of claiming it was applied.

4. Start the deployment: `docker compose up -d`.

**Success check:** the restore prints `Restore complete: <n> archive entries applied.` and exits 0, and `data/api/restore/safety-<stamp>/restore.log` records each step. After `docker compose up -d`, `docker compose ps` reports the container healthy, the admin page accepts an existing account, and clients connect without changing their server key.

#### Verification, rollback and compatibility

After a restore, verify:

- `docker compose ps` is healthy and `docker compose logs --tail=100` shows no key or migration errors.
- `data/server/id_ed25519.pub` matches the key configured in clients.
- Admin login works; devices, address book entries and uploads are present.
- For an external database, check the expected tables and row counts.

**Rollback:** keep the archive and the safety directory until verification passes. To return to the pre-restore state, stop the services, copy the files from `data/api/restore/safety-<stamp>/` back to their original paths (the directory mirrors the archive layout) and start again. A restore is not transactional: a failure can leave a mix of restored and preserved files, which is what the safety copies and `restore.log` are for.

**Version compatibility:** the archive's database engine must always match the configuration; this is never forced. By default the app version and commit must also exactly match the running binary. `--force` accepts a different version/commit after you check schema compatibility (for example, restoring an older archive on a newer image). An archive from a newer release may not be readable by an older binary. For a full loss, the archived `deployment/.env` supplies the engine and paths that the placeholder `.env` does not set; the local artifact root is supplied explicitly by the operator, not from the archived `.env`. Archives created before local artifact-root coverage have no artifact storage manifest fields and remain restorable.

**External databases:** the archive holds a logical dump (`database/api.mysql.sql` or `database/api.postgresql.dump`), not a database file. The target database must already exist; the image includes the `mysqldump`/`mysql` and `pg_dump`/`psql` clients. Connection settings come from `RUSTDESK_API_MYSQL_*` / `RUSTDESK_API_POSTGRESQL_*` (see [Environment notes](#environment-notes)); during a full loss the archived `.env` fills any setting the current environment does not provide, and an explicit current setting always wins. Restoring over an existing target is defined: MySQL dumps drop and recreate their tables, and the PostgreSQL plain-SQL dump does the same while `psql --single-transaction` with `ON_ERROR_STOP` makes it atomic, so a failure leaves the target unchanged (unrelated objects are untouched; the database itself must exist). The MySQL dump omits tablespace definitions (`--no-tablespaces`, which also avoids the PROCESS-privilege warning): tables are recreated in the target's default tablespace, so a schema that relies on general tablespaces needs those created manually. A PostgreSQL statement that only a newer client emits and an older supported server rejects (`SET transaction_timeout`, a PostgreSQL 17 GUC) is filtered from the restore stream; every other error still aborts. The pre-restore safety dump is best effort: when the database is unreachable the restore continues and records the failure in `restore.log`.

The restore rejects a truncated archive, a modified entry (checksum mismatch), an unsafe entry name (absolute path, `..` or backslash), an entry outside the known component set, an invalid local artifact root (a relative path, `/`, parent traversal, a symlink or non-directory component, or overlap with another restore destination), a conflicting archived artifact root, a non-canonical deployment file name, and a missing or wrong password with a specific error and a non-zero exit status.

## Image channels

Registry: `ghcr.io/bashrusakh/deskforge`

| Tag | Contract |
| --- | --- |
| `latest`, `stable` | Same tested stable release manifest; advances only on a stable Git tag build |
| `MAJOR.MINOR.PATCH` | Stable Git tag `vMAJOR.MINOR.PATCH` |
| `beta` | Tested development build, opt-in and unstable |
| `sha-<full commit SHA>` | Tested build identified by source commit |

Choose a version tag to pin a release or a digest for exact artifact identity. The installer downloads fresh templates from main; the explicit host upgrade reads tag-pinned release assets instead. Review compatibility with your chosen image.

<details>
<summary>Build identity and publication contract</summary>

CI-built images carry three build identities, reported by the public admin
configuration endpoint (`GET /api/admin/config/admin`):

| Field | Meaning |
| --- | --- |
| `version` | Exact Git tag for a tag push; otherwise the nearest reachable tag; `dev` when the repository has no tags. |
| `commit` | Short source commit SHA. |
| `beta` | Channel marker: set only for main-branch or manual beta builds; absent for tag releases and validation builds. |

The channel marker, not the version string, distinguishes beta from stable: a
main build that happens to sit on a tagged commit reports exactly that tag (for
example `v1.0.0`) with `beta` set and its commit, while the stable image from the
same commit reports the same version without the marker. The admin panel footer
shows the version, the short commit and a Beta chip for beta images. Local
source builds have no commit or beta marker and keep the checked-in
`api/resources/version`. Stable publication does not require editing that file.

There is no scheduled publication. PR validation does not publish images.
Before the first stable tag is successfully published, the previous `latest`
image remains available and does not become a tagged release retroactively.

</details>

## Commercial licensing

Commercial mode is **opt-in**. A fresh or upgraded installation runs with the
activation profile `off`: every feature is available, no quota applies and the
license tables are inert. Only an administrator can change the profile, from
the admin UI (`Server > License`) or `POST /api/admin/license/profile` with
`confirm: true`.

Program acceptance status (what was verified, what was not) is recorded in
[Licensing and resource governance acceptance](LICENSING-ACCEPTANCE.md).

### Offline license file

A license is a JSON file:

```json
{
  "payload": {
    "version": 1,
    "license_id": "lic_...",
    "scope": { "type": "self_hosted", "identifier": "installation-..." },
    "features": ["sso", "audit"],
    "quotas": { "users": 50, "managed_devices": 500 },
    "issued_at": 1767225600,
    "not_before": 1767225600,
    "expires_at": 1798761600,
    "policy_version": "2026.1"
  },
  "signature": "<standard base64 Ed25519 signature>"
}
```

- `version` must be `1`; a newer artifact is rejected as unsupported.
- `scope.type` is `self_hosted` or `cloud` and must match the active profile
  when one is selected (`off` accepts either).
- `features` come from the bounded v1 vocabulary (`sso`, `ldap`, `audit`,
  `web_client`, `custom_client_builder`, `address_book`, `device_groups`,
  `api_tokens`, `multi_user`, `concurrent_relay_limit`,
  `relay_bandwidth_limit`); an unknown id rejects the whole file.
- `quotas` come from `users`, `managed_devices`, `relay_channels`,
  `address_book_entries`, `assignments`. A value of `0` means **unset**, not
  "zero allowed": it is dropped and a warning is logged.
- Unknown fields anywhere in the document are rejected.
- Tariff values are never hard-coded: features and quotas come only from the
  signed license or configuration.

**Canonicalization.** The signature covers the exact UTF-8 bytes of the
`payload` member as they appear in the file - the verifier never
re-canonicalizes. Issuers must therefore serialize deterministically (sorted
object keys, no insignificant whitespace, integers only, no duplicate keys).
The verifier rejects duplicate object keys and excessive nesting before
verifying, then parses exactly the bytes it verified.

The artifact is at most 64 KiB. The file and its signature are verified and
discarded; only payload fields and the SHA-256 of the signed payload bytes
(`artifact_hash`) are stored. A failed import never replaces an applied
license; renewal is replacement.

### Public keys

`license.public-keys` (`RUSTDESK_API_LICENSE_PUBLIC_KEYS`) is a comma-separated
list of standard base64 Ed25519 **public** keys (32 bytes). Multiple keys allow
rotation: a license is accepted when any configured key verifies it. There is
no default key. A 64-byte private key is rejected by the length check, but a
32-byte private **seed** is byte-for-byte indistinguishable from a public key
and therefore cannot be structurally rejected: an operator who pastes a seed
gets a key that simply never verifies anything. Only ever configure public
keys. The private/issuance key never ships with the server. An empty
configuration disables import.

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_LICENSE_PUBLIC_KEYS` | empty | Comma-separated base64 Ed25519 public keys for offline license verification |
| `RUSTDESK_API_LICENSE_CLOCK_SKEW` | 5m | Tolerance before a clock rollback is declared (zero selects the default) |

The relay caps of this family (`RUSTDESK_API_LICENSE_RELAY_*`) are documented
with the relay context in [Commercial relay context](#commercial-relay-context).

Free-tier quotas are a map, `license.free-quotas` (`users`,
`managed_devices`, `address_book_entries`, `assignments`, `relay_channels`;
0/unset = no limit). Each of the five bounded names can also be set through
its own environment variable, `RUSTDESK_API_LICENSE_FREE_QUOTAS_<NAME>`
(for example `RUSTDESK_API_LICENSE_FREE_QUOTAS_USERS`); the environment wins
over the config file, and an unknown name or a zero entry is reported at
startup and either ignored or treated as no limit. A positive
`relay_channels` is the Free per-user relay pair cap and overrides
`license.relay.free-channels`; it never applies to the anonymous pool, whose cap
is HBBR's `RELAY_ANON_FREE_CHANNELS`. A zero or unset `relay_channels` means
"use `license.relay.free-channels`" (the one exception to "0 = no limit", and
only for choosing the fallback): that setting is itself `0` = no cap, exactly
like the other relay caps, so setting both to 0 deliberately disables the Free
relay cap instead of silently hiding an unlimited default. A Pro license's own
`relay_channels` quota is never read for a Free evaluation.

### State machine

The effective state is recomputed from stored fields, the clock and the
profile at every evaluation; the stored `state` column is only a snapshot and
is never trusted to grant Pro.

| State | Meaning | Pro |
| --- | --- | --- |
| `not_activated` | no license applied | no |
| `valid` | inside `not_before .. expires_at` | yes |
| `grace` | up to 14 days after `expires_at` | yes |
| `expired` | after the grace period | no |
| `invalid` | scope mismatch, unusable claims, not yet valid, or an unknown profile | no |
| `revoked` | locally revoked by an administrator | no |
| `clock_rollback` | clock is behind the persisted watermark beyond the skew | no |

Precedence: revoked, then clock rollback, then scope/claims, then expiry.
Grace can never extend past a detected rollback. Restart recovery recomputes
everything from the database; the license row (with its watermark) is never
deleted.

The evaluated license snapshot is cached per API process: import, revoke,
profile change and clock reset invalidate it only in the process that handled
the request. A multi-process API deployment is therefore not supported for
commercial mode - another process keeps serving the old entitlements until it
restarts - and one API process per installation is required (the bundled image
runs one).

Advance notifications use documented thresholds: 14, 7, 3 and 1 day before
expiry, and 7, 3 and 1 day of remaining grace. They are returned in the status
response (`warnings`) and shown in the admin UI; there are no mandatory
client-side marketing screens.

### Clock rollback and its limits

The greatest observed UTC time is persisted as a watermark (`last_seen_at`)
at startup and whenever the license or profile changes. If the system clock is
behind `watermark - clock_skew`, the state becomes `clock_rollback` and no
commercial feature is granted until time catches up. This detects a
rolled-back clock; it is **not absolute protection from the machine owner**,
who controls the clock, the files and the process. The goal is honest drift
detection for an honest operator, not tamper-proofing a hostile root.

The watermark is monotonic but bounded: every write is clamped to
`expires_at + grace + skew`, because past that instant the license is expired
anyway and a larger watermark only turns a forward clock error into a long
lockout. A poisoned watermark from an earlier clock error is clamped at
startup too. If the corrected clock is still behind the clamped watermark, an
administrator can recover with the confirmed `reset-clock` action below; it
lowers only the watermark, never the license.

### Feature gating

With the activation profile on, commercial features are gated per existing
route group. The policy lives in one table
(`api/http/router/feature_policy.go`):

| Feature id | Existing route groups |
| --- | --- |
| `sso` | `/api/admin/oauth/*` provider management only (`list`, `detail`, `create`, `update`, `delete`) |
| `ldap` | LDAP administration only: the `ldap.*` keys of `/api/admin/config/product_settings/*`. LDAP authentication is a login entry and is never gated |
| `audit` | `/api/admin/audit_conn/*`, `/api/admin/audit_file/*` (the commercial centralized-audit views) |
| `web_client` | `/webclient/*`, `/webclient-config/index.js`, `/ws/id`, `/ws/relay`, `/api/shared-peer`, `/api/server-config`, `/api/admin/address_book/shareByWebClient` |
| `custom_client_builder` | `/api/admin/custom_build/*`, `/api/admin/custom_preset/*`, `/api/admin/github_build_config/*`; public capability URLs (`/api/admin/custom_build/public/*`) stay usable |
| `address_book` | `/api/admin/address_book_collection/*`, `/api/admin/address_book_collection_rule/*`, `/api/admin/my/address_book_collection/*`, `/api/admin/my/address_book_collection_rule/*` |
| `device_groups` | `/api/admin/group/*`, `/api/admin/device_group/*` |
| `api_tokens` | `/api/admin/user_token/*` |
| `multi_user` | `/api/admin/user/*` (directory read for privileged roles; global account mutations admin-only) and `/api/admin/org/users/*` mutations (`create`, `update`, `status`, `delete`, `changePwd`); `GET /api/admin/org/users` is not gated |

With the profile off every guard is a no-op and every route behaves exactly as
before. Never gated: local login, LDAP authentication, and the OIDC login
entry (`/api/oidc/*`, the `/api/oauth/*` callbacks, `/api/admin/oidc/*`, and
`/api/admin/oauth/{confirm,bind,bindConfirm,unbind,info}`), 2FA, password
reset, ACL enforcement, the admin console, license management, and the audit
write endpoints - server-side audit logging always stays on. Infrastructure
and diagnostics administration stays ungated as well:
`/api/admin/server_audit/*` (server-observed audit history),
`/api/admin/metrics` (the API's own observability snapshot) and
`/api/admin/device_token/*` (the device API credential) stay role-guarded and
rate limited, but are not commercial features: server-audit reads are
administrator/auditor (deletes administrator-only), metrics is open to
administrator, operator and auditor, and device tokens are
administrator/operator.
SSO/LDAP sign-in therefore works at every profile/license state; only SSO and
LDAP administration are commercial features. When password login is disabled,
LDAP (if enabled) stays a password entry and the license status warns
(`sso_login_entry`) that SSO remains the login entry even if the `sso` feature
is not included. The public custom-build capability URLs
(`/api/admin/custom_build/public/*`) are outside the guard as well: a link
already issued to a client keeps working after a downgrade.

The audit gate covers only the centralized commercial audit views
(`audit_conn`, `audit_file`). `server_audit` (server-observed audit) and
`login_log` (administrative and personal sign-in history) are administrative
security surfaces that stay available at every profile: server-audit reads are
administrator/auditor (deletes administrator-only), login-log reads are open to
administrator, operator and auditor (deletes administrator-only), and
recording audit events is never gated.

A rejection is a standard envelope with code `402` and the message "feature
not included in the current license", distinct from authentication (`403`),
ACL (`101`/`NoAccess`) and generic validation (`400`) errors; denials are
logged with throttling. Native client routes keep their own `{"error": ...}`
error shape.

### Quotas

Quotas come from the license (Pro), or from `license.free-quotas` when
commercial mode is on without a valid license (Free). `0`/unset means **no
limit** and logs a warning; it never means "zero allowed". Enforcement happens
only on creation/mutation: at `N` used a create is rejected with envelope code
`409`, at `N-1` it is accepted (the `N/N+1` boundary). There is no silent
truncation: batches are rejected as a whole.

| Quota | Counts |
| --- | --- |
| `users` | Account rows, on new account creation (register, admin create, SSO/LDAP provisioning) |
| `managed_devices` | Centrally managed devices: peer rows assigned to an account or a device group whose registration is not confirmed gone |
| `address_book_entries` | Address-book entry rows, on create and bulk sync |
| `assignments` | Devices assigned to an account whose registration is not confirmed gone |
| `relay_channels` | Not an API row count: carried to HBBR as the Pro concurrent relay pair cap (see [Commercial relay context](#commercial-relay-context)) |

Anonymous HBBS registrations are not managed licensed devices: they never
appear in the API device table and never count. The managed-device count is a
single documented seam (`service.ManagedDeviceCount`) over peer rows with an
account owner or a device group; the Device Management assignment state stays
the permission model and does not change what the quota counts. Peer rows whose
registration is confirmed gone (`registration_gone`) keep their metadata and
history but do not count toward `managed_devices` or `assignments`; a restored
same-GUID registration counts again. Sync-detected absence keeps the stored
owner for such a restore, while an admin-confirmed delete clears the owner,
group and assignment with the flag off and keeps them with the flag on so the
tombstone retains its derived organization attribution. Login and device
registration never fail on a quota. An
explicit assignment that would exceed a quota is rejected with an entitlement
error (`managed_devices` or `assignments`) and writes nothing. Session duration
and P2P are never commercially limited. Audit retention stays a separate
setting (90 days by default; 0 keeps history forever).

### Free tier

When commercial mode is on and no valid license is present, the installation
runs as Free. The feature set is fixed by the policy and the numbers come only
from configuration:

| Area | Free |
| --- | --- |
| Basic address-book entries | Available, subject to `address_book_entries` |
| Device assignment | Available, subject to `assignments` |
| Relay | Available within the Free relay context: the configured Free per-user pair cap (default one outgoing pair), one shared anonymous pool, the configured per-pair bandwidth cap |
| Device groups, commercial audit views (`audit_conn`/`audit_file`; server-observed audit and login history stay available), LDAP administration, SSO administration (SSO/LDAP sign-in itself always stays available), web client, custom client builder, API tokens, multi-user administration | Not included |

### Downgrade

After expiry, revocation or a lower license, nothing is deleted and no ACL is
reset. Existing rows stay listable, readable, updatable and deletable; new
over-quota operations are blocked, and an enforced `expired` license after
grace additionally blocks the organization-bound device mutations below.
Protected devices are never opened by a license: ACL enforcement is always
authoritative and is never gated by a tariff. A Pro license with no ACL still
cannot reach a device. The admin console and license management stay
accessible, and the license page shows which quotas are over their limit.

With organizations enabled, an enforced `expired` license after grace blocks
new and replacing organization-bound device deployments (`SERVER_ERROR` without
writing a row or a successful `device_deploy` audit), organization-owned
deployment consumption (`deploy-policy` / `deploy-consume`; denied without
consuming, writing a `device_deploy_consume` audit or issuing a receipt), and
CLI changes that add `managed_devices` or
`assignments` (rejected with `cause=license_expired`, no peer change and no
success audit). Metadata-only CLI changes, clears/unassigns and repeats with no
positive delta stay allowed; active, grace, profile-off, flag-off and
organization-zero legacy cases are unchanged, and Auto mode
(`require_deployment` off) is outside the organization-bound boundary for
deployment and consumption. Existing devices, assignments and sessions are
never revoked by this check; the CLI is bound to the token organization and
does not consult `require_deployment`. See
[Organization portal](#organization-portal) and
[Device deployment](../api/README.md#device-deployment).

### Admin API

All routes require an administrator session (`api-token`):

| Method and path | Purpose |
| --- | --- |
| `GET /api/admin/license/status` | Secret-free status: profile, evaluated state and reason, granted and denied features, quotas with usage and over-quota names, scope and license identity, expiry, grace, watermark, relay caps and warnings |
| `POST /api/admin/license/import` | `{"artifact": "<file contents>"}` - verify and apply/replace |
| `POST /api/admin/license/profile` | `{"profile": "off|self_hosted|cloud", "confirm": true}` - non-off requires confirmation |
| `POST /api/admin/license/revoke` | `{"confirm": true}` - revoke locally, keep the record |
| `POST /api/admin/license/reset-clock` | `{"confirm": true}` - lower a poisoned clock watermark, keep the license |

## Troubleshooting

| Symptom | Check |
| --- | --- |
| Healthy container, HTTPS admin unavailable | Check host port mappings, DNS and firewall: [manual TLS setup](#enable-tlsacme-in-an-existing-composeyaml). |
| Clients work but browser access fails | Verify [gateway/proxy configuration](#websocket-gateway) or direct WS port mappings. |
| Native registrations rejected | Review [per-IP limits](#per-ip-registration-limits) and [key exchange](#requiring-key-exchange-v1). |
| Container exits or API does not start | Inspect logs, database connectivity, original keys and [credential migration](#credential-migration). |
| Lost 2FA factor | Follow [account recovery](#account-recovery). |

```sh
docker compose ps
docker compose logs --tail=100
```

The Docker healthcheck probes API and native listening TCP ports inside the container. It does not confirm external access or ACME certificate issuance. Docker restart policies react to container exit, not `unhealthy`; after startup s6 retries native longrun services independently.

### Logging

| Output | Location / retention |
| --- | --- |
| Container stdout (all services) | `docker compose logs`; Docker `json-file`, 10m × 5 files |
| API file log | `data/api/log/api.log`; 10 MB per file, up to 10 gzip backups, no age limit |

<details>
<summary>Logging options and format</summary>

The API uses slog text with microseconds, UTC offset, level, `component=api` and structured attributes; caller location is optional. Native logs keep their own format with corresponding timestamp precision; 2FA warnings are single-line records.

`RUSTDESK_API_LOGGER_PATH` selects file logging (without a configured path, stdout only); the bundled Compose files set it to `/app/data/log/api.log` when unset or empty. `RUSTDESK_API_LOGGER_LEVEL` accepts trace, debug, info, warn/warning, error (fatal/panic map to error), case-insensitively; the shipped `api/conf/config.yaml` sets `info`. An empty or unknown programmatic value warns and falls back to debug. `RUSTDESK_API_LOGGER_REPORT_CALLER` adds caller location. Recreate to apply environment changes. Local maintenance subcommands log only to stdout to avoid concurrent rotation.

</details>


## Client Builder

See [Client Builder](../github-build/README.md) for GitHub setup, workflow approval, first build and downloads. The [Client workflow lifecycle](CLIENT-WORKFLOWS.md) defines source/workflow tag roles and the release process.

## Two-factor authentication

2FA applies to web, native account and OIDC login, not devices using only the server public key. Configure HTTPS and the original encryption key before enrollment.

### Mandatory administrator policy

| Installation | Administrator 2FA |
| --- | --- |
| Fresh install | Required by default |
| Existing install without explicit setting | Previous disabled policy retained |

Set `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true` or `false` in `.env` and recreate; for a fresh installer run, set it to false in the installer environment to opt out.

Required administrators must enroll in the admin panel before signing in elsewhere and cannot remove their own required factor. Disabling enforcement does not remove existing factors. The panel and logs warn when enforcement is off; the panel also warns separately if the encryption key is missing. The policy covers the `admin` role only: operator and auditor accounts are not subject to it, and extending it is a separate product decision.

### Voluntary enrollment

1. Open **Profile → Two-factor authentication**.
2. Scan the QR code with an authenticator and confirm the six-digit code.
3. Save the ten single-use recovery codes and sign in again.

Factor changes require a recent full login and revoke API sessions. Already
issued HBBS JWTs and active remote-control sessions are not revoked by this
operation. Five failed factor attempts begin escalating lockouts. See the
[API 2FA contract](../api/README.md#account-2fa) for session and lockout semantics.

### Account recovery

Use a recovery code if the authenticator is unavailable. After signing in,
disable and re-enroll the factor. For required administrators, removal requires
the local operator reset below. **Regenerate recovery codes** replaces the old codes and
revokes API sessions.

A trusted local operator can unlock an account while preserving its factor:

```bash
docker compose exec -w /app rustdesk /app/apimain unlock-2fa admin
```

If both authenticator and recovery codes are lost:

```bash
docker compose exec -w /app rustdesk /app/apimain reset-2fa admin
```

Replace `admin` with the account username; retain the deployment's Compose selection. Reset removes the factor and revokes API sessions, not the password
or role. Sign in again and enroll a new factor. Keep the encryption key with
backups. Rolling back to a version without 2FA enforcement removes that protection.

## Interactive API documentation

Enabled by default. Change **Server settings → General → API docs**, save and apply (bundled API-only restart). Externally supervised APIs restart via their process manager. Fallback: `RUSTDESK_API_APP_SHOW_SWAGGER=1` or `0`; saved settings override it; Reset restores inheritance on apply.

| Interface | URL on the public API origin |
| --- | --- |
| Native-client API | `/swagger/index.html` |
| Administration API | `/admin/swagger/index.html` |

> [!NOTE]
> When enabled, Swagger and JSON schemas are accessible without login. The admin header menu is not an access-control boundary. Disable the feature or restrict both URL prefixes. API access controls remain active; admin session tokens are not passed to Swagger.

When disabled, documentation routes return 404 and the menu disappears; normal admin/client APIs remain available. No extra listener is required. See [API README](../api/README.md#interactive-api-documentation).

## Relay configuration

Edit the configured relay list under ID server control. Saved native commands override `RELAY`; both command spellings share one stored setting. Health filtering selects usable relays without replacing the configured list. Standalone Compose owns the relay list and disables editing; saved overrides are retained inactive.

- Single relay: the bundled API and Client Builder derive its address from the configured list.
- Multiple relays: set a public relay prefill for builder targets requiring one endpoint.
- Deliberately distinct `RUSTDESK_API_RUSTDESK_RELAY_SERVER` and public builder prefills remain compatible. Failed native queries do not invent a single relay; separately managed APIs retain their configured endpoint.

Relay authorization is delivered locally: HBBS pushes a short-lived grant to
the local HBBR command port over loopback before a relay can pair. `HBBR_PORT`
is the single owner of that local port (default 21117): hbbr listens on it,
HBBS delivers grants to `127.0.0.1:HBBR_PORT`, and the API derives its relay
command/WebSocket port from it, overriding `admin.relay-server-port`. The
advertised relay address (`RELAY`, `RUSTDESK_API_RUSTDESK_RELAY_SERVER`) is
only what clients are told; its hostname/port is never used for local grant
delivery. An invalid `HBBR_PORT` is never silently defaulted: hbbs refuses
relay grants (fail closed, fixed log line), while the API logs it and keeps the
configured/default relay port.
Grants are create-once and expire after 30 seconds; a parked relay leg is
bounded by the same lifetime.

The supported topology for relay admission is HBBS and HBBR sharing a host and
loopback namespace, as in the shipped single-image deployment. With HBBR on
another node the grant reaches only the local command port, so the remote HBBR
denies the pair (or HBBS refuses the attempt when no local command port is
reachable). A split relay deployment is a proven boundary, not a silently
broken configuration, and correlating it would need a wire/contract change.

### Commercial relay context

The commercial relay context is opt-in. With the license activation profile off
(the default) the API admission answer is exactly the ACL verdict, HBBS pushes
the legacy three-field grant, and HBBR applies only its protective limits: no
scope counter and no extra cap.

For an allowed `relay` admission the API resolves one bounded context from the
effective entitlements:

- **Pro with a usable license scope:** class `pro`, scope
  `license:<first 16 characters of the artifact hash>`, the signed
  `relay_channels` quota as the channel cap (only when the concurrent-relay
  feature is included and the quota is positive), and the Pro per-pair
  bandwidth.
- **Authenticated non-Pro:** class `free`, scope `user:<id>`, and the Free
  per-user channel cap.
- **Anonymous:** class `free` and no scope; anonymous Free pairs share HBBR's
  own anonymous pool. Even on a Pro installation an anonymous requester is
  never treated as the licensee.
- **Pro with an unusable scope** (for example an empty artifact hash) falls
  back to the Free context: it never keeps the Pro class or the Pro quota.

A zero channel or bandwidth value means "no commercial cap" and is omitted.
With the profile off none of the members is present, so an older HBBS keeps
working with the byte-identical answer.

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_LICENSE_RELAY_FREE_CHANNELS` | 1 | Concurrent outgoing relay pairs per authenticated Free user (`0` = no cap) |
| `RUSTDESK_API_LICENSE_RELAY_FREE_BANDWIDTH_MBPS` | 5 | Per-pair Free relay bandwidth cap in Mb/s (`0` = no cap; a negative or non-finite value aborts startup) |
| `RUSTDESK_API_LICENSE_RELAY_PRO_BANDWIDTH_MBPS` | 32 | Per-pair Pro relay bandwidth cap in Mb/s (`0` = no cap; a negative or non-finite value aborts startup) |
| `RELAY_ANON_FREE_CHANNELS` | 8 | Shared channel cap of anonymous Free relay pairs; `0`/invalid keeps the protective default (never "no cap") |
| `RELAY_PRO_RESERVED_SHARE` | 0.5 | Largest share of the total relay bandwidth reserved for Pro pairs (0-0.99) |

The relay values are protective starting defaults, not final tariffs; the
bandwidth unit is binary, matching HBBR's own Mb/s settings. A positive
`relay_channels` entry in `license.free-quotas` overrides
`FREE_CHANNELS` for authenticated Free users; a Pro license's quota is never
read for a Free evaluation. `RELAY_ANON_FREE_CHANNELS` is a per-HBBR-process
pool: with several relay nodes set each one so their sum is the intended
global anonymous pool.

#### Grant extension

When the admission answer carries commercial context, the grant line gains
four bounded fields:

```text
relay-grant <uuid> <guid> <subject-id> <class> <scope> <channels> <bandwidth-kbps>
```

`class` is `free` or `pro`, `scope` is `-` or 1-64 characters from
`A-Z a-z 0-9 . _ : -`, `channels` is `-` or 1-1000000 and `bandwidth-kbps` is
`-` or 1-1000000000 (kbit/s, 1 kbit = 1024 bit). The three-field form is the
legacy line and means "no commercial context". Anything between the two forms,
an out-of-bounds value, a Pro claim without a scope or an unscoped context with
a channel cap is rejected with `ERROR`. The grant is create-once: a repeated
push for the same uuid and target is a no-op that never extends the TTL or
replaces the commercial context.

HBBR parses both forms. With no context it behaves exactly as before; with a
context it enforces:

- One RAII per-scope counter is taken when a pair completes and released when
  the relay ends; entries are removed at zero. At cap `N` the N+1th pair is
  rejected, leaving the parked leg and its unconsumed grant usable (exactly
  like the active-pair cap). Anonymous Free pairs share one pool capped by
  `RELAY_ANON_FREE_CHANNELS`. The scope map is bounded by
  `max(4096, RELAY_MAX_ACTIVE_PAIRS)`: every active commercial pair owns at
  least one entry, so raising the pair cap raises the map bound with it.
- The pair's bandwidth limiter is `min(SINGLE_BANDWIDTH, grant bandwidth)` and
  the downgrade limiter is capped the same way. Protective caps always win; a
  zero grant value is "no commercial cap", never a zero-speed relay.

#### Several relay nodes

When the configured relay list has several entries, HBBS gives each node only
its share of a scope's channel cap instead of the whole cap:

```text
share_i = channels / nodes + (i < channels % nodes ? 1 : 0)
```

`i` is the selected relay's unique index in the configured relay list (the
`relay-servers` list, which only changes on operator action) and `nodes` is
that list's length, so the shares sum to exactly `channels` and parallel
admissions on different nodes cannot exceed the global ceiling. Reachability
is deliberately not part of the partition: a relay going down or coming back
never changes a share, so it can only lower utilization, never raise it while
pairs admitted under a larger share are still active. One node keeps the full
cap. A node whose share is zero (more nodes than channels) refuses new pairs
for that scope: the grant grammar has no zero cap, so HBBS refuses the relay
attempt instead of granting it uncapped. The per-node share is conservative:
a node can sit below its share while another node's unused capacity cannot be
borrowed.

A share change - a relay list change, or a license quota change including a
reduction - applies to new grants only: already-active pairs keep the scope
counters they were admitted under, so the aggregate can stay above the cap
until they end. Active pairs are never killed. A LAN client's local relay entry
must also be in the configured list and own the command port the grant is
delivered to (`HBBR_PORT`): the entry whose host matches this host's address is
preferred, but a unique command-port match attributes the entry even when its
advertised host differs from that address. An address HBBS cannot attribute to
one consistent node has no provable share, so a capped attempt is refused
instead of granted uncapped.

#### Relay bandwidth fair share

Bandwidth is limited by three layers, applied in order:

1. **Per pair** (always): `min(SINGLE_BANDWIDTH, the grant's bandwidth cap)`.
   A commercial cap only lowers the protective single cap, never raises it.
2. **Free pool** (Free-class pairs only): one aggregate limiter shared by all
   Free pairs (authenticated and anonymous). Pro pairs skip it.
3. **Total** (always): `TOTAL_BANDWIDTH` is the hard aggregate ceiling. It is
   never raised by a commercial class.

The Free pool's cap is `total - reserved` (at least one bit), where

```text
reserved = min(total * RELAY_PRO_RESERVED_SHARE, pro_pairs * SINGLE_BANDWIDTH)
           when at least one Pro pair is connected, else 0
```

So a connected Pro pair reserves a bounded part of the total, Free can never
consume it, and with no connected Pro pairs Free may use everything. The
reservation follows connected pairs, not measured traffic: an idle but
connected Pro pair reserves exactly like a busy one. That over-reserves for
idle Pro sessions but never under-reserves for a burst, and it needs no traffic
estimator; the tradeoff is deliberate. The reservation is recomputed on
class-count changes at most once a second, with hysteresis (a change is applied
only when it exceeds the smaller of 1% of the total and a quarter of one Pro
pair cap), and a deferred change is applied by the next relay tick. A held
value is still re-clamped to the current share bound, and hysteresis never
holds a reservation once no Pro pair is connected: the computed reservation is
zero, applied at the next recomputation (at most the refresh interval, or the
next relay tick). When the last pair exits, the release is applied
immediately. There is no absolute priority and no session is ever terminated:
the pools only schedule bandwidth.

`RELAY_PRO_RESERVED_SHARE` (0-0.99, default 0.5) is the protective starting
value for the largest reserved share; tune it after measuring a deployment.
The relay console's `metrics` command reports these commercial aggregates (all
process-local, in memory only), and `limits` shows the same pair and scope
counts, the reserved share and the Free-pool split:

| Field | Unit | Meaning |
| --- | --- | --- |
| `relay_pairs_free` | pairs | Active Free relay pairs with an authenticated scope |
| `relay_pairs_pro` | pairs | Active Pro relay pairs |
| `relay_pairs_anonymous` | pairs | Active anonymous Free relay pairs (one shared pool) |
| `relay_scope_entries` | scopes | Distinct commercial scopes with an active pair |
| `relay_quota_rejections` | pairs | Pairings refused by a commercial channel cap or the scope-entry bound |
| `anonymous_channels_limit` | pairs | Configured shared anonymous pool cap |
| `free_pool_bandwidth_limit` | bit/s | Applied aggregate cap of the Free pool |
| `pro_reserved_bandwidth` | bit/s | Part of the total reserved for Pro pairs |
| `fair_share_pairs_free` | pairs | Active pairs consuming the Free pool |
| `fair_share_pairs_pro` | pairs | Active Pro pairs; this count sets the reservation, independent of traffic |

HBBS and HBBR ship in the same image and must be upgraded together: the
previous release has no grant push at all, so either mixed direction fails
closed and relays stop working. The API may lag: an older API sends no
commercial members, HBBS pushes the legacy grant, and HBBR applies only its
protective caps, so relays keep working without commercial enforcement.
Upgrading the API first is harmless.

## Moving an existing installation

### RustDesk OSS or SCTGDesk to DeskForge

**Transfer only the native keypair.** Do not transfer the old databases, `.env` or JWT secret; database migration is not supported.

1. Back up and stop the old server. Find the actual key location (classic OSS: `/root`; OSS s6: `/data`; SCTGDesk: `/usr/local/share/sctgdesk`). For a bind mount, use its host path.

2. For a named volume, copy both files from the stopped container into a private staging directory:

   ```bash
   old_container='old-server'
   key_dir='/data'
   stage='/path/to/private-deskforge-keys'
   install -d -m 0700 "$stage"
   docker cp "${old_container}:${key_dir}/id_ed25519" "$stage/"
   docker cp "${old_container}:${key_dir}/id_ed25519.pub" "$stage/"
   ```

3. Prepare [manual setup](#manual-setup) in a fresh directory, **without starting DeskForge**. Copy the pair, adjusting both paths. The script refuses missing, empty or unreadable sources and existing destinations (including symlinks).

   ```bash
   (
     set -e
     stage='/path/to/private-deskforge-keys'
     dest='/opt/stacks/deskforge/data/server'
     for key in id_ed25519 id_ed25519.pub; do
       test -f "$stage/$key" && test -s "$stage/$key" && test -r "$stage/$key" || exit 1
       sudo test ! -e "$dest/$key" && sudo test ! -L "$dest/$key" || exit 1
     done
     sudo install -d -m 0750 "$dest"
     sudo install -m 0600 "$stage/id_ed25519" "$dest/id_ed25519"
     sudo install -m 0644 "$stage/id_ed25519.pub" "$dest/id_ed25519.pub"
   )
   ```

4. Continue only if both keys copied successfully. Set client-reachable addresses, start DeskForge and verify the public key.

Keep the original installation and backup until verified. Rollback: stop DeskForge and restart the old service with its original configuration and data.

### Existing DeskForge Compose deployment

1. Back up `.env` and data; retain JWT and encryption keys. Retain required WS mappings or [enable the gateway](#existing-deployments).
2. Move required old Compose settings into `.env`. Preserve the deployment directory and actual Compose project name to reuse named volumes (an older project might use `docker`).
3. Stop the old service without removing its container. If uploads were not bind-mounted, rescue them before replacing it:

   ```bash
   old_container='old-rustdesk-container'
   mkdir -p ./data/uploads
   docker cp "${old_container}:/app/resources/public/upload/." ./data/uploads/
   ```

4. Stop/remove retired local builder containers if present, retaining the `rdgen-data` volume. Pull and start with the actual project name and files:

   ```bash
   project='docker'
   sudo docker compose -p "$project" pull
   sudo docker compose -p "$project" up -d
   ```

5. Verify health and `data/server/id_ed25519.pub`.

Historical unbounded public build-download links are retired on upgrade (see [API capability policy](../api/README.md#public-capability-routes)); restoring an older pre-upgrade database with the older API also restores those links.

For rollback, use the original Compose/project and matching pre-upgrade data backup if the schema changed.

## Source build

Prepare the environment as in [Manual setup](#manual-setup) without starting
the published image. Build and run the local source image using
[Dev Commands](../CONTRIBUTING.md#dev-commands). Client builds use
[Client Builder](../github-build/README.md); preserve the `rdgen-data` volume
during upgrades.

---

## Environment notes

The full reference is [`.env.example`](../.env.example). Use the admin panel for supported product settings; change deployment-only settings via the environment and [recreate the container](#configuration-and-network). For direct binaries, restart the affected process with the new environment/INI.

| Setting | Purpose / caveat |
| --- | --- |
| `RELAY` | Comma-separated reachable relays; nonempty value becomes the bundled HBBS CLI argument. |
| `RELAY_SERVERS`, `RENDEZVOUS_SERVERS`, `SOFTWARE_URL` | Portable aliases; explicit CLI/INI and hyphenated names win. |
| `RUSTDESK_API_RUSTDESK_KEY_FILE` | Validated native public-key file (default `/data/id_ed25519.pub`); older `RUSTDESK_API_KEY_FILE` was not read. |
| `SECRET_ENCRYPTION_KEY` | Required for nonempty GitHub/OAuth credentials, secret-bearing builder data, LDAP bind password, TOTP, address-book and web-share credentials. No key rotation; missing key rejects secret writes. Do not reuse the builder's GitHub Actions secret `WORKFLOW_PAYLOAD_KEY`. |
| `RUSTDESK_API_RUSTDESK_PUBLIC_*` | Optional builder prefills; unset falls back to operational endpoints. `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` is also the branding-asset origin reachable by GitHub runners (no operational fallback for that purpose). |
| `RUSTDESK_API_BACKUP_ENABLED` | Enables the admin-only backup export (`/api/admin/backup`); off by default. The archive contains every secret and the server private key and includes the configured local artifact root (default `/rdgen-data`); S3 artifact storage is excluded explicitly and backed up separately; see [Server backup and restore](#server-backup-and-restore). |
| `RUSTDESK_API_APP_ORGANIZATIONS_ENABLED` | Enables organization administration, the organization portal and organization-scoped data-plane isolation (`app.organizations-enabled`); off by default. Off keeps existing routes and behavior unchanged and logs only aggregate shadow classifications; on exposes global administrator organization CRUD, `org_admin` own-organization reads, organization user create/update/status/delete/password management with seat and license expiry enforcement, and organization scope on native, address-book, ACL, device-token and audit surfaces. See [Organization portal](#organization-portal). |
| `RUSTDESK_API_GORM_TYPE`, `RUSTDESK_API_GORM_MAX_IDLE_CONNS`, `RUSTDESK_API_GORM_MAX_OPEN_CONNS`, `RUSTDESK_API_GORM_CONN_MAX_LIFETIME`, `RUSTDESK_API_GORM_CONN_MAX_IDLE_TIME`, `RUSTDESK_API_GORM_CONNECT_TIMEOUT`; `RUSTDESK_API_MYSQL_*`; `RUSTDESK_API_POSTGRESQL_*` | Database engine, pool bounds and connection fields (including `RUSTDESK_API_MYSQL_TLS` and `RUSTDESK_API_POSTGRESQL_TIME_ZONE`). Defaults and field meanings are in [`.env.example`](../.env.example) and [Database support](DATABASE-SUPPORT.md#configuration-keys). |

Bundled native launchers require the server key (`-k _`); raw `KEY` and `ENCRYPTED_ONLY` do not control them. Configure OAuth/OIDC in the admin panel, not historical `RUSTDESK_API_OAUTH_*` variables. Remove ignored legacy `oss`, `cache`, `redis`, and `rustdesk.personal` YAML sections or `RUSTDESK_API_RUSTDESK_PERSONAL`; uploads and existing address books, entries and tags are retained.

- `RUSTDESK_API_ADMIN_INTERNAL_PORT` (default `21120`): loopback-only internal
  command channel between hbbs and the API in the same container/host, used for
  the `peer-policy`, `admission`, `deploy-policy` and `deploy-consume` queries
  from hbbs (not only registration continuity). It binds `127.0.0.1` only;
  never publish or port-map it. This setting is deployment-env-only for both
  processes: it has no config-file representation. A malformed or out-of-range
  value stops the API at startup; hbbs treats the same value as unavailable,
  logs it and fails closed. If the port cannot be bound, the API keeps running
  and HBBS policy queries fail closed.
- `HBBR_PORT` (default `21117`): single owner of HBBR's local port. hbbr
  listens on it, HBBS delivers relay grants to `127.0.0.1:HBBR_PORT`, and the
  API resolves its local relay command/WebSocket port from it with precedence
  `HBBR_PORT` > `RUSTDESK_API_ADMIN_RELAY_SERVER_PORT` (or
  `admin.relay-server-port`) > `21117`. It must be a TCP port: an invalid
  value is never silently defaulted (hbbs refuses relay grants and fails
  closed; the API logs it and keeps the configured/default relay port). The
  advertised relay address is separate and is never used for local grant
  delivery.
- `RUSTDESK_API_GIN_TRUST_PROXY`: comma-separated proxy IPs/CIDRs Gin trusts for
  `ClientIP`. Unset or empty trusts no proxy, so `X-Forwarded-For` is ignored and
  the client IP is the direct connection address. A deployment behind a reverse
  proxy must set it to that proxy's address; otherwise every client shares one
  address for rate limiting and audit. That also merges the login limiter's
  per-IP state: with a ban threshold configured (for example 5), five failed
  logins from anyone can ban the shared proxy address for the 30-minute ban
  window and lock out every user behind it (the default `ban-threshold` is 0,
  which disables banning, but captcha still applies to all of them at 3
  attempts). Invalid entries stop the API at startup. Standalone HTTPS
  terminates TLS in the API and ignores the setting. The login limiter's
  per-IP attempts, captchas and bans live in memory only: restarting the API
  clears them, which is also the recovery path after an accidental mass ban.
- `RUSTDESK_API_APP_REPORT_RATE_PER_MINUTE` (default `300`) and
  `RUSTDESK_API_APP_SWITCH_GRANT_RATE_PER_MINUTE` (default `60`): per-client-IP
  token-bucket budgets for the unauthenticated report endpoints
  (`/api/sysinfo`, `/api/audit/conn`, `/api/audit/file`; `/api/switch-grant`).
  Exceeding a budget answers HTTP 429 with `Retry-After` before any database
  write, so a limited switch-grant never reaches its loopback HBBS
  registration read. The classes are independent. An explicitly configured
  value (config file or environment) must be positive: `0` or a negative value
  stops the API at startup instead of silently selecting the default; an unset
  value selects the default. A budget never disables the limiter. At the
  defaults, 300 report/min covers the far rarer sysinfo/audit reports, and 60
  switch-grant/min covers many devices behind one NAT because a grant is
  registered only when a switch session starts; raise them for larger shared
  NATs. Each class tracks at most 10000 IPs. While full, active entries are
  kept and new IPs are denied until idle entries are reclaimed, so a sustained
  flood can answer 429 to legitimate new IPs: that is an availability limit,
  not an authentication bypass. Values are defaults derived from documented
  client intervals, not measured throughput.
- `POST /api/heartbeat` has no per-IP budget. The handler validates the claimed
  id/UUID shape and records the observation in a bounded in-memory plane (16
  shards, 32768 entries; per-entry size is bounded by the claim grammar and a
  64-byte address cap). It performs no HBBS lookup and no database I/O and keeps
  the stock empty `200 {}` answer. The plane is authoritative for the live
  value: the admin device list, device detail and personal device list overlay
  `last_online_time` and `last_online_ip` when the plane entry's normalized
  UUID matches the row's and its time is newer, and keep the persisted value
  on a UUID mismatch, an older observation, eviction or restart. Opening one device detail lazily persists that single
  row, guarded by row id, stored UUID, GUID and a monotonic 60-second window;
  list responses never write. It never inserts a row and never writes identity,
  owner, group, alias, note, projection state, HBBS status or HBBS presence. It
  is a diagnostic that presence classification and authorization never read.

  At 100k-1M devices a periodic per-device write is O(N) per interval no
  matter how it is throttled, so the plane now holds only recent activity:
  sorting, filtering and paging run in SQL against the persisted values, and
  rows beyond the plane's capacity show their last persisted history. An API
  restart loses the live overlay, not the history, and the plane is per API
  process: with several replicas a request sees only the heartbeats that
  reached that replica. The earlier per-IP
  heartbeat budget was removed because it gated request volume at the API
  rather than the resource it was meant to bound. The load report recorded for
  that change estimated that, in a shared NAT with about 1000 devices,
  ordinary client traffic would receive roughly 70% false 429 answers at the
  1200/min default; treat that as a scenario estimate, not a measured
  production figure. This does not bound a network-level flood: connection
  handling, TLS, JSON parsing and request logging still cost work per request,
  so an edge rate limit or reverse-proxy protection remains the control for
  volumetric abuse.

## Native runtime policies

ID and relay policies saved in the admin panel are stored in the API database. Before each native start, the bundled launcher exports/restores saved policy, including cleared blocklists/blacklists; legacy list files are rewritten to match. Direct binaries without the snapshot retain legacy behavior.

**Precedence:** saved admin policy → explicit CLI (including nonempty `RELAY` launcher argument) → hyphenated Rust environment → supported underscore alias. Explicit HBBS INI options also win over environment.

| Deployment option | Default | When to change |
| --- | --- | --- |
| `MAX_MESSAGE_KB` | 64 KiB | Large HBBS online-status queries |
| `REQUIRE_KX_V1` | `Y` | Compatibility with older native clients |
| `STUN` | `N` | Enable STUN Binding on HBBS UDP |
| `TRUSTED_PROXIES` | Empty; template: `127.0.0.1` | Actual proxies forwarding native WS client IPs |
| `MAX_REGISTER_BURST_PER_IP` | 30 | Many registrations from one NAT IP |
| `MAX_NEW_IDS_PER_IP` | 300 | Many distinct IDs from one NAT IP |
| `MAX_RELAY_CONNECTIONS` | 4096 sockets | Relay concurrency, memory and FD budget |
| `WS_SOCKET`, `WS_ONLY` | Empty, `N` | Specialized native deployments only |

### Message and relay limits

Invalid explicit message limits abort HBBS startup. Existing installations inherit the default unless configured otherwise.

- `MAX_MESSAGE_KB`: 1..65536, HBBS TCP/WS/NAT-helper payload including encryption overhead, excluding framing. WS frames capped at 16 MiB. UDP and HBBR unaffected. Example: 10,000 ten-character IDs in a stock client's unbatched online-status request exceed 64 KiB; set 256 before upgrading if needed.
- `MAX_RELAY_CONNECTIONS`: minimum 2; reserves two slots per waiting/active pair. A matching partner may finish its pair at capacity; excess new requests close, not queue. Up to 128 extra handshakes (or the configured limit if smaller) are bounded separately. Invalid explicit values abort HBBR startup. Established pairs and management are not displaced. This is a deployment limit, not a licensing quota.

HBBR bounds its relay state so a burst or a hostile peer cannot grow sockets,
tasks or half-open pairings without limit. These are protective
infrastructure bounds, independent of any commercial license:

| Variable | Default | Meaning |
| --- | --- | --- |
| `MAX_RELAY_CONNECTIONS` | 4096 | Reserved relay session sockets (minimum 2) |
| `RELAY_MAX_PENDING_PAIRS` | 512 | Half-open pairings waiting for their peer |
| `RELAY_MAX_ACTIVE_PAIRS` | 1024 | Concurrently relaying pairs |
| `RELAY_MAX_CONNECTIONS_PER_IP` | 128 | Concurrent relay connections per source IP |
| `TRUSTED_PROXIES` | none (empty) | Comma-separated IPs or CIDRs whose forwarded client-IP headers are trusted; shared with HBBS, see [Trusted proxy headers](#trusted-proxy-headers) |

`RELAY_MAX_PENDING_PAIRS`, `RELAY_MAX_ACTIVE_PAIRS` and
`RELAY_MAX_CONNECTIONS_PER_IP` take positive integers: unset or empty keeps the
default, and an invalid explicit value aborts startup with a diagnostic
instead of silently becoming the default. Both the underscore names and their
hyphenated aliases are read (the underscore spelling wins when both are set).
The per-IP slot is reserved before the WebSocket upgrade and moved to the
trusted-proxy-resolved client address after it; pending and active slots are
RAII reservations released on pairing, timeout, error and task end. A pair
refused by the active cap leaves its parked leg and unconsumed grant usable
for a later partner. These are additional bounds, not a replacement for
`MAX_RELAY_CONNECTIONS`; the relay console's `limits` command shows the
current counts.

<details>
<summary>Relay sizing and transport details</summary>

At the default,
2,048 pairs plus up to 128 handshakes imply at most 4,224 external socket FDs
in HBBR; leave room for listeners, administration and runtime FDs (for example,
a process nofile limit of at least 8,192). The API proxy has its own separate
FD budget. At the default 1,024 Mibit/s aggregate bandwidth limit, 2,048
simultaneously busy pairs average just 0.5 Mibit/s each; this default is a
connection ceiling for largely idle or intermittently active sessions, not a
throughput capacity guarantee. Large framed messages and kernel socket buffers
can dominate memory; lower the limit on small hosts and validate with the actual
transport mix and concurrency. Existing installations inherit the default.

The first TCP relay request is limited to 128 KiB before decoding; WebSocket
requests have the same pre-protobuf limit but retain session-sized transport
limits (64 MiB message, 16 MiB frame). Established relay traffic keeps its
original framing and size limits. A socket write stalled for 30 seconds fails;
successful writes reset the deadline. Slow transfers with continued socket
write progress are not terminated just for taking longer than 30 seconds.
Bandwidth limiter waits are not counted as socket write stalls.

</details>

Rejections are logged at a bounded rate - the first and every 1000th - so a
connection flood cannot flood the log.

Two commercial knobs configure HBBR's relay pools on top of these bounds:
`RELAY_ANON_FREE_CHANNELS` (default 8) caps the shared anonymous Free pool,
and `RELAY_PRO_RESERVED_SHARE` (default 0.5, 0-0.99) is the largest share of
the total bandwidth reserved for Pro pairs. An invalid value for either keeps
the protective default instead of aborting: for the anonymous pool `0` is
deliberately neither "no cap" nor "zero channels". Both are described in
[Commercial relay context](#commercial-relay-context), and the computation in
[Relay bandwidth fair share](#relay-bandwidth-fair-share).

These defaults are protective starting values, not final commercial quotas;
tune them to the expected relay load.

### Requiring key exchange v1

`REQUIRE_KX_V1=Y` (default, including unset/empty) offers v1 and refuses v0 native TCP exchange; it requires the ID server's private signing key. Invalid explicit values abort startup. To permit legacy clients, set `N` and recreate/restart; removing the option restores `Y`. The effective value and refusals are logged.

WS clients omitting key exchange (the browser client uses TLS), NAT-test and UDP are unaffected. With `Y`, WS clients attempting exchange are refused because no v1 offer exists. Values are trimmed and case-insensitive; explicit `--require-kx-v1`/INI and `REQUIRE-KX-V1` take precedence over the underscore alias.

### STUN responder

`STUN=Y` enables RFC 8489 Binding on the existing HBBS UDP port (21116 by default); no additional port is needed. Point clients/ICE agents at that host and port.

In same-origin WS gateway deployments, `STUN=Y` also enables the web client's `stun:<public-origin-host>:<HBBS UDP port>` ICE server. The port follows the API's `admin.id-server-port` (set it equal to `HBBS_PORT` when changing the ID port), and the public origin host must forward that UDP port to HBBS; the standalone Compose file publishes `21116/udp`. UDP reachability is required for server-reflexive candidates. With `STUN=N` or unset, gateway mode configures no STUN server and the WSS relay remains the fallback. Only the browser's ICE uses this HBBS STUN endpoint; native hosts apply their own ICE/STUN configuration.

`N`, unset or empty means off. Y/N values are trimmed, case-insensitive; invalid values abort startup. Explicit `--stun`/INI wins over environment. The effective value is logged.

<details>
<summary>STUN protocol scope</summary>

Returns IPv4/IPv6 XOR-MAPPED-ADDRESS, without authentication, SOFTWARE or FINGERPRINT/MESSAGE-INTEGRITY validation or echo. Malformed requests are ignored; at most one response is sent per valid request.

</details>


### Trusted proxy headers

Native HBBS/HBBR accept forwarded client IPs on WebSocket connections only from `TRUSTED_PROXIES` IPs/CIDRs. An empty list trusts no proxy; invalid entries or /0 networks abort startup. The supplied template trusts loopback for the bundled gateway; add only actual direct native WS proxy IPs/CIDRs. The bundled gateway connects over loopback and forwards the resolved client IP in X-Real-IP. The API independently resolves client addresses using its connection proxy-trust setting.

<details>
<summary>Header resolution and precedence</summary>

- Untrusted peers retain their transport address. For trusted peers, only the IP changes; the port is retained.
- X-Real-IP takes precedence: it must contain one bare IP in its first field; malformed input keeps the transport address with no fallback.
- Without X-Real-IP, X-Forwarded-For is scanned right to left across fields. Skip trusted and malformed (including port-suffixed) entries; use the first untrusted valid IP, or the peer address if none exists.
- IPv4-mapped IPv6 entries/peers match their IPv4 form. The comma-separated list ignores whitespace and empty entries.
- Proxies must overwrite X-Real-IP and append the real connecting peer to X-Forwarded-For or overwrite it. Existing deployments relying on previously unconditional headers must configure trust.
- CLI/INI (HBBS), then `TRUSTED-PROXIES`, then `TRUSTED_PROXIES`. Both native services log their effective trust list at startup.

</details>


### Per-IP registration limits

| Variable | Admitted registrations |
| --- | --- |
| `MAX_REGISTER_BURST_PER_IP` | Consecutive registrations without a 60-second pause (default 30) |
| `MAX_NEW_IDS_PER_IP` | Distinct IDs per 24-hour window restarting after the last accepted registration below the limit (default 300) |

Excess requests receive `TOO_FREQUENT`; reaching the distinct-ID limit still permits IDs already registered from that IP. Values are exact positive integers (unset/empty uses defaults, invalid aborts HBBS). Increase for large shared NATs.

The loopback console `ip-blocker <ip> [-]` shows or clears one IP's state. Hyphenated names and explicit INI win over underscore aliases.

`HBBS_MAX_TRACKED_IPS` (default 100000) caps the source IPs and peer IDs HBBS
remembers for those limits. Entries are pruned when their windows end, least
recently active entries are evicted over the cap, and a background sweep runs
every 60 seconds so an idle map does not stay at its high-water mark. Invalid
or zero values warn and keep the default.

The loopback console also has `metrics` (one JSON line of aggregate counters;
no peer ID, IP or UUID) and `limits` (the current bounds and per-source usage).
Both are administrative and are served only on the local console, like
`peer-list`.

### Connection admission and peer residency

HBBS bounds concurrent connections with `HBBS_MAX_CONNECTIONS` (default 2048)
and the per-source-IP share with `HBBS_MAX_CONNECTIONS_PER_IP` (default 512).
Both apply to the native TCP, WebSocket and NAT-test listeners; the reservation
is taken before a connection task or WebSocket handshake is started and is held
for the connection's lifetime, so a peer that stalls its handshake is still
bounded. Over a cap the socket is closed and the rejection is logged with a
rate-limited counter, never by evicting an established connection. The loopback
admin CLI on the NAT port is exempt. When a trusted proxy resolves the real
client address, the socket-IP reservation is moved to that address (released
first, then acquired), so a connection is never counted twice; if the resolved
address is at its cap the connection is rejected.

`HBBS_MAX_PEERS_IN_MEMORY` (default 100000) caps the in-memory peer cache. The
cache also has a time-based sweep (see `peer.rs`), which stays: idle offline
entries and placeholders expire after their TTL. At the hard cap HBBS evicts
only entries that are provably safe to drop - stale placeholders and cached
database peers older than the 30-second registration window (the database is
authoritative and re-reads them on demand). A fresh registration, an online
peer, or an id with a registration in flight is never evicted. When nothing is
evictable the registration is refused explicitly with `TOO_FREQUENT`; it is
never answered as if it succeeded. `HBBS_MAX_REGISTERED_PEERS` (default 0 =
unlimited) optionally caps persisted registrations: the cap check and the
insert are one database statement, so concurrent registrations cannot exceed
it; new ids are refused with `TOO_FREQUENT` while existing registrations keep
updating. Positive integers; an invalid explicit value aborts startup rather
than silently becoming the default (for `HBBS_MAX_PEERS_IN_MEMORY` an invalid
value warns and keeps the default, like `HBBS_MAX_TRACKED_IPS`).

### Unix socket WebSocket endpoint and WS-only mode

> [!WARNING]
> These options target direct native server deployments, not the bundled gateway. `WS_SOCKET` breaks the gateway's port+2 connection; `WS_ONLY=Y` closes the native ports required by the healthcheck, peer counts and server commands.

<details>
<summary>Specialized deployment details</summary>

- `WS_SOCKET`: replaces TCP WS listener (HBBS ID+2, HBBR relay+2) with a Unix socket. Empty keeps TCP; non-Unix systems reject nonempty paths. Use distinct paths for the two processes; they share the bundled environment. A writable parent directory and suitable socket permissions for the proxy are required.
- The process creates the socket with its umask (commonly 0755), leaving it after exit. Startup replaces stale sockets, but refuses live sockets and non-socket files without overwriting them.
- Unix peers have no client IP and cannot match trusted proxies; forwarded headers are ignored. Synthetic addresses distinguish up to 65,535 concurrent peers internally, but admin views and registration limits use one shared 0.0.0.0 source.
- `WS_ONLY=Y`: opens only WS, no native TCP/UDP, NAT-test or relay management console. Native clients and UDP-delivered server messages to WS peers cannot work as in normal mode. Independent of `WS_SOCKET`; without a socket path the usual TCP WS port remains. Y/N values are trimmed and case-insensitive; invalid values abort startup.
- CLI (`--ws-socket`, `--ws-only`) / HBBS INI wins over hyphenated names and underscore aliases.

</details>


### Metrics and health endpoint

Set either or both free ports (1..65535); unset/empty disables the respective exporter. Use `METRICS_ADDR` for the shared bind IP (default 0.0.0.0 when enabled, ignored when both disabled).

| Variable | Example |
| --- | --- |
| `HBBS_METRICS_PORT` | 21130 |
| `HBBR_METRICS_PORT` | 21131 |

> [!WARNING]
> Use free ports. Do not reuse a listener port: the API address port, HBBS and HBBR with the NAT-test and WebSocket ports they derive, or the internal HBBS-to-API policy port (`RUSTDESK_API_ADMIN_INTERNAL_PORT`, default 21120).

The bundled Compose files do not publish metrics ports. Add mappings to the service for exporters that must be reached outside the container, e.g. append these mappings alongside existing ports for local host monitoring:

```yaml
ports:
  - 127.0.0.1:21130:21130
  - 127.0.0.1:21131:21131
```

Keep these unauthenticated endpoints private or restrict access at the firewall/proxy.

| Endpoint | Response |
| --- | --- |
| `GET /metrics` | Prometheus text format; `deskforge_hbbs_*` / `deskforge_hbbr_*` counters and gauges, process-local and reset on restart |
| `GET /health` | 200, short plaintext body |

Unknown paths return 404; non-GET methods return 405. Invalid explicit ports/bind IPs abort the native process with an error; effective listen addresses are logged. HBBS explicit CLI/INI and hyphenated names win over underscore aliases; HBBR CLI wins over its environment values.

### Server metrics (admin CLI)

Both servers expose aggregate runtime metrics as one line of JSON on their
existing loopback admin CLI: `metrics`. On hbbs the CLI listens on the NAT port
(`HBBS_PORT - 1`, for example 21115); on hbbr it is the relay port
(`HBBR_PORT`, default 21117). The output is a flat object of snake_case keys
whose values are strings, numbers or booleans: no peer id, IP address, UUID,
session id or payload is ever included, so cardinality stays bounded no matter
how many clients connect. Counters are process-lifetime aggregates since the
last restart (64-bit, so they only wrap after extreme volumes); every field is
read with a brief lock or a relaxed atomic load, so the document is a
point-in-time report rather than a transactionally atomic snapshot across
subsystems. `limits` prints the same state as readable text for one server.

The API collects both documents, together with its own protection counters, at
`GET /api/admin/metrics` (see [API metrics endpoint](#api-metrics-endpoint)).
The optional Prometheus exporter of each native service is a different surface
([Metrics and health endpoint](#metrics-and-health-endpoint)): it exposes
`deskforge_hbbs_*` / `deskforge_hbbr_*` families (connections, sessions,
rejections and the queue, waiting-peer and slot gauges) rather than this JSON
document.

These are aggregate usage signals for the licensing and resource-governance
limits: they report current bounds, consumption and refusals. They enforce
nothing themselves.

#### hbbs fields

| Field | Unit | Meaning |
| --- | --- | --- |
| `version` | string | Server version. |
| `registration_slots_limit` | workers | Bound of concurrent registration workers. |
| `registration_slots_in_flight` | workers | Registration workers currently in use. |
| `peers_in_memory` | entries | Entries in the in-memory peer cache. |
| `online_peers` | peers | Cached peers whose registration is younger than the 30-second timeout. |
| `registered_peers` | peers | Rows in the persisted peer table. Omitted when the database cannot be read, instead of reported as zero. |
| `ip_blocker_entries` | IPs | Source IPs tracked by the registration rate limiter. |
| `ip_changes_entries` | peer ids | Peer ids tracked by the IP-change tracker. |
| `ip_tracked_limit` | entries | Cap of each tracking map (`HBBS_MAX_TRACKED_IPS`). |
| `ip_block_max_burst` | registrations | Configured registration burst per IP (`MAX_REGISTER_BURST_PER_IP`). |
| `ip_block_max_ids` | ids | Configured distinct ids per IP and window (`MAX_NEW_IDS_PER_IP`). |
| `punch_tasks_limit` | tasks | Maximum concurrent punch-hole lookup tasks. |
| `punch_tasks_available` | tasks | Punch-hole lookup permits currently free. |
| `punch_drops` | requests | Punch-hole requests dropped at the task cap. |
| `invalid_registrations` | registrations | Registration inputs refused as out of shape (bad id, machine UID, key or info length). |
| `admission_rejections` | connections | Connections refused by admission (connection or per-IP cap). |
| `data_queue_capacity` | messages | Bound of the internal control-message queue. |
| `data_queue_drops` | messages | Control messages dropped because that queue was full. |
| `peer_map_limit` | entries | Configured in-memory peer cache cap (`HBBS_MAX_PEERS_IN_MEMORY`). |
| `peer_map_rejections` | registrations | Registrations refused because the peer cache was at its cap with nothing evictable. |
| `registered_peer_limit` | peers | Configured persisted-registration cap (`HBBS_MAX_REGISTERED_PEERS`, 0 = unlimited). |
| `registered_peer_rejections` | registrations | Registrations refused by that cap. |
| `attempt_entries` | attempts | Live punch/relay authorization attempts. |
| `attempt_limit` | attempts | Bound of the attempt map. |
| `webrtc_routes` | routes | Live WebRTC signaling routes. |
| `webrtc_routes_limit` | routes | Bound of the WebRTC route map. |
| `webrtc_routes_per_ip_limit` | routes | Per-source-IP route bound. |
| `webrtc_routes_per_peer_limit` | routes | Per-peer route bound. |
| `ws_routes` | routes | Registered WebSocket sinks. |
| `tcp_punch_entries` | sinks | Retained TCP punch sinks. |
| `must_login` | boolean | Whether clients must present a login token. |
| `always_use_relay` | boolean | Whether relay use is forced. |

#### hbbr fields

| Field | Unit | Meaning |
| --- | --- | --- |
| `version` | string | Server version. |
| `usage_entries` | pairs | Relaying pairs with per-pair usage tracking. |
| `blacklist_entries` | IPs | Addresses on the blacklist (speed-limited). |
| `blocklist_entries` | IPs | Addresses on the blocklist (refused). |
| `grant_entries` | grants | Stored relay grants. |
| `grant_limit` | grants | Bound of the grant map. |
| `total_bandwidth_limit` | bit/s | Aggregate relay bandwidth cap (`TOTAL_BANDWIDTH`). |
| `single_bandwidth_limit` | bit/s | Per-session bandwidth cap (`SINGLE_BANDWIDTH`). |
| `limit_speed` | bit/s | Cap applied to blacklisted or downgraded sessions (`LIMIT_SPEED`). |
| `downgrade_threshold` | percent | Fraction of the single-session cap that triggers a downgrade (66 = 66%). |
| `downgrade_start_check_ms` | milliseconds | Minimum session age before a downgrade can start. |
| `relay_pairs_free` | pairs | Active Free relay pairs with an authenticated scope. |
| `relay_pairs_pro` | pairs | Active Pro relay pairs. |
| `relay_pairs_anonymous` | pairs | Active anonymous Free relay pairs (one shared pool). |
| `relay_scope_entries` | scopes | Distinct commercial scopes with an active pair. |
| `relay_quota_rejections` | pairs | Pairings refused by a commercial channel cap or the scope-entry bound. |
| `anonymous_channels_limit` | pairs | Configured shared anonymous pool cap (`RELAY_ANON_FREE_CHANNELS`). |
| `free_pool_bandwidth_limit` | bit/s | Applied aggregate cap of the Free pool (`total - pro_reserved_bandwidth`, at least 1 bit/s). |
| `pro_reserved_bandwidth` | bit/s | Part of the total reserved for Pro pairs by the fair share. |
| `fair_share_pairs_free` | pairs | Active pairs consuming the Free pool (any Free-class pair, scoped or anonymous). |
| `fair_share_pairs_pro` | pairs | Active Pro relay pairs; this count sets the reservation, independent of their traffic. |

The bandwidth settings are entered in Mb/s (`LIMIT_SPEED`, `TOTAL_BANDWIDTH`,
`SINGLE_BANDWIDTH`) and reported here in bit/s, the unit the relay uses
internally.

### Startup, policy application and failure

- Bundled `config-init` initializes/migrates the database before HBBS/HBBR and API start. An unavailable external database or failed migration prevents startup. Failed stage2 initialization (including key/config validation) halts the image; Compose's `restart: unless-stopped` retries with backoff. A standalone Docker run without a restart policy must be restarted manually.
- Native export/read/validation failures stop the affected native service before listeners open. Export or validation failures do not overwrite a previous snapshot.
- Saved native policy changes are persisted before live delivery. If delivery fails or is unknown, the API reports an application failure; inspect active state before retrying. Saved policies are restored on the next native start.

### Internal environment variables

Reserved for the bundled s6 scripts; **do not set these manually**.

| Variable | Owner / consequence |
| --- | --- |
| `DESKFORGE_NATIVE_STARTUP=1` | API launcher: managed validation and persist-before-send; disables legacy command replay. A separate API without native snapshots would lose restart persistence. |
| `DESKFORGE_NATIVE_STATE_FILE` | Native launchers: private snapshot (`/run/deskforge-hbbs-state.json` or `/run/deskforge-hbbr-state.json`); invalid/unreadable snapshot prevents startup. |
| `DESKFORGE_MANAGED_API=1` | API launcher: validated/audited product-settings apply drains responses and lets s6 restart only API; externally supervised deployments restart API externally. |

## API request protection

The Go API bounds request bodies and request rates, and trusts no proxy by
default. These are protective infrastructure bounds, not final commercial
quotas; every value below is a per-deployment setting (`api/conf/config.yaml`
or the environment).

### Request body limits

`app.request-body-limit` (default 1048576 = 1 MiB) caps every API request
body. Oversized requests are rejected with HTTP 413 and the standard response
envelope before handlers run, so no downstream reader (including the
server-command audit middleware) can consume an unbounded body. A declared
`Content-Length` is checked first; chunked bodies are bounded while reading.

Explicit route overrides:

| Route | Bound | Reason |
| --- | --- | --- |
| `POST /api/admin/file/upload` | `app.request-body-limit-upload` (default 6291456 = 6 MiB) | 5 MiB PNG limit plus multipart overhead |

The server-command audit middleware additionally caps its own buffered copy at
1 MiB.

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_APP_REQUEST_BODY_LIMIT` | 1048576 | Default request body bound in bytes |
| `RUSTDESK_API_APP_REQUEST_BODY_LIMIT_UPLOAD` | 6291456 | Bound for the admin PNG upload route |

### Endpoint-class rate limits

Each request is checked against every class boundary it crosses: public for all
`/api` and `/api/admin` entry, user after authentication, admin on privileged
admin groups, sensitive on selected expensive routes. Each class keeps its own
bounded sliding window (two adjacent fixed windows, weighted) in three
dimensions:

- **per source IP** for every request;
- **per authenticated account**, keyed by the stable user id, for the user,
  admin and sensitive classes; anonymous requests have no account budget;
- **process-wide**, one window per class shared by every source.

The account budget is charged in addition to the per-IP one: two accounts
behind one NAT do not share it, and one account cannot escape it by changing
source address. The process-wide cap bounds address spraying or a distributed
flood that would otherwise multiply the per-IP budget by the number of
addresses. Each window is bounded by `max-entries` and periodically cleaned up.
Rejections are HTTP 429 with `Retry-After` and the standard response envelope;
the throttled log line names the reason (`ip`, `user` or `global`).

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_WINDOW` | `1m` | Window for every class and dimension |
| `RUSTDESK_API_APP_RATE_LIMIT_MAX_ENTRIES` | 10000 | Hard cap on distinct keys in each per-IP and per-user class window; new keys are rejected while full |
| `RUSTDESK_API_APP_RATE_LIMIT_DISABLE` | false | Disable the class limits |

Per-class per-IP budgets (every request):

| Variable | Default | Class |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_PUBLIC` | 6000 | Unauthenticated native/public API |
| `RUSTDESK_API_APP_RATE_LIMIT_USER` | 3000 | Authenticated user API |
| `RUSTDESK_API_APP_RATE_LIMIT_ADMIN` | 600 | Role-guarded console API (administrator, operator or auditor) |
| `RUSTDESK_API_APP_RATE_LIMIT_SENSITIVE` | 120 | File upload, server-command send, GitHub provider calls, license mutations, capability ZIP download |

Per-class per-account budgets (authenticated requests only):

| Variable | Default | Class |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_PER_USER_USER` | 1200 | One account across all its addresses |
| `RUSTDESK_API_APP_RATE_LIMIT_PER_USER_ADMIN` | 300 | One console account (administrator, operator or auditor) |
| `RUSTDESK_API_APP_RATE_LIMIT_PER_USER_SENSITIVE` | 60 | One account's uploads, commands and provider calls |

Per-class process-wide caps (all sources together):

| Variable | Default | Class |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_PUBLIC` | 60000 | Unauthenticated native/public API |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_USER` | 30000 | Authenticated user API |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_ADMIN` | 6000 | Role-guarded console API |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_SENSITIVE` | 1200 | Sensitive operations |

Default justification:

- public 6000/min: a RustDesk client heartbeats about every 40 s (1.5/min), so
  2000 devices behind one NAT produce ~3000/min, leaving room for logins,
  audit writes and panel traffic. Raise it for larger NAT aggregates.
- user 3000/min: several hundred authenticated devices or admin panel
  sessions behind one NAT.
- admin 600/min: role-guarded console operations are operator-driven.
- sensitive 120/min: uploads, server commands and outbound provider calls are
  expensive or abuse-prone; keep this strictest.
- per-user values stay below their per-IP budget (1200 user, 300 admin,
  60 sensitive per minute): one account is one identity whatever address it
  uses, while a NAT still gets the aggregate per-IP budget.
- global caps are ten times one saturated per-IP budget. A legitimate large
  self-hosted fleet spread over several NAT aggregates stays below them, while
  a spray is capped at what ten saturated aggregates imply. Confirm with load
  tests before tightening.

The existing login captcha/ban limiter (`captcha-threshold`, `ban-threshold`)
and the pre-login report budgets (`report-rate-per-minute`,
`switch-grant-rate-per-minute`) are unchanged and independent; they key on the
same resolved client IP.

### API metrics endpoint

`GET /api/admin/metrics` (privileged console session required: administrator,
operator or auditor) exposes the
observability surface for these limits: rate-limit denials by class and scope,
body-limit rejections, the login-limiter ban count, database pool statistics
and the HBBS/HBBR `metrics` documents from
[Metrics and health endpoint](#metrics-and-health-endpoint). Add
`?format=prometheus` for the Prometheus text exposition. The response carries
aggregate counters only - no per-IP or per-user labels, peer ids or addresses -
so its cardinality stays bounded. The admin UI page is Server > Metrics.

### Data growth bounds and retention

List and batch endpoints are bounded so one request cannot materialize or
mutate an unbounded set:

- Every list query serves at most **10000 rows per page** (`page_size` is
  clamped, `page` is capped so the OFFSET cannot overflow). The echoed
  pagination reflects the clamped values. Admin UI option lists request 9999
  rows and are served in full; export helpers request far more, so an export
  larger than the cap is a partial CSV and the UI warns when it is truncated.
- Batch delete/update/create endpoints accept at most **1000 identifiers**.
  A larger list is rejected with the standard envelope
  (`code: 101`, message stating the maximum); it is never truncated.

Audit rows written by unauthenticated endpoints are also bounded per field
(independently of the request-body limit): peer IDs 128 bytes, names 255, IPs
64, session IDs 64, UUIDs 128, file paths 1024, file-info JSON 4096 (trimmed to
the longest valid prefix of its file list). Values are cut on UTF-8
boundaries.

The stored columns hold those bounds: `audit_file.info` and `audit_file.path`
are `text`. MySQL maps untagged strings to `varchar(256)` (the ORM's
`DefaultStringSize`), which strict mode would reject for a legitimate bounded
row. PostgreSQL already stored these as `text`, and SQLite does not enforce
widths, so the database-version 307 migration (295 on the licensing line,
originally 288) only widens MySQL storage; it preserves existing rows. The
startup migration and the bounded audit queries are exercised on SQLite by
default.

Audit/login history retention defaults to 90 days
(`audit.retention-days` / `RUSTDESK_API_AUDIT_RETENTION_DAYS`). A positive
value enables the maintenance pass to delete older `audit_conn`, `audit_file`,
`login_log`, `server_cmd_audit` and `server_audits` rows in batches of 1000,
at most 100 batches per table per run. Setting `0` keeps audit/login history
forever and disables only that purge loop. The pass runs once at startup and
then daily (containers often restart more often than that, so a ticker-only
schedule would never run); each purge is logged, and hitting the batch cap is
logged as a warning.

> [!IMPORTANT]
> After upgrading, existing history older than the effective retention window
> (90 days by default) is permanently deleted on the next pass. Back up the
> database first and set `audit.retention-days: 0` if the old history must be
> kept.

The same pass always removes rows that can no longer be used: `user_token`
rows whose `expired_at` is in the past (including legacy zero expiry, which
the authentication check already rejects), `mfa_challenge` rows whose
`expires_at` is in the past, and `device_deployments` rows with a positive
`expires_at` in the past (consumed or not; `expires_at = 0` is preserved).
This needs no opt-in and is not disabled by audit retention `0` because no
authentication or deployment path can accept those rows; it is bounded and
logged the same way.

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_AUDIT_RETENTION_DAYS` | 90 | Days to keep audit/login history (`audit_conn`, `audit_file`, `login_log`, `server_cmd_audit`, `server_audits`); 0 = forever, positive = daily bounded purge |

### HTTP server timeouts

The API sets `ReadHeaderTimeout` 10 s (slow-header/Slowloris bound),
`IdleTimeout` 120 s (keep-alive reuse across ~40 s client heartbeats and admin
polling) and `MaxHeaderBytes` 1 MiB on the plain, managed and ACME listeners.
It deliberately sets no `ReadTimeout` or `WriteTimeout`: those would abort
legitimate large uploads and long-running build/download responses.

## Upgrade compatibility reference

### Timestamps

The API stores, queries and serializes model timestamps in UTC (RFC3339 with a
`Z` suffix in API responses) on SQLite, MySQL and PostgreSQL; this is an
API/database storage concern with no client protocol impact. The backend's UTC
storage is the single source of truth for stored time: the container's `TZ`
affects the API's log output only, `postgresql.time-zone` must be `UTC` on a
PostgreSQL deployment (any other value is rejected at startup there; a MySQL or
SQLite deployment never reads the key), and the Admin UI's display-time
preference is presentation only.

Rows written before the UTC standardization may carry the host's local wall
clock instead of the UTC instant. The default container image runs with
`TZ=UTC`, so default installations are unaffected; only installations that ran
the API under a non-UTC OS timezone (or MySQL rows written with a mismatched
old session/local time zone) may need manual normalization, and no automatic
conversion is applied because the prior effective zone is not recorded. Back up
first and follow the legacy timestamp procedure in
[Database support](DATABASE-SUPPORT.md#legacy-timestamps-written-before-the-utc-standardization)
before changing an existing installation.

### Credential migration

> [!IMPORTANT]
> Stop all old API writers before upgrading, back up database/configuration privately, and preserve the original `SECRET_ENCRYPTION_KEY`. Never replace an existing key or run old API replicas against newly encrypted data.

<details>
<summary>Migration behavior and recovery</summary>

**At API startup:**

| Credential scope | Migration behavior |
| --- | --- |
| GitHub/OAuth credentials and secret-bearing or noncanonical Custom Builder JSON | Transactional conversion with a durable completion marker (including incomplete migrations at schema 290); later starts skip completed scans. |
| Personal address-book hashes, shared address-book passwords, web-share passwords (schema 293) | Separate transaction using the same key/envelope; preserves protocol bytes, ownership, tokens and durations. |

- Migrations finish before HTTP requests or build polling can access data. Startup samples one stored value per populated protocol credential column and, with a configured key, existing encrypted installation credential columns. This is a key check, not a full integrity scan; authorized reads authenticate ciphertext.
- Missing required key, failed authentication, unknown encryption version, malformed custom JSON or database failure prevents API startup. A failing migration rolls back its own changes and marker; earlier committed migrations/DDL are not undone. Startup retries incomplete migrations.
- Restore the original key or repair/restore the affected record from a trusted backup. Local recovery commands remain available without running the credential migration. A plaintext-only installation cannot verify the intended key from ciphertext, so confirm it manually.
- Older readers see ciphertext instead of credentials: rollback requires the matching pre-upgrade backup and configuration. Old backups and database pages/logs may retain plaintext; protect and retire them per your database's procedures.

**Repairing one OAuth provider after successful startup:**

1. Verify the original installation encryption key.
2. Open **Security → Sign-in providers → Edit** and enter a new client secret from the identity provider.
3. Save and verify sign-in. Leaving the field blank preserves the secret only if readable. A provider with linked accounts cannot be deleted as a substitute for repair.

If the key is missing/incorrect, restore it and recreate the container first. If migration prevents API startup, the admin panel is not a recovery path.
</details>


### Retired configuration

Before upgrading, keep the existing native private/public keypair and the
deployment configuration backed up.

| Retired input | Supported replacement | Upgrade behavior |
| --- | --- | --- |
| `rustdesk.key` / `RUSTDESK_API_RUSTDESK_KEY` | `rustdesk.key-file` / `RUSTDESK_API_RUSTDESK_KEY_FILE` | A nonempty legacy value is accepted only as a continuity check against the validated file, never as the effective key. |
| `ldap.tls-verify` / `RUSTDESK_API_LDAP_TLS_VERIFY` | `ldap.tls-skip-verify` / `RUSTDESK_API_LDAP_TLS_SKIP_VERIFY` | If the preferred setting is absent, invert the explicit legacy boolean at startup; remove the old input after conversion. |
| `gin.admin-addr` / `RUSTDESK_API_GIN_ADMIN_ADDR` | `gin.api-addr` for the shared HTTP listener | The old field was unused; remove it from custom configuration. |
| `app.api-base` / `RUSTDESK_API_APP_API_BASE` | `rustdesk.public-api-server` / `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` for runner-fetched branding assets | The old field was unused; non-strict YAML loading ignores it, and it should be removed from custom configuration. |
| `app.heartbeat-rate-per-minute` / `RUSTDESK_API_APP_HEARTBEAT_RATE_PER_MINUTE` | None: HTTP heartbeats are recorded in a bounded in-memory plane; the endpoint has no per-IP budget | The value is ignored; a startup warning names it. Remove it from custom configuration. |

<details>
<summary>Native key and LDAP compatibility</summary>

For a bundled deployment, compare the old raw public key with the existing
`data/server/id_ed25519.pub`; restore the original **pair** if needed. Do not
generate a replacement pair or copy a public key over a different private key.
If the API is supervised separately, configure the path to the authoritative
public-key file supplied by the actual native server. Once the file and
legacy value agree, remove the raw input from YAML and/or the environment.
A mismatch, malformed value or unreadable file blocks startup when a raw
value remains. A missing native pair with a legacy raw value blocks fresh
key generation. No migration writes key material.

In the bundled image, first-boot key generation refuses to create a new pair
while a legacy raw key remains, and the `config-init` step (`apimain
prepare-native`) requires the configured public-key file to be readable and
valid before native services and the API start. A custom `/app/conf/config.yaml`
must set `rustdesk.key-file` (or `RUSTDESK_API_RUSTDESK_KEY_FILE`). A separately
supervised API keeps its existing startup tolerance for a missing key; the
key-file is read only at startup and load errors are cached, so capabilities
requiring the server key (including custom-client builds) remain failed until a
valid file is configured and the API is restarted.

For LDAP, preserve the effective trust policy explicitly: old
`tls-verify: true` becomes `tls-skip-verify: false`; old
`tls-verify: false` becomes `tls-skip-verify: true` only if you deliberately
accept unverified TLS. The preferred option retains precedence when both
names are present; environment values override YAML for the same name.
If an environment-only preferred setting would newly override legacy
verification with unverified TLS, startup refuses the conflict. Choose an
explicit trust policy and remove the legacy name before restarting.
Remove the old setting after conversion. If neither is set, certificates
are now verified (older custom YAML could implicitly skip verification).
Install the correct CA or configure `ldap.tls-ca-file` rather than disabling
verification. UI-managed enabled LDAP continues to require verified LDAPS;
the host trust policy is not persisted in product settings.

</details>


### OAuth redirect compatibility

Register `<public API origin>/api/oidc/callback` as the redirect URI at each
external identity provider. DeskForge already generates this canonical URI
from its API server setting for login and account binding. Before upgrading,
check the provider's allowed redirect URIs and reverse-proxy rules, add the
canonical URI if necessary, and verify login and account binding with a test
account. Remove obsolete entries after verifying the canonical flow.

The obsolete `/api/oauth/callback`, `/api/oauth/login` and `/api/oidc/login`
callback aliases and `/api/oauth/msg` message alias are no longer served.
Restart any in-progress login after upgrading. The message script is served at
`/api/oidc/msg`; admin OAuth provider management and binding routes are unchanged.
