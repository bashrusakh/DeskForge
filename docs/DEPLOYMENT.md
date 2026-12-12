# Deployment and environment

Variable defaults are in [`.env.example`](../.env.example).

## Fresh install

Install Docker Engine with Compose v2 and start the daemon. The installer needs `curl`
and access to the Docker daemon: run it as root (`sudo sh`), or as an account in the
`docker` group. Docker group access is root-equivalent on the host, so only trusted
administrators should have it. It pulls `ghcr.io/bashrusakh/deskforge:latest` and starts
DeskForge from `/opt/stacks/deskforge/`; override the location with an absolute
`DESKFORGE_INSTALL_DIR` without `.`/`..` components, for example
`... | sudo DESKFORGE_INSTALL_DIR=/srv/deskforge sh`.

The installer uses ordinary Linux filesystem access. The install directory only has to
be writable and traversable by the invoking account (directly, through its group, or with
ACLs); it does not have to be root-owned, and existing user-owned or group-administered
directories are used as-is. It never changes the owner or mode of an existing directory.
A new install directory is `700`, a new `compose.yaml` is `644`, a new `.env` is `600`,
and new `data/` directories are `700`.
Re-running the installer preserves existing `compose.yaml`, `.env` content, the JWT key
and data; `.env` is only rewritten when a JWT key must be generated or replaced. A
rewritten `.env` is installed `600`, or `640` when its original group is preserved and
was group-readable; group/other write and other read are always removed. Root can
preserve owner and group; a non-root rewrite can change them. See
[Configuration trust model](#configuration-trust-model).

Edit configuration and restart with (prefix with `sudo` when the files are root-owned):

```bash
sudoedit /opt/stacks/deskforge/.env
sudo sh -c 'cd /opt/stacks/deskforge && docker compose up -d'
```

Set remote `RUSTDESK_API_RUSTDESK_*` addresses in `.env` to values clients can reach;
`RELAY` may remain blank or name the externally reachable relay. Use `https://`/`wss://`
only when TLS is configured. The installer generates a unique JWT key when the variable
is missing, blank, or has the old shared placeholder; `.env` is the single active source
and must contain `RUSTDESK_API_JWT_KEY`. Persistent
directories are `data/server` (`/data`),
`data/api` (`/app/data`), and `data/uploads` (`/app/resources/public/upload`). Admin panel:
`http://<host>:21114/admin/`, login `admin`. The generated password is printed once in
the container log; retrieve it without exposing other log lines:

```bash
sudo sh -c 'cd /opt/stacks/deskforge && docker compose logs | grep "Admin Password"'
```

Configure RustDesk clients with ID server `<host>:21116` and relay `<host>:21117`;
the API is `http://<host>:21114`. Set the client's key to the public key in
`/opt/stacks/deskforge/data/server/id_ed25519.pub` (read with
`sudo cat /opt/stacks/deskforge/data/server/id_ed25519.pub`). Published host ports are
defined in the root [`compose.yaml`](../compose.yaml); allow the required TCP/UDP ports
through the host firewall and any upstream firewall. The default publishes TCP 21114,
21115, 21116, 21117, 21118 and UDP 21116; relay WebSocket port 21119 is not published.

## Configuration trust model

`compose.yaml` and `.env` in the install directory are trusted local configuration.
Whoever can write them chooses the image, mounts, ports and environment, and Docker
access is already root-equivalent on the host. Treat the install directory as
administrator-only (no other-write, and only a trusted group for shared administration).

The installer enforces Docker daemon access and the Compose v2 plugin, write access to
the install directory, no symlinks at the paths it writes (`compose.yaml`, `.env`,
`data/` and its subdirectories, or the install directory itself), regular file/directory
types, a valid Compose configuration, and a nonempty non-placeholder JWT key in `.env`
(it generates a random key when the value is missing, blank or the legacy placeholder; it
does not verify uniqueness of a user-supplied value).

Parent components of the install path are resolved with normal Linux semantics, so point
`DESKFORGE_INSTALL_DIR` at a trusted location; no owner checks are performed.

It deliberately does not enforce ownership or modes of existing directories, ACLs beyond
the invoking account's own access, whether other accounts can read an unchanged `.env`
(it warns), or the trustworthiness of the Docker daemon, which is shared with everything
else on the host. `.env` holds the JWT key: keep it `600`, or `640` for a trusted
administrator group. When a JWT is generated or replaced, `.env` is rewritten with a safe
mode: never group/other-write or other-read, group-read only if the original group is
preserved, otherwise `600` with a warning. The `data/` directories hold the server
identity private key and the database; they are created `700`, and the container (running
as root) writes them regardless of which account installed the stack. For shared
administration, either give the administrator group access to `data/` yourself or use
`sudo` for data operations; the installer never changes the ownership of existing data
directories. If `data/` exists but its subdirectories cannot be created by the invoking
account, it warns and continues, since the container runs as root and Docker creates
missing bind sources at `up`.

## Updates and backups

The published image supports Linux amd64 and arm64 hosts. Before updating, back up
the deployment's `.env`, Compose file, server keys and database, API database and
uploads, and the actual Compose project's named `rdgen-data` volume (client build
outputs). Stop the service or use a consistent database backup; external databases
need their own backup. Keep the encryption/JWT keys and backups private.

From the existing Compose directory, using the existing project name:

```bash
docker compose pull
docker compose up -d
docker compose ps
docker compose logs --tail=100
```

Use sudo if required by your installation's file and Docker permissions. A failed
`pull` leaves the running containers unchanged, but a partially failed `up` can leave
some containers on the new JWT and others on the old one; fix the reported error and
rerun until `up` succeeds (sessions may be invalidated meanwhile). Check that the
container is healthy, open the admin panel, and verify client connectivity.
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

Only the server identity keys migrate; DeskForge creates a fresh database, not accounts,
groups, or address books. Back up and stop the old service. Find both key files in its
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
the JWT key/settings; move needed values formerly supplied by the old Compose file into
`.env` using the template above. Use the old Compose project name so its named volumes are reused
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

From the repository root, set a unique nonempty `RUSTDESK_API_JWT_KEY` in `.env`. The
source overlay uses `deskforge:source`, separate from the published image. Build and
start commands are in [CONTRIBUTING.md, Dev Commands](../CONTRIBUTING.md#dev-commands).

`SOURCE_DATE_EPOCH` sets Rust build metadata; otherwise active builds use `unknown`.
Wall-clock metadata is limited to local debug builds with
`RUSTDESK_NON_REPRODUCIBLE_DEBUG=1`.

## Environment notes

- `SECRET_ENCRYPTION_KEY`: required for new non-empty secret writes and secret-bearing
  Custom Builder operations; without it those writes are rejected, not stored in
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
