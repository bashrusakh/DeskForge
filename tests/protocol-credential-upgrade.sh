#!/usr/bin/env bash
# Disposable database engines for startup upgrade, account MFA, address-book
# identity, account-role migration and backup dump/restore integration tests.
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
# mysqldump|mariadb-dump, mysql|mariadb, pg_dump and psql. It runs against
# dedicated disposable databases, provisioned below, and the integration tests
# include the organization schema/MFA/session/audit fixture. CI sets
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
run_backup_tests() {
  local output status=0
  output=$(go test -count=1 -v ./service -run '^Test(MySQL|Postgres)DumpRestoreIntegration$' 2>&1) || status=$?
  printf '%s\n' "$output"
  if ((status != 0)); then
    return "$status"
  fi
  if [[ "${DESKFORGE_REQUIRE_DATABASE_CLIENTS:-0}" == 1 ]] && grep -q -- '--- SKIP' <<<"$output"; then
    echo "Backup integration tests skipped although their clients and databases are provisioned" >&2
    return 1
  fi
}
if ((${#missing_clients[@]})); then
  if [[ "${DESKFORGE_REQUIRE_DATABASE_CLIENTS:-0}" == 1 ]]; then
    echo "Missing database clients required for backup integration tests: ${missing_clients[*]}" >&2
    exit 1
  fi
  echo "SKIP backup dump/restore integration tests: missing client(s): ${missing_clients[*]}" >&2
else
  # Whole-database dumps need their own disposable databases: the fixture user
  # has no global CREATE, and a restore must not touch the migration database.
  docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_backup'
  docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_backup; GRANT ALL PRIVILEGES ON deskforge_backup.* TO 'fixture'@'%';"
  # The backup DSNs live only in this subshell; later phases get the previous
  # migration-database DSNs back.
  (
    export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_backup sslmode=disable TimeZone=UTC"
    export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_backup?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
    run_backup_tests
  )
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

# The role fixtures drop and recreate tables, so they get their own database.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_role'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_role; GRANT ALL PRIVILEGES ON deskforge_role.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_role sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_role?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./cmd -run '^TestUserRoleMigrationReplacesIsAdmin$'

# Projection cross-engine fixtures migrate the peers table and clean up their
# rows; keep them in their own database.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_projection'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_projection; GRANT ALL PRIVILEGES ON deskforge_projection.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_projection sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_projection?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service -run '^(TestWritePeerPresenceChunkCrossEngine|TestWritePeerAbsentChunkCrossEngine|TestInsertPeerRegistrationBatchCrossEngine)$'

# Uniqueness, hot-path index and software-release migration fixtures drop and
# recreate every table, so they get their own disposable database and run
# sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_uniqueness'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_uniqueness; GRANT ALL PRIVILEGES ON deskforge_uniqueness.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_uniqueness sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_uniqueness?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./cmd -run '^(TestUniquenessConstraintsMigration|TestHotPathIndexesMigrateOnFreshAndExistingInstalls)$'
go test -p 1 -count=1 -v ./cmd -run '^TestSoftwareReleaseTableMigratesThroughStartupGate$'

# Schema-313/314 organization migration fixtures drop and recreate every table,
# so they get their own disposable database and run sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_organization'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_organization; GRANT ALL PRIVILEGES ON deskforge_organization.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_organization sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_organization?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./cmd -run '^TestOrganization(Migration(FreshInstall|Upgrade312To313|FailureRollsBackDataAndMarker)|IdentityV314(Upgrade|RetryAndMarkerGate|StartupFlagOn|StaleKeysAndDowngrade))$'

# Identity-key and historical-email backfill fixtures drop and recreate the
# users table, so they get their own disposable database and run sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_backfill'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_backfill; GRANT ALL PRIVILEGES ON deskforge_backfill.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_backfill sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_backfill?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service -run '^Test(EnsureIdentityKeysCrossPageSwapAcrossEngines|EnsureIdentityKeysCrossPageCollisionsAcrossEngines|EnsureIdentityKeysEmailEligibilityAcrossEngines|BackfillHistoricalEmailLinkEligibleAcrossEngines)$'

# P2 mutation-guard/quota race fixtures drop and recreate every table they use,
# so they get their own disposable database and run sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_guards'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_guards; GRANT ALL PRIVILEGES ON deskforge_guards.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_guards sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_guards?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service -run '^(TestP2.*|TestOrgUserConcurrencyAcrossEngines|TestOrgUserProvisioningConcurrencyAcrossEngines)$'

# P3 identity/OAuth/LDAP/login fixtures drop and recreate every table they use,
# so they get their own disposable database and run sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_identity'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_identity; GRANT ALL PRIVILEGES ON deskforge_identity.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_identity sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_identity?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service -run '^TestP3'
go test -p 1 -count=1 -v ./http/router -run '^TestP3'

# OAuth provider visibility fixtures drop and recreate the oauths table, so
# they get their own disposable database and run sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_oauth'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_oauth; GRANT ALL PRIVILEGES ON deskforge_oauth.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_oauth sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_oauth?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service -run '^TestGetOauthProvidersFiltersLegacyRowsAcrossEngines$'

# P6a peer organization/HBBS fixtures drop and recreate every table they use,
# so they get their own disposable database and run sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_peers'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_peers; GRANT ALL PRIVILEGES ON deskforge_peers.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_peers sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_peers?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service -run '^(TestP6PeerOrganizationAcrossEngines|TestP6PeerConcurrencyAcrossEngines)$'

# P6b device API organization/concurrency fixtures drop and recreate every
# table they use, so they get their own disposable database and run sequentially.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_device'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_device; GRANT ALL PRIVILEGES ON deskforge_device.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_device sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_device?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
go test -p 1 -count=1 -v ./service -run '^(TestP6bDeviceOrganizationAcrossEngines|TestP6bDeviceConcurrencyAcrossEngines)$'

# Stage 5/6 organization portal, role-invariant, promotion-email and
# access-lock fixtures drop and recreate every table they use, so they get
# their own disposable database and run sequentially. The cross-engine subtests
# must not silently skip while the script provisioned both external engines.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_stage6'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_stage6; GRANT ALL PRIVILEGES ON deskforge_stage6.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_stage6 sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_stage6?charset=utf8mb4&parseTime=True&loc=UTC&tls=false"
run_stage6_cross_engine() {
  local output status=0
  output=$(go test -p 1 -count=1 -v ./service -run '^(TestStage5OrgPortalReadsAcrossEngines|TestStage6.*AcrossEngines|TestOrganizationRole.*AcrossEngines|TestAccessCreators.*AcrossEngines)$' 2>&1) || status=$?
  printf '%s\n' "$output"
  if ((status != 0)); then
    return "$status"
  fi
  if grep -q -- '--- SKIP' <<<"$output"; then
    echo "Stage 6 cross-engine tests skipped although their disposable databases are provisioned" >&2
    return 1
  fi
}
run_stage6_cross_engine

# The UTC timestamp matrix drops and recreates every table it uses, so it gets
# its own disposable database.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_utc'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_utc; GRANT ALL PRIVILEGES ON deskforge_utc.* TO 'fixture'@'%';"
# The DSNs carry the session pinning the API builds: PostgreSQL scans and
# writes timestamps in UTC, MySQL pins the session zone and the driver
# location to UTC.
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_utc sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_utc?charset=utf8mb4&parseTime=True&loc=UTC&tls=false&time_zone=%27%2B00%3A00%27"
run_utc_matrix() {
  # An optional argument pins the time zone of the test process itself; the
  # database servers keep their own defaults. Without it the matrix inherits
  # the time zone of the script.
  local zone="${1-}" output status=0
  if [[ -n "$zone" ]]; then
    output=$(TZ="$zone" DESKFORGE_TEST_HOST_TIME_ZONE="$zone" go test -p 1 -count=1 -v ./http/controller/admin -run '^TestUTCTimestampMatrix' 2>&1) || status=$?
  else
    output=$(go test -p 1 -count=1 -v ./http/controller/admin -run '^TestUTCTimestampMatrix' 2>&1) || status=$?
  fi
  printf '%s\n' "$output"
  if ((status != 0)); then
    return "$status"
  fi
  # The disposable databases are provisioned here, so a skipped suite is a
  # broken phase, not a missing engine.
  if grep -q -- '--- SKIP' <<<"$output"; then
    echo "UTC timestamp matrix skipped although its disposable databases are provisioned" >&2
    return 1
  fi
}
run_utc_matrix

# The database servers now default to a non-UTC time zone: the session-level
# pinning has to win over the server default on every engine.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c "ALTER DATABASE deskforge_utc SET timezone TO 'Europe/Berlin'"
docker exec "$my" mysql -u root -pfixture -e "SET GLOBAL time_zone = '+05:00'"
if [[ "$(docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge_utc -tAc 'SHOW timezone')" != "Europe/Berlin" ]]; then
  echo "PostgreSQL database default time zone was not applied" >&2
  exit 1
fi
if [[ "$(docker exec "$my" mysql -u root -pfixture -N -e 'SELECT @@global.time_zone')" != "+05:00" ]]; then
  echo "MySQL global time zone was not applied" >&2
  exit 1
fi
run_utc_matrix

# The test process itself now runs in a non-UTC time zone: the host time zone
# selects the API's log output and nothing else, so the stored instants must
# not depend on it. The zone applies to the test process only; the database
# servers keep the non-UTC defaults of the phase above.
run_utc_matrix "Europe/Berlin"

# The legacy timestamp procedure test drops and recreates the example table it
# uses, so it gets its own disposable database. It runs after the server
# defaults were changed: the session pinning has to win over the server
# default for the documented procedure as well.
docker exec -e PGPASSWORD=fixture "$pg" psql -h 127.0.0.1 -U postgres -d deskforge -v ON_ERROR_STOP=1 -c 'CREATE DATABASE deskforge_legacy'
docker exec "$my" mysql -u root -pfixture -e "CREATE DATABASE deskforge_legacy; GRANT ALL PRIVILEGES ON deskforge_legacy.* TO 'fixture'@'%';"
export DESKFORGE_TEST_POSTGRES_DSN="host=127.0.0.1 port=$pg_port user=postgres password=fixture dbname=deskforge_legacy sslmode=disable TimeZone=UTC"
export DESKFORGE_TEST_MYSQL_DSN="fixture:fixture@tcp(127.0.0.1:$my_port)/deskforge_legacy?charset=utf8mb4&parseTime=True&loc=UTC&tls=false&time_zone=%27%2B00%3A00%27"
run_legacy_procedure() {
  local output status=0
  output=$(go test -p 1 -count=1 -v ./lib/orm -run '^TestLegacyTimestamp' 2>&1) || status=$?
  printf '%s\n' "$output"
  if ((status != 0)); then
    return "$status"
  fi
  # The disposable databases are provisioned here, so a skipped suite is a
  # broken phase, not a missing engine.
  if grep -q -- '--- SKIP' <<<"$output"; then
    echo "Legacy timestamp procedure skipped although its disposable databases are provisioned" >&2
    return 1
  fi
}
run_legacy_procedure
