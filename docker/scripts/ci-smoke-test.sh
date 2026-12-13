#!/usr/bin/env bash
# Test the exact native image before it is promoted to a release tag.
set -eu
platform=${1:?platform required}
image=${2:?image required}
case "$platform" in
  amd64)
    set -eu
    cp .env.example .env
    DESKFORGE_DOMAIN=desk.example.org docker compose -f compose.standalone.yaml config --quiet
    container=deskforge-standalone-ci
    trap 'docker rm -f "$container" >/dev/null 2>&1 || true; rm -f .env' EXIT
    docker run --detach --network none --name "$container" \
      -e DESKFORGE_DOMAIN=desk.example.org "$image"
    ready=0
    for attempt in $(seq 1 30); do
      if docker exec "$container" /usr/bin/healthcheck.sh; then
        ready=1
        break
      fi
      sleep 2
    done
    test "$ready" = 1
    docker exec "$container" sh -ec '
      curl -fsS -D /tmp/headers -o /dev/null http://127.0.0.1/admin/
      grep -i "^Location: https://desk.example.org/admin/" /tmp/headers
      if nc -z 127.0.0.1 21114; then exit 1; fi
    '
    ;;
  arm64)
    set -eu
    container=deskforge-arm64-ci
    cleanup() {
      docker rm --force "$container" >/dev/null 2>&1 || true
    }
    report_failure() {
      docker inspect --format \
        'state={{.State.Status}} exit={{.State.ExitCode}} health={{.State.Health.Status}}{{range .State.Health.Log}} probe_exit={{.ExitCode}} probe_output={{.Output}}{{end}}' \
        "$container"
    }
    trap cleanup EXIT
    
    docker run --detach --network none --name "$container" "$image"
    for attempt in $(seq 1 36); do
      health="$(docker inspect --format '{{.State.Health.Status}}' "$container")"
      if [ "$health" = healthy ]; then
        echo "ARM64 container is healthy"
        exit 0
      fi
      if [ "$health" = unhealthy ]; then
        report_failure
        echo "ARM64 container became unhealthy"
        exit 1
      fi
      sleep 5
    done
    report_failure
    echo "ARM64 container did not become healthy in 180 seconds"
    exit 1
    ;;
  *) echo "Unsupported platform: $platform" >&2; exit 1 ;;
esac
