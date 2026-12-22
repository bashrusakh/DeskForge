#!/usr/bin/env bash
# Test both deployment modes of the exact native image, without rebuilding.
set -euo pipefail
platform=${1:?platform required}
image=${2:?image required}
expected_version=${3:-$(cat api/resources/version)}
expected_commit=${4:-$(git rev-parse --short HEAD)}
expected_beta=${5:-false}
test -n "$expected_version"
test -n "$expected_commit"
case "$expected_beta" in true|false) ;; *) echo "Unsupported beta marker: $expected_beta" >&2; exit 1 ;; esac
case "$platform" in amd64|arm64) ;; *) echo "Unsupported platform: $platform" >&2; exit 1 ;; esac

# Compose uses an explicit .env file. Never overwrite or remove a local one.
if [[ -e .env || -L .env ]]; then
  echo "Smoke test requires a clean checkout without .env" >&2
  exit 1
fi
containers=()
cleanup() {
  for container in "${containers[@]}"; do
    docker rm -fv "$container" >/dev/null 2>&1 || true
  done
  rm -f .env
  if [[ -n "${key_guard_data:-}" ]]; then
    rm -rf -- "$key_guard_data"
  fi
  if [[ -n "${invalid_key_data:-}" ]]; then
    rm -rf -- "$invalid_key_data"
  fi
}
trap cleanup EXIT
cp .env.example .env
docker compose -f compose.yaml -f docker/compose.source.yaml config --quiet
test "$(docker compose -f compose.yaml -f docker/compose.source.yaml config --services)" = rustdesk
DESKFORGE_DOMAIN=desk.example.org docker compose -f compose.standalone.yaml config --quiet

# Start both isolated containers in parallel so the Docker health interval is
# paid once. IDs rather than fixed names also keep cleanup scoped to this run.
proxy="$(docker run --detach --network none -e DESKFORGE_DOMAIN= -e MAX_MESSAGE_KB=256 -e MAX_RELAY_CONNECTIONS=256 "$image")"
containers+=("$proxy")
standalone="$(docker run --detach --network none -e DESKFORGE_DOMAIN=desk.example.org "$image")"
containers+=("$standalone")

wait_healthy() {
  local container=$1 mode=$2 health
  for attempt in $(seq 1 36); do
    health="$(docker inspect --format '{{.State.Health.Status}}' "$container")"
    case "$health" in
      healthy) echo "$platform $mode: healthy"; return 0 ;;
      unhealthy) break ;;
    esac
    sleep 5
  done
  echo "$platform $mode: health check failed" >&2
  docker inspect --format 'state={{.State.Status}} exit={{.State.ExitCode}} health={{.State.Health.Status}}{{range .State.Health.Log}} probe_exit={{.ExitCode}} probe_output={{.Output}}{{end}}' "$container"
  return 1
}

wait_healthy "$proxy" reverse-proxy
wait_healthy "$standalone" standalone

# Verify the actual supervised HBBS process receives the deployment override,
# and a fresh deployment retains the upstream default.
proxy_logs="$(docker logs "$proxy" 2>&1)"
standalone_logs="$(docker logs "$standalone" 2>&1)"
[[ "$proxy_logs" == *"MAX_MESSAGE_KB=256"* ]]
[[ "$standalone_logs" == *"MAX_MESSAGE_KB=64"* ]]
[[ "$proxy_logs" == *"MAX_RELAY_CONNECTIONS=256"* ]]
[[ "$standalone_logs" == *"MAX_RELAY_CONNECTIONS=4096"* ]]
[[ "$standalone_logs" == *"Standalone HTTPS listeners ready"* ]]
# The isolated container must become healthy without triggering issuance or
# creating a broken TLS handshake on every local probe.
[[ "$standalone_logs" != *"TLS handshake error from 127.0.0.1:"* ]]
[[ "$standalone_logs" != *"ACME certificate cache miss"* ]]
[[ "$standalone_logs" != *"ACME CA request started"* ]]
if invalid_limit_logs="$(timeout 10s docker exec -w /tmp -e MAX_MESSAGE_KB=0 "$proxy" /usr/bin/hbbs 2>&1)"; then
  echo "$platform: invalid HBBS limit was accepted" >&2
  exit 1
fi
[[ "$invalid_limit_logs" == *"MAX_MESSAGE_KB must be an integer"* ]]
if invalid_limit_logs="$(timeout 10s docker exec -w /tmp -e MAX_RELAY_CONNECTIONS=1 "$proxy" /usr/bin/hbbr 2>&1)"; then
  echo "$platform: invalid HBBR limit was accepted" >&2
  exit 1
fi
[[ "$invalid_limit_logs" == *"MAX_RELAY_CONNECTIONS must be an integer"* ]]

# The running API must report the version, the short source commit and the
# explicit beta channel marker baked at build time.
for container in "$proxy" "$standalone"; do
  test "$(docker exec "$container" cat /app/resources/version)" = "$expected_version"
  test "$(docker exec "$container" cat /app/resources/commit)" = "$expected_commit"
  if [ "$expected_beta" = true ]; then
    test "$(docker exec "$container" cat /app/resources/beta)" = 1
  elif docker exec "$container" sh -c 'test -e /app/resources/beta'; then
    echo "$platform: unexpected beta marker in a non-beta image" >&2
    exit 1
  fi
done
docker exec "$proxy" curl -fsS http://127.0.0.1:21114/api/version |
  jq -e --arg version "$expected_version" '.code == 0 and .data == $version' >/dev/null
docker exec "$proxy" curl -fsS http://127.0.0.1:21114/api/admin/config/admin |
  jq -e --arg version "$expected_version" --arg commit "$expected_commit" --argjson beta "$expected_beta" \
    '.code == 0 and .data.version == $version and .data.commit == $commit and .data.beta == $beta' >/dev/null

# A legacy public-key override is not permission to generate a new identity.
# Use isolated storage to verify that startup fails before creating either key.
key_guard_data=$(mktemp -d)
rejected="$(docker create --network none \
  -e RUSTDESK_API_RUSTDESK_KEY=5Qbwsde3unUcJBtrx9ZkvUmwFNoExHzpryHuPUdqlWM= \
  --mount "type=bind,source=$key_guard_data,target=/data" "$image")"
containers+=("$rejected")
docker start "$rejected" >/dev/null
for attempt in $(seq 1 30); do
  [[ "$(docker inspect --format '{{.State.Running}}' "$rejected")" == false ]] && break
  sleep 1
done
test "$(docker inspect --format '{{.State.Running}}' "$rejected")" = false
rejected_exit="$(docker inspect --format '{{.State.ExitCode}}' "$rejected")"
if [[ "$rejected_exit" == 0 ]]; then
  echo "$platform: rejected legacy key container exited zero" >&2
  exit 1
fi
guard_logs="$(docker logs "$rejected" 2>&1)"
case "$guard_logs" in
  *'refusing to generate a new identity'*) ;;
  *)
    echo "$platform: legacy key guard did not refuse a new identity" >&2
    printf '%s\n' "$guard_logs" >&2
    exit 1
    ;;
esac
test ! -e "$key_guard_data/id_ed25519"
test ! -e "$key_guard_data/id_ed25519.pub"
rmdir "$key_guard_data"

# An invalid existing public-key file must also fail bundled startup without
# generating or replacing key material.
invalid_key_data=$(mktemp -d)
printf 'invalid-private-key\n' > "$invalid_key_data/id_ed25519"
printf 'invalid-public-key\n' > "$invalid_key_data/id_ed25519.pub"
invalid_key="$(docker create --network none \
  --mount "type=bind,source=$invalid_key_data,target=/data" "$image")"
containers+=("$invalid_key")
docker start "$invalid_key" >/dev/null
for attempt in $(seq 1 30); do
  [[ "$(docker inspect --format '{{.State.Running}}' "$invalid_key")" == false ]] && break
  sleep 1
done
test "$(docker inspect --format '{{.State.Running}}' "$invalid_key")" = false
invalid_key_exit="$(docker inspect --format '{{.State.ExitCode}}' "$invalid_key")"
if [[ "$invalid_key_exit" == 0 ]]; then
  echo "$platform: invalid public key container exited zero" >&2
  exit 1
fi
invalid_key_logs="$(docker logs "$invalid_key" 2>&1)"
case "$invalid_key_logs" in
  *'public key'*) ;;
  *)
    echo "$platform: invalid public key startup did not report validation failure" >&2
    printf '%s\n' "$invalid_key_logs" >&2
    exit 1
    ;;
esac
test "$(cat "$invalid_key_data/id_ed25519")" = 'invalid-private-key'
test "$(cat "$invalid_key_data/id_ed25519.pub")" = 'invalid-public-key'
rm -rf -- "$invalid_key_data"
docker exec "$proxy" sh -ec '
  test "$(curl -fsS -o /dev/null -w "%{http_code}" http://127.0.0.1:21114/admin/)" = 200
  for prefix in swagger admin/swagger; do
    for asset in index.html swagger-initializer.js swagger-ui.css swagger-ui-bundle.js swagger-ui-standalone-preset.js oauth2-redirect.html oauth2-redirect.js; do
      curl -fsS "http://127.0.0.1:21114/$prefix/$asset" >/dev/null
    done
  done
  test -s /app/resources/swagger/LICENSE
  test -s /app/resources/swagger/NOTICE
'
docker exec "$proxy" curl -fsS http://127.0.0.1:21114/swagger/doc.json | jq -e '(.openapi | startswith("3.0")) and (.paths["/currentUser"] | has("post")) and (.paths | has("/user/info") | not) and (.paths | has("/admin/config/all") | not)' >/dev/null
docker exec "$proxy" curl -fsS http://127.0.0.1:21114/admin/swagger/doc.json | jq -e '(.openapi | startswith("3.0")) and (.paths | has("/admin/config/all"))' >/dev/null
docker exec "$standalone" sh -ec '
  curl -fsS -D /tmp/headers -o /dev/null http://127.0.0.1/admin/
  grep -i "^Location: https://desk.example.org/admin/" /tmp/headers
  if nc -z 127.0.0.1 21114; then exit 1; fi
'


# Verify the saved policy on the first successful query after an independent
# native-service restart. Do not restart the API or wait for its legacy replay.
docker exec "$proxy" /app/apimain reset-admin-pwd native-policy-test-password >/dev/null
# Exercise the canonical native and web-client contracts on the packaged API.
native_token="$(docker exec "$proxy" curl -fsS -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"native-policy-test-password","type":"account"}' \
  http://127.0.0.1:21114/api/login |
  jq -er 'select(.type == "access_token") | .access_token | select(type == "string" and length > 0)')"
docker exec "$proxy" curl -fsS -X POST -H "Authorization: Bearer $native_token" \
  http://127.0.0.1:21114/api/currentUser |
  jq -e '.name == "admin" and .is_admin == true' >/dev/null
docker exec "$proxy" curl -fsS -X POST -H "Authorization: Bearer $native_token" \
  http://127.0.0.1:21114/api/server-config |
  jq -e '.code == 0 and (.data.id_server | type == "string") and (.data.key | type == "string") and (.data.peers | type == "object")' >/dev/null
docker exec "$proxy" curl -fsS -X POST -H "Authorization: Bearer $native_token" \
  http://127.0.0.1:21114/api/logout >/dev/null
test "$(docker exec "$proxy" curl -sS -X POST -o /dev/null -w '%{http_code}' \
  -H "Authorization: Bearer $native_token" http://127.0.0.1:21114/api/currentUser)" = 401
unset native_token
callback="$(docker exec "$proxy" curl -fsS http://127.0.0.1:21114/api/oidc/callback)"
grep -Fq 'data-message="ParamIsEmpty"' <<<"$callback"
grep -Fq '/api/oidc/msg' <<<"$callback"
unset callback

token="$(docker exec "$proxy" curl -fsS -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"native-policy-test-password"}' \
  http://127.0.0.1:21114/api/admin/login |
  jq -er 'select(.code == 0) | .data.token | select(type == "string" and length > 0)')"

native_cmd() {
  local target=$1 cmd=$2 option=$3
  docker exec "$proxy" curl -fsS -H 'Content-Type: application/json' \
    -H "api-token: $token" \
    -d "$(jq -cn --arg target "$target" --arg cmd "$cmd" --arg option "$option" \
      '{target:$target,cmd:$cmd,option:$option}')" \
    http://127.0.0.1:21114/api/admin/rustdesk/sendCmd |
    jq -er 'select(.code == 0) | .data'
}

native_cmd_failure() {
  local target=$1 cmd=$2 option=$3
  docker exec "$proxy" curl -fsS -H 'Content-Type: application/json' \
    -H "api-token: $token" \
    -d "$(jq -cn --arg target "$target" --arg cmd "$cmd" --arg option "$option" \
      '{target:$target,cmd:$cmd,option:$option}')" \
    http://127.0.0.1:21114/api/admin/rustdesk/sendCmd |
    jq -er 'select(.code == 101) | .message |
      select(contains("Policy saved, but live application failed"))'
}

stop_native() {
  local service=$1 port=$2
  docker exec "$proxy" /command/s6-svc -d "/run/service/$service"
  for attempt in $(seq 1 50); do
    if ! docker exec "$proxy" nc -z 127.0.0.1 "$port"; then
      return 0
    fi
    sleep 0.1
  done
  echo "$service did not stop" >&2
  return 1
}

start_native() {
  local service=$1
  docker exec "$proxy" /command/s6-svc -u "/run/service/$service"
}

restart_native() {
  local service=$1 port=$2
  stop_native "$service" "$port"
  start_native "$service"
}

first_native_response() {
  local target=$1 cmd=$2 option=$3 result
  for attempt in $(seq 1 60); do
    if result="$(native_cmd "$target" "$cmd" "$option")"; then
      # Assert the first successful response, not an eventually correct one.
      printf '%s\n' "$result"
      return 0
    fi
    sleep 0.1
  done
  return 1
}

native_cmd 21115 ml Y >/dev/null
native_cmd 21115 aur Y >/dev/null
native_cmd 21115 rs 127.0.0.1:21118 >/dev/null
native_cmd 21117 tb 128 >/dev/null
native_cmd 21117 Ba 192.0.2.8 >/dev/null
restart_native hbbs 21116
test "$(first_native_response 21115 ml '')" = 'MUST_LOGIN: true'
test "$(first_native_response 21115 aur '')" = 'ALWAYS_USE_RELAY: true'
# Saved relay-servers policy must override the bundled RELAY env/CLI baseline.
test "$(first_native_response 21115 rs '')" = '127.0.0.1:21118'
first_native_response 21115 rsc '' | jq -e '.servers == ["127.0.0.1:21118"] and .locked == false' >/dev/null
native_cmd 21115 rs '127.0.0.1:21117,192.0.2.1:21117' >/dev/null
restart_native hbbs 21116
first_native_response 21115 rsc '' | jq -e '.servers == ["127.0.0.1:21117","192.0.2.1:21117"] and .locked == false' >/dev/null
# Health filtering may remove an unreachable relay, but must not change the editor's list.
sleep 4
native_cmd 21115 rsc '' | jq -e '.servers == ["127.0.0.1:21117","192.0.2.1:21117"]' >/dev/null
docker exec "$proxy" curl -fsS -H "api-token: $token" http://127.0.0.1:21114/api/admin/config/all |
  jq -e '.code == 0 and .data.relay_server == ""' >/dev/null
native_cmd 21115 relay-servers '127.0.0.1:21117' >/dev/null
restart_native hbbs 21116
first_native_response 21115 rsc '' | jq -e '.servers == ["127.0.0.1:21117"]' >/dev/null
docker exec "$proxy" curl -fsS -H "api-token: $token" http://127.0.0.1:21114/api/admin/config/all |
  jq -e '.code == 0 and .data.relay_server == "127.0.0.1:21117"' >/dev/null
restart_native hbbr 21117
test "$(first_native_response 21117 tb '')" = '128Mb/s'
test "$(first_native_response 21117 B 192.0.2.8)" = 'true'

# Removing a blocklist entry while hbbr is down persists the removal; the stale
# legacy file must not resurrect the entry on an independent hbbr restart.
native_cmd 21117 Ba 192.0.2.7 >/dev/null
docker exec "$proxy" grep -Fxq '192.0.2.7' /data/blocklist.txt
stop_native hbbr 21117
native_cmd_failure 21117 Br 192.0.2.7 >/dev/null
start_native hbbr
test "$(first_native_response 21117 B 192.0.2.7)" = 'false'
docker exec "$proxy" sh -ec '
  test -f /data/blocklist.txt
  if grep -Fxq 192.0.2.7 /data/blocklist.txt; then exit 1; fi
'

# Clearing the blocklist while hbbr is down is restored as an empty list and
# rewrites the legacy file on the next independent hbbr restart.
native_cmd 21117 Ba 192.0.2.9 >/dev/null
docker exec "$proxy" grep -Fxq '192.0.2.9' /data/blocklist.txt
stop_native hbbr 21117
native_cmd_failure 21117 Br all >/dev/null
start_native hbbr
test "$(first_native_response 21117 B 192.0.2.9)" = 'false'
test "$(first_native_response 21117 B 192.0.2.8)" = 'false'
docker exec "$proxy" sh -ec '
  test -f /data/blocklist.txt
  if grep -Fxq 192.0.2.9 /data/blocklist.txt; then exit 1; fi
  if grep -Fxq 192.0.2.8 /data/blocklist.txt; then exit 1; fi
'
unset token
echo "$platform: native restart policies verified"

# Verify the actual managed API restart and a persisted override through
# the published image, not just the service-level restart signal.
docker exec "$proxy" /app/apimain reset-admin-pwd product-settings-test-password >/dev/null
token="$(docker exec "$proxy" curl -fsS -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"product-settings-test-password"}' \
  http://127.0.0.1:21114/api/admin/login |
  jq -er 'select(.code == 0) | .data.token | select(type == "string" and length > 0)')"

product_api() {
  local path=$1
  shift
  docker exec "$proxy" curl -fsS --max-time 5 -H "api-token: $token" \
    -H 'Content-Type: application/json' "$@" \
    "http://127.0.0.1:21114/api/admin/config/product_settings$path" |
    jq -c 'if .code == 0 then .data else error("product settings API rejected request") end'
}
native_pid() {
  docker exec "$proxy" /command/s6-svstat -o pid "/run/service/$1"
}
hbbs_pid=$(native_pid hbbs)
hbbr_pid=$(native_pid hbbr)
before=$(product_api '')
old_generation=$(jq -er '.generation' <<<"$before")
old_title=$(jq -er '.settings[] | select(.name == "admin.title") | .value' <<<"$before")
test "$(jq -er '.restart_available' <<<"$before")" = true
product_api /save -d '{"name":"admin.title","value":"CI product override"}' >/dev/null
test "$(jq -er '.settings[] | select(.name == "app.show-swagger") | .value' <<<"$before")" = 1
product_api /save -d '{"name":"app.show-swagger","value":0}' >/dev/null
staged=$(product_api '')
jq -e '.settings[] | select(.name == "app.show-swagger") | .value == 1 and .desired == 0 and .pending' <<<"$staged" >/dev/null
docker exec "$proxy" curl -fsS http://127.0.0.1:21114/admin/swagger/doc.json >/dev/null
test "$(jq -er '.settings[] | select(.name == "admin.title") | .desired' <<<"$staged")" = 'CI product override'
test "$(jq -er '.settings[] | select(.name == "admin.title") | .value' <<<"$staged")" = "$old_title"
product_api /apply -X POST >/dev/null
wait_product_generation() {
  local previous=$1 result generation
  for attempt in $(seq 1 80); do
    if result=$(product_api '' 2>/dev/null); then
      generation=$(jq -er '.generation' <<<"$result")
      if [[ "$generation" != "$previous" ]]; then
        printf '%s\n' "$result"
        return 0
      fi
    fi
    sleep 0.25
  done
  echo 'managed API did not return with a new generation' >&2
  return 1
}
applied=$(wait_product_generation "$old_generation")
test "$(jq -er '.settings[] | select(.name == "admin.title") | .value' <<<"$applied")" = 'CI product override'
test "$(native_pid hbbs)" = "$hbbs_pid"
test "$(native_pid hbbr)" = "$hbbr_pid"
jq -e '.settings[] | select(.name == "app.show-swagger") | .value == 0 and (.pending | not)' <<<"$applied" >/dev/null
for prefix in swagger admin/swagger; do
  for asset in index.html doc.json swagger-ui-bundle.js; do
    test "$(docker exec "$proxy" curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:21114/$prefix/$asset")" = 404
  done
done
docker exec "$proxy" curl -fsS http://127.0.0.1:21114/admin/ >/dev/null
product_api /reset -d '{"name":"admin.title"}' >/dev/null
product_api /reset -d '{"name":"app.show-swagger"}' >/dev/null
product_api /apply -X POST >/dev/null
restored=$(wait_product_generation "$(jq -er '.generation' <<<"$applied")")
test "$(jq -er '.settings[] | select(.name == "admin.title") | .value' <<<"$restored")" = "$old_title"
jq -e '.settings[] | select(.name == "app.show-swagger") | .value == 1 and (.saved | not)' <<<"$restored" >/dev/null
for prefix in swagger admin/swagger; do
  docker exec "$proxy" curl -fsS "http://127.0.0.1:21114/$prefix/doc.json" >/dev/null
done
test "$(native_pid hbbs)" = "$hbbs_pid"
test "$(native_pid hbbr)" = "$hbbr_pid"
unset token
echo "$platform: managed API restart, persistence and native PID isolation verified"
