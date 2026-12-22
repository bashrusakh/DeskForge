# DeskForge Helm chart

Runs DeskForge on Kubernetes: hbbs (ID/rendezvous), hbbr (relay), the Go API
and the admin UI in one s6-supervised container.

- One replica with `strategy: Recreate`; there is no replica count or HPA.
- HTTP/WS through an Ingress, or built-in ACME TLS on ports 80/443.
- Native RustDesk TCP/UDP ports through a separate L4 Service: an Ingress
  cannot carry them.

## Install

```sh
kubectl create namespace deskforge
kubectl -n deskforge create secret generic deskforge-secrets \
  --from-literal=jwt-key="$(openssl rand -hex 32)" \
  --from-literal=encryption-key="$(openssl rand -hex 32)"

helm install deskforge . -n deskforge \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=desk.example.org \
  --set ingress.hosts[0].paths[0].path=/ \
  --set ingress.hosts[0].paths[0].pathType=Prefix \
  --set native.service.type=LoadBalancer \
  --set endpoints.idServer=native.desk.example.org \
  --set endpoints.relayServer=native.desk.example.org
```

`native.desk.example.org` must reach the native Service; the Ingress host is
never used as the ID/relay address. For built-in TLS instead:

```sh
helm install deskforge . -n deskforge \
  --set tls.mode=builtin \
  --set tls.domain=desk.example.org \
  --set native.service.type=LoadBalancer \
  --set endpoints.idServer=native.desk.example.org \
  --set endpoints.relayServer=native.desk.example.org
```

The full guide - external databases, native port exposure, values reference,
backup/upgrade and the smoke test - is in
[docs/HELM.md](../../docs/HELM.md). `helm show values .` lists every value with
its default. The release workflow packages the chart as a GitHub Actions
artifact (7-day retention); there is no OCI/chart repository publication yet.

## Checks

```sh
helm lint .
bash ../../tests/helm_chart_test.sh
```
