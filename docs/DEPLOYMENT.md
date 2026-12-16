# Deployment and environment

Variable defaults are in [`.env.example`](../.env.example).

## Fresh install

Run the [installer](../README.md#quick-start) with Docker access. It creates
missing files in `/opt/stacks/deskforge` (override with `DESKFORGE_INSTALL_DIR`),
generates independent JWT and secret-encryption keys, and starts the published image.
Existing configuration values and permissions are preserved. On a rerun, the installer
reuses the project name and ordered Compose files recorded by existing containers.
Without containers it uses normal Compose discovery (including overrides), or the
standalone file if it is the only base file. When both variants exist, specify
`COMPOSE_FILE` explicitly; ambiguous existing deployments require a manual update.
Fresh installs enable the
WebSocket gateway and administrator 2FA.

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
RELAY specifies comma-separated client-reachable relay servers announced by
HBBS. The bundled launcher passes nonempty RELAY as an explicit argument,
taking precedence over RELAY-SERVERS / RELAY_SERVERS. RENDEZVOUS_SERVERS and
SOFTWARE_URL are portable aliases; explicit CLI/INI and hyphenated values win.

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

## Web client

Open `/webclient/` on the public API origin. The web client is enabled by default.
Set `RUSTDESK_API_APP_WEB_CLIENT=0` to disable browser sessions and gateway routes;
set it to `1` to restore them. Apply as described under
[Configuration and network](#configuration-and-network). Native clients remain available.

## WebSocket gateway

Fresh installs use `DESKFORGE_WS_PROXY=1`: the web client connects to
`/ws/id` (local HBBS 21118) and `/ws/relay` (local HBBR 21119) on its own origin.
HTTP uses WS; HTTPS uses WSS. Native TCP/UDP ports are unchanged.

### External reverse proxy

Leave `DESKFORGE_DOMAIN` unset. Terminate TLS at the proxy and forward the
entire host to HTTP 21114, including WebSocket upgrades. Preserve the original
`Host` header; a mismatching `Origin` host is rejected with HTTP 403.
Set `RUSTDESK_API_GIN_TRUST_PROXY` to the actual trusted proxy IP/CIDR
(comma-separated for multiple proxies). When unset, forwarded IP headers are
ignored; the backend uses the transport peer IP for rate limits and auditing.
Existing reverse-proxy deployments relying on implicit trust must configure
this setting explicitly before upgrading. Standalone HTTPS ignores it.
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

The configured relay list is managed by HBBS and edited in the existing ID
server control panel. Saved native relay-list commands override the deployment
fallback RELAY; both command spellings share one stored setting. Health checks
may select a subset for traffic but never replace the configured list in the
editor. Standalone Compose owns RELAY and disables relay-list editing; saved
relay-list overrides are retained but inactive in standalone mode.

For one configured relay the API and builder use that address without a
second setting. For multiple configured relays, set an explicit public relay
address for the builder if its target requires a single endpoint. Existing
deliberately distinct RUSTDESK_API_RUSTDESK_RELAY_SERVER environment values
are respected as compatibility overrides, as are explicit public builder
prefills. A failed native query does not invent a single relay address.

## Native runtime policies

ID and relay settings saved in the admin panel are stored in the API database.
The bundled s6 services initialize the database before starting HBBS/HBBR and
read the saved settings again before each native process starts, including an
independent service restart. Saved settings override the corresponding startup
environment settings. A failed database read prevents the affected native
service from opening listeners instead of falling back to weaker defaults.

If an admin command is saved but live delivery fails, the API reports an
application failure; verify the active state before retrying. The saved
settings are restored at the next native service start.

## Product settings

Use Server configuration in the administration panel for supported product
settings. Explicit saved overrides take precedence over deployment fallbacks;
reset removes the override. Changes are staged until the API restarts. The
bundled supervisor can restart the API from the panel without restarting HBBS
or HBBR. Browser gateway sessions can disconnect. Deployment topology, domain,
ACME, database and infrastructure secrets remain host-managed. For recovery
and the exact precedence rules, see the [API settings documentation](../api/README.md#product-configuration-storage).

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
template cannot be downloaded or the file cannot be safely updated, the
installer reports that synchronization was skipped. Linked `.env` files are
not rewritten.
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

- HBBS/HBBR always require the server key in the bundled deployment; legacy
  ENCRYPTED_ONLY and raw KEY do not control it.
- RUSTDESK_API_RUSTDESK_KEY_FILE is the public-key file setting; the older
  RUSTDESK_API_KEY_FILE spelling was not read by Viper.
- OAuth/OIDC providers are managed in the admin panel; historical
  RUSTDESK_API_OAUTH_* entries are not supported.
- Redis/cache ENV entries were not loaded by bundled YAML; custom YAML remains supported.

- `SECRET_ENCRYPTION_KEY`: required for new non-empty secret writes and secret-bearing
  Custom Builder operations and TOTP enrollment; without it those writes are rejected, not stored in
  plaintext. Existing plaintext rows remain readable and are encrypted when saved again
  with the key configured.
- `RUSTDESK_API_RUSTDESK_PUBLIC_*`: optional Custom Client Builder prefills, distinct from
  operational server addresses. Unset prefill values fall back to their operational
  values. `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` also supplies the public HTTP(S)
  origin used by the build runner to fetch branding assets; it must be reachable by that
  runner and has no operational-address fallback.
