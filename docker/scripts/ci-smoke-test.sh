#!/usr/bin/env bash
# Test both deployment modes of the exact native image, without rebuilding.
set -euo pipefail
platform=${1:?platform required}
image=${2:?image required}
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
}
trap cleanup EXIT
cp .env.example .env
docker compose -f compose.yaml -f docker/compose.source.yaml config --quiet
test "$(docker compose -f compose.yaml -f docker/compose.source.yaml config --services)" = rustdesk
DESKFORGE_DOMAIN=desk.example.org docker compose -f compose.standalone.yaml config --quiet

# Start both isolated containers in parallel so the Docker health interval is
# paid once. IDs rather than fixed names also keep cleanup scoped to this run.
proxy="$(docker run --detach --network none -e DESKFORGE_DOMAIN= "$image")"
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
docker exec "$proxy" sh -ec '
  test "$(curl -fsS -o /dev/null -w "%{http_code}" http://127.0.0.1:21114/admin/)" = 200
'
docker exec "$standalone" sh -ec '
  curl -fsS -D /tmp/headers -o /dev/null http://127.0.0.1/admin/
  grep -i "^Location: https://desk.example.org/admin/" /tmp/headers
  if nc -z 127.0.0.1 21114; then exit 1; fi
'
