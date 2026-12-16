# Deployment and environment

Variable defaults are in [`.env.example`](../.env.example).

## Fresh install

Run the [installer](../README.md#quick-start) with Docker access. It creates
missing files in `/opt/stacks/deskforge` (override with `DESKFORGE_INSTALL_DIR`),
generates independent JWT and secret-encryption keys, and starts the published image.
Existing configuration and permissions are preserved. Fresh installs enable the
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
`data/` but no `.env`.

### Configuration and network

Edit `.env` and apply changes from the deployment directory:

```bash
docker compose up -d
```

Use sudo if required. A container restart does not reload environment changes.
For standalone deployments, add `-f compose.standalone.yaml` to Compose commands.

Set `RUSTDESK_API_RUSTDESK_*` addresses to client-reachable endpoints.
`RELAY` can be empty or specify the externally reachable relay.

| Purpose | Default endpoint |
| --- | --- |
| API / admin / browser gateway | TCP 21114 |
| NAT test | TCP 21115 |
| ID server | TCP/UDP 21116 |
| Relay | TCP 21117 |

Open required ports at the host and upstream firewall. The standard Compose
keeps WS 21118/21119 internal; see [WebSocket gateway](#websocket-gateway).
Configure native clients with the ID and relay endpoints, public API URL and the
public key in `data/server/id_ed25519.pub`.

Persistent storage: `data/server`, `data/api`, `data/uploads`, and the named
`rdgen-data` volume. Keep the directory, keys and Docker access private.
The installer creates directories with mode 770, Compose with 640, and
`.env` with 600; when using sudo, new files belong to the invoking user/group.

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
Set `RUSTDESK_API_GIN_TRUST_PROXY` to the actual trusted proxy IP/CIDR.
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

## Standalone HTTPS

For automatic Let's Encrypt certificates without a reverse proxy, use
[`compose.standalone.yaml`](../compose.standalone.yaml).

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

## Updates and backups

The published image supports Linux amd64 and arm64 hosts. Before updating, back up
the deployment's `.env`, Compose file, server keys and database, API database and
uploads, and the actual Compose project's named `rdgen-data` volume (client build
outputs). Standalone certificates are included in `data/api/acme/`. Stop the service
or use a consistent database backup; external databases
need their own backup. Keep the encryption/JWT keys and backups private.

From the existing Compose directory, using the existing project name (add
`-f compose.standalone.yaml` to each command for standalone HTTPS):

```bash
docker compose pull
docker compose up -d
docker compose ps
docker compose logs --tail=100
```

Use sudo if required. Check that the container is healthy, open the admin panel,
and verify client connectivity. If `pull` or `up` fails, correct the reported error
and retry; the installer does not change existing configuration.
The installer preserves an existing `compose.yaml`; review changes to the published
Compose file separately rather than assuming a rerun updates it. For a fixed image
version, replace `latest` with a published `sha-<full commit SHA>` tag in your Compose file.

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

Prepare a fresh deployment using [Manual setup](#manual-setup), including its new
`.env` and Compose file, **without starting it yet**. Copy both keys to the fresh
destination before the first start:

```bash
stage='/path/to/private-deskforge-keys'
src="$stage/id_ed25519"
pub="$stage/id_ed25519.pub"
dest='/opt/stacks/deskforge/data/server'
if [ -f "$src" ] && [ -s "$src" ] && [ -r "$src" ] &&
   [ -f "$pub" ] && [ -s "$pub" ] && [ -r "$pub" ] &&
   sudo test ! -e "$dest/id_ed25519" && sudo test ! -L "$dest/id_ed25519" &&
   sudo test ! -e "$dest/id_ed25519.pub" && sudo test ! -L "$dest/id_ed25519.pub"; then
  sudo install -d -m 0750 "$dest" &&
    sudo install -m 0600 "$src" "$dest/id_ed25519" &&
    sudo install -m 0644 "$pub" "$dest/id_ed25519.pub"
else
  printf 'Check both source files and destination; nothing copied.\n' >&2
fi
```

Continue only after both keys were copied successfully. Set client-reachable
addresses, run `docker compose up -d` from the fresh deployment directory, and
verify the public key. Keep
the old installation and backup until verified; rollback by stopping DeskForge and
restarting the old service with its original data and configuration.

### Existing DeskForge Compose deployment

Back up `.env` and data. Before switching to the current root `compose.yaml`,
retain required WS port mappings or enable the [gateway](#existing-deployments).
Run Compose from the directory
containing the existing `.env`, `data/server`, `data/api`, and `data/uploads`. Preserve
the JWT and `SECRET_ENCRYPTION_KEY` (if configured); move needed values formerly
supplied by the old Compose file into `.env` using the template above. Use the old Compose project name so its named volumes are reused
(for the former `docker/docker-compose.yml` run from `docker/`, commonly `docker`; check
the actual name).

Stop the old service without removing its container. If it did not bind-mount `data/uploads`,
rescue container-local uploads before the first new `up` replaces the container:

```bash
old_container='old-rustdesk-container'
mkdir -p ./data/uploads
docker cp "${old_container}:/app/resources/public/upload/." ./data/uploads/
```

Skip if uploads already reside in the bound directory. If migrating from a deployment
with separate local client-builder containers, stop and remove those containers
while retaining the `rdgen-data` volume. Then pull and start using the same
project name and data directory:

```bash
project='docker'
sudo docker compose -p "$project" pull
sudo docker compose -p "$project" up -d
```

Confirm the service and `data/server/id_ed25519.pub`. To roll back, stop DeskForge first
(it uses the same ports), then restart the old deployment with its original project name,
Compose file, and pre-upgrade data backup if the new deployment migrated the database.

## Source build

Prepare the environment as in [Manual setup](#manual-setup) without starting
the published image. Build and run the local source image using
[Dev Commands](../CONTRIBUTING.md#dev-commands). Client builds use
[Client Builder](../github-build/README.md); preserve the `rdgen-data` volume
during upgrades.

## Environment notes

- `SECRET_ENCRYPTION_KEY`: required for new non-empty secret writes and secret-bearing
  Custom Builder operations and TOTP enrollment; without it those writes are rejected, not stored in
  plaintext. Existing plaintext rows remain readable and are encrypted when saved again
  with the key configured.
- `RUSTDESK_API_RUSTDESK_PUBLIC_*`: optional Custom Client Builder prefills, distinct from
  operational server addresses. Unset prefill values fall back to their operational
  values. `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` also supplies the public HTTP(S)
  origin used by the build runner to fetch branding assets; it must be reachable by that
  runner and has no operational-address fallback.
