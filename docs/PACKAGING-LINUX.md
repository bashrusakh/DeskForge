# Native Linux packages

DeskForge ships `.deb` and `.rpm` packages for systemd hosts in addition to the
container image. The package runs the same three processes directly on the
host: the `hbbs` ID/rendezvous server, the `hbbr` relay and the Go API with its
admin panel. Docker is not required at runtime.

**Contents:** [Supported systems](#supported-systems) ·
[Install](#install) · [Configure](#configure) · [Ports](#ports) ·
[Data layout](#data-layout) · [Operations](#operations) ·
[Migrate from Docker](#migrate-from-docker) · [Standalone HTTPS](#standalone-https) ·
[SELinux and firewalld](#selinux-and-firewalld) · [Build and test](#build-and-test) ·
[Troubleshooting](#troubleshooting)

## Supported systems

The package needs systemd, glibc and a 64-bit little-endian Linux:

| Distribution | Minimum release | Architectures |
| --- | --- | --- |
| Debian | 12 | amd64, arm64 |
| Ubuntu | 22.04 | amd64, arm64 |
| Rocky Linux / AlmaLinux | 9 | amd64, arm64 |

The amd64 binaries require **glibc 2.34 or newer** (the highest `GLIBC_`
symbol version referenced by `hbbs`, `hbbr`, `rustdesk-utils` and `apimain`),
which is why Rocky/AlmaLinux 9 is the oldest RPM target. The packages declare
`libc6 (>= 2.34)` and `glibc >= 2.34` accordingly. The static package check,
including the glibc symbol scan, runs for both amd64 and arm64 packages, but
arm64 is not install-tested; the automated install test runs on amd64 only.
Listing a distribution states the compatibility target, not that every
environment is exercised. **Ubuntu 22.04 is a compatibility target, not a
tested runtime** - the install test images are Debian 12 and Rocky Linux 9. See
[Known limits](#known-limits).

The package is not for musl distributions such as Alpine. Use the container
image there.

## Install

Download the package for the host architecture, then install it with the
distribution's package manager so dependencies are resolved:

```sh
# Debian / Ubuntu
sudo apt install ./deskforge_<version>-1_amd64.deb

# Rocky / AlmaLinux
sudo dnf install ./deskforge-<version>-1.x86_64.rpm
```

Replace `amd64`/`x86_64` with `arm64`/`aarch64` on ARM hosts. arm64 packages
are built by CI but not install-tested; see [Supported systems](#supported-systems).

The package creates the `deskforge` system user/group, the runtime directories
and `/etc/deskforge/deskforge.env`, with a unique JWT key and a unique secret
encryption key. It does **not** ship or reuse a default key.

Enable and start everything through the target:

```sh
sudo systemctl enable --now deskforge.target
systemctl status deskforge.target
```

Read the generated administrator password on first start. It is printed during
database migration by `apimain prepare-native`, which runs in
`deskforge-init`; the later API start skips migration and does not repeat it:

```sh
sudo journalctl -u deskforge-init | grep -F 'Admin Password Is'
```

Then sign in at `http://<host>:21114/admin/`, change the password and enroll in
2FA. Fresh installations default to mandatory administrator 2FA
(`RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true`); set it to `false` before the first
start to make enrollment voluntary.

### Package contents

| Path | Purpose |
| --- | --- |
| `/usr/bin/hbbs`, `/usr/bin/hbbr`, `/usr/bin/rustdesk-utils` | Native servers and key generator |
| `/app/apimain`, `/app/resources/`, `/app/conf/config.yaml` | API binary, admin panel, web client, configuration |
| `/usr/libexec/deskforge/{init,setup,hbbs,hbbr,api}` | Launchers that mirror the s6 scripts |
| `/usr/lib/systemd/system/deskforge*.{target,service}` | systemd units |
| `/usr/lib/sysusers.d/deskforge.conf`, `/usr/lib/tmpfiles.d/deskforge.conf` | Declarative user and directory state |
| `/usr/share/deskforge/deskforge.env.example` | Environment template |
| `/etc/deskforge/deskforge.env` | Generated environment (0600), see [Configure](#configure) |

## Configure

`/etc/deskforge/deskforge.env` is read by every unit. It is created once, with
mode `0600`, and **never overwritten**: upgrades and reinstalls preserve local
edits. The required values are:

| Variable | Meaning |
| --- | --- |
| `RUSTDESK_API_JWT_KEY` | JWT signing/verification key shared by the API and hbbs |
| `SECRET_ENCRYPTION_KEY` | Encryption key for stored secrets (2FA seeds, OAuth/LDAP credentials, ...) |
| `RUSTDESK_API_RUSTDESK_KEY_FILE` | Public key file; keep `/data/id_ed25519.pub` |
| `RUSTDESK_API_RUSTDESK_ID_SERVER`, `RUSTDESK_API_RUSTDESK_API_SERVER`, `RELAY` | Client-reachable endpoints |
| `HBBS_PORT`, `HBBR_PORT` | Native ports (defaults 21116, 21117) |

Generate a missing value with `openssl rand -hex 32`. Restoring an existing
installation? Restore its original keys: existing encrypted data and issued
tokens cannot be read with new ones. The init service refuses to start when
either key is empty, and the setup step refuses to generate keys when product
data exists but `deskforge.env` is missing (restore the file instead).

Other settings use the same names and semantics as the container deployment
(`RUSTDESK_API_*` environment variables, or `/app/conf/config.yaml`, which is a
dpkg conffile / RPM `%config(noreplace)` file). See
[.env.example](../.env.example) and [DEPLOYMENT.md](DEPLOYMENT.md).

Apply environment changes with a restart:

```sh
sudo systemctl restart deskforge.target
```

`DESKFORGE_NATIVE_STARTUP`, `DESKFORGE_MANAGED_API` and
`DESKFORGE_NATIVE_STATE_FILE` are internal to the units/launchers; do not set
them in the environment file.

## Ports

| Port | Protocol | Purpose | Package default |
| --- | --- | --- | --- |
| 21114 | TCP | API, admin panel, browser gateway | Public |
| 21115 | TCP | NAT/type test and hbbs command | Public |
| 21116 | TCP + UDP | ID/rendezvous server | Public |
| 21117 | TCP | Relay server and relay command | Public |
| 21118 / 21119 | TCP | Direct WebSocket endpoints for hbbs/hbbr | Optional |
| 80 / 443 | TCP | ACME and HTTPS (standalone mode) | Optional |
| operator-selected | TCP | Prometheus metrics (`HBBS_METRICS_PORT`, `HBBR_METRICS_PORT`) | Off |

The API needs the loopback command ports (hbbs on 21115 and HBBR on
`HBBR_PORT`, default 21117) and must run on the same host as hbbs/hbbr. The
packaged units enforce the ordering (`deskforge-api.service` requires
`deskforge-hbbs.service`).

When `HBBS_PORT` is not 21116, hbbs moves its command/NAT port to
`HBBS_PORT - 1`, and the API computes the same port as
`admin.id-server-port - 1`. Set `RUSTDESK_API_ADMIN_ID_SERVER_PORT` **equal to
`HBBS_PORT`** (not to `HBBS_PORT - 1`): for example `HBBS_PORT=30000` and
`RUSTDESK_API_ADMIN_ID_SERVER_PORT=30000`. The default is 21116 (command port
21115). The API does not read `HBBS_PORT` directly; that deeper invariant
belongs to the API follow-up, not to this package.

## Data layout

The product's container paths are the deployment contract and are preserved
exactly:

| Path | Contents |
| --- | --- |
| `/data` | Native keypair (`id_ed25519`, `id_ed25519.pub`), hbbs/hbbr SQLite state |
| `/app/data` | API SQLite database (`rustdeskapi.db`), logs, ACME certificates (`acme/`) |
| `/app/resources/public/upload` | Persistent uploads |
| `/rdgen-data` | Custom client build output |
| `/app/runtime` | Runtime logs for the Docker-default `./runtime/log.txt` logger path (not persistent state) |
| `/etc/deskforge` | Environment configuration |

`/app` and `/data` are outside the FHS. This is intentional: the API hardcodes
`/app/data/acme`, resolves `./data/rustdeskapi.db` from its `/app` working
directory and stores builder artifacts under `/rdgen-data`. The package keeps
those semantics instead of changing product code.

Back up `/data`, `/app/data`, `/app/resources/public/upload`,
`/rdgen-data` and `/etc/deskforge` together while the services are stopped.

## Operations

### Upgrade

```sh
sudo apt install ./deskforge_<new>.deb      # or: sudo dnf upgrade ./deskforge-<new>.rpm
```

Upgrades preserve `/etc/deskforge`, `/data`, `/app/data`, uploads and
`/rdgen-data`. Database migrations run on the next start (`prepare-native` and
the API startup). Running services are restarted; a stopped deployment stays
stopped.

### Uninstall

```sh
sudo apt remove deskforge        # or: sudo dnf remove deskforge
```

Removal stops and disables the target and keeps **all** state and configuration,
including `/etc/deskforge`. `apt purge deskforge` additionally removes package
configuration:

- `/app/conf/config.yaml` is a conffile and purge always removes it. Back it up
  if you customized it, or use `apt remove` instead of purge to keep it.
- `/etc/deskforge/deskforge.env` is kept while `/data`, `/app/data`, uploads or
  `/rdgen-data` contain non-empty files, because it holds the JWT and
  encryption keys protecting that data. Reinstalling reuses those keys.
- If no product data remains, purge also removes `/etc/deskforge`; a later
  install starts a fresh identity.
- If the env file is missing but data exists, installation fails closed rather
  than generating new keys. Restore the file (or deliberately delete the data
  first).

To delete everything after a deliberate backup:

```sh
sudo systemctl disable --now deskforge.target || true
sudo rm -rf /data /app/data /rdgen-data /etc/deskforge
sudo rm -rf /app/resources/public/upload
sudo apt purge deskforge          # removes the remaining empty package config
sudo userdel deskforge && sudo groupdel deskforge
```

The package ships no `deskforge` user removal in its scriptlets, matching common
practice for service accounts that may own preserved data.

## Migrate from Docker

1. Stop the container and back up `.env` plus all volumes.
2. Install the package on the target host (do not start it yet).
3. Copy the state, preserving the container layout:

   ```sh
   sudo systemctl stop deskforge.target
   sudo rsync -a /path/to/compose/data/server/ /data/
   sudo rsync -a /path/to/compose/data/api/ /app/data/
   sudo rsync -a /path/to/compose/data/uploads/ /app/resources/public/upload/
   sudo rsync -a /path/to/rdgen-data-volume/ /rdgen-data/
   sudo chown -R deskforge:deskforge /data /app/data /app/resources/public/upload /rdgen-data
   ```

4. Copy `RUSTDESK_API_JWT_KEY`, `SECRET_ENCRYPTION_KEY` and the endpoint settings
   from the Docker `.env` into `/etc/deskforge/deskforge.env`. Keep the original
   values; do not regenerate them.
5. Adjust client-reachable addresses for the new deployment, then start:

   ```sh
   sudo systemctl start deskforge.target
   ```

The keypair in `/data` is the server identity; the API database in `/app/data`
is the same SQLite/MySQL/PostgreSQL state. The package and the container can
read each other's directories because they use identical paths and working
directories.

## Standalone HTTPS

The API can terminate TLS itself with Let's Encrypt, like
`compose.standalone.yaml`. Set a bare public DNS hostname and the
client-reachable endpoints together:

```dotenv
DESKFORGE_DOMAIN=desk.example.org
RUSTDESK_API_RUSTDESK_ID_SERVER=desk.example.org
#RUSTDESK_API_RUSTDESK_RELAY_SERVER=desk.example.org  # distinct relay endpoint only
RELAY=desk.example.org
RUSTDESK_API_RUSTDESK_API_SERVER=https://desk.example.org
RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER=https://desk.example.org
```

In this mode the API listens on TCP 80/443 only: **port 21114 is not served**.
The endpoint settings are locked, so the admin UI cannot correct them later;
they must be right in the environment file. The init service warns when
`DESKFORGE_DOMAIN` is set while the API server still points at localhost or
`:21114`. Apply with `systemctl restart deskforge.target`.

Open TCP 80/443. `deskforge-api.service` already grants
`CAP_NET_BIND_SERVICE`, so the unprivileged `deskforge` user can bind the
low ports; no unit override is needed. Certificates are cached in
`/app/data/acme`. Standalone mode locks the same-origin WebSocket gateway and
redirects HTTP to HTTPS.

Without `DESKFORGE_DOMAIN`, run HTTP on 21114 behind a reverse proxy. Point the
proxy at `http://127.0.0.1:21114` and set
`RUSTDESK_API_GIN_TRUST_PROXY` to the proxy address.

## SELinux and firewalld

No DeskForge SELinux policy module ships with the package. The runtime domain
is whatever the host policy assigns (inspect a service process with
`ps -eZ`); the package makes no assumption about it. If the host confines the
services, label the product paths and ports explicitly:

```sh
sudo semanage fcontext -a -t bin_t '/app/apimain'
sudo semanage fcontext -a -t usr_t '/app(/.*)?'
sudo semanage fcontext -a -t var_lib_t '/data(/.*)?'
sudo semanage fcontext -a -t var_lib_t '/rdgen-data(/.*)?'
sudo restorecon -Rv /app /data /rdgen-data

sudo semanage port -a -t http_port_t -p tcp 21114
sudo semanage port -a -t unreserved_port_t -p tcp 21115-21119
sudo semanage port -a -t unreserved_port_t -p udp 21116
```

Use `semanage port -m` when the port is already defined. Check denials with
`sudo ausearch -m avc -ts recent`.

Firewalld ports are **not** opened automatically. For a public deployment:

```sh
sudo firewall-cmd --permanent --add-port=21114-21117/tcp
sudo firewall-cmd --permanent --add-port=21116/udp
# direct WebSocket endpoints, only when clients use them:
sudo firewall-cmd --permanent --add-port=21118-21119/tcp
# standalone HTTPS:
sudo firewall-cmd --permanent --add-port=80/tcp --add-port=443/tcp
sudo firewall-cmd --reload
```

No AppArmor profile is shipped. Whether the services are confined on Ubuntu
depends on the host's profile set; check with `aa-status` and write a local
profile if confinement is required.

## Build and test

Packages are built from an already-built release tree; the packaging script
never compiles code and contains no developer paths:

```sh
packaging/linux/build.sh \
  --release-tree /path/to/release \
  --version v1.2.3 \
  --arch amd64 \
  --out dist/packages
```

The release tree contract:

```text
release/
  bin/hbbs  bin/hbbr  bin/rustdesk-utils
  app/apimain
  app/conf/config.yaml
  app/resources/           # API resources, admin UI, web client
```

`build.sh` stages the runtime tree, writes the version identity, and calls
[nFPM](https://nfpm.goreleaser.com) once for `.deb` and once for `.rpm` from the
same staged content. It follows the image identity contract: package metadata
uses the unprefixed `X.Y.Z`, while `/app/resources/version` contains the
v-prefixed tag and `/app/resources/commit` the short Git SHA. nFPM is the
single packaging source: one declarative
[`nfpm.yaml`](../packaging/linux/nfpm.yaml) instead of separate debhelper and
rpmbuild pipelines. Install it with
`go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2` or from its release
page.

Static checks (contents, metadata, conffiles, scriptlets, `systemd-analyze
verify`) run by default; `--install` adds a real systemd-container smoke test
(services start, `/api/version` responds, `/admin/` returns 200, upgrade and
uninstall preserve state):

```sh
tests/package_linux_test.sh \
  --deb dist/packages/deskforge_1.2.3-1_amd64.deb \
  --rpm dist/packages/deskforge-1.2.3-1.x86_64.rpm \
  --version 1.2.3

sudo tests/package_linux_test.sh ... --install
```

The GitHub workflow [package-linux.yml](../.github/workflows/package-linux.yml)
builds amd64 and arm64 packages on `v*` tag pushes (after validating the tag with
the same contract as the image release), on manual dispatch, and on
path-filtered pull requests that touch the packaging inputs or the server,
API and UI sources. It uploads the packages as artifacts.

### Known limits

- The automated package install test runs on amd64 only: Debian 12 for the
  `.deb` and Rocky Linux 9 for the `.rpm` systemd containers. arm64 packages
  are built and statically checked, not install-tested.
- Ubuntu 22.04 is a compatibility target, not a tested runtime: the install
  test images are Debian 12 and Rocky Linux 9.
- MySQL and PostgreSQL backends are supported by the API, but the packaging
  test uses the default SQLite backend.
- Standalone HTTPS/ACME, a real external reverse proxy and a confined SELinux
  policy are not exercised by the packaging test.
- The glibc 2.34 floor was measured on amd64 binaries. The static check,
  including the symbol scan, runs for both amd64 and arm64 packages, but arm64
  is not install-tested.

## Troubleshooting

| Symptom | Check |
| --- | --- |
| `deskforge-init` fails | `journalctl -u deskforge-init`; missing secrets or a partial keypair are refused deliberately |
| API restarts repeatedly | `journalctl -u deskforge-api`; a managed API applies settings and exits once, which is expected |
| Admin page unreachable | `ss -lntp` for 21114, firewalld, and the configured `RUSTDESK_API_GIN_API_ADDR` |
| Clients cannot connect | `ID`/`RELAY` addresses and ports 21116 TCP+UDP, 21117 TCP |
| HTTPS fails | `DESKFORGE_DOMAIN` must be a bare public hostname; 80/443 must be reachable; ACME logs are in the API journal |
