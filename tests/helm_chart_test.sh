#!/usr/bin/env bash
# Helm chart checks for charts/deskforge.
#
# Runs helm lint plus a values matrix of helm template renders with assertions,
# and validates every render with kubeconform when it is installed.
#
# Optional kind path (creates and deletes a throwaway cluster):
#   HELM_KIND_TEST=1 bash tests/helm_chart_test.sh
#   HELM_KIND_TEST=1 DESKFORGE_IMAGE=ghcr.io/bashrusakh/deskforge:1.0.0 bash tests/helm_chart_test.sh
#
# Everything runs offline except the optional kind path and kubeconform's
# schema download.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHART="$ROOT/charts/deskforge"
HELM="${HELM:-helm}"
KUBECONFORM="${KUBECONFORM:-kubeconform}"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/deskforge-helm.XXXXXX")"
cleanup() { rm -rf "$TMP"; }
trap cleanup EXIT

fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

pass() {
    printf 'ok: %s\n' "$*"
}

command -v "$HELM" >/dev/null 2>&1 || fail "helm not found (set HELM=...)"
[ -f "$CHART/Chart.yaml" ] || fail "chart not found at $CHART"

render() {
    local name="$1"
    shift
    "$HELM" template deskforge "$CHART" --namespace deskforge "$@" >"$TMP/$name.yaml"
    pass "rendered $name"
}

expect_render_failure() {
    local name="$1"
    shift
    if "$HELM" template deskforge "$CHART" --namespace deskforge "$@" \
        >"$TMP/$name.out" 2>"$TMP/$name.err"; then
        fail "expected helm template to fail: $name"
    fi
    pass "rejected $name"
}

assert_contains() {
    local file="$1" pattern="$2"
    grep -Eq -- "$pattern" "$file" || fail "$(basename "$file"): missing pattern: $pattern"
}

assert_not_contains() {
    local file="$1" pattern="$2"
    if grep -Eq -- "$pattern" "$file"; then
        fail "$(basename "$file"): unexpected pattern: $pattern"
    fi
}

# RELAY must always be rendered explicitly so the image placeholder cannot leak.
assert_relay() {
    local file="$1" expected="$2"
    assert_env "$file" RELAY "$expected"
}

assert_env() {
    local file="$1" name="$2" expected="$3"
    grep -A1 -- "name: $name" "$file" | grep -qF -- "value: $expected" ||
        fail "$(basename "$file"): $name is not $expected"
}

assert_node_port() {
    local file="$1" port_name="$2" expected="$3" actual
    actual="$(awk -v want="$port_name" '
        $1 == "-" && $2 == "name:" { current = $3 }
        current == want && $1 == "nodePort:" { print $2 }
    ' "$file")"
    [ "$actual" = "$expected" ] ||
        fail "$(basename "$file"): $port_name nodePort is ${actual:-<missing>}, want $expected"
}

echo "== helm lint"
"$HELM" lint "$CHART"

echo "== template matrix"
render default

# One replica, Recreate, drain-friendly grace period; no scaling surface.
assert_contains "$TMP/default.yaml" '^  replicas: 1$'
assert_contains "$TMP/default.yaml" '^    type: Recreate$'
assert_contains "$TMP/default.yaml" '^      terminationGracePeriodSeconds: 40$'
assert_not_contains "$TMP/default.yaml" 'HorizontalPodAutoscaler'
assert_not_contains "$TMP/default.yaml" 'kind: Ingress'
assert_not_contains "$TMP/default.yaml" 'DESKFORGE_DOMAIN'
assert_contains "$TMP/default.yaml" 'port: 21114'
# The smoke-test image is pinned by digest.
assert_contains "$TMP/default.yaml" 'curlimages/curl@sha256:'
# The existing-Secret default renders no Secret of its own.
assert_not_contains "$TMP/default.yaml" 'kind: Secret'
# RELAY is always explicit. With the local-only ClusterIP native Service the
# chart announces the in-cluster DNS name instead of the image placeholder or
# the API config's 192.168.1.66 default.
assert_relay "$TMP/default.yaml" '"deskforge-native"'
assert_env "$TMP/default.yaml" RUSTDESK_API_RUSTDESK_ID_SERVER '"deskforge-native"'
assert_env "$TMP/default.yaml" RUSTDESK_API_RUSTDESK_API_SERVER '"http://deskforge-api:21114"'
assert_not_contains "$TMP/default.yaml" 'relay.example.com'
assert_not_contains "$TMP/default.yaml" '192.168.1.66'
assert_contains "$TMP/default.yaml" 'name: RUSTDESK_API_APP_REQUIRE_ADMIN_MFA'

echo "== ingress TLS"
render ingress \
    --set ingress.enabled=true \
    --set ingress.hosts[0].host=desk.example.org \
    --set ingress.hosts[0].paths[0].path=/ \
    --set ingress.hosts[0].paths[0].pathType=Prefix \
    --set ingress.tls[0].secretName=deskforge-tls \
    --set ingress.tls[0].hosts[0]=desk.example.org
assert_contains "$TMP/ingress.yaml" 'kind: Ingress'
assert_contains "$TMP/ingress.yaml" 'secretName: deskforge-tls'
assert_contains "$TMP/ingress.yaml" 'value: "https://desk.example.org"'
assert_not_contains "$TMP/ingress.yaml" 'DESKFORGE_DOMAIN'
# The HTTP host is never announced as the native ID/relay address.
assert_env "$TMP/ingress.yaml" RUSTDESK_API_RUSTDESK_ID_SERVER '"deskforge-native"'
assert_relay "$TMP/ingress.yaml" '"deskforge-native"'

echo "== hostless Ingress"
render ingress-hostless \
    --set ingress.enabled=true \
    --set ingress.hosts[0].paths[0].path=/
assert_contains "$TMP/ingress-hostless.yaml" 'kind: Ingress'
assert_not_contains "$TMP/ingress-hostless.yaml" '%!s'
assert_env "$TMP/ingress-hostless.yaml" RUSTDESK_API_RUSTDESK_API_SERVER '"http://deskforge-api:21114"'
assert_relay "$TMP/ingress-hostless.yaml" '"deskforge-native"'

echo "== built-in TLS"
render builtin --set tls.mode=builtin --set tls.domain=desk.example.org
assert_contains "$TMP/builtin.yaml" 'name: DESKFORGE_DOMAIN'
assert_contains "$TMP/builtin.yaml" 'value: "desk.example.org"'
assert_contains "$TMP/builtin.yaml" '^      port: 80$'
assert_contains "$TMP/builtin.yaml" '^      port: 443$'
assert_contains "$TMP/builtin.yaml" 'type: LoadBalancer'
assert_not_contains "$TMP/builtin.yaml" 'kind: Ingress'
# tls.domain is the HTTP/ACME host, not a native endpoint.
assert_env "$TMP/builtin.yaml" RUSTDESK_API_RUSTDESK_ID_SERVER '"deskforge-native"'
assert_relay "$TMP/builtin.yaml" '"deskforge-native"'
assert_contains "$TMP/builtin.yaml" '--connect-to desk.example.org:443:'
assert_contains "$TMP/builtin.yaml" 'value: "https://desk.example.org"'

echo "== native endpoint derivation"
render native-lb --set native.service.type=LoadBalancer --set native.service.loadBalancerIP=203.0.113.10
assert_contains "$TMP/native-lb.yaml" 'name: RUSTDESK_API_RUSTDESK_ID_SERVER'
assert_contains "$TMP/native-lb.yaml" 'value: "203.0.113.10"'
assert_relay "$TMP/native-lb.yaml" '"203.0.113.10"'

# NodePort without endpoint overrides: announce externalAddress:nodePort.
render native-nodeport \
    --set native.service.type=NodePort \
    --set native.service.externalAddress=203.0.113.10 \
    --set native.service.nodePorts.id=30016 \
    --set native.service.nodePorts.relay=30017
assert_env "$TMP/native-nodeport.yaml" RUSTDESK_API_RUSTDESK_ID_SERVER '"203.0.113.10:30016"'
assert_relay "$TMP/native-nodeport.yaml" '"203.0.113.10:30017"'
# hbbs port model: NAT = ID - 1 and UDP ID shares the ID nodePort.
assert_node_port "$TMP/native-nodeport.yaml" nat 30015
assert_node_port "$TMP/native-nodeport.yaml" id 30016
assert_node_port "$TMP/native-nodeport.yaml" id-udp 30016
assert_node_port "$TMP/native-nodeport.yaml" relay 30017

# NodePort + direct WebSocket: wsId = id + 2, wsRelay = relay + 2.
render native-nodeport-ws \
    --set native.service.type=NodePort \
    --set native.service.externalAddress=203.0.113.10 \
    --set native.service.nodePorts.id=30016 \
    --set native.service.nodePorts.relay=30017 \
    --set native.service.websocketPorts=true
assert_node_port "$TMP/native-nodeport-ws.yaml" ws-id 30018
assert_node_port "$TMP/native-nodeport-ws.yaml" ws-relay 30019

# endpoints.* takes precedence over the NodePort derivation.
render native-nodeport-override \
    --set native.service.type=NodePort \
    --set native.service.externalAddress=203.0.113.10 \
    --set native.service.nodePorts.id=30016 \
    --set native.service.nodePorts.relay=30017 \
    --set endpoints.idServer=id.example.org \
    --set endpoints.relayServer=relay.example.org
assert_env "$TMP/native-nodeport-override.yaml" RUSTDESK_API_RUSTDESK_ID_SERVER '"id.example.org"'
assert_relay "$TMP/native-nodeport-override.yaml" '"relay.example.org"'

echo "== external PostgreSQL, persistence off"
render postgres \
    --set database.type=postgresql \
    --set database.postgresql.host=pg.example.org \
    --set database.postgresql.existingSecret=pg-creds \
    --set persistence.data.enabled=false \
    --set persistence.api.enabled=false \
    --set persistence.uploads.enabled=false
assert_contains "$TMP/postgres.yaml" 'name: RUSTDESK_API_POSTGRESQL_HOST'
assert_contains "$TMP/postgres.yaml" 'name: pg-creds'
assert_env "$TMP/postgres.yaml" RUSTDESK_API_POSTGRESQL_TIME_ZONE '"UTC"'
assert_contains "$TMP/postgres.yaml" 'emptyDir: \{\}'
assert_not_contains "$TMP/postgres.yaml" 'kind: PersistentVolumeClaim'

echo "== external MySQL, existing claim, websocket ports, rdgen volume"
render mysql \
    --set database.type=mysql \
    --set database.mysql.addr=mysql.example.org:3306 \
    --set database.mysql.dbname=deskforge \
    --set database.mysql.existingSecret=mysql-creds \
    --set persistence.data.existingClaim=existing-data \
    --set persistence.rdgen.enabled=true \
    --set native.service.websocketPorts=true
assert_contains "$TMP/mysql.yaml" 'name: RUSTDESK_API_MYSQL_ADDR'
assert_contains "$TMP/mysql.yaml" 'name: mysql-creds'
assert_contains "$TMP/mysql.yaml" 'claimName: existing-data'
assert_contains "$TMP/mysql.yaml" 'name: ws-id'
assert_contains "$TMP/mysql.yaml" 'name: ws-relay'
assert_contains "$TMP/mysql.yaml" 'mountPath: /rdgen-data'
assert_contains "$TMP/mysql.yaml" 'kind: PersistentVolumeClaim'

echo "== generated application Secret"
render generated --set secrets.existingSecret= --set secrets.generate=true
assert_contains "$TMP/generated.yaml" 'kind: Secret'
assert_contains "$TMP/generated.yaml" 'helm.sh/resource-policy: keep'
assert_contains "$TMP/generated.yaml" 'jwt-key:'
assert_contains "$TMP/generated.yaml" 'encryption-key:'

echo "== mutually exclusive / invalid values"
expect_render_failure builtin-without-domain --set tls.mode=builtin
assert_contains "$TMP/builtin-without-domain.err" 'tls.domain is required'
expect_render_failure builtin-with-ingress \
    --set tls.mode=builtin --set tls.domain=desk.example.org --set ingress.enabled=true
assert_contains "$TMP/builtin-with-ingress.err" 'ingress.enabled must be false'
expect_render_failure invalid-mode --set tls.mode=sidecar
assert_contains "$TMP/invalid-mode.err" 'tls.mode must be'
expect_render_failure ingress-with-domain --set tls.domain=desk.example.org
assert_contains "$TMP/ingress-with-domain.err" 'only used when tls.mode is'
expect_render_failure postgres-without-secret \
    --set database.type=postgresql --set database.postgresql.host=pg.example.org
assert_contains "$TMP/postgres-without-secret.err" 'database.postgresql.existingSecret is required'
expect_render_failure mysql-without-addr \
    --set database.type=mysql --set database.mysql.existingSecret=mysql-creds
assert_contains "$TMP/mysql-without-addr.err" 'database.mysql.addr is required'
expect_render_failure mysql-without-dbname \
    --set database.type=mysql --set database.mysql.addr=mysql:3306 --set database.mysql.existingSecret=mysql-creds
assert_contains "$TMP/mysql-without-dbname.err" 'database.mysql.dbname is required'
expect_render_failure invalid-database --set database.type=oracle
assert_contains "$TMP/invalid-database.err" 'database.type must be'
expect_render_failure short-grace --set terminationGracePeriodSeconds=10
assert_contains "$TMP/short-grace.err" 'terminationGracePeriodSeconds must be at least 40'
expect_render_failure no-secrets --set secrets.existingSecret= --set secrets.generate=false
assert_contains "$TMP/no-secrets.err" 'secrets.existingSecret is required'
expect_render_failure ingress-without-hosts --set ingress.enabled=true
assert_contains "$TMP/ingress-without-hosts.err" 'ingress.hosts must not be empty'
expect_render_failure invalid-native-type --set native.service.type=ExternalName
assert_contains "$TMP/invalid-native-type.err" 'native.service.type must be'
expect_render_failure nodeport-without-ports \
    --set native.service.type=NodePort --set native.service.externalAddress=203.0.113.10
assert_contains "$TMP/nodeport-without-ports.err" 'nodePorts.id'
expect_render_failure nodeport-inconsistent-nat \
    --set native.service.type=NodePort --set native.service.externalAddress=203.0.113.10 \
    --set native.service.nodePorts.id=30016 --set native.service.nodePorts.relay=30017 \
    --set native.service.nodePorts.nat=30100
assert_contains "$TMP/nodeport-inconsistent-nat.err" 'nodePorts.nat must equal nodePorts.id - 1'
expect_render_failure nodeport-inconsistent-udp \
    --set native.service.type=NodePort --set native.service.externalAddress=203.0.113.10 \
    --set native.service.nodePorts.id=30016 --set native.service.nodePorts.relay=30017 \
    --set native.service.nodePorts.idUdp=30100
assert_contains "$TMP/nodeport-inconsistent-udp.err" 'nodePorts.idUdp must equal nodePorts.id'
expect_render_failure nodeport-ws-inconsistent-id \
    --set native.service.type=NodePort --set native.service.externalAddress=203.0.113.10 \
    --set native.service.nodePorts.id=30016 --set native.service.nodePorts.relay=30017 \
    --set native.service.websocketPorts=true --set native.service.nodePorts.wsId=30100
assert_contains "$TMP/nodeport-ws-inconsistent-id.err" 'nodePorts.wsId must equal nodePorts.id \+ 2'
expect_render_failure nodeport-ws-inconsistent-relay \
    --set native.service.type=NodePort --set native.service.externalAddress=203.0.113.10 \
    --set native.service.nodePorts.id=30016 --set native.service.nodePorts.relay=30017 \
    --set native.service.websocketPorts=true --set native.service.nodePorts.wsRelay=30100
assert_contains "$TMP/nodeport-ws-inconsistent-relay.err" 'nodePorts.wsRelay must equal nodePorts.relay \+ 2'
expect_render_failure builtin-nodeport \
    --set tls.mode=builtin --set tls.domain=desk.example.org --set api.service.type=NodePort
assert_contains "$TMP/builtin-nodeport.err" 'cannot use api.service.type=NodePort'
expect_render_failure builtin-wsproxy-off \
    --set tls.mode=builtin --set tls.domain=desk.example.org --set api.wsProxy=false
assert_contains "$TMP/builtin-wsproxy-off.err" 'cannot be used with tls.mode=builtin'
expect_render_failure native-lb-without-address --set native.service.type=LoadBalancer
assert_contains "$TMP/native-lb-without-address.err" 'no ID endpoint is known'
expect_render_failure native-address-url --set native.service.externalAddress=https://native.example.org
assert_contains "$TMP/native-address-url.err" 'must be a host or IP'
expect_render_failure ingress-pathless \
    --set ingress.enabled=true --set ingress.hosts[0].host=desk.example.org
assert_contains "$TMP/ingress-pathless.err" 'must define at least one path'
expect_render_failure ingress-empty-path \
    --set ingress.enabled=true --set ingress.hosts[0].host=desk.example.org \
    --set ingress.hosts[0].paths[0].pathType=Prefix
assert_contains "$TMP/ingress-empty-path.err" 'non-empty path'

echo "== no scaling surface"
if grep -Rq 'replicaCount\|HorizontalPodAutoscaler' "$CHART"; then
    fail "chart must not expose replicas or autoscaling"
fi

echo "== schema validation"
if command -v "$KUBECONFORM" >/dev/null 2>&1; then
    for file in "$TMP"/*.yaml; do
        [ -s "$file" ] || continue
        "$KUBECONFORM" -strict -summary "$file" || fail "kubeconform rejected $(basename "$file")"
    done
else
    echo "skip: kubeconform not found"
fi

echo "== optional kind smoke test"
if [ "${HELM_KIND_TEST:-0}" = "1" ]; then
    for tool in kind kubectl docker openssl; do
        command -v "$tool" >/dev/null 2>&1 || fail "HELM_KIND_TEST=1 requires $tool"
    done
    cluster="deskforge-helm-test-$$"
    kind_cleanup() { kind delete cluster --name "$cluster" >/dev/null 2>&1 || true; }
    trap 'kind_cleanup; cleanup' EXIT
    kind create cluster --name "$cluster" --wait 120s
    kubectl create namespace deskforge
    kubectl -n deskforge create secret generic deskforge-secrets \
        --from-literal=jwt-key="$(openssl rand -hex 32)" \
        --from-literal=encryption-key="$(openssl rand -hex 32)"

    image_args=()
    if [ -n "${DESKFORGE_IMAGE:-}" ]; then
        case "$DESKFORGE_IMAGE" in
            *@sha256:*)
                image_ref=(
                    --set "image.repository=${DESKFORGE_IMAGE%%@*}"
                    --set "image.digest=${DESKFORGE_IMAGE#*@}"
                )
                ;;
            *:*)
                image_ref=(
                    --set "image.repository=${DESKFORGE_IMAGE%:*}"
                    --set "image.tag=${DESKFORGE_IMAGE##*:}"
                )
                ;;
            *)
                fail "DESKFORGE_IMAGE must be repository:tag or repository@sha256:..."
                ;;
        esac
        image_args=("${image_ref[@]}" --set image.pullPolicy=Always)
        # Multi-platform images pulled from a registry often cannot be loaded
        # into a kind node (missing platform manifests). Fall back to a pull.
        if docker image inspect "$DESKFORGE_IMAGE" >/dev/null 2>&1; then
            if kind load docker-image "$DESKFORGE_IMAGE" --name "$cluster"; then
                image_args=("${image_ref[@]}" --set image.pullPolicy=IfNotPresent)
            else
                echo "warning: kind could not load $DESKFORGE_IMAGE; the node will pull it"
            fi
        fi
    fi

    # Ingress mode keeps the API on ClusterIP 21114; kind has no LoadBalancer
    # implementation, so the native Service uses ClusterIP for this smoke test.
    "$HELM" install deskforge "$CHART" -n deskforge \
        --set ingress.enabled=false \
        --set native.service.type=ClusterIP \
        "${image_args[@]}" \
        --wait --timeout 10m
    "$HELM" test deskforge -n deskforge --timeout 5m
else
    echo "skip: kind smoke test (set HELM_KIND_TEST=1 to enable)"
fi

echo "All Helm chart checks passed."
