#!/usr/bin/env bash
# Apply the same smoke contract to the exact native image on both platforms.
set -euo pipefail
platform=${1:?platform required}
image=${2:?image required}
case "$platform" in amd64|arm64) ;; *) echo "Unsupported platform: $platform" >&2; exit 1 ;; esac

container="deskforge-$platform-ci"
cleanup() {
  docker rm -f "$container" >/dev/null 2>&1 || true
  rm -f .env
}
trap cleanup EXIT
cp .env.example .env
docker compose -f compose.yaml -f docker/compose.source.yaml config --quiet
test "$(docker compose -f compose.yaml -f docker/compose.source.yaml config --services)" = rustdesk
DESKFORGE_DOMAIN=desk.example.org docker compose -f compose.standalone.yaml config --quiet
docker run --detach --network none --name "$container" \
  -e DESKFORGE_DOMAIN=desk.example.org "$image"

for attempt in $(seq 1 36); do
  health="$(docker inspect --format '{{.State.Health.Status}}' "$container")"
  case "$health" in
    healthy) break ;;
    unhealthy) break ;;
  esac
  sleep 5
done
if [ "$health" != healthy ]; then
  docker inspect --format 'state={{.State.Status}} exit={{.State.ExitCode}} health={{.State.Health.Status}}{{range .State.Health.Log}} probe_exit={{.ExitCode}} probe_output={{.Output}}{{end}}' "$container"
  exit 1
fi

docker exec "$container" sh -ec '
  curl -fsS -D /tmp/headers -o /dev/null http://127.0.0.1/admin/
  grep -i "^Location: https://desk.example.org/admin/" /tmp/headers
  if nc -z 127.0.0.1 21114; then exit 1; fi
'
