# Kubernetes deployment with Helm

The Helm chart in [`charts/deskforge`](../charts/deskforge) runs DeskForge on
Kubernetes: one Pod with one container running hbbs (ID/rendezvous), hbbr
(relay), the Go API and the admin UI under s6.

The chart is deliberately single-replica (`replicas: 1`, `strategy: Recreate`).
The API and the native servers share a loopback namespace inside the container,
and commercial mode supports one API process, so there is no replica count or
autoscaler to configure.

- **Get started:** [Prerequisites](#prerequisites) · [Quick start](#quick-start-sqlite) · [External database](#external-postgresql-or-mysql)
- **Networking:** [TLS modes](#tls-ingress-vs-built-in) · [Native ports](#native-ports-and-why-ingress-is-not-enough)
- **Operate:** [Persistence and backup](#persistence-backup-and-upgrade) · [Smoke test](#smoke-test) · [Troubleshooting](#troubleshooting)
- **Configure:** [Values reference](#values-reference)

## What the chart creates

| Resource | Notes |
| --- | --- |
| Deployment | One container, one replica, `Recreate`, 40s termination grace period |
| API Service | `21114` in ingress mode; `80`/`443` in built-in TLS mode |
| Native Service | TCP `21115`, TCP+UDP `21116`, TCP `21117`; optional `21118`/`21119` |
| Ingress | Only in ingress mode, HTTP/WS to the API Service |
| PVCs | `/data`, `/app/data`, uploads, optional `/rdgen-data` |
| ServiceAccount | No RBAC: the application never calls the Kubernetes API |
| Secret | Only when you choose generated keys instead of an existing Secret |
| Test Pod | `helm test` smoke check, image pinned by digest |

The chart never creates separate hbbs/hbbr/API Deployments, an HPA or a
StatefulSet.

## Prerequisites

- Kubernetes: 1.25 or newer is the compatibility target (the chart uses
  `networking.k8s.io/v1` Ingress); CI exercises Kubernetes 1.37 via kind.
- Helm 3.12+ or Helm 4 is the compatibility target; CI exercises Helm 3.22.2
  and 4.3.3.
- A default StorageClass, or explicit `persistence.*.storageClass` values.
- The DeskForge image, `ghcr.io/bashrusakh/deskforge`.
- Public DNS and firewall rules for the ports you expose.

> [!NOTE]
> The container runs s6-overlay as root. Namespaces enforcing the `restricted`
> Pod Security Standard reject it; use a namespace with an appropriate policy
> exemption. The chart already sets a `RuntimeDefault` seccomp profile and does
> not mount a ServiceAccount token.

## Quick start (SQLite)

The chart's documented default is an **existing Secret** for the two
application keys. Create it once and keep it:

```sh
kubectl create namespace deskforge
kubectl -n deskforge create secret generic deskforge-secrets \
  --from-literal=jwt-key="$(openssl rand -hex 32)" \
  --from-literal=encryption-key="$(openssl rand -hex 32)"
```

> [!IMPORTANT]
> `jwt-key` and `encryption-key` must stay stable for the life of the
> installation. The encryption key decrypts stored secrets (2FA seeds,
> OAuth/LDAP credentials, address-book and share credentials); changing it
> makes existing ciphertext unreadable. Back the Secret up with the PVCs.

Install with an Ingress for HTTP/WS and a LoadBalancer for native client ports:

```sh
helm install deskforge charts/deskforge -n deskforge \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=desk.example.org \
  --set ingress.hosts[0].paths[0].path=/ \
  --set ingress.hosts[0].paths[0].pathType=Prefix \
  --set native.service.type=LoadBalancer \
  --set endpoints.idServer=native.desk.example.org \
  --set endpoints.relayServer=native.desk.example.org
```

`desk.example.org` must reach the Ingress controller; `native.desk.example.org`
must reach the native Service (LoadBalancer/NodePort). The API origin is
derived from the Ingress setup. ID/relay endpoints are **never** derived from
the Ingress host or `tls.domain`: set `endpoints.*` or
`native.service.externalAddress`.

`endpoints.idServer`/`relayServer` take precedence over
`native.service.externalAddress` and the NodePort derivation. Clear them when
switching to NodePort, where the announced port is the configured nodePort:

```sh
helm upgrade deskforge charts/deskforge -n deskforge \
  --reuse-values \
  --set endpoints.idServer= \
  --set endpoints.relayServer= \
  --set native.service.type=NodePort \
  --set native.service.externalAddress=203.0.113.10 \
  --set native.service.nodePorts.id=30016 \
  --set native.service.nodePorts.relay=30017
```

In NodePort mode `nodePorts.id` is required. hbbs's port model is NAT = ID - 1
and the UDP ID socket shares the TCP ID port number, so the chart derives
NAT=30015 and UDP=30016 from `id=30016`. With
`native.service.websocketPorts=true` it also derives the direct WebSocket
nodePorts as `wsId = id + 2` and `wsRelay = relay + 2` (matching the in-container
21118/21119 listeners); `nodePorts.relay` is then required. Explicit `nat`,
`idUdp`, `wsId` or `wsRelay` values are accepted only when they match;
inconsistent combinations are rejected.

Set `api.trustedProxies` to the Ingress controller's actual Pod/Node CIDR so
rate limits and audit logs see client IPs instead of the proxy address (for
example `--set api.trustedProxies=10.244.0.0/16`; use your cluster's CIDR, not
this example). An over-broad value lets clients spoof `X-Forwarded-For`.
`native.trustedProxies` defaults to `127.0.0.1` for the bundled gateway.

Without an Ingress, reach the API with a port-forward:

```sh
kubectl -n deskforge port-forward svc/deskforge-api 21114:21114
# http://127.0.0.1:21114/admin/
```

Retrieve the initial admin password from the container logs after first start.
The admin account is created by the migration that runs during container
initialization, before the API serves requests, so the API file log on
`/app/data` cannot contain it on first start:

```sh
kubectl -n deskforge logs deploy/deskforge -c deskforge | grep "Admin Password"
```

The admin account is `admin`. `api.requireAdminMfa` defaults to `true`,
matching fresh `install.sh` installs: the first login enrolls TOTP. Set it to
`false` to allow voluntary enrollment.

### Generated keys (not recommended)

With `secrets.existingSecret=` (empty) and `secrets.generate=true` the chart
creates the Secret named `<fullname>-secrets` once (`deskforge-secrets` for
release `deskforge`): `lookup` reuses it on later upgrades and
`helm.sh/resource-policy: keep` preserves it on uninstall. This only works with
`helm install`/`helm upgrade` against a live cluster. `helm template`, dry runs
without a cluster and GitOps renderers that do not support `lookup` generate
new random keys on every render, making existing encrypted data unreadable. Use
an existing Secret for GitOps. If the generated Secret is ever lost or changed,
restart the Deployment so the container reads the new values.

## External PostgreSQL or MySQL

External databases: PostgreSQL requires the database and role to exist before
the first start. MySQL also expects the database, but the API runs
`CREATE DATABASE IF NOT EXISTS` when its credentials allow it
(`api/cmd/apimain.go`); pre-creating it is still recommended. This section
assumes the namespace and `deskforge-secrets` Secret from the quick start.
Create a second Secret with the database credentials:

```sh
kubectl -n deskforge create secret generic deskforge-db \
  --from-literal=postgresql-username=deskforge \
  --from-literal=postgresql-password='<password>'
```

```sh
helm install deskforge charts/deskforge -n deskforge \
  --set database.type=postgresql \
  --set database.postgresql.host=postgres.example.org \
  --set database.postgresql.dbname=deskforge \
  --set database.postgresql.existingSecret=deskforge-db
```

MySQL uses `database.mysql.addr`, `dbname`, `tls` and its own Secret keys
(`mysql-username`/`mysql-password` by default). The `/app/data` volume still
holds logs and ACME certificates. See
[database support](DATABASE-SUPPORT.md) for verified server versions.

## TLS: Ingress vs built-in

`tls.mode` is mutually exclusive:

| | `ingress` | `builtin` |
| --- | --- | --- |
| TLS terminates at | your Ingress controller | the API container (ACME) |
| `DESKFORGE_DOMAIN` | unset | set to `tls.domain` |
| API Service ports | `21114` | `80` and `443` |
| Ingress | allowed | rejected (`ingress.enabled` must be false) |
| Certificates | your Ingress / cert-manager | Let's Encrypt, stored in `/app/data/acme` |
| API Service type | any | `LoadBalancer` by default; `NodePort` is rejected |

Built-in TLS needs a bare public DNS name, TCP 80/443 reachable from the
internet, and the API Service LoadBalancer address as the DNS target.
`tls.mode=builtin` with `api.service.type=NodePort` is rejected: ACME HTTP-01
cannot complete without an external mapping of ports 80/443. Use the default
LoadBalancer, or terminate TLS at an Ingress (`tls.mode=ingress`).

```sh
helm install deskforge charts/deskforge -n deskforge \
  --set tls.mode=builtin \
  --set tls.domain=desk.example.org \
  --set native.service.type=LoadBalancer \
  --set endpoints.idServer=native.desk.example.org \
  --set endpoints.relayServer=native.desk.example.org
```

`desk.example.org` must resolve to the API LoadBalancer (ACME and HTTPS). It is
only the API/ACME hostname: never use it for ID/relay unless that address also
serves TCP/UDP 21116/21117. The native names must resolve to the native
Service. Do not set `tls.domain` in ingress mode; the chart rejects it rather
than silently switching modes.

## Native ports and why Ingress is not enough

Ingress carries HTTP and WebSocket only. Native RustDesk clients speak the
ID/rendezvous and relay protocols over raw TCP and UDP, so they need an L4
path to the Pod:

| Port | Protocol | Purpose |
| --- | --- | --- |
| 21115 | TCP | NAT type test |
| 21116 | TCP + UDP | ID/rendezvous server |
| 21117 | TCP | Relay |
| 21118 / 21119 | TCP | Direct WebSocket endpoints (optional) |

The native Service defaults to `ClusterIP` (local-only). In that mode the chart
announces the in-cluster Service DNS name (`<fullname>-native`) for both ID and
relay: the API's shipped `rustdesk.id-server` default (`192.168.1.66`) is never
advertised and `RELAY` is never left at the image placeholder. Those names only
resolve inside the cluster.

For external native clients set `native.service.type=LoadBalancer` (or
`NodePort`) and provide a public address: `endpoints.idServer`/`relayServer`, or
`native.service.externalAddress` (or `loadBalancerIP` for a LoadBalancer). The
chart fails when the native Service is externally exposed without a known
endpoint. In NodePort mode the announced port is the nodePort and
`nodePorts.id` is required (NAT = id - 1, UDP = id). The admin UI, native API
calls and the browser client can go through the Ingress; the ID/relay
connection cannot.

`api.wsProxy=false` disables the same-origin gateway. Direct WebSocket mode then
needs `native.service.websocketPorts=true` so 21118/21119 are reachable on the
announced ID/relay hosts (in NodePort mode these are
`nodePorts.wsId`/`wsRelay`). `RUSTDESK_API_RUSTDESK_WS_HOST` / `rustdesk.ws-host`
is not consumed by clients. Built-in TLS forces the gateway on, so
`tls.mode=builtin` with `api.wsProxy=false` is rejected; use
`tls.mode=ingress` to disable it.

In built-in TLS mode `tls.domain` points at the API LoadBalancer only. The
native Service is a separate address when you expose it
(LoadBalancer/NodePort), so use distinct ID/relay hostnames or `endpoints.*`
overrides for it.

## Values reference

Defaults from [`values.yaml`](../charts/deskforge/values.yaml). Use
`helm show values charts/deskforge` for the annotated source.

### Image and naming

| Key | Default | Purpose |
| --- | --- | --- |
| `image.repository` | `ghcr.io/bashrusakh/deskforge` | Image repository |
| `image.tag` | `""` | Defaults to `Chart.appVersion` |
| `image.digest` | `""` | Takes precedence over the tag when set |
| `image.pullPolicy` | `IfNotPresent` | |
| `imagePullSecrets` | `[]` | |
| `nameOverride` / `fullnameOverride` | `""` | Resource naming |

### TLS and HTTP

| Key | Default | Purpose |
| --- | --- | --- |
| `tls.mode` | `ingress` | `ingress` or `builtin` |
| `tls.domain` | `""` | Required for `builtin`, rejected for `ingress` |
| `ingress.enabled` | `false` | Must be false in `builtin` mode |
| `ingress.className` | `""` | |
| `ingress.annotations` | `{}` | Controller-specific settings (proxy body size, timeouts, ...) |
| `ingress.hosts` | `[]` | `[{host, paths: [{path, pathType}]}]`; host is optional, paths are required |
| `ingress.tls` | `[]` | Standard Ingress TLS list |
| `endpoints.idServer` | `""` | Explicit native ID endpoint; never derived from HTTP hosts |
| `endpoints.relayServer` | `""` | Explicit native relay endpoint |
| `endpoints.apiServer` | `""` | Derived from the Ingress host or `tls.domain` when empty |
| `endpoints.publicApiServer` | `""` | Defaults to `apiServer` |

### API and native services

| Key | Default | Purpose |
| --- | --- | --- |
| `api.wsProxy` | `true` | Same-origin `/ws/id`, `/ws/relay` gateway; forced on by builtin TLS |
| `api.trustedProxies` | `""` | `RUSTDESK_API_GIN_TRUST_PROXY`; set the Ingress CIDR behind a proxy |
| `api.requireAdminMfa` | `true` | `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA`; matches fresh installs |
| `api.loggerPath` | `/app/data/log/api.log` | API log file on the `/app/data` volume |
| `api.service.type` | `""` | ClusterIP in ingress mode, LoadBalancer in builtin; NodePort rejected in builtin |
| `api.service.annotations` | `{}` | |
| `api.service.nodePorts.{api,http,https}` | `""` | Only with NodePort/LoadBalancer |
| `native.trustedProxies` | `127.0.0.1` | `TRUSTED_PROXIES` for hbbs/hbbr |
| `native.service.type` | `ClusterIP` | Local-only by default; LoadBalancer/NodePort for external clients |
| `native.service.loadBalancerIP` | `""` | Also announced for type LoadBalancer |
| `native.service.externalAddress` | `""` | Announced host; required for NodePort |
| `native.service.websocketPorts` | `false` | Publish 21118/21119; NodePort derives `wsId = id + 2`, `wsRelay = relay + 2` |
| `native.service.nodePorts.*` | `""` | NodePort mode requires `id`; `nat` = `id - 1` and `idUdp` = `id` are derived |

### Database and secrets

| Key | Default | Purpose |
| --- | --- | --- |
| `database.type` | `sqlite` | `sqlite`, `mysql` or `postgresql` |
| `database.mysql.addr` | `""` | Required for MySQL |
| `database.mysql.existingSecret` | `""` | Required for MySQL |
| `database.mysql.{usernameKey,passwordKey}` | `mysql-username`, `mysql-password` | Secret keys |
| `database.postgresql.host` | `""` | Required for PostgreSQL |
| `database.postgresql.existingSecret` | `""` | Required for PostgreSQL |
| `database.postgresql.timeZone` | `UTC` | PostgreSQL session time zone |
| `database.postgresql.{usernameKey,passwordKey}` | `postgresql-username`, `postgresql-password` | Secret keys |
| `secrets.existingSecret` | `deskforge-secrets` | Recommended default |
| `secrets.jwtKeyKey` / `encryptionKeyKey` | `jwt-key` / `encryption-key` | Secret keys |
| `secrets.generate` | `false` | Generate once with `lookup` if no existing Secret |

### Storage

| Key | Default | Purpose |
| --- | --- | --- |
| `persistence.data.enabled` | `true` | `/data` (native keypair and state) |
| `persistence.api.enabled` | `true` | `/app/data` (SQLite DB, logs, ACME) |
| `persistence.uploads.enabled` | `true` | `/app/resources/public/upload` |
| `persistence.rdgen.enabled` | `false` | `/rdgen-data` (Client Builder output) |
| `persistence.<volume>.existingClaim` | `""` | Use a pre-created PVC |
| `persistence.<volume>.size` | `5Gi` / `20Gi` for rdgen | |
| `persistence.<volume>.storageClass` | `""` | Cluster default when empty |
| `persistence.<volume>.accessModes` | `[ReadWriteOnce]` | |

Disabling a persistence entry mounts an `emptyDir` instead (the rdgen entry is
simply not mounted when disabled). That loses data when the Pod is replaced and
is meant for experiments only.

### Runtime tuning

| Key | Default | Purpose |
| --- | --- | --- |
| `resources.requests` | `100m` CPU, `256Mi` memory | No limits by default |
| `terminationGracePeriodSeconds` | `40` | Minimum 40 for API drain plus s6 shutdown |
| `probes.startup` / `readiness` / `liveness` | enabled | Readiness in builtin mode is an HTTPS handshake with the configured SNI |
| `probes.liveness.exec.enabled` | `true` | Runs the image healthcheck (API + native listeners) |
| `env` | `{}` | Extra name/value variables |
| `extraEnv` / `extraEnvFrom` | `[]` | Full env entries / envFrom sources |
| `podAnnotations`, `podLabels` | `{}` | |
| `podSecurityContext`, `securityContext` | seccomp `RuntimeDefault`; container `{}` | The image runs s6 as root |
| `nodeSelector`, `tolerations`, `affinity` | empty | |
| `tests.enabled` | `true` | Render the `helm test` Pod |
| `tests.image.*` | `curlimages/curl` | Pinned by digest |

## Persistence, backup and upgrade

| Volume | Contents | Loss impact |
| --- | --- | --- |
| `/data` | Native Ed25519 keypair, ID/relay state | Clients reject the server; IDs change |
| `/app/data` | SQLite DB, logs, ACME certificates | Accounts, settings, certificates |
| uploads | Uploaded images and files | Missing assets |
| `/rdgen-data` | Client Builder output | Build artifacts |

PVCs (and the generated application Secret) carry
`helm.sh/resource-policy: keep`, so `helm uninstall` does not delete them.
Delete them explicitly when you really mean to discard the installation.

Backup before upgrades:

- Use CSI VolumeSnapshots for `/data` and `/app/data`, or stop the workload and
  copy the volumes.
- For SQLite, a consistent copy is only guaranteed while the API is stopped
  (`kubectl -n deskforge scale deploy/deskforge --replicas=0`, copy, scale back).
- Back up the application Secret (`deskforge-secrets` by default) with the volumes.

Upgrade with `helm upgrade deskforge charts/deskforge -n deskforge -f values.yaml`.
`strategy: Recreate` means a short outage. Keep the same keys and database
credentials; `--reuse-values` is convenient but does not merge new defaults.

## Smoke test

```sh
helm test deskforge -n deskforge
```

The test Pod (curl, pinned by digest) requests `/api/version` and `/admin/`
from the API Service with retries and fails on any non-200 response. In ingress
mode it uses HTTP on 21114. In built-in TLS mode it connects to the Service but
keeps `tls.domain` as SNI/Host (`curl --connect-to ...`) and skips certificate
verification, because the Pod has no public DNS or CA trust for the Pod
network. Built-in mode therefore requires a successfully issued certificate.

## Packaging and verification status

`.github/workflows/helm.yml` packages the chart on release tags and uploads
`deskforge-<version>.tgz` as a GitHub Actions artifact retained for 7 days.
There is no OCI registry or chart repository publication yet.

Tag-time artifacts are not release-approved by this workflow alone: it does not
wait for the Build workflow's `CI gate` for the same SHA. `appVersion` is the
release image tag taken from the Git tag, while the kind smoke job validates the
chart against a pinned baseline image digest (pinned in `helm.yml`), not the
image built from that tag. Treat the `.tgz` as publishable only after `CI gate`
passes for the tag commit.

Verified by the chart checks and CI:

- `helm lint` with Helm 3 and Helm 4;
- the `helm template` values matrix, including mutual-exclusion failures, with
  kubeconform schema validation;
- a kind install with SQLite followed by `helm test` (the CI smoke job uses a
  pinned published image digest).

Not verified here:

- ACME certificate issuance end-to-end. It needs public DNS and reachable TCP
  80/443; builtin readiness proves an HTTPS handshake with the configured SNI
  but deliberately skips certificate verification.
- Cloud LoadBalancer provisioning (kind has no LoadBalancer implementation).
- External MySQL/PostgreSQL at runtime; those paths are rendered and
  schema-validated only.
- Multi-node scheduling, shared/network storage and production load.

## Uninstall

```sh
helm uninstall deskforge -n deskforge
kubectl -n deskforge get pvc           # kept by design
kubectl -n deskforge delete pvc <name> # only when discarding the data
kubectl -n deskforge delete secret <application-secret> # same, for the keys
```

## Troubleshooting

| Symptom | Check |
| --- | --- |
| Pod `Pending` | PVC events: missing StorageClass or no provisioner |
| `CreateContainerConfigError` | Missing `deskforge-secrets` or DB Secret/keys |
| CrashLoopBackOff | `kubectl logs deploy/deskforge -c deskforge`: keypair, DB or config-init error |
| Admin page unreachable | API Service/Ingress wiring. Ingress mode: `kubectl port-forward svc/deskforge-api 21114:21114` and open `http://127.0.0.1:21114/admin/`. Builtin mode: `kubectl port-forward svc/deskforge-api 8443:443` then `curl -k --connect-to <tls.domain>:443:127.0.0.1:8443 https://<tls.domain>/admin/` (autocert rejects any other SNI; a browser needs `<tls.domain>` mapped to 127.0.0.1 and `https://<tls.domain>:8443/admin/`) |
| Native clients cannot connect | Ingress cannot carry TCP/UDP; check the native Service external address, firewall and UDP 21116 |
| Certificate not issued | DNS points at the API LoadBalancer, TCP 80/443 reachable, API logs show ACME errors |
| Web client WebSocket fails | Ingress controller must allow WebSocket upgrades; the gateway path is `/ws/id`, `/ws/relay` |
