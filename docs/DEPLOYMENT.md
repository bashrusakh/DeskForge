# Deployment and environment

Operational reference for running DeskForge. The quick start is in the [README](../README.md);
every variable is listed with a comment in [`.env.example`](../.env.example).

## Installer and fresh setup

The one-line installer requires `curl`, `jq`, Docker Engine with the Docker Compose v2
plugin, and a running Docker daemon; run it as root (for example, with `sudo`). It
downloads the root `compose.yaml` and `.env.example` from the same `main` ref as
`install.sh`, then pulls `ghcr.io/bashrusakh/deskforge:latest` and starts it. It does not
clone the repository, build an image, or install Docker. A published commit can be pinned
by changing the image to `ghcr.io/bashrusakh/deskforge:sha-<full-commit-sha>`.

### First package publication

The first successful GitHub Container Registry (GHCR) publication may create the package
with private visibility. After that first successful publish from `main`, a maintainer
must open the package's GitHub **Settings**, check its visibility, and change it to
**Public** if needed so unauthenticated installs work. GitHub does not allow a public
package to be made private again. This is a one-time package setup; later successful
`main` publications update the stable and commit-tagged images automatically.

Do not treat successful workflow checks or image publication alone as proof that the
public installer works. Verify an unauthenticated pull of
`ghcr.io/bashrusakh/deskforge:latest` and complete an installed smoke test without registry
credentials before considering first-publication setup verified.

The installation directory contains the Compose file and `.env`, loaded together there,
plus `data/server` → container `/data`, `data/api` → `/app/data`, and `data/uploads` →
`/app/resources/public/upload`.

The installer creates `.env` from the canonical template only when it does not exist.
It generates a unique 32-byte random `RUSTDESK_API_JWT_KEY` when that value is blank or
is the old shared placeholder; it does not print the key. It sets `.env` to mode `0600`.
On reruns it preserves an existing nonempty JWT key, settings, databases, and data. It
does not rotate keys or overwrite an existing Compose file.

Edit `/opt/stacks/deskforge/.env` as root (for example, with
`sudoedit /opt/stacks/deskforge/.env`); set operational addresses to hostnames/IPs
reachable by clients (for example `RELAY=remote.example:21117`,
`RUSTDESK_API_RUSTDESK_ID_SERVER=remote.example:21116`,
`RUSTDESK_API_RUSTDESK_RELAY_SERVER=remote.example:21117`,
`RUSTDESK_API_RUSTDESK_API_SERVER=http://remote.example:21114`, and
`RUSTDESK_API_RUSTDESK_WS_HOST=ws://remote.example:21118`). Use `https://` and `wss://`
only when TLS is actually configured for those endpoints (for example, by a reverse
proxy). Set `RELAY` and the API relay address to the externally reachable relay host
when it differs from the ID server. `RELAY` is the hbbs announcement value;
`RUSTDESK_API_RUSTDESK_RELAY_SERVER` is the API operational relay address. The
`RUSTDESK_API_RUSTDESK_PUBLIC_*` values are separate optional Custom Client Builder
prefills, not replacements for operational settings. See [`.env.example`](../.env.example)
for the canonical variable list.

For a source checkout, create `.env` at the repository root from `.env.example` if it
does not already exist. Root `compose.yaml` uses that file and the same three bind paths
under `./data/`. Generate a unique key with `openssl rand -hex 32` and put it in
`RUSTDESK_API_JWT_KEY` before starting Compose; never leave it blank or use the former
shared placeholder. Do not launch the base and source Compose configuration as separate
projects.

### Source build

The overlay gives source builds a local image name instead of overwriting official
`latest`. Build, then disable builds and pulls when starting:

```bash
docker compose -f compose.yaml -f docker/compose.source.yaml build rustdesk
docker compose -f compose.yaml -f docker/compose.source.yaml up --no-build --pull never -d
```

The build context is the repository root and the Dockerfile is `docker/Dockerfile`.

Set the optional `RUSTDESK_API_RUSTDESK_PUBLIC_*` values there to prefill the Custom Client
Builder with addresses clients can reach. They do not replace the operational server
addresses. Do not add `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` to the `environment:` block
of the Compose file: an explicit entry would blank the value from `.env`.
Rules for these variables: [below](#rustdesk_api_rustdesk_public_).

## Moving an existing installation

### RustDesk OSS or SCTGDesk to DeskForge

This is a **server-key-only migration**, not a database or account migration. The
installer starts the Compose service; DeskForge initializes a fresh database on
startup. Do not copy the old `db_v2.sqlite3`, API database, or other application data:
accounts, groups, address books, and other application data are not imported, and client
devices may need to register again.

1. Back up the old installation and configuration. Find the old keypair's **data
   storage** in its Compose file or `docker inspect`; it may be a host bind mount or a
   named volume. Do not assume a container path is also a host path. Common container
   key locations are classic RustDesk OSS shared `/root`, OSS s6 `/data`, and
   [SCTGDesk](https://github.com/sctg-development/sctgdesk-server)'s shared
   `/usr/local/share/sctgdesk`. For a named volume, inspect which volume is mounted and
   copy the keypair out of the stopped container with
   `docker cp <old-container>:/<container-key-path>/id_ed25519 ./id_ed25519` and the
   corresponding `.pub` file; use those staged host-side files below.
2. Stop the old service after the backup. Before starting the new service, copy both
   key files into the installer's bind directory:

   ```bash
   sudo install -d -m 0750 /opt/stacks/deskforge/data/server
   if sudo test -e /opt/stacks/deskforge/data/server/id_ed25519 ||
      sudo test -e /opt/stacks/deskforge/data/server/id_ed25519.pub; then
     echo "Destination key exists; verify it before proceeding; nothing was copied." >&2
   else
     sudo install -m 0600 /path/to/old-host-data/id_ed25519 \
       /opt/stacks/deskforge/data/server/id_ed25519
     sudo install -m 0644 /path/to/old-host-data/id_ed25519.pub \
       /opt/stacks/deskforge/data/server/id_ed25519.pub
   fi
   ```

   If the guard reports an existing key, stop and verify the identity before continuing;
   do not overwrite or rotate it. Keep the private key readable only by the service
   identity/root as appropriate.
3. Run the installer only after the keypair is in place. It brings up Compose; keep the
   new `.env` and its unique JWT key, do not transfer the old database or use the former
   shared JWT placeholder, and set operational addresses and relay values as described
   above.
4. Verify the service is running and confirm
   `/opt/stacks/deskforge/data/server/id_ed25519.pub` matches the old public key. Then
   reconnect clients to the same reachable server address or update their endpoints.

Keep the old installation and backup stopped but intact until the new service is
verified. To roll back, stop DeskForge and restart the old service with its original
data and configuration. This procedure does not migrate application data or promise
that an old database can be relocated to a different Compose/data directory.

### Upgrading an existing DeskForge Compose deployment

This is an **in-place upgrade**, not the OSS/SCTGDesk key-only migration above. Keep the
existing `.env` and all three host bind sources (`data/server`, `data/api`, and
`data/uploads`) in place; the new root `compose.yaml` uses the same relative
`./data/...` paths. Run it from the directory containing those paths. Do not copy only
the server key into a fresh `/opt/stacks/deskforge` directory and expect the old
DeskForge database or uploads to follow.

If the former `docker/docker-compose.yml` deployment was started with `cd docker` and
plain `docker compose`, its project name was commonly `docker`. Use the **actual**
previous project name so its named volume is reused; if the old project used a different
name or `-p`, use that instead. Back up the `.env` and data first. The installer does
not overwrite an existing `compose.yaml`;
reconcile that file with the canonical root Compose file before using it. Preserve
existing settings and a real JWT key. The former Compose file set runtime defaults
separately from `.env`; compare them with the current [`.env.example`](../.env.example)
and restore any needed values there. Never retain the shared JWT placeholder.

After the backup, stop the old deployment without removing its container. Do not run
`down` or start the new Compose configuration before the optional upload rescue below;
the stopped container must remain available for `docker cp`.

**Before the first new `up` can replace/remove the old container**, preserve uploads if
that old container did not already bind-mount `data/uploads`. The new mount shadows
container-local files. With the old container still present, copy them to the new
mount's host directory:

```bash
mkdir -p ./data/uploads
docker cp <old-rustdesk-container>:/app/resources/public/upload/. ./data/uploads/
```

Skip this copy when uploads already reside in the existing bound `data/uploads`
directory. Keep the old data and backup for rollback; rollback means stopping the new
service and restarting the old Compose deployment with its original project name,
Compose file, and data. After backing up and, if needed, copying the uploads, run the
new root Compose file from the directory containing the existing data paths. For the
common former project name, the invocation is:

```bash
sudo docker compose -p docker up -d
```

Replace `docker` with the actual prior project name when different.
Verify that the service is running and the public key in `data/server/id_ed25519.pub`
is unchanged, then reconnect clients as needed.

## Environment variables in depth

Defaults and one-line descriptions are in [`.env.example`](../.env.example).
The notes below cover variables that need more explanation.

### `SECRET_ENCRYPTION_KEY`

New non-empty secret writes and secret-bearing Custom Builder operations require this
key and are rejected rather than stored as plaintext when it is missing. Legacy plaintext
rows remain readable; saving them again encrypts them when the key exists.

### `RUSTDESK_API_RUSTDESK_PUBLIC_*`

The `RUSTDESK_API_RUSTDESK_PUBLIC_*` variables are optional external/public addresses.
They prefill the Custom Client Builder's Host / Relay / API server fields.
They are needed behind Docker/NAT, where the server cannot discover its own external address.

They are intentionally distinct from `RUSTDESK_API_RUSTDESK_ID_SERVER` /
`RUSTDESK_API_RUSTDESK_RELAY_SERVER` / `RUSTDESK_API_RUSTDESK_API_SERVER`.
Those operational values may legitimately hold internal or Docker addresses consumed by the dashboard and server commands.

`RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` additionally serves as the public origin that resolves a server-relative branding asset (`/upload/...`) into an absolute URL for the build workflow.
The build runner fetches that URL, so the origin must be a public http(s) address the runner can reach:

- A literal address on a non-public special-purpose range is refused at create and dispatch, without a DNS lookup.
  Non-public ranges: loopback, unspecified, private, link-local, shared, documentation, benchmarking, multicast, reserved, NAT64/6to4, ...
- A DNS hostname passes that syntactic check and is finally constrained when the workflow fetches the asset.

The operational `RUSTDESK_API_RUSTDESK_API_SERVER` is never used as a fallback.

**Fallback rule:** when a `PUBLIC_*` value is unset, the builder falls back to the operational value for its prefill fields.
The asset origin has no such fallback.

The builder's "Local IP" button additionally resolves the server's own network interface addresses server-side.
In Docker bridge setups those are container addresses.
The picker labels each candidate with its source interface.

### `SOURCE_DATE_EPOCH`

Rust build metadata uses `SOURCE_DATE_EPOCH` when supplied. Without it, active
builds use the deterministic value `unknown`; wall-clock metadata is available
only for explicitly non-reproducible local debug builds with
`RUSTDESK_NON_REPRODUCIBLE_DEBUG=1`.
