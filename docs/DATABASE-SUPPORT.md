# Database support

Supported datastores of the Go API (`api/`, GORM) and how they were verified.
The Rust ID/relay server keeps its own SQLite database (`db_v2.sqlite3`, sqlx,
`server/src/peer.rs`) and is not part of this matrix.

Verification date: 2026-12-15 · branch `chore/arch-optimization` (HEAD `1592400`; verified at `42facae`)
Environment: Linux amd64, Go 1.27.5 (`GOTOOLCHAIN=go1.27.5`), Docker 29.10.1.
Drivers: `api/go.mod` at `42facae`. The runtime matrix below was exercised at
`d51ae2c` with the previous driver set; PG/MySQL migration + login smoke was
re-verified by final review with these drivers.

## Matrix

| Engine | Driver (`api/go.mod`) | Selected by | Version verified | Startup migration | Auth/CRUD smoke | Automated `go test ./...` |
| --- | --- | --- | --- | --- | --- | --- |
| SQLite (default) | `gorm.io/driver/sqlite` v1.6.0 (`mattn/go-sqlite3` v1.14.55, CGO) | `gorm.type: sqlite` (default) | embedded SQLite from `mattn/go-sqlite3` v1.14.23 (runtime matrix) | OK, schema version 287 | OK (login + writes) | OK (general suite; targeted upgrade included) |
| PostgreSQL | `gorm.io/driver/postgres` v1.6.3 | `gorm.type: postgresql` | PostgreSQL 16.16 (`postgres:16-alpine`) | OK, schema version 287 | OK (login + writes) | Targeted schema-293 upgrade in CI; general suite uses SQLite |
| MySQL | `gorm.io/driver/mysql` v1.6.0 | `gorm.type: mysql` | MySQL 8.4.13 (`mysql:8`) | OK, schema version 287 | OK (login + writes) | Targeted schema-293 upgrade in CI; general suite uses SQLite |

All three GORM backends are supported and were exercised at runtime.

## Migration mechanism

- There is no `api/migrations/` directory. The schema is defined by the GORM
  models in `api/model/` and applied with `db.AutoMigrate(...)` from
  `Migrate()` in [`api/cmd/apimain.go`](../api/cmd/apimain.go)
  (`DatabaseVersion` is the authoritative current schema version).
- Migration runs at startup in `DatabaseAutoUpdate()`:
  - if the `versions` table is missing, `Migrate(DatabaseVersion)` creates the full schema
    and seeds the default groups and the `admin` account (a random admin
    password is printed once to the log);
  - otherwise the last recorded version is compared and `Migrate` runs only
    when it is lower. `AutoMigrate` is idempotent, so re-runs add missing
    tables/columns.
- `Migrate` also runs data preflights before `AutoMigrate` (custom-preset
  duplicate names, custom-build branding fields, OAuth identity duplicates,
  the schema-312 duplicate address-book collection rules, user tokens and share
  tokens, and the address-book peer dedupe that collapses duplicates before the
  308 unique index). The schema-312 pre-AutoMigrate work also adds/backfills the
  `server_cmd_states.identity_key` column, deduplicates its rows and removes
  legacy non-unique indexes so `AutoMigrate` can create the unique indexes.
  Explicit schema changes run after `AutoMigrate`, then the version is recorded.
  Schema 294 adds the explicit share credential format with a legacy hash default.
  Schema 293 widens protocol credential columns before the separate startup
  data migration; schema 292 drops the retired Builder configuration column if present; see
  [API secrets and schema](../api/README.md#secrets-and-schema).
- Schema 312 enforces the existing uniqueness invariants in the database.
  `AddressBookCollectionRule` is unique on `(type, collection_id, to_id)` via
  `idx_ab_rules_type_coll_to`; `UserToken.Token` and
  `ShareRecord.ShareToken` use unique indexes with their existing names. On an
  upgrade, duplicate rules, access tokens or share tokens fail closed during
  preflight with an error naming the duplicate count, before any DDL: existing
  rows and schema are preserved and the version is not recorded. After the
  preflight passes, the legacy non-unique indexes are dropped only when they
  are still non-unique and `AutoMigrate` recreates them as unique; retries are
  idempotent. `ServerCmdState` gains a nullable `identity_key` (SHA-256 hex of
  the canonical row identity with a unique index). Existing
  `server_cmd_states` rows are backfilled in Go with exact-case classification
  and exact duplicates are removed deterministically keeping the highest id
  (the last replay value for replace rows); the removed count is logged in a
  single DML transaction before `AutoMigrate` creates the unique index. Fresh
  installs get the column and unique index from `AutoMigrate`. Schema-312
  preflight, clean-upgrade, fresh-install and idempotent-retry cases are
  covered on SQLite; MySQL/PostgreSQL subtests are DSN-gated
  (`DESKFORGE_TEST_MYSQL_DSN` / `DESKFORGE_TEST_POSTGRES_DSN`).
- Schema 311 adds indexes only, with no data transform. Model-tagged indexes are
  created by `AutoMigrate`; indexes on embedded `created_at` columns are added
  by an idempotent version-gated helper after it. Fresh and 310-to-311
  migrations are covered on SQLite; MySQL/PostgreSQL index-migration subtests
  are DSN-gated (`DESKFORGE_TEST_MYSQL_DSN` / `DESKFORGE_TEST_POSTGRES_DSN`).
- MySQL only: if the target database does not exist, startup recognizes the
  missing-database error, opens a temporary connection without a database
  using the same TLS and timeout settings, runs
  `CREATE DATABASE IF NOT EXISTS` with a backtick-quoted identifier, closes
  that connection, and retries the main pool. The configured MySQL user needs
  `CREATE` privilege for this path; insufficient privilege or other creation
  failure stops startup with a clear error. Pre-create the database to avoid
  requiring that privilege.
- PostgreSQL does not create its database or role; they must exist before the
  first start.

## Configuration keys

```yaml
gorm:
  type: sqlite                 # sqlite | mysql | postgresql; unknown values abort startup
  max-idle-conns: 10           # >= 0; database/sql caps effective idle at max-open
  max-open-conns: 100          # >= 1
  conn-max-lifetime: 30m       # 0 disables connection recycling
  conn-max-idle-time: 10m      # 0 disables idle connection eviction
  connect-timeout: 10s         # >= 1s for every engine; MySQL/PostgreSQL dial timeout; no query timeout
mysql:
  username: ""
  password: ""
  addr: ""
  dbname: ""
  tls: "false"                 # true / false / skip-verify / preferred
postgresql:
  host: "127.0.0.1"
  port: "5432"
  user: ""
  password: ""
  dbname: "postgres"
  sslmode: "disable"
  time-zone: "UTC"             # IANA time zone; default UTC
```

Environment overrides use the `RUSTDESK_API_` prefix and are bound explicitly
for every database key, including older config files that omit the key or its
section: `RUSTDESK_API_GORM_TYPE`, `RUSTDESK_API_GORM_MAX_IDLE_CONNS`,
`RUSTDESK_API_GORM_MAX_OPEN_CONNS`, `RUSTDESK_API_GORM_CONN_MAX_LIFETIME`,
`RUSTDESK_API_GORM_CONN_MAX_IDLE_TIME`,
`RUSTDESK_API_GORM_CONNECT_TIMEOUT`, `RUSTDESK_API_MYSQL_*` (including
`RUSTDESK_API_MYSQL_TLS`) and `RUSTDESK_API_POSTGRESQL_*` (including
`RUSTDESK_API_POSTGRESQL_TIME_ZONE`). See
[`.env.example`](../.env.example) and
[`api/README.md`](../api/README.md). Invalid pool bounds (negative
`max-idle-conns` or lifetimes, `max-open-conns` below 1), unknown `gorm.type`
values and `connect-timeout` below 1s abort startup. `max-idle-conns` may exceed
`max-open-conns`; `database/sql` caps effective idle connections at
`max-open-conns`. `connect-timeout` is validated for every engine even though
only MySQL/PostgreSQL dialing uses it; no value silently falls back to SQLite.

For MySQL, the DSN is constructed through the driver's `mysql.Config`
(`FormatDSN`) with URL-escaped database name and parameters, producing
`<user>:<password>@tcp(<host>:<port>)/<db>` plus `charset=utf8mb4`,
`parseTime=true`, `timeout=<connect-timeout>`, `tls=<tls>` and the escaped
session parameter `time_zone='+00:00'`. The driver's `Loc` is `time.UTC`; the
driver omits `loc` from the formatted DSN for UTC (its default), so no
`loc=Local` is emitted
([`api/cmd/dbinit/database.go`](../api/cmd/dbinit/database.go)); `username` is
the plain MySQL user, not part of a DSN. MySQL `TIMESTAMP` conversions therefore
use UTC regardless of the server's default session time zone. Only the dial
timeout is configured; read and write timeouts remain unset so large migrations
and queries are not cut off.

For PostgreSQL, the DSN is built as libpq keyword/value pairs with
single-quoted, escaped values (quotes, backslashes and `=` are escaped).
Optional empty fields such as an empty password are represented safely.
`postgresql.time-zone` defaults to `UTC`, and an empty value also selects `UTC`
in `BuildPostgresDSN`; an explicit IANA zone is still honored. The zone is
emitted first as a bare `TimeZone=<zone>` keyword because the GORM PostgreSQL
driver scans the DSN for that form to configure timestamp scan locations and the
session time zone; unsupported characters in the zone are rejected at startup.
`connect-timeout` is rounded up to whole seconds in `connect_timeout`.

The backup and restore clients treat `mysql.tls: "true"` as full certificate
verification against the system CA bundle: a server with a private CA needs
that CA installed in the system trust store, or `skip-verify` must be chosen
deliberately (encryption without verification). The export fails closed when no
CA bundle exists instead of silently accepting any certificate.

### Time zones

Timestamp storage and query conventions are UTC on SQLite, MySQL and
PostgreSQL. This is an API database-storage convention only; it has no client
protocol impact.

- The shared GORM pool config sets `NowFunc` to `time.Now().UTC()`, so generated
  `created_at`/`updated_at` values are UTC on every engine.
- `custom_types.AutoTime` normalizes values to UTC when writing and serializing.
  API responses serialize model timestamps as strict RFC3339 UTC strings ending
  in `Z` (for example `2026-12-23T10:15:30Z`); Unix-second fields remain numbers.
- History ranges (`created_from`/`created_to`), dashboard windows and the
  maintenance default clock use UTC boundaries.
- MySQL uses `Loc = time.UTC` and the session `time_zone='+00:00'` described
  above; PostgreSQL defaults its session `TimeZone` to `UTC` as described above.
  An explicit non-UTC `postgresql.time-zone` is still honored.

Legacy data: PostgreSQL `timestamp` columns store wall-clock components without
a zone. The default container image runs with `TZ=UTC`, so rows written by
default installations already stored UTC wall-clock values and read the same
after the switch to UTC defaults. Only installations that ran the API under a
non-UTC OS timezone (or MySQL rows written with a mismatched old session/local
time zone) may need manual normalization; automatic conversion is not applied
because the prior effective zone is not recorded. Back up first and verify or
migrate stored timestamps before switching.

## How it was verified

`apimain` was built from the working tree with
`GOTOOLCHAIN=go1.27.5 go build -o /tmp/opencode/dbmatrix/apimain cmd/apimain.go`
and run from a temporary directory with a copy of `api/conf/config.yaml` whose
`gorm`, `mysql`/`postgresql`, `gin.api-addr`, `logger.path`, `jwt.key`,
`rustdesk.key-file` and `admin.hello*` values were pointed at the test
environment. No repository config file was changed.

Containers:

```bash
docker run -d --rm --name df-pg -e POSTGRES_PASSWORD=test -e POSTGRES_DB=deskforge -p 55432:5432 postgres:16-alpine
docker run -d --rm --name df-mysql -e MYSQL_ROOT_PASSWORD=test -e MYSQL_DATABASE=deskforge -p 53306:3306 mysql:8
```

For each engine the API was started, allowed to migrate, then checked by table
count, recorded schema version, `POST /api/admin/login` with the `admin`
account, and row counts after login:

| Engine | Startup log | Tables | `versions` | Login response | Rows after login |
| --- | --- | --- | --- | --- | --- |
| PostgreSQL | `Migrating....287` | 23 | 287 | `code: 0`, JWT returned | `users=1, login_logs=1, user_tokens=1` |
| MySQL | `Migrating....287` | 23 | 287 | `code: 0`, JWT returned | `users=1, login_logs=1, user_tokens=1` |
| SQLite | `Migrating....287` | 24 (23 + `sqlite_sequence`) | 287 | `code: 0`, JWT returned | `users=1, login_logs=1, user_tokens=1` |

The login endpoint reads the user row and writes a login log and a session
token, so it proves read and write access on each engine.

### SQLite specifics

- Default DSN is fixed in `api/lib/orm/sqlite.go`:
  `./data/rustdeskapi.db?_txlock=immediate&_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL`
  (relative to the process working directory). It is not configurable through
  `config.yaml`.
- `_txlock=immediate` serializes writers at `BEGIN`; `_busy_timeout=5000`
  waits for the write lock instead of failing with `SQLITE_BUSY`.
- `_journal_mode=WAL` enables write-ahead logging: readers do not block the
  writer and the writer does not block readers, while writers remain
  serialized. WAL stores `rustdeskapi.db-wal` and `rustdeskapi.db-shm` next to
  the database file.
- `_synchronous=FULL` is the accepted default durability setting. It is a
  durability increase over the previous default, not preservation of prior
  behavior: `mattn/go-sqlite3` defaults every connection to
  `synchronous=NORMAL` and keeps `NORMAL` for WAL unless `_synchronous` is set
  explicitly, so earlier DSNs ran `NORMAL`. `FULL` adds a per-commit fsync cost
  in exchange for full commit durability. Stop the API before copying the
  database files, or use a SQLite-aware online backup that includes the WAL
  contents; see [Updates and backups](DEPLOYMENT.md#updates-and-backups).
- The API creates the parent `data/` directory (mode `0750` when absent)
  before opening the default database. If directory creation or opening fails,
  startup returns a contextual error instead of continuing with a nil database
  handle and panicking later.

### Automated tests

```bash
cd api
GOTOOLCHAIN=go1.27.5 GOWORK=off go test ./... -count=1
# 18 packages ok, 0 failed
```

Most Go tests use isolated SQLite databases. The protocol credential upgrade
test additionally supports disposable MySQL and PostgreSQL databases; from the
repository root run:

```bash
bash tests/protocol-credential-upgrade.sh
```

This runs in the Go CI job and exercises the affected schema-292 tables,
the current schema and startup data migration, rollback, key rejection, exact
credential round-trip, share expiry, restart and the schema-310 software-release,
schema-311 hot-path index and schema-312 uniqueness migration suites. It does
not replace the full runtime matrix or general CRUD tests on external engines.

## Untested cells / limitations

- The runtime matrix above records schema 287, not validation of subsequent
  migrations. Live MySQL/PostgreSQL upgrades past schema 287 remain unverified;
  schema 292's Builder column drop has SQLite regression tests. Schema 293's
  targeted upgrade test is configured for SQLite, MySQL and PostgreSQL;
  consult CI results for the tested revision.
- MySQL missing-database auto-creation flow (unit tests cover identifier
  quoting, DSN construction, error classification and create/retry flow; the
  live matrix above used a pre-created database).
- PostgreSQL database/role provisioning (manual by design; not automated).
- General automated tests on MySQL/PostgreSQL beyond the targeted credential upgrade.
- Other server versions (only PostgreSQL 16.16 and MySQL 8.4.13 were used),
  other architectures/OSes, runtime TLS (`sslmode=require/verify-*`,
  `mysql.tls=true`; DSN construction is unit-tested), replication, failover,
  backups/restores, concurrency and load/performance.
- SQLite with multiple API processes or a network filesystem.
- The Rust hbbs SQLite database (`db_v2.sqlite3`) was not exercised here.

## Recommendation

- **SQLite** stays the default for simple, single-node installs: zero external
  service, shortest setup, fully covered by the automated suite.
- **PostgreSQL** is the best-supported non-default choice for larger
  deployments. Basic operation is verified; scale/performance was not
  benchmarked, so "for scale" rests on PostgreSQL's operational model, not on
  measurements from this task.
- **MySQL** works and is verified at the same level, but general automated CRUD
  coverage and scale evidence remain limited; keep it as a supported secondary option
  (undecided for the primary recommendation).
