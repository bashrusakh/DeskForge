# Database support

Supported datastores of the Go API (`api/`, GORM) and how they were verified.
The Rust ID/relay server keeps its own SQLite database (`db_v2.sqlite3`, sqlx,
`server/src/peer.rs`) and is not part of this matrix.

Verification date: 2026-12-23 · branch `fix/680-utc-cross-engine-coverage`
(timestamp suites verified at `ac1c7780`, base `c262f724`); the runtime matrix
was verified on 2026-12-15 on branch `chore/arch-optimization` (HEAD `1592400`;
verified at `42facae`).
Environment: Linux amd64, Go 1.27.5 (`GOTOOLCHAIN=go1.27.5`), Docker 29.10.1.
Drivers: `api/go.mod` at `42facae`. The runtime matrix below was exercised at
`d51ae2c` with the previous driver set; PG/MySQL migration + login smoke was
re-verified by final review with these drivers.

## Matrix

The table below records the 2026-12-15 manual runtime verification at schema
287. Later automated engine coverage is described under
[Current CI coverage](#current-ci-coverage).

| Engine | Driver (`api/go.mod`) | Selected by | Version verified | Startup migration | Auth/CRUD smoke | Automated `go test ./...` |
| --- | --- | --- | --- | --- | --- | --- |
| SQLite (default) | `gorm.io/driver/sqlite` v1.6.0 (`mattn/go-sqlite3` v1.14.55, CGO) | `gorm.type: sqlite` (default) | embedded SQLite from `mattn/go-sqlite3` v1.14.23 (runtime matrix) | OK, schema version 287 | OK (login + writes) | OK (general suite; targeted upgrade included) |
| PostgreSQL | `gorm.io/driver/postgres` v1.6.3 | `gorm.type: postgresql` | PostgreSQL 16.16 (`postgres:16-alpine`) | OK, schema version 287 | OK (login + writes) | Targeted schema-293 upgrade in CI; general suite uses SQLite |
| MySQL | `gorm.io/driver/mysql` v1.6.0 | `gorm.type: mysql` | MySQL 8.4.13 (`mysql:8`) | OK, schema version 287 | OK (login + writes) | Targeted schema-293 upgrade in CI; general suite uses SQLite |

All three GORM backends are supported and were exercised at runtime.

## Current CI coverage

As of schema version 314 (2026-12-30), the Go CI job runs
[`tests/protocol-credential-upgrade.sh`](../tests/protocol-credential-upgrade.sh)
against disposable MySQL 8.4 (`mysql:8.4`) and PostgreSQL 16
(`postgres:16-alpine`) containers. It covers:

- protocol credential upgrade from frozen schema-292 fixtures to the current
  schema (upgrade, rollback, key rejection, exact credential round-trip, share
  expiry and restart);
- the schema-310 software-release, schema-311 hot-path index, schema-312
  uniqueness, schema-313 organization and schema-314 organization data/identity
  migration suites (including fresh install, frozen 313 to 314 upgrade, retry
  rollback, flag-on startup attribution/validation and stale-key repair);
- the UTC timestamp matrix across SQLite, MySQL and PostgreSQL and the legacy
  timestamp procedure on MySQL and PostgreSQL (see
  [Automated tests](#automated-tests));
- account MFA login routes (`TestAccountMFALoginRoutes` on both engines);
- OAuth provider login-option filtering of legacy reserved and invalid rows
  (`TestGetOauthProvidersFiltersLegacyRowsAcrossEngines` on both engines);
- organization role invariants, promotion eligible-email uniqueness and
  access-creator organization locks across SQLite, MySQL and PostgreSQL
  (`TestOrganizationRole*AcrossEngines`, `TestAccessCreators*AcrossEngines`);
- address-book peer identity dedupe and upsert
  (`TestAddressBookAddPeerKeepsOneRowPerIdentity`,
  `TestDatabaseAutoUpdateCollapsesDuplicateAddressBookPeers`);
- account-role migration from `users.is_admin`
  (`TestUserRoleMigrationReplacesIsAdmin`);
- external database logical dump/restore with the real client binaries
  (`TestMySQLDumpRestoreIntegration`,
  `TestPostgresDumpRestoreIntegration`).

SQLite runs the general Go suite, and the protocol credential upgrade test also
includes a SQLite subtest. This targeted CI coverage does not replace the full
runtime matrix or general CRUD tests on external engines.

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
- Schema 314 adds the organization data-plane schema and canonical identity
  keys. DDL runs outside the transaction (MySQL implicitly commits DDL):
  `peers.organization_id` with `idx_peers_org_match` and `idx_peers_org_id`;
  `users.username_key`/`email_key` (nullable varchar 72) with unique
  `idx_users_username_key`, non-unique `idx_users_org_email_key` and
  `idx_users_org_role_status`, plus `users.email_link_eligible`; composite org
  indexes on `groups`, `device_groups` and `device_api_tokens`; and
  `mutation_guards` seeded with `global`. `EnsureIdentityKeys` runs on every
  startup outside the version gate: canonical keys are `v1:` + SHA-256 of the
  trimmed, NFC-normalized, case-folded value; username collisions leave every
  row of the collision group NULL; stale keys are repaired two-phase; email keys
  apply only to eligible non-empty emails (duplicate emails in an org keep the
  same key). An `organization_data_backfill_v314` marker-gated transaction in
  the same transaction as the markers and version attributes only org-0 rows
  (peers by ordered owner/group rules with conflict check before group
  fallback; legacy groups/device_groups; self-service users whose group is 0 or
  default; login logs by user; client audit by unique peer GUID; device tokens
  to default org; deployments to default org except a deployment id matching a
  peer in another org; historical non-empty emails eligible), leaving
  `server_audits` and personal tables unchanged. Failures roll back data,
  markers and version; retries are idempotent and the marker skips on rerun.
  Fresh installs create the default organization, its default/share groups, the
  global admin (`organization_id = 0, org_role = ''`, key computed) and the
  guard row. Flag-off startup repairs keys best-effort and keeps legacy org-0
  writes; flag-on startup repeats the org-0 attribution for rows created after
  314 (never peers), clears non-canonical organization membership from
  global-staff rows (preserving `group_id`), logs conflicting deployments and
  the normalized count, and fails closed on unresolved self-service org-0
  accounts, missing username keys or a missing guard row (email duplicates do
  not fail startup). Downgrade is additive:
  older binaries write NULL keys, `email_link_eligible = false` and peer org 0;
  re-upgrade repairs username keys, keeps historical eligibility and does not
  auto-derive peer org from owner/group. Flag-on downgrade is unsafe; use
  flag-off or restore a backup.
- Schema 313 adds the `organizations` root table and additive `organization_id`
  columns/indexes on `groups`, `device_groups`, `users` (plus `org_role`),
  `login_logs`, `audit_conns`, `audit_files`, `server_audits`,
  `device_api_tokens` and `device_deployments`. Schema 313 derived a peer's
  organization from its verified owner or device group; schema 314 adds
  `peers.organization_id` and its ordered attribution rules. DDL runs
  outside the transaction (MySQL implicitly commits DDL); a
  `organization_backfill_v313` marker-gated backfill runs in one transaction
  with the marker and version rows. It inserts the default organization without
  an explicit id, attributes legacy groups/device_groups, self-service users
  (`org_role = 'org_member'`), login logs by user, and client audit rows whose
  `registration_guid` unambiguously maps to one matched peer with one verified
  organization; global staff stay `organization_id = 0, org_role = ''` and
  `server_audits` stays at 0. Any failure inside the gate rolls back the data
  and marker. Fresh installs create the default organization, its
  default/share groups, the global admin (`organization_id = 0`,
  `org_role = ''`) and (from schema 314) the guard row; `DefaultGroupIdFor`
  never falls back to org 1. The 313 marker means the 313 backfill does not
  retroactively re-attribute rows created after it; the schema-314 backfill and
  flag-on startup attribution are separate documented exceptions. Downgrade is
  additive; an older binary ignores the new schema, and rows it creates stay
  `organization_id = 0` on re-upgrade because the marker exists (subject to the
  schema-314 rules), until a global admin assigns them explicitly (or a backup
  is restored).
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
  time-zone: "UTC"             # only UTC is accepted; default UTC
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
in `BuildPostgresDSN`; every other value is rejected at startup **on a
PostgreSQL deployment**, with an error naming the key and the required value,
because a non-UTC zone re-anchors the stored UTC wall clock into another
instant on every read. The zone is emitted first as a bare `TimeZone=<zone>`
keyword because the GORM PostgreSQL driver scans the DSN for that form to
configure timestamp scan locations and the session time zone; unsupported
characters in the zone are rejected at startup on a PostgreSQL deployment as
well. `connect-timeout` is rounded up to whole seconds in `connect_timeout`.

The `postgresql.time-zone` check lives where the PostgreSQL DSN is built
(`BuildPostgresDSN`), which only a PostgreSQL deployment
(`gorm.type: postgresql`) reaches. The value is read into the configuration on
every deployment, but a MySQL or SQLite deployment never uses it: a stale
non-UTC value there does not affect startup and is not an error.

The backup and restore clients treat `mysql.tls: "true"` as full certificate
verification against the system CA bundle: a server with a private CA needs
that CA installed in the system trust store, or `skip-verify` must be chosen
deliberately (encryption without verification). The export fails closed when no
CA bundle exists instead of silently accepting any certificate.

### Time zones

Timestamp storage and query conventions are UTC on SQLite, MySQL and
PostgreSQL. This is an API database-storage convention only; it has no client
protocol impact.

**The backend's UTC storage is the single source of truth for stored time.**
Neither the container's `TZ` nor the Admin UI's display-time preference changes
what is stored:

- The container image sets `TZ=UTC` (`docker/Dockerfile`). `TZ` selects the
  **log output** of the API — the offset in every log line — and nothing else.
- `postgresql.time-zone` must be `UTC` on a PostgreSQL deployment (see
  [Configuration keys](#configuration-keys)); any other value is rejected at
  startup there. A MySQL or SQLite deployment never reads the key, so a stale
  value does not affect its startup.
- The Admin UI's display-time preference is **presentation only**: it renders
  the instants the API returns in the browser's or the chosen time zone.

The storage rules themselves:

- The shared GORM pool config sets `NowFunc` to `time.Now().UTC()`, so generated
  `created_at`/`updated_at` values are UTC on every engine.
- `custom_types.AutoTime` normalizes values to UTC when writing and serializing.
  API responses serialize model timestamps as strict RFC3339 UTC strings ending
  in `Z` (for example `2026-12-23T10:15:30Z`); Unix-second fields remain numbers.
- History ranges (`created_from`/`created_to`), dashboard windows and the
  maintenance default clock use UTC boundaries.
- MySQL uses `Loc = time.UTC` and the session `time_zone='+00:00'` described
  above; PostgreSQL pins its session `TimeZone` and its timestamp scan location
  to `UTC` as described above. A non-UTC `postgresql.time-zone` is rejected at
  startup on a PostgreSQL deployment instead of being honored; the other
  engines never read the key.

#### Legacy timestamps written before the UTC standardization

Commit `6b18086c` (PR #686) standardized the API's timestamp handling on UTC.
Before it, `custom_types.AutoTime` wrote the host's local wall clock and
GORM's `NowFunc` was local, so an API running under a non-UTC OS time zone
stored that wall clock instead of the UTC instant:

| Engine | Column | What a pre-standardization row holds |
| --- | --- | --- |
| PostgreSQL | `timestamp` (no zone) | the host's local wall clock, verbatim |
| MySQL | `TIMESTAMP` | an instant shifted by (host offset − server session offset) |
| SQLite | `timestamp` | the local wall clock **with its offset**, so the instant was already correct |

Automatic conversion is **not** applied: the zone that was in effect when a
row was written is not recorded anywhere, so a shifted value cannot be told
apart from a correct one. Normalizing is an operator decision, made by hand,
after a backup.

The procedure below is per database. Repeat it for every table that stores
`created_at`/`updated_at` columns.

**1. Is this installation affected?**

The default installation is **not** affected: the shipped container image sets
`TZ=UTC` (`docker/Dockerfile`), so the API already stored UTC wall clocks and
the standardization changed nothing for those rows.

An installation **is** affected when the API ran under a non-UTC OS time zone
(for example a bare-metal deployment, or a container started with
`TZ=Europe/Berlin`). For MySQL the shift is the host's offset **minus the
MySQL server's session offset** at write time; a MySQL server whose session
zone was UTC — the usual default — stores the shift equal to the host's
offset. When the two offsets were equal, the stored instants were correct and
nothing needs to change.

**2. Check the stored rows (non-destructive)**

Read the host's UTC offset from an API log line: the API logs
`[2006-01-02 15:04:05.000000 -07:00]`, and the suffix is the host's offset at
that moment. Note the IANA zone name of the host as well (`timedatectl`, or
`date +%Z`): step 4 needs the zone, not a fixed offset, because the offset
changes across a daylight-saving transition.

PostgreSQL — in `psql`, connected to the API database:

```sql
SELECT id,
       created_at AS stored_wall_clock,
       (now() AT TIME ZONE 'UTC') AS database_utc_wall_clock,
       EXTRACT(EPOCH FROM (created_at - (now() AT TIME ZONE 'UTC')))::bigint AS difference_seconds
FROM login_logs
ORDER BY id DESC
LIMIT 50;
```

MySQL — in `mysql`, connected to the API database:

```sql
SET time_zone = '+00:00';

SELECT id,
       created_at AS stored_wall_clock,
       UTC_TIMESTAMP() AS database_utc_wall_clock,
       TIMESTAMPDIFF(SECOND, UTC_TIMESTAMP(), created_at) AS difference_seconds
FROM login_logs
ORDER BY id DESC
LIMIT 50;
```

The `SET time_zone` pins the session to UTC exactly as the API's own
connection does; without it MySQL renders the stored instant in the server's
default zone.

Reading the result:

- `stored_wall_clock` is the value as stored. Compare it with the API log line
  for the same event; the log line shows the host's **local** wall clock and
  its offset (`2026-07-23 12:15:30.000000 +02:00`). On MySQL the shift also
  depends on the server's session zone, so read that too:
  `SELECT @@global.time_zone, @@session.time_zone;` on the MySQL server. The
  three cases below are one installation's values: a `Europe/Berlin` host in
  July, where the host's offset is `+02:00`, so the UTC instant of that event
  is `10:15:30`.
  - The stored value equals the log's local wall clock (`12:15:30`) → the row
    holds a local wall clock: **affected**, shifted by the log's offset. This is
    the PostgreSQL case, and the MySQL case when the server's session zone was
    UTC.
  - The stored value equals the log's local wall clock **minus the MySQL
    server's session offset** (`07:15:30` for a server whose session zone was
    `+05:00`) → **affected**, shifted by the host's offset minus the server's
    session offset. Convert it with that server zone as the second conversion
    zone of step 4.
  - The stored value equals the log's local wall clock **minus the log's
    offset** (`10:15:30`) → the row already holds the UTC instant: **not
    affected**.
- `difference_seconds` is the stored value minus the database's current UTC
  wall clock: about `−n` for a row written *n* seconds ago, plus the shift on
  an affected installation.

The query samples the newest rows (`LIMIT 50`), so it establishes the shift of
the rows it shows and nothing more. A history whose host zone changed over
time, or in which only some tables were written under a differently zoned host,
is not covered by the sample: the newest rows can carry no shift while older
rows do, and converting everything below the id boundary would then rewrite
correct rows with the wrong zone. Establish the shift for the rows you intend
to convert before you convert them — run the query over the whole id range of
the table (drop the `LIMIT`) and look for the row where the shift changes, or
check the tables and the eras separately — and convert only the rows the check
identified.

If no row of the range you checked carries a shift, stop here: nothing needs to
change.

**3. Back up before changing anything**

> [!IMPORTANT]
> Take the backup before the upgrade: it is the rollback path and the source of
> the id boundary used in step 4.

- The admin backup export (`RUSTDESK_API_BACKUP_ENABLED=true`, then
  `GET /api/admin/backup`) archives the API database, the configuration, the
  keys and the volumes in one file; for MySQL and PostgreSQL the archive holds
  a logical dump. See [Server backup and restore](DEPLOYMENT.md#server-backup-and-restore)
  for what the archive contains, how to download it and how to restore it.
- The same logical dumps are produced by the engine-native clients the API
  uses: `mysqldump --single-transaction --no-tablespaces --routines --triggers`
  for MySQL and `pg_dump --format=plain` for PostgreSQL. The restore path for
  both dumps is documented in [Server backup and restore](DEPLOYMENT.md#restore).
- SQLite: stop the API before copying `data/api/rustdeskapi.db` **and** its
  `-wal`/`-shm` sidecars, or use a SQLite-aware online backup that includes
  the WAL contents. A copy taken while the API runs can miss committed
  transactions. See [Updates and backups](DEPLOYMENT.md#updates-and-backups).

**4. Normalize the affected rows (optional)**

> [!WARNING]
> The conversion is never applied automatically and it rewrites stored data.
> The backup from step 3 must exist first, and the API must be stopped: a
> running API writes new rows while the conversion runs, and those rows already
> hold UTC and must not be converted.

Stop the API, then convert every table that stores `created_at`/`updated_at`.
The API schema has no other timestamp columns; the tables are the ones this
query returns:

PostgreSQL:

```sql
SELECT table_name, column_name
FROM information_schema.columns
WHERE table_schema = 'public' AND data_type = 'timestamp without time zone'
ORDER BY table_name, column_name;
```

MySQL:

```sql
SELECT table_name, column_name
FROM information_schema.columns
WHERE table_schema = DATABASE() AND data_type = 'timestamp'
ORDER BY table_name, column_name;
```

Then run the conversion for each of those tables. PostgreSQL:

```sql
UPDATE login_logs
SET created_at = (created_at AT TIME ZONE 'Europe/Berlin') AT TIME ZONE 'UTC',
    updated_at = (updated_at AT TIME ZONE 'Europe/Berlin') AT TIME ZONE 'UTC'
WHERE id <= 42;
```

MySQL:

```sql
SET time_zone = '+00:00';

UPDATE login_logs
SET created_at = CONVERT_TZ(created_at, 'Europe/Berlin', '+00:00'),
    updated_at = CONVERT_TZ(updated_at, 'Europe/Berlin', '+00:00')
WHERE id <= 42;
```

- `Europe/Berlin` is the host's IANA time zone from step 2, `login_logs` is the
  table, and `42` is the largest id the pre-upgrade API wrote in it.
- PostgreSQL: `AT TIME ZONE 'Europe/Berlin'` reads the stored wall clock as a
  Berlin wall clock and yields the instant; `AT TIME ZONE 'UTC'` renders that
  instant as the UTC wall clock. The named zone applies the offset **in effect
  on that date**, so rows written before and after a daylight-saving
  transition are both corrected.
- MySQL: `CONVERT_TZ(value, 'Europe/Berlin', '+00:00')` does the same for the
  stored instant. The second zone is the MySQL server's **old session zone** —
  `'+00:00'` when the server ran in UTC. If the server's session zone was not
  UTC, name that zone instead (for example `'+05:00'`): the correction is the
  host's offset minus the server's session offset.
- `CONVERT_TZ` with a named zone needs the server's time zone tables. Check
  that first with
  `SELECT CONVERT_TZ('2026-01-15 11:15:30', 'Europe/Berlin', '+00:00');` — a
  `NULL` result means the server does not know the zone, and the conversion
  would write `NULL` instead of the corrected instant. Load the tables (see the
  MySQL manual) or use a fixed offset, which is not daylight-saving correct.
- `WHERE id <= 42` keeps the rows written **after** the upgrade out of the
  conversion, because they already hold UTC. `42` is the largest id the
  pre-upgrade API wrote in this table; read it from the pre-upgrade backup
  (`SELECT MAX(id) FROM login_logs;` against the restored backup copy). If the
  upgraded API has not written a row of this table yet, drop the `WHERE` clause
  and convert the whole table. When step 2 found more than one shift in the
  history, convert one id range at a time (`WHERE id BETWEEN <first> AND
  <last>`) and use the zone that was in effect for that range.
- SQLite needs no conversion: the driver stored the value together with its
  offset, so pre-standardization rows already hold the correct instant.

**5. Verify**

Re-run the check query of step 2 on the rows you converted:

- `stored_wall_clock` now equals the API log's local wall clock **minus** the
  offset, so the rows read as the intended UTC instants.
- `difference_seconds` no longer carries the shift.

Start the API and confirm that the Admin UI and the API responses show the
expected times. If the conversion was wrong, restore the backup from step 3.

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
# 28 packages ok, 0 failed (as of the verification above)
```

Most Go tests use isolated SQLite databases. The protocol credential upgrade
test additionally supports disposable MySQL and PostgreSQL databases; from the
repository root run:

```bash
bash tests/protocol-credential-upgrade.sh
```

The script provisions its disposable databases in `postgres:16-alpine`
(PostgreSQL 16.16) and `mysql:8.4` (MySQL 8.4.13) containers and runs there
in the Go CI job. It exercises the affected schema-292 tables,
the current schema and startup data migration, rollback, key rejection, exact
credential round-trip, share expiry, restart and the schema-310 software-release,
schema-311 hot-path index, schema-312 uniqueness, schema-313 organization and
schema-314 organization data/identity migration suites. It does
not replace the full runtime matrix or general CRUD tests on external engines.
The targeted suites are summarized under
[Current CI coverage](#current-ci-coverage).

The same script runs the UTC timestamp matrix (`TestUTCTimestampMatrix*`) on
SQLite, MySQL and PostgreSQL: a stored instant is the same instant on the way
back, the history range, the dashboard window, the retention cutoff and the
share-record expiry order select exactly the intended rows, and a row without a
creation instant breaks none of them. The matrix runs three times: once with
the database servers' default time zone, once with a non-UTC server default
(`ALTER DATABASE ... SET timezone` on PostgreSQL, `SET GLOBAL time_zone` on
MySQL) — so the session-level pinning is proven to win over the server default
— and once with the **test process itself** pinned to `TZ=Europe/Berlin`, after
the server defaults were made non-UTC. That third phase covers the other half
of the storage convention: the host process's own time zone selects the API's
log output and nothing else, so the stored instants must not depend on it
(`TestUTCTimestampMatrixHostTimeZoneDoesNotChangeStorage` writes a row whose
creation instant the ORM generates from the process clock and asserts that it
reads back as the same UTC instant). The zone applies to the test process
only; the database servers keep the non-UTC defaults of the phase before.

The third phase needs the runner's system time-zone data: without it the test
process cannot enter `Europe/Berlin` and falls back to UTC, so the phase would
prove nothing. The suite fails loudly in that case instead of passing
silently — the test asserts that the process really entered the requested
zone.

The script also runs the legacy timestamp procedure
(`TestLegacyTimestampProcedure*`) against MySQL and PostgreSQL. It writes rows
that hold the host's local wall clock, as the pre-standardization API wrote
them, and then runs **the statements published in
[Legacy timestamps written before the UTC standardization](#legacy-timestamps-written-before-the-utc-standardization)**:
the check query must report the host's UTC offset as the shift, the conversion
statement must turn the stored wall clock into the intended UTC instant, the
rows outside the documented id boundary must stay untouched, and the API must
read the converted row back as that instant. A winter-time and a summer-time
reference instant prove that the conversion uses the zone's offset at the
row's date instead of a fixed offset. `TestLegacyTimestampProcedureIsDocumented`
runs without a database and fails when the published procedure no longer
contains the statements the procedure test executes.

The procedure test covers MySQL and PostgreSQL only: SQLite needs no
conversion, because the driver stored the value together with its offset.

## Untested cells / limitations

- The historical runtime matrix above records schema 287; later MySQL/PostgreSQL
  coverage is limited to the targeted suites in
  [`tests/protocol-credential-upgrade.sh`](../tests/protocol-credential-upgrade.sh)
  (see [Current CI coverage](#current-ci-coverage)). Full runtime and general
  CRUD coverage on external engines beyond those suites remains unverified.
- MySQL missing-database auto-creation flow (unit tests cover identifier
  quoting, DSN construction, error classification and create/retry flow; the
  live matrix above used a pre-created database).
- PostgreSQL database/role provisioning (manual by design; not automated).
- General automated CRUD tests on MySQL/PostgreSQL beyond the targeted suites
  in
  [`tests/protocol-credential-upgrade.sh`](../tests/protocol-credential-upgrade.sh)
  (including the credential upgrade, timestamp matrix and timestamp
  procedure). The timestamp coverage on the external engines is deliberately
  narrow: the procedure test proves the published statements, not every table
  of the schema.
- The legacy procedure's id boundary is not exercised against a real
  pre-upgrade database: the test writes its own rows with known ids, and the
  boundary an operator takes from the pre-upgrade backup is a manual step.
- Rows written in the hour that a daylight-saving transition repeats (the
  local wall clock occurs twice) cannot be resolved to a single instant from
  the stored value alone; PostgreSQL and MySQL resolve that wall clock
  differently. The published conversion is correct for every other row.
- Other server versions (the historical runtime matrix used PostgreSQL 16.16
  and MySQL 8.4.13), other architectures/OSes, runtime TLS
  (`sslmode=require/verify-*`, `mysql.tls=true`; DSN construction is
  unit-tested), replication, failover, concurrency and load/performance. CI
  covers external database logical dump/restore on MySQL 8.4 and PostgreSQL 16;
  full server archive export, offline `apimain restore` on external engines and
  S3 artifact storage remain untested; custom local artifact roots are covered
  by the Go service tests.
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
