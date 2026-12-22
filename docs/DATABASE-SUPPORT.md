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
  and the address-book peer dedupe that collapses duplicates before the 308
  unique index),
  applies explicit schema changes after `AutoMigrate`, then records the version.
  Schema 294 adds the explicit share credential format with a legacy hash default.
  Schema 293 widens protocol credential columns before the separate startup
  data migration; schema 292 drops the retired Builder configuration column if present; see
  [API secrets and schema](../api/README.md#secrets-and-schema).
- MySQL only: if the target database does not exist, `DatabaseAutoUpdate`
  opens a DSN without a database on a separate connection and runs
  `CREATE DATABASE IF NOT EXISTS`; the subsequent migration still runs on the
  original pool. Pre-create the database, or restart the API after it is
  created, so the original pool does not keep a connection made before the
  database existed. **This branch was not exercised** (the test database was
  pre-created by the container).
- PostgreSQL does not create its database or role; they must exist before the
  first start.

## Configuration keys

```yaml
gorm:
  type: sqlite        # sqlite | mysql | postgresql
mysql:
  username: ""
  password: ""
  addr: ""
  dbname: ""
  tls: "false"
postgresql:
  host: "127.0.0.1"
  port: "5432"
  user: ""
  password: ""
  dbname: "postgres"
  sslmode: "disable"
  time-zone: "Asia/Shanghai"
```

Environment overrides use the `RUSTDESK_API_` prefix (for example
`RUSTDESK_API_GORM_TYPE`), as documented in
[`api/README.md`](../api/README.md).

For MySQL, the API assembles the DSN from these fields as
`<user>:<password>@(<host>:<port>)/<db>?charset=utf8mb4&parseTime=True&loc=Local&tls=<tls>`
([`api/cmd/apimain.go`](../api/cmd/apimain.go)); `username` is the plain MySQL
user, not part of a DSN.

The backup and restore clients treat `mysql.tls: "true"` as full certificate
verification against the system CA bundle: a server with a private CA needs
that CA installed in the system trust store, or `skip-verify` must be chosen
deliberately (encryption without verification). The export fails closed when no
CA bundle exists instead of silently accepting any certificate.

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
  `./data/rustdeskapi.db?_txlock=immediate&_busy_timeout=5000` (relative to the
  process working directory). It is not configurable through `config.yaml`.
- `_txlock=immediate` serializes writers at `BEGIN`; `_busy_timeout=5000`
  waits for the write lock instead of failing with `SQLITE_BUSY`.
- The parent `data/` directory must already exist. Starting without it fails
  with `unable to open database file` (the driver then nil-panics in the
  migrator); this was reproduced and is an install-time requirement, not a
  schema failure.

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
credential round-trip, share expiry and restart. It does not replace the full
runtime matrix or general CRUD tests on external engines.

## Untested cells / limitations

- The runtime matrix above records schema 287, not validation of subsequent
  migrations. Live MySQL/PostgreSQL upgrades past schema 287 remain unverified;
  schema 292's Builder column drop has SQLite regression tests. Schema 293's
  targeted upgrade test is configured for SQLite, MySQL and PostgreSQL;
  consult CI results for the tested revision.
- MySQL `CREATE DATABASE IF NOT EXISTS` fallback (database pre-created in the test).
- PostgreSQL database/role provisioning (manual by design; not automated).
- General automated tests on MySQL/PostgreSQL beyond the targeted credential upgrade.
- Other server versions (only PostgreSQL 16.16 and MySQL 8.4.13 were used),
  other architectures/OSes, TLS (`sslmode=require/verify-*`, `mysql.tls=true`),
  replication, failover, backups/restores, concurrency and load/performance.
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
