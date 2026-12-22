#!/usr/bin/env bash
# Disposable database engines for startup upgrade, account MFA, address-book
# identity and backup dump/restore integration tests.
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

# Backup dump/restore needs the host client binaries it actually invokes:
# mysqldump|mariadb-dump, mysql|mariadb, pg_dump and psql. It scopes itself to
# disposable tables, so it can share the main database. CI sets
# DESKFORGE_REQUIRE_DATABASE_CLIENTS=1: there a missing client fails the job.
# Local runs skip this phase loudly and continue with the other suites.
missing_clients=()
require_any() {
  local client label
  for client in "$@"; do
    command -v "$client" >/dev/null && return 0
  done
  label=$1
  shift
  for client in "$@"; do label+="/$client"; done
  missing_clients+=("$label")
}
require_any mysqldump mariadb-dump
require_any mysql mariadb
require_any pg_dump
require_any psql
if ((${#missing_clients[@]})); then
  if [[ "${DESKFORGE_REQUIRE_DATABASE_CLIENTS:-0}" == 1 ]]; then
    echo "Missing database clients required for backup integration tests: ${missing_clients[*]}" >&2
    exit 1
  fi
  echo "SKIP backup dump/restore integration tests: missing client(s): ${missing_clients[*]}" >&2
else
  go test -count=1 -v ./service -run '^Test(MySQL|Postgres)DumpRestoreIntegration$'
fi

# Reuse both containers but keep MFA fixtures separate from migration data.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_mfa'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_mfa; GRANT ALL PRIVILEGES ON deskforge_mfa.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_mfa sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_mfa?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -count=1 -v ./http/router -run '^TestAccountMFALoginRoutes$/(mysql|postgresql)$'

# Address-book identity fixtures drop and recreate every table, so they get
# their own database.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_ab'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_ab; GRANT ALL PRIVILEGES ON deskforge_ab.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_ab sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_ab?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service ./cmd -run '^(TestAddressBookAddPeerKeepsOneRowPerIdentity|TestDatabaseAutoUpdateCollapsesDuplicateAddressBookPeers)$'
