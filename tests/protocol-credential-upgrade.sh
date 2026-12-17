#!/usr/bin/env bash
# Disposable database engines for the schema 292 -> current startup upgrade.
set -euo pipefail
cd "$(dirname "$0")/../api"
containers=()
cleanup() {
  if (("${#containers[@]}")); then
    docker rm -f "${containers[@]}" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT
pg=$(docker run -d --rm -e POSTGRES_PASSWORD=fixture -e POSTGRES_DB=deskforge -p 127.0.0.1::5432 postgres:16-alpine)
containers+=("$pg")
my=$(docker run -d --rm -e MYSQL_ROOT_PASSWORD=fixture -e MYSQL_DATABASE=deskforge -e MYSQL_USER=fixture -e MYSQL_PASSWORD=fixture -p 127.0.0.1::3306 mysql:8.4)
containers+=("$my")
ready() {
  for attempt in {1..120}; do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  echo "Disposable database did not become ready" >&2
  return 1
}
ready docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -c 'SELECT 1'
ready docker exec "$my" mysql --protocol=TCP -h 127.0.0.1 -u fixture -pfixture deskforge -e 'SELECT 1'
pg_port=$(docker port "$pg" 5432/tcp | cut -d: -f2)
my_port=$(docker port "$my" 3306/tcp | cut -d: -f2)
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -count=1 -v ./cmd -run '^TestProtocolCredentialUpgrade$'
