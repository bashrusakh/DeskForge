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
| `rdgen-data` (named volume) | Client build output |

Keep the directory, keys and Docker access private. The installer creates new directories with mode 770, Compose files with 640 and `.env` with 600; when using sudo, new files belong to the invoking user/group.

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
- Actual Compose project's `rdgen-data` named volume.
- Any external database.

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

## Image channels

Registry: `ghcr.io/bashrusakh/deskforge`

| Tag | Contract |
| --- | --- |
| `latest`, `stable` | Same tested stable release manifest; advances only on a stable Git tag build |
| `MAJOR.MINOR.PATCH` | Stable Git tag `vMAJOR.MINOR.PATCH` |
| `beta` | Tested development build, opt-in and unstable |
| `sha-<full commit SHA>` | Tested build identified by source commit |

Choose a version tag to pin a release or a digest for exact artifact identity. The installer downloads templates from main; review compatibility with your chosen image.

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

`RUSTDESK_API_LOGGER_PATH` selects file logging (without a configured path, stdout only). `RUSTDESK_API_LOGGER_LEVEL` defaults to info; accepts trace, debug, info, warn/warning, error (fatal/panic map to error), case-insensitively. Unknown values warn and fall back to debug. Recreate to apply environment changes. Local maintenance subcommands log only to stdout to avoid concurrent rotation.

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

Required administrators must enroll in the admin panel before signing in elsewhere and cannot remove their own required factor. Disabling enforcement does not remove existing factors. The panel and logs warn when enforcement is off; the panel also warns separately if the encryption key is missing.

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
| `RENDEZVOUS_SERVERS`, `SOFTWARE_URL` | Portable aliases; explicit CLI/INI and hyphenated names win. |
| `RUSTDESK_API_RUSTDESK_KEY_FILE` | Validated native public-key file (default `/data/id_ed25519.pub`); older `RUSTDESK_API_KEY_FILE` was not read. |
| `SECRET_ENCRYPTION_KEY` | Required for nonempty GitHub/OAuth credentials, secret-bearing builder data, LDAP bind password, TOTP, address-book and web-share credentials. No key rotation; missing key rejects secret writes. Do not reuse the builder workflow payload key. |
| `RUSTDESK_API_RUSTDESK_PUBLIC_*` | Optional builder prefills; unset falls back to operational endpoints. `PUBLIC_API_SERVER` is also the branding-asset origin reachable by GitHub runners (no operational fallback for that purpose). |

Bundled native launchers require the server key (`-k _`); raw `KEY` and `ENCRYPTED_ONLY` do not control them. Configure OAuth/OIDC in the admin panel, not historical `RUSTDESK_API_OAUTH_*` variables. Remove ignored legacy `oss`, `cache`, `redis`, and `rustdesk.personal` YAML sections or `RUSTDESK_API_RUSTDESK_PERSONAL`; uploads and existing address books, entries and tags are retained.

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


### Requiring key exchange v1

`REQUIRE_KX_V1=Y` (default, including unset/empty) offers v1 and refuses v0 native TCP exchange; it requires the ID server's private signing key. Invalid explicit values abort startup. To permit legacy clients, set `N` and recreate/restart; removing the option restores `Y`. The effective value and refusals are logged.

WS clients omitting key exchange (the browser client uses TLS), NAT-test and UDP are unaffected. With `Y`, WS clients attempting exchange are refused because no v1 offer exists. Values are trimmed and case-insensitive; explicit `--require-kx-v1`/INI and `REQUIRE-KX-V1` take precedence over the underscore alias.

### STUN responder

`STUN=Y` enables RFC 8489 Binding on the existing HBBS UDP port (21116 by default); no additional port is needed. Point clients/ICE agents at that host and port.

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
| `HBBS_METRICS_PORT` | 21120 |
| `HBBR_METRICS_PORT` | 21121 |

The bundled Compose files do not publish metrics ports. Add mappings to the service for exporters that must be reached outside the container, e.g. append these mappings alongside existing ports for local host monitoring:

```yaml
ports:
  - 127.0.0.1:21120:21120
  - 127.0.0.1:21121:21121
```

Keep these unauthenticated endpoints private or restrict access at the firewall/proxy.

| Endpoint | Response |
| --- | --- |
| `GET /metrics` | Prometheus text format; `deskforge_hbbs_*` / `deskforge_hbbr_*` counters and gauges, process-local and reset on restart |
| `GET /health` | 200, short plaintext body |

Unknown paths return 404; non-GET methods return 405. Invalid explicit ports/bind IPs abort the native process with an error; effective listen addresses are logged. HBBS explicit CLI/INI and hyphenated names win over underscore aliases; HBBR CLI wins over its environment values.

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

## Upgrade compatibility reference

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
