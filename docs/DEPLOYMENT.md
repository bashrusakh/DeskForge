# Deployment and environment

Variable defaults are in [`.env.example`](../.env.example).

## Fresh install

Run the [installer](../README.md#quick-start) with Docker access. It creates
missing files in `/opt/stacks/deskforge` (override with `DESKFORGE_INSTALL_DIR`),
generates independent JWT and secret-encryption keys, and starts the published image.
Existing configuration values and permissions are preserved. The installer selects the
Compose configuration in this order:

1. Labels of existing `rustdesk` containers (including stopped containers) take
   precedence over `COMPOSE_FILE`. The installer reuses the recorded project
   name, ordered Compose files (`com.docker.compose.project.config_files`) and
   project directory (`com.docker.compose.project.working_dir`). Matching is by
   directory identity, so symlinks and alternate paths to the install directory
   reuse the same deployment.
2. Without a matching container, an explicit `COMPOSE_FILE` set in the shell
   environment or assigned in `.env` is handled by Compose. The shell environment
   takes precedence over `.env`, and Compose's own path-list syntax applies.
3. Without `COMPOSE_FILE`, the installer uses Compose's normal discovery,
   including `compose.override.yaml`, or selects `compose.standalone.yaml` when
   it is the only base file.
4. The installer refuses to start when auto-discovery finds both a standard base
   file (`compose.yaml`, `compose.yml`, `docker-compose.yaml` or
   `docker-compose.yml`) and `compose.standalone.yaml` (set `COMPOSE_FILE` to
   select), when existing deployment configuration (`.env` with `data/` or a
   `DESKFORGE_DOMAIN` assignment) has no Compose files, or when existing
   containers record multiple or incomplete deployments (update manually). With
   no `COMPOSE_FILE` and no Compose files, a fresh install downloads the standard
   `compose.yaml`.

Fresh installs enable the WebSocket gateway and administrator 2FA.

The default admin panel is `http://<host>:21114/admin/`. Sign in as `admin`
using the generated password from the container log:

```bash
sudo docker compose --project-directory /opt/stacks/deskforge logs | grep "Admin Password"
```

Configure HTTPS before entering credentials remotely.

### Manual setup

For a fresh deployment without the installer, download
[`compose.yaml`](../compose.yaml) and [`.env.example`](../.env.example) into a
private directory, naming the latter `.env`. Set independent random values
for `RUSTDESK_API_JWT_KEY` and `SECRET_ENCRYPTION_KEY` (run
`openssl rand -hex 32` separately for each) and restrict `.env` to mode 600.
For standard installation, start with `docker compose up -d`. For migration or
standalone HTTPS, complete the respective setup below before the first start.

If restoring an existing deployment, restore its original keys and configuration
rather than generating replacements. The installer refuses to start with existing
`data/` but no `.env`, or with an existing `.env` missing a nonblank
`SECRET_ENCRYPTION_KEY`. It never changes existing configuration values. Restore the
original key if one was used; only if no previous key was used, generate a new
one with `openssl rand -hex 32` and set it in `.env` before rerunning.

### Configuration and network

Edit `.env` and apply changes from the deployment directory:

```bash
docker compose up -d
```

Use sudo if required. A container restart does not reload environment changes.
For standalone deployments, add `-f compose.standalone.yaml` to Compose commands.

Set `RUSTDESK_API_RUSTDESK_*` addresses to client-reachable endpoints.
`RELAY` specifies the comma-separated, client-reachable relay servers announced
by HBBS. The bundled launcher passes a nonempty `RELAY` as an explicit argument,
which takes precedence over the legacy `RELAY-SERVERS` / `RELAY_SERVERS` names.
`RENDEZVOUS_SERVERS` and `SOFTWARE_URL` are accepted as portable aliases for their
hyphenated Rust arguments; explicit CLI/INI and existing hyphenated settings win.

| Purpose | Default endpoint |
| --- | --- |
| API / admin / browser gateway | TCP 21114 |
| NAT test | TCP 21115 |
| ID server | TCP/UDP 21116 |
| Relay | TCP 21117 |

Open required ports at the host and upstream firewall. The standard Compose
keeps WS 21118/21119 internal. For public access, configure [standalone HTTPS](#standalone-https)
or an [external reverse proxy](#external-reverse-proxy).

Persistent storage: `data/server`, `data/api`, `data/uploads`, and the named
`rdgen-data` volume. Keep the directory, keys and Docker access private.
The installer creates directories with mode 770, Compose with 640, and
`.env` with 600; when using sudo, new files belong to the invoking user/group.

### Logging

The Go API writes its text logs (`time="[2006-01-02 15:04:05]" level=... msg=...`,
plus structured attributes and, when `report-caller` is enabled, the source
location) to stdout and, when a log path is configured, also to that file. The
shipped Compose files set `RUSTDESK_API_LOGGER_PATH=/app/data/log/api.log`, so
the file appears on the host as `./data/api/log/api.log` through the
`./data/api:/app/data` volume. With no configured path the API logs to stdout
only.

The startup 2FA security banner is a single log record: its line breaks are
escaped as `\n` in the text output, so the record metadata stays outside the
banner and the whole warning is one log entry.

The file writer rotates at 10 MB, keeps at most 10 gzip-compressed backups, and
does not delete backups by age. Docker additionally caps the container's stdout
with the `json-file` driver (`max-size: 10m`, `max-file: 5`) in the shipped
Compose files. That cap covers the combined stdout of hbbs, hbbr and the API in
the one container, and pins the driver so it does not inherit another Docker
default; raise the values in Compose for longer stdout retention. The API's own
file log under `data/api/log/` is bounded separately by the rotation settings.

Local maintenance subcommands (`reset-admin-pwd`, `reset-pwd`, `reset-2fa`,
`unlock-2fa`) log to stdout only and never open the server's log file: they run
as a separate process, and sharing the rotating file with a running server could
lose lines on concurrent rotation.

The level is set by `RUSTDESK_API_LOGGER_LEVEL` (the `logger.level` setting,
default `info` in `api/conf/config.yaml`). Accepted names, case-insensitively,
are `trace` (below `debug`), `debug`, `info`, `warn`/`warning`, and `error`
(`fatal` and `panic` also map to `error`). An unknown level falls back to
`debug` and logs a warning naming the value, so fix the typo and recreate the
container to restore the intended level.

## Standalone HTTPS

For a fresh installation with automatic Let's Encrypt certificates:

```bash
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh -s -- --domain desk.example.org
```

Use a bare DNS hostname, not a URL, IP address or port. The installer downloads
`compose.standalone.yaml` and stores the hostname in the new `.env`. Public DNS
must point to the host and TCP 80/443 must be reachable for certificate issuance.
The installer does not claim that ACME has already succeeded. Run the installer
without arguments to update an existing deployment; `--domain` never switches
an existing configuration. If only the standalone Compose download completed
during an interrupted fresh installation, retry the same command.

For manual setup, use [`compose.standalone.yaml`](../compose.standalone.yaml).

1. Prepare `.env` as in [Manual setup](#manual-setup) or keep the existing one.
2. Set `DESKFORGE_DOMAIN=desk.example.org` and point public DNS to the server.
   Allow inbound TCP 80/443 and the native client ports. Ports 80/443 must be free.
3. Download `compose.standalone.yaml` beside `.env`. If switching from the
   default Compose, stop that deployment first and keep the same project name.
4. Start:

```bash
docker compose -f compose.standalone.yaml up -d
```

Open `https://desk.example.org/admin/`. The first TLS connection obtains the
certificate automatically; renewal and storage use `data/api/acme/`.
Port 80 handles ACME challenges and HTTP redirects; HTTP 21114 is not served.
The Compose file advertises the domain for ID, relay and API endpoints; adjust
for nonstandard native ports or separate nodes as needed.
Browser WSS shares the HTTPS listener. Use the same Compose file and project
name for subsequent operations.

## Connect clients

Configure native clients with the ID and relay endpoints, the public API URL and
the public key in `data/server/id_ed25519.pub`.

Existing installations may still contain the obsolete `rustdesk.personal` YAML option or `RUSTDESK_API_RUSTDESK_PERSONAL` environment variable. They are ignored and may be removed; the modern personal/shared address-book API is always enabled. Existing books, entries and tags are retained without a special data migration. See [native address books](../api/README.md#native-address-books) for the client compatibility boundary.

## Web client

Open `/webclient/` on the public API origin. The web client is enabled by default.
Set `RUSTDESK_API_APP_WEB_CLIENT=0` to disable browser sessions and gateway routes;
set it to `1` to restore them. Apply as described under
[Configuration and network](#configuration-and-network). Native clients remain available.

## Interactive API documentation

Swagger is enabled by default. Administrators can enable or disable it in
Server settings → General → API docs. Save the setting and apply pending
changes; the bundled supervisor restarts only the API. The header menu follows
the active setting after the restart. For externally supervised APIs, restart
the API through the deployment manager.

The deployment fallback is `RUSTDESK_API_APP_SHOW_SWAGGER` (1 or 0) in `.env`.
An explicitly saved product override takes precedence over the environment;
Reset restores the current environment or YAML fallback after applying it.
Apply environment changes using the existing Compose configuration, as described
under [Configuration and network](#configuration-and-network). Existing explicit
disabled values are preserved. Deployments without an explicit value now
inherit the enabled default.

On the public API origin:

- `/swagger/index.html` — native-client API.
- `/admin/swagger/index.html` — administration API.

Administrators can open both pages from the API documentation menu in the
admin header. The menu is not an access-control boundary: documentation and
JSON schemas are accessible without login when enabled. For public deployments
that should not expose API schemas, disable the feature or restrict both URL
prefixes at the reverse proxy. API requests retain their normal access
controls; the admin session token is not forwarded to Swagger.

When disabled, documentation routes return 404 and the menu disappears.
Normal admin and client API routes remain available. No extra listener or
published port is required.

For local builds and the API contract, see [API README](../api/README.md#interactive-api-documentation).

## WebSocket gateway

Fresh installs use `DESKFORGE_WS_PROXY=1`: the web client connects to
`/ws/id` (local HBBS 21118) and `/ws/relay` (local HBBR 21119) on its own origin.
HTTP uses WS; HTTPS uses WSS. Native TCP/UDP ports are unchanged.
The Rust listeners bound the WebSocket handshake separately; see the
[transport contract](ARCHITECTURE.md#rust-websocket-transport).

### External reverse proxy

Leave `DESKFORGE_DOMAIN` unset. Terminate TLS at the proxy and forward the
entire host to HTTP 21114, including WebSocket upgrades. Preserve the original
`Host` header; a mismatching `Origin` host is rejected with HTTP 403.
Set `RUSTDESK_API_GIN_TRUST_PROXY` to the actual trusted proxy IP/CIDR
(comma-separated for multiple proxies). An invalid value aborts API startup;
standalone HTTPS ignores this setting. When unset, forwarded IP headers are
ignored; the backend uses the transport peer IP for rate limits, auditing and
login captcha/ban thresholds (`api/utils/login_limiter.go`). Existing
reverse-proxy deployments relying on implicit trust must configure this
setting explicitly before upgrading. Clients sharing one client IP, such as
the proxy peer IP when forwarded trust is ignored or a shared proxy egress
IP, share those thresholds.
Restrict backend access and keep interactive web-login middleware off the
protocol WebSocket routes.

### Direct WebSocket endpoints

For distributed HBBS/HBBR or dedicated WSS endpoints, set
`DESKFORGE_WS_PROXY=0` and leave `DESKFORGE_DOMAIN` unset. The gateway supports
only local HBBS/HBBR. If direct access to local WS is required, add to the
service's existing `ports`:

```yaml
      - 21118:21118
      - 21119:21119
```

The browser derives direct endpoints from the configured server host and ports
(default 21118/21119). HTTPS requires TLS termination on both WS endpoints;
plaintext WS cannot accept WSS directly.

### Existing deployments

An unset gateway variable retains direct mode outside standalone HTTPS.
To switch an existing single-node deployment, set `DESKFORGE_WS_PROXY=1`,
configure the proxy if applicable and recreate the container. Verify browser
connectivity before removing unused WS port mappings. Keep required mappings
when updating a direct-mode Compose file. Standalone HTTPS always enables the
gateway, including when the variable is `0`.

## Two-factor authentication

2FA applies to web, native account and OIDC login, not devices using only the
server public key. Configure HTTPS before enrollment. If `SECRET_ENCRYPTION_KEY`
is missing, restore the original key if encrypted data depends on it; otherwise
set a new key (`openssl rand -hex 32`) in `.env` and recreate the container
before enabling 2FA. Never replace an existing key.

### Mandatory administrator policy

Fresh installs enable `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true`. Existing
installations without this setting retain the previous disabled policy.
To change it, set `true` or `false` in `.env` and recreate the container.
For a fresh installer run, `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=false` is an opt-out.

When required, every administrator must enroll in the admin panel before signing
in elsewhere. The panel and server logs warn when enforcement is disabled;
the panel also warns separately if the encryption key is missing.
Ordinary users can enroll voluntarily; disabling enforcement does not remove
existing factors. Administrators cannot disable their own required factor.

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

Replace `admin` with the account username; use the standalone Compose file when
applicable. Reset removes the factor and revokes API sessions, not the password
or role. Sign in again and enroll a new factor. Keep the encryption key with
backups. Rolling back to a version without 2FA enforcement removes that protection.

## Relay configuration

The configured relay list is managed by HBBS and edited in ID server control.
Saved native relay-list commands override the deployment fallback RELAY;
both command spellings share one stored setting. Health checks may select
a subset for traffic but never replace the configured list in the editor.
Standalone Compose owns RELAY and disables relay-list editing; saved overrides
are retained but inactive in standalone mode.

For one configured relay the bundled API and builder use that address without
a second setting. For multiple configured relays, set a public relay address
for the builder if its target requires a single endpoint. Existing deliberately
distinct RUSTDESK_API_RUSTDESK_RELAY_SERVER environment values remain compatible,
as do explicit public builder prefills. A failed native query does not invent a
single relay address. Manually managed API deployments keep their existing endpoint.

## Native runtime policies

ID-server and relay settings saved in the admin panel live in the API database.
The bundled s6 `config-init` step initializes and migrates that database before
HBBS/HBBR start. Each native service independently exports a private snapshot of
saved policies before every process start, including independent service
restarts. Saved settings override startup environment settings.

Effective precedence for ID-server relay settings: saved admin policy > explicit
CLI/`RELAY` argument from the bundled launcher > hyphenated Rust environment
names (for example `RELAY-SERVERS`) > portable underscore aliases (for example
`RELAY_SERVERS`) when supported.

Relay block lists (blocklist/blacklist): admin removals and clears are persisted
in the database. The bundled launcher restores the database snapshot as the
complete list state on every native start (including after an unavailable
hbbr) and rewrites the legacy `blocklist.txt`/`blacklist.txt` files to match the
saved policy, so stale legacy entries cannot reappear. Direct standalone binary
invocations without `DESKFORGE_NATIVE_STATE_FILE` keep the legacy environment
and list-file behavior.

Fail-closed behavior: a database read or export failure, a missing or invalid
snapshot, or a malformed/invalid saved policy prevents the affected native
service from opening listeners; an export failure aborts the launcher before
exec. The bundled API persists supported native policy changes before
delivery. If live delivery fails, it reports an application failure ("Policy
saved, but live application failed or is unknown; inspect current state before
retrying") and the saved policy is restored at the next native start. Export or
validation failures do not overwrite a previous snapshot.

Because `config-init` runs API database initialization and migrations before
HBBS/HBBR, an unavailable external MySQL/PostgreSQL database or a failed
migration prevents the native services and the API from starting. The image
sets `S6_BEHAVIOUR_IF_STAGE2_FAILS=2`, so a failed stage2 initialization (for
example `config-init` or `key-secret`) halts the container instead of leaving
an unhealthy PID 1 with no listeners. Docker's restart policy then retries with
backoff (both bundled Compose files use `restart: unless-stopped`); a standalone
`docker run` without a restart policy exits and must be restarted after fixing
the database or configuration. Docker restart policies react to container exit,
not to healthcheck `unhealthy`; after startup, native longrun services retry
independently.

### Internal environment variables

These variables are reserved for the bundled s6 scripts; do not set them in
`.env`.

- `DESKFORGE_NATIVE_STARTUP=1`: set by `docker/scripts/api-run.sh`. Enables
  managed validation and persist-before-send in the API controller and disables
  the legacy `ReplayServerCmds` startup path (native services restore the
  snapshot themselves). Setting `DESKFORGE_NATIVE_STARTUP=1` on a standalone API
  server without a native snapshot disables legacy `ReplayServerCmds` replay and
  silently loses restart persistence for saved admin server commands.
- `DESKFORGE_NATIVE_STATE_FILE`: set by `docker/scripts/hbbs-run.sh` and
  `docker/scripts/hbbr-run.sh` to the private snapshot path
  (`/run/deskforge-hbbs-state.json` or `/run/deskforge-hbbr-state.json`); the
  bundled scripts export the snapshot before each native start. Do not set it
  manually: an unreadable or malformed snapshot fails native startup before
  listeners open, while leaving it unset keeps standalone environment and
  legacy list-file behavior.
- `DESKFORGE_MANAGED_API=1`: set by `docker/scripts/api-run.sh`. Enables the
  API-only supervised restart/apply path
  (`POST /api/admin/config/product_settings/apply`): after validating and
  auditing the staged configuration, the API drains HTTP responses and exits so
  s6 restarts only the API service, leaving HBBS/HBBR running. Do not set it in
  `.env`; manually supervised deployments restart the API through their
  process manager.

## Updates and backups

The published image supports Linux amd64 and arm64. Before updating, back up:

- `.env` and the Compose file, including the original JWT and encryption keys.
- `data/server`, `data/api` (including standalone certificates), `data/uploads`
  and the Compose project's `rdgen-data` volume.
- Any external database.

Stop the service or use a consistent database backup. Keep backups private.

From the existing Compose directory, using the existing project name (add
`-f compose.standalone.yaml` to each command for standalone HTTPS):

```bash
docker compose pull
docker compose up -d
docker compose ps
docker compose logs --tail=100
```

Check container health, the admin panel and client connectivity. Review upstream
Compose changes separately. After a successful installer rerun, missing keys
from the current `.env.example` are appended to `.env` as comments only.
Existing active and commented keys are not replaced or activated. A private
mode-600 `.env.bak.*` copy is created only when options are added. If the
template cannot be downloaded or `.env` cannot be safely inspected or updated,
the installer reports that synchronization could not complete and existing
values remain unchanged; symlinked or hardlinked `.env` files are skipped
without changes.
For a fixed image version, use a published `sha-<full commit SHA>` tag instead of `latest`.

For rollback after a database migration, stop the new deployment and restore the
matching pre-upgrade data, configuration and named-volume backup before starting
the previous image. Do not assume the previous binary can read a newer schema.

## Client Builder

See [Client Builder](../github-build/README.md) for GitHub setup, workflow
approval, first build and downloads.

## Moving an existing installation

### RustDesk OSS or SCTGDesk to DeskForge

Transfer only `id_ed25519` and `id_ed25519.pub`. Database migration is not supported;
do not transfer the old databases, `.env`, or JWT secret. Back up and stop the old
service. Find both key files in its
actual data storage: common container paths are classic OSS `/root`, OSS s6 `/data`, and
SCTGDesk `/usr/local/share/sctgdesk`. A bind mount uses its host path. For a named volume,
copy both files from the stopped container into a private host directory, using the actual
container key path:

```bash
old_container='old-server'
key_dir='/data'
stage='/path/to/private-deskforge-keys'
install -d -m 0700 "$stage"
docker cp "${old_container}:${key_dir}/id_ed25519" "$stage/"
docker cp "${old_container}:${key_dir}/id_ed25519.pub" "$stage/"
```

Prepare [Manual setup](#manual-setup) in a fresh directory, but do not start
DeskForge yet. The following copies the key pair from the staging directory;
adjust both paths to your deployment. It stops if either source is missing,
empty or unreadable, or either destination already exists (including symlinks).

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

Continue only if both keys copied successfully. Set client-reachable addresses,
run `docker compose up -d` from the new deployment directory and verify the public key.
Keep the original installation and backup until verified. To roll back, stop
DeskForge and restart the old service with its original configuration and data.

### Existing DeskForge Compose deployment

Back up `.env` and data. Before switching to the current root `compose.yaml`,
retain required WS port mappings or enable the [gateway](#existing-deployments).
Use the existing deployment directory, JWT and `SECRET_ENCRYPTION_KEY` (if set).
Historical unbounded public build-download links are retired on upgrade; see the
[API capability policy](../api/README.md#public-capability-routes). Restoring an older
pre-upgrade database backup also restores those links on an older API.
Move any settings from the old Compose file into `.env`. Keep the actual Compose
project name to reuse named volumes (check it; an older installation may use `docker`).

Stop the old service without removing its container. If it did not bind-mount `data/uploads`,
rescue container-local uploads before the first new `up` replaces the container:

```bash
old_container='old-rustdesk-container'
mkdir -p ./data/uploads
docker cp "${old_container}:/app/resources/public/upload/." ./data/uploads/
```

Skip if uploads are already bind-mounted. Stop and remove retired local builder containers
if present, retaining the `rdgen-data` volume. Pull and start with the actual
project name and existing data directory:

```bash
project='docker'
sudo docker compose -p "$project" pull
sudo docker compose -p "$project" up -d
```

Verify service health and `data/server/id_ed25519.pub`. For rollback, stop DeskForge
and restart with the original project name, Compose file and pre-upgrade data
backup if the database was migrated.

## Source build

Prepare the environment as in [Manual setup](#manual-setup) without starting
the published image. Build and run the local source image using
[Dev Commands](../CONTRIBUTING.md#dev-commands). Client builds use
[Client Builder](../github-build/README.md); preserve the `rdgen-data` volume
during upgrades.

## Environment notes

- The bundled HBBS/HBBR launchers always require the server key (`-k _`).
  `ENCRYPTED_ONLY` and raw `KEY` do not control this deployment and are no
  longer advertised in the environment template.
- `RUSTDESK_API_RUSTDESK_KEY_FILE` is the API public-key file setting; the older
  `RUSTDESK_API_KEY_FILE` spelling was not read by Viper. The default remains
  `/data/id_ed25519.pub`. The API validates the native padded-base64 public key
  before using it. See [retired configuration](#retired-configuration) before
  upgrading an installation with a raw key override.
- Configure OAuth/OIDC providers in the admin panel. The historical
  `RUSTDESK_API_OAUTH_*` environment entries are not supported.
  See [OAuth redirect compatibility](#oauth-redirect-compatibility) before upgrading.
- Legacy `oss`, `cache`, and `redis` YAML sections are ignored; remove them from
  custom configuration files. Local PNG uploads continue to use persistent
  `data/uploads`; existing files and valid external branding URLs are unchanged.
- `SECRET_ENCRYPTION_KEY`: required for new non-empty GitHub/OAuth credentials,
  secret-bearing Custom Builder operations, LDAP bind password overrides and TOTP enrollment.
  Missing keys cause secret writes to fail rather than store plaintext.
  See [credential migration](#credential-migration) for existing data.
- `RUSTDESK_API_RUSTDESK_PUBLIC_*`: optional Custom Client Builder prefills, distinct from
  operational server addresses. Unset prefill values fall back to their operational
  values. `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` also supplies the public HTTP(S)
  origin used by the build runner to fetch branding assets; it must be reachable by that
  runner and has no operational-address fallback.

### Credential migration

Before upgrading, stop all old API writers and back up the database and deployment
configuration with restricted access. Keep the existing SECRET_ENCRYPTION_KEY; do
not replace it. Startup migrates legacy GitHub credentials, OAuth client secrets
and secret-bearing or noncanonical custom-build/preset JSON in one data transaction
and records a durable completion marker in that same transaction. Later starts skip
credential scanning and decryption entirely. Installations already at schema version
290 are handled idempotently, including databases where the earlier startup credential
migration did not complete. The migration runs before HTTP requests or build polling
can access the data.

A missing key when stored credentials require encryption or decryption, failed
authentication of existing ciphertext, unknown encryption
version, malformed custom JSON or database failure prevents API startup and rolls
back both credential changes and the completion marker, so a later startup retries
the migration. Restore the original key or repair/restore the affected
record from a trusted backup; local recovery commands remain available without
applying credential migration. An
installation with only legacy plaintext has no ciphertext with which to verify a
key, so the operator must confirm the configured key is the intended one. Never
generate a replacement automatically. Do not start old API replicas against the
migrated database: an older OAuth reader would see ciphertext instead of the
credential. For rollback use the pre-upgrade backup and matching configuration.
Existing backups and database pages/logs may contain historical plaintext; protect
and retire them according to your database's backup and sanitization procedures.

### Retired configuration

Before upgrading, keep the existing native private/public keypair and the
deployment configuration backed up.

| Retired input | Supported replacement | Upgrade behavior |
| --- | --- | --- |
| `rustdesk.key` / `RUSTDESK_API_RUSTDESK_KEY` | `rustdesk.key-file` / `RUSTDESK_API_RUSTDESK_KEY_FILE` | A nonempty legacy value is accepted only as a continuity check against the validated file, never as the effective key. |
| `ldap.tls-verify` / `RUSTDESK_API_LDAP_TLS_VERIFY` | `ldap.tls-skip-verify` / `RUSTDESK_API_LDAP_TLS_SKIP_VERIFY` | If the preferred setting is absent, invert the explicit legacy boolean at startup; remove the old input after conversion. |
| `gin.admin-addr` / `RUSTDESK_API_GIN_ADMIN_ADDR` | `gin.api-addr` for the shared HTTP listener | The old field was unused; remove it from custom configuration. |
| `app.api-base` / `RUSTDESK_API_APP_API_BASE` | `rustdesk.public-api-server` / `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` for runner-fetched branding assets | The old field was unused; non-strict YAML loading ignores it, and it should be removed from custom configuration. |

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
