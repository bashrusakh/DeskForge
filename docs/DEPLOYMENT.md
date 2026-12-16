# Deployment and environment

Variable defaults are in [`.env.example`](../.env.example).

## Fresh install

Install Docker Engine with Compose v2 and `curl`. Run the installer from the
[README](../README.md#quick-start) with access to Docker and permission to create
missing files in the chosen directory. Use sudo if needed. The default is
`/opt/stacks/deskforge/`; override with an absolute `DESKFORGE_INSTALL_DIR`,
for example `... | sudo DESKFORGE_INSTALL_DIR=/srv/deskforge sh`.

The installer creates missing configuration files, generates independent unique
JWT and secret-encryption keys for a fresh `.env` (mode `600`), enables mandatory
administrator 2FA and the same-origin WebSocket gateway by default, validates Compose,
pulls the image and starts the service.
To opt out on a fresh install, pass `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=false`
to the installer, or set it to false in `.env` and recreate the container.
It never rewrites existing Compose or `.env` files or changes their permissions.
If an existing `.env` has no usable JWT, set `RUSTDESK_API_JWT_KEY` manually
(for example, generate a key with `openssl rand -hex 32`) before retrying.
If persistent data exists but `.env` is missing, restore the original configuration
and keys; the installer refuses to invent replacement keys. Back up both keys.
Custom Compose environment overrides are managed by the administrator.

Edit configuration and restart with (prefix with `sudo` when the files are root-owned):

```bash
sudoedit /opt/stacks/deskforge/.env
sudo sh -c 'cd /opt/stacks/deskforge && docker compose up -d'
```

Set remote `RUSTDESK_API_RUSTDESK_*` addresses in `.env` to values clients can reach;
`RELAY` may remain blank or name the externally reachable relay. Use `https://`/`wss://`
only when TLS is configured. Keep the existing JWT on subsequent deployments.
Persistent directories are `data/server` (`/data`),
`data/api` (`/app/data`), and `data/uploads` (`/app/resources/public/upload`). Admin panel:
`http://<host>:21114/admin/`, login `admin`. The generated password is printed once in
the container log; retrieve it without exposing other log lines:

```bash
sudo docker compose --project-directory /opt/stacks/deskforge logs | grep "Admin Password"
```

Configure RustDesk clients with ID server `<host>:21116` and relay `<host>:21117`;
the API is `http://<host>:21114`. Set the client's key to the public key in
`/opt/stacks/deskforge/data/server/id_ed25519.pub` (read with
`sudo cat /opt/stacks/deskforge/data/server/id_ed25519.pub`). Published host ports are
defined in the root [`compose.yaml`](../compose.yaml); allow the required TCP/UDP ports
through the host firewall and any upstream firewall. The default publishes TCP 21114,
21115–21117 and UDP 21116. TCP 21118/21119 are internal ID/relay WebSocket ports
in the fresh-install gateway configuration. See [WebSocket gateway](#websocket-gateway)
for direct WebSocket access and migration of existing deployments.

Keep the deployment directory and `.env` accessible only to trusted administrators.
Docker access is root-equivalent for a standard rootful daemon. New deployment and data
directories use mode `770`, Compose `640`, and `.env` `600`. With sudo, new files
and directories belong to the invoking user and group. Existing permissions and ownership
are unchanged.

## Web client

The built-in web client is enabled by default (`app.web-client: 1` in the
bundled API configuration). Both standard and standalone Compose deployments
inherit this default unless `.env` overrides it.

Open `/webclient/` on the public API origin: it redirects to the Vue web
client at `/webclient/ui/`. To disable browser-based remote sessions, set
`RUSTDESK_API_APP_WEB_CLIENT=0` in `.env`; set it to `1` to re-enable them.
Apply the change from the deployment directory:

```bash
docker compose up -d
```

For standalone HTTPS, use `docker compose -f compose.standalone.yaml up -d`
instead. Compose recreates the container when its environment changes; a simple
container restart does not reload `.env`. The admin UI reports the server's
current web client availability. Disabling the web client does not disable the
native client API or the ID/relay services. Browser connectivity also requires
reachable WebSocket endpoints; see [WebSocket gateway](#websocket-gateway).

## WebSocket gateway

Fresh installations set `DESKFORGE_WS_PROXY=1` in `.env`. The built-in web
client uses the same origin as the web UI: `/ws/id` → local HBBS (21118)
and `/ws/relay` → local HBBR (21119). It uses WS over HTTP or WSS over HTTPS;
the gateway does not provide TLS by itself. Native TCP/UDP ports are unchanged.
The gateway routes are available only when the built-in web client is enabled.

### External reverse proxy

For a single-node deployment, leave `DESKFORGE_DOMAIN` unset and use the gateway.
Forward the entire public host, including `/ws/id` and `/ws/relay` with WebSocket
upgrades, to HTTP 21114. The proxy must preserve the original `Host` header:
the gateway rejects a mismatching `Origin` host with HTTP 403. Set
`RUSTDESK_API_GIN_TRUST_PROXY` to the actual trusted proxy IP/CIDR so client IPs
are preserved. Restrict direct access to backend HTTP/WS ports; do not apply
interactive web-login middleware to protocol WebSocket routes.

### Direct WebSocket endpoints

For distributed ID/relay servers or dedicated WSS endpoints, leave
`DESKFORGE_DOMAIN` unset and set `DESKFORGE_WS_PROXY=0`. The gateway targets only
local HBBS/HBBR. If the local WS endpoints need direct host access, add the
following entries under the service's existing `ports` in `compose.yaml`:

```yaml
      - 21118:21118
      - 21119:21119
```

For HTTPS, terminate TLS in front of both WS endpoints (do not expose plaintext
on the public WSS listener). In direct mode the browser derives endpoints from
the configured server host and ports (default ID WS 21118, relay WS 21119).
An HTTPS page connects using WSS; plaintext HBBS/HBBR cannot accept it directly.

### Existing deployments

Updates do not rewrite existing `.env` or Compose files. An unset
`DESKFORGE_WS_PROXY` still means direct mode outside standalone HTTPS.
To migrate an existing single-node deployment, set `DESKFORGE_WS_PROXY=1`,
configure the reverse proxy as above if applicable, and recreate the container
with `docker compose up -d`. After verifying browser connectivity, remove
21118/21119 host mappings if no direct WS consumers need them. Do not replace
an existing direct-mode Compose file with the new default without restoring any
required WS mappings or enabling the gateway. Standalone HTTPS always enables
the gateway, even when `DESKFORGE_WS_PROXY=0`.

## Standalone HTTPS

Use the default Compose deployment behind a reverse proxy (HTTP port `21114`), or
use [`compose.standalone.yaml`](../compose.standalone.yaml) for automatic HTTPS with
Let's Encrypt. Both use the same persistent data and image.

For standalone, keep a valid `.env` with a unique JWT key, set
`DESKFORGE_DOMAIN=desk.example.org`, point public DNS to the server, and allow inbound
TCP 80/443 in addition to the RustDesk ports. Ports 80/443 must be free. The installer
uses the default HTTP Compose file; prepare `.env` and stop that deployment before
setting the domain. Download `compose.standalone.yaml` beside `.env` and run:

```bash
docker compose -f compose.standalone.yaml up -d
```

Open `https://desk.example.org/admin/`. The first TLS connection obtains the
certificate automatically; Go renews it and caches it in `data/api/acme/` (keep
this directory private and backed up). HTTP is used only for the ACME challenge
and redirect; the plaintext API on 21114 is not served in this mode.
The standalone file sets the advertised ID, relay and API addresses to the
domain; adjust it for nonstandard ports or separate nodes. Configure native clients
with API `https://desk.example.org`.

The built-in Web Client uses the same certificate and HTTPS listener for WSS:
`wss://desk.example.org/ws/id` → HBBS 21118 and `wss://desk.example.org/ws/relay`
→ HBBR 21119. The raw WebSocket ports stay internal in standalone Compose.
Native TCP/UDP clients continue using the existing ID/relay ports.

When switching an existing deployment, stop it first and use the same Compose
project name. Use `docker compose -f compose.standalone.yaml` for subsequent logs,
updates and restarts. Leave `DESKFORGE_DOMAIN` unset for external TLS termination;
configure public API addresses and trusted proxy settings for your reverse proxy.

## Two-factor authentication

2FA applies to web, RustDesk account and OIDC login. It does not affect devices
using only the server public key. Ordinary users can enroll voluntarily.

### Mandatory administrator policy

Fresh installations use `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true` by default
(opt-out). The installer generates an independent stable `SECRET_ENCRYPTION_KEY`.
For manual fresh deployment from `.env.example`, generate both blank keys before
starting. Configure HTTPS before entering credentials or enrolling over a network.
Existing deployments keep their original `.env`; if the policy is absent, the
API fallback remains false. Do not copy a fresh template over an existing
deployment. To enable the policy on an existing deployment, preserve the current
encryption key (or configure a new one only if no encrypted data depends on one):

```dotenv
RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true
```

To opt out, set the value to false. Recreate the API container after either
change. When enabled, it is enforced for every administrator, including
existing accounts and newly promoted users.

When enforcement is disabled, the API logs a prominent SECURITY WARNING banner on each server startup
(visible in `docker compose logs rustdesk`). The admin panel displays an
administrator-only warning while enforcement is off, and separately reports
whether the signed-in administrator has enabled their own 2FA. A missing
encryption key is reported independently. These warnings do not enable policy
or block ordinary optional-MFA sign-in.

With enforcement enabled:

- A password or independent OIDC first factor produces a five-minute, enrollment-only
  challenge in the web admin panel. No API access token or JWT is issued before
  enrollment. Scan the QR code, confirm the authenticator code, save the recovery
  codes, and sign in again using 2FA.
- Stock/native RustDesk and bundled WebClient sign-in reject unenrolled administrators
  with instructions to enroll through the admin panel first.
- Password-only API sessions of unenrolled administrators cannot access resources
  or authorize session-derived SSO while policy is active. Successful enrollment
  revokes all old API sessions and pending challenges. Existing enrolled sessions
  are unchanged. This does not revoke already issued stateless HBBS JWTs or close
  active remote-control sessions.
- Administrators cannot disable 2FA via API or UI. Local `reset-2fa` remains
  an operator recovery tool: the next login requires fresh enrollment. Never
  discard or rotate an existing encryption key; missing keys fail closed.
- The operator can explicitly revert the policy in server configuration if necessary;
  this does not remove existing factors. Password-only sessions blocked solely by
  policy may become usable until their expiry if policy is deliberately disabled.

### Voluntary enrollment

1. Serve the web/API over HTTPS and configure `SECRET_ENCRYPTION_KEY` in `.env`
   (if unset, generate a random value with `openssl rand -hex 32` and recreate
   the container; never replace an existing key).
2. Sign in, open **Profile → Two-factor authentication**, scan the QR code
   with a standard authenticator app and confirm a six-digit code.
3. Save the ten single-use recovery codes before signing in again.

Enabling or disabling 2FA revokes existing web/API sessions. The existing HBBS
`MUST_LOGIN` check validates JWT signatures and expiry without consulting the API
session database, so previously issued JWTs may still satisfy that connection
check until expiry. This does not terminate active remote-control sessions.
Configuration changes require a login within the last five minutes. Sessions from
before the update require a new login for these changes. Web SSO and OAuth account
binding confirmed through an existing session preserve that session's original
full-login time. Adding or removing a provider and setting a first local
password also require a recent full login. Later independent provider logins
are new authentications. Revoked source sessions cannot complete delegated
logins. Five failed factor attempts trigger escalating account lockouts
(5 minutes, 15 minutes, 1 hour, 6 hours, then 24 hours); successful factor
verification or a local unlock/reset clears the escalation. To replace lost or used
backup codes, sign in with the authenticator and select **Regenerate recovery codes**;
this invalidates the old set and revokes existing API sessions. Use a recovery code in the web login if the
authenticator is lost. After successful recovery login, disable and re-enroll 2FA.
A trusted server operator can recover any account, including the main administrator, using the local deployment. If the factor is still available, prefer unlocking:

```bash
docker compose exec -w /app rustdesk /app/apimain unlock-2fa admin
```

This clears only the failed-attempt counter and lockout. TOTP, recovery codes,
replay protection, pending challenges, and existing API sessions remain intact.
The next login still requires the second factor.

If the factor and recovery codes are lost, perform a full reset:

```bash
docker compose exec -w /app rustdesk /app/apimain reset-2fa admin
```

Use the selected Compose file (e.g. `-f compose.standalone.yaml`) and replace
`admin` with the account username. A reset disables the factor, removes the TOTP
secret and recovery codes, clears replay and lockout state, and revokes existing
API sessions. Both commands are local-only and log the username on success.
Neither changes the password or account role. After a reset, sign in again and
re-enroll 2FA.
Keep the existing
encryption key with database backups. Administrator-enforced enrollment is not
part of this initial optional-account feature. Do not downgrade to a server
version without 2FA enforcement while enrolled accounts exist; such a version
will not enforce their factors. Follow the backup/restore procedure for rollback.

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

Copy both keys to a fresh DeskForge destination **before** running the installer:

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

Then run the installer, set client-reachable addresses, and verify the public key. Keep
the old installation and backup until verified; rollback by stopping DeskForge and
restarting the old service with its original data and configuration.

### Existing DeskForge Compose deployment

Back up `.env` and data, then run the current root `compose.yaml` from the directory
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

Skip if uploads already reside in the bound directory. Then pull and start using the same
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

From the repository root, set independent unique nonempty `RUSTDESK_API_JWT_KEY`
and `SECRET_ENCRYPTION_KEY` in `.env` for fresh deployments (preserve existing
keys). The
source overlay uses `deskforge:source`, separate from the published image. Build and
start commands are in [CONTRIBUTING.md, Dev Commands](../CONTRIBUTING.md#dev-commands).

The source overlay builds the combined server/API/admin UI image only. Client
builds use the GitHub provider described in [Client Builder](../github-build/README.md).
If you previously started the retired local client builders manually, stop and
remove those containers before upgrading. Keep the existing `rdgen-data` volume:
it contains client build artifacts. Do not remove deployment volumes as part of
this cleanup.

`SOURCE_DATE_EPOCH` sets Rust build metadata for local builds; otherwise active builds use `unknown`. CI uses a stable image epoch (`0`) and passes `RUST_BUILD_EPOCH` (the latest commit touching Rust sources or the Dockerfile) only to the final Rust build. This preserves deterministic Rust metadata without invalidating dependencies or Rust binaries on unrelated API/UI commits.
Wall-clock metadata is limited to local debug builds with
`RUSTDESK_NON_REPRODUCIBLE_DEBUG=1`.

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

### GHCR publication (maintainers)

The first successful publication may create a private package. Make it Public in GitHub
Settings if anonymous pulls are needed; a public package cannot be made private again.
Verify with an unauthenticated pull and installed smoke test.
