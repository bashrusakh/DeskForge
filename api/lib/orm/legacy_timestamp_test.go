package orm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
)

// The statements of the legacy timestamp procedure published in
// docs/DATABASE-SUPPORT.md. The test below executes them against a
// disposable engine; TestLegacyTimestampProcedureIsDocumented asserts that the
// document still contains exactly these statements, so the published procedure
// and the verified one cannot drift apart.
const (
	// legacyHostZone is the example host time zone of the documented
	// procedure. It has a daylight-saving transition, so a conversion that
	// applied a fixed offset instead of the zone's offset at the row's date
	// would fail one of the two reference instants.
	legacyHostZone = "Europe/Berlin"

	// legacyTable is the example table of the documented procedure.
	legacyTable = "login_logs"

	// legacyBoundaryID is the example id boundary of the documented
	// procedure: rows with a larger id were written after the upgrade and
	// already hold UTC.
	legacyBoundaryID = 42

	legacyMySQLSessionZone = "SET time_zone = '+00:00';"

	legacyPostgresCheck = `SELECT id,
       created_at AS stored_wall_clock,
       (now() AT TIME ZONE 'UTC') AS database_utc_wall_clock,
       EXTRACT(EPOCH FROM (created_at - (now() AT TIME ZONE 'UTC')))::bigint AS difference_seconds
FROM login_logs
ORDER BY id DESC
LIMIT 50;`

	legacyMySQLCheck = `SELECT id,
       created_at AS stored_wall_clock,
       UTC_TIMESTAMP() AS database_utc_wall_clock,
       TIMESTAMPDIFF(SECOND, UTC_TIMESTAMP(), created_at) AS difference_seconds
FROM login_logs
ORDER BY id DESC
LIMIT 50;`

	legacyPostgresUpdate = `UPDATE login_logs
SET created_at = (created_at AT TIME ZONE 'Europe/Berlin') AT TIME ZONE 'UTC',
    updated_at = (updated_at AT TIME ZONE 'Europe/Berlin') AT TIME ZONE 'UTC'
WHERE id <= 42;`

	legacyMySQLUpdate = `UPDATE login_logs
SET created_at = CONVERT_TZ(created_at, 'Europe/Berlin', '+00:00'),
    updated_at = CONVERT_TZ(updated_at, 'Europe/Berlin', '+00:00')
WHERE id <= 42;`
)

// legacyReferenceRows are the two reference instants of the procedure: one in
// winter time and one in summer time. A conversion that applied a fixed
// offset would correct one of them and break the other.
var legacyReferenceRows = []struct {
	device  string
	instant time.Time
}{
	{"legacy-winter", time.Date(2026, 1, 15, 10, 15, 30, 0, time.UTC)},
	{"legacy-summer", time.Date(2026, 7, 15, 10, 15, 30, 0, time.UTC)},
}

// legacyProcedure is one engine of the documented procedure.
type legacyProcedure struct {
	name   string
	env    string
	open   func(string) gorm.Dialector
	setup  []string
	check  string
	update string
}

// legacyProcedures returns the engines the procedure covers. SQLite needs no
// conversion: the driver stored the value together with its offset, so its
// pre-standardization rows already hold the correct instant.
func legacyProcedures() []legacyProcedure {
	return []legacyProcedure{
		{
			name: "mysql",
			env:  "DESKFORGE_TEST_MYSQL_DSN",
			open: func(dsn string) gorm.Dialector {
				return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
			},
			setup:  []string{legacyMySQLSessionZone},
			check:  legacyMySQLCheck,
			update: legacyMySQLUpdate,
		},
		{
			name:   "postgresql",
			env:    "DESKFORGE_TEST_POSTGRES_DSN",
			open:   postgres.Open,
			check:  legacyPostgresCheck,
			update: legacyPostgresUpdate,
		},
	}
}

// legacyCheckRow is one row of the documented check query.
type legacyCheckRow struct {
	Id                   int64     `gorm:"column:id"`
	StoredWallClock      time.Time `gorm:"column:stored_wall_clock"`
	DatabaseUTCWallClock time.Time `gorm:"column:database_utc_wall_clock"`
	DifferenceSeconds    int64     `gorm:"column:difference_seconds"`
}

// TestLegacyTimestampProcedureIsDocumented keeps the published procedure and
// the verified statements in sync: the document must contain every statement
// this package runs.
func TestLegacyTimestampProcedureIsDocumented(t *testing.T) {
	path := filepath.Join("..", "..", "..", "docs", "DATABASE-SUPPORT.md")
	document, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := string(document)
	for name, statement := range map[string]string{
		"MySQL session zone": legacyMySQLSessionZone,
		"MySQL check":        legacyMySQLCheck,
		"MySQL update":       legacyMySQLUpdate,
		"PostgreSQL check":   legacyPostgresCheck,
		"PostgreSQL update":  legacyPostgresUpdate,
	} {
		if !strings.Contains(text, statement) {
			t.Errorf("%s does not contain the statement the procedure test executes:\n%s", name, statement)
		}
	}
}

// TestLegacyTimestampProcedure proves the documented procedure against a live
// engine: it writes rows that simulate the pre-standardization storage, runs
// the documented check query and asserts that it reports the shift, runs the
// documented conversion and asserts that the stored value becomes the
// intended UTC instant, and asserts that the API reads the row back as that
// instant. The engine databases must be disposable: the test drops and
// recreates the example table.
func TestLegacyTimestampProcedure(t *testing.T) {
	zone, err := time.LoadLocation(legacyHostZone)
	if err != nil {
		t.Fatalf("load the host time zone %s: %v", legacyHostZone, err)
	}
	for _, procedure := range legacyProcedures() {
		t.Run(procedure.name, func(t *testing.T) {
			dsn := ""
			if procedure.env != "" {
				dsn = os.Getenv(procedure.env)
				if dsn == "" {
					t.Skip("external test database not configured")
				}
			}
			db, err := gorm.Open(procedure.open(dsn), &gorm.Config{
				Logger:                                   logger.Default.LogMode(logger.Silent),
				DisableForeignKeyConstraintWhenMigrating: true,
			})
			if err != nil {
				t.Fatalf("open %s: %v", procedure.name, err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatalf("database handle: %v", err)
			}
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = sqlDB.Close() })
			if err := db.Migrator().DropTable(&model.LoginLog{}); err != nil {
				t.Fatalf("drop %s: %v", legacyTable, err)
			}
			if err := db.AutoMigrate(&model.LoginLog{}); err != nil {
				t.Fatalf("migrate %s: %v", legacyTable, err)
			}
			// The documented session setup runs before the fixture is
			// written: the pre-standardization API wrote its wall clock into
			// a UTC session, and the fixture reproduces that.
			applyLegacySessionSetup(t, db, procedure)
			seedLegacyRows(t, db, zone)
			checkLegacyShift(t, db, procedure, zone)
			convertLegacyRows(t, db, procedure)
		})
	}
}

// applyLegacySessionSetup runs the documented session setup of the
// procedure. It runs before every phase because the connection pool may hand
// out a fresh connection, and the session zone is part of the documented
// procedure.
func applyLegacySessionSetup(t *testing.T, db *gorm.DB, procedure legacyProcedure) {
	t.Helper()
	for _, statement := range procedure.setup {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
}

// seedLegacyRows writes the fixture of the procedure: for every reference
// instant one row that holds the host's local wall clock, as the
// pre-standardization API wrote it, and one row that holds the UTC instant,
// as the current API writes it. The local-wall-clock rows carry the low ids
// the documented id boundary covers, the current rows carry ids above it.
func seedLegacyRows(t *testing.T, db *gorm.DB, zone *time.Location) {
	t.Helper()
	for i, row := range legacyReferenceRows {
		wallClock := row.instant.In(zone).Format("2006-01-02 15:04:05")
		statement := fmt.Sprintf(
			"INSERT INTO %s (id, device_id, created_at, updated_at) VALUES (%d, '%s', '%s', '%s')",
			legacyTable, i+1, row.device, wallClock, wallClock)
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("write the pre-standardization %s row: %v", row.device, err)
		}
		current := &model.LoginLog{
			IdModel:  model.IdModel{Id: uint(legacyBoundaryID + 1 + i)},
			UserId:   1,
			Client:   model.LoginLogClientWebAdmin,
			DeviceId: "current-" + row.device,
			TimeModel: model.TimeModel{
				CreatedAt: custom_types.AutoTime(row.instant),
				UpdatedAt: custom_types.AutoTime(row.instant),
			},
		}
		if err := db.Create(current).Error; err != nil {
			t.Fatalf("write the current %s row: %v", row.device, err)
		}
	}
}

// checkLegacyShift runs the documented check query and asserts that it
// reports the shift of the pre-standardization rows and none for the current
// ones. Both rows of a reference pair hold the same instant, so the age of
// the rows cancels and the difference of the reported differences is exactly
// the host's UTC offset at that instant.
func checkLegacyShift(t *testing.T, db *gorm.DB, procedure legacyProcedure, zone *time.Location) {
	t.Helper()
	applyLegacySessionSetup(t, db, procedure)
	var rows []legacyCheckRow
	if err := db.Raw(procedure.check).Scan(&rows).Error; err != nil {
		t.Fatalf("run the documented check query: %v", err)
	}
	byID := make(map[int64]legacyCheckRow, len(rows))
	for _, row := range rows {
		byID[row.Id] = row
	}
	if len(byID) != len(rows) {
		t.Fatalf("the documented check query returned %d rows with duplicate ids", len(rows))
	}
	for i, reference := range legacyReferenceRows {
		legacy, ok := byID[int64(i+1)]
		if !ok {
			t.Fatalf("the documented check query did not report the %s row", reference.device)
		}
		current, ok := byID[int64(legacyBoundaryID+1+i)]
		if !ok {
			t.Fatalf("the documented check query did not report the current %s row", reference.device)
		}
		// The query reports the database's own UTC wall clock: it must be
		// the current UTC instant, otherwise the comparison with the stored
		// value would be meaningless.
		if now := time.Now().UTC(); legacy.DatabaseUTCWallClock.UTC().Sub(now).Abs() > time.Minute {
			t.Errorf("%s: the documented check query reports the database's UTC wall clock as %s, want the current UTC instant %s",
				reference.device, legacy.DatabaseUTCWallClock, now.Format(time.RFC3339))
		}
		_, offset := reference.instant.In(zone).Zone()
		if want := int64(offset); legacy.DifferenceSeconds-current.DifferenceSeconds != want {
			t.Errorf("%s: the documented check query reports a shift of %d seconds, want %d",
				reference.device, legacy.DifferenceSeconds-current.DifferenceSeconds, want)
		}
		wallClock := reference.instant.In(zone).Format("2006-01-02 15:04:05")
		if got := legacy.StoredWallClock.Format("2006-01-02 15:04:05"); got != wallClock {
			t.Errorf("%s: the documented check query reports the stored value %s, want the host's local wall clock %s",
				reference.device, got, wallClock)
		}
		if got := current.StoredWallClock.Format("2006-01-02 15:04:05"); got != reference.instant.Format("2006-01-02 15:04:05") {
			t.Errorf("%s: the current row reads back as %s, want %s",
				reference.device, got, reference.instant.Format("2006-01-02 15:04:05"))
		}
	}
}

// convertLegacyRows runs the documented conversion and asserts that the
// pre-standardization rows become the intended UTC instants, that the rows
// outside the documented id boundary are untouched, and that the API reads the
// converted rows back as the intended instants.
func convertLegacyRows(t *testing.T, db *gorm.DB, procedure legacyProcedure) {
	t.Helper()
	applyLegacySessionSetup(t, db, procedure)
	result := db.Exec(procedure.update)
	if result.Error != nil {
		t.Fatalf("run the documented conversion: %v", result.Error)
	}
	if result.RowsAffected != int64(len(legacyReferenceRows)) {
		t.Errorf("the documented conversion changed %d rows, want %d (the pre-standardization rows only)",
			result.RowsAffected, len(legacyReferenceRows))
	}
	for i, reference := range legacyReferenceRows {
		var legacy model.LoginLog
		if err := db.First(&legacy, i+1).Error; err != nil {
			t.Fatalf("read the converted %s row: %v", reference.device, err)
		}
		if got := time.Time(legacy.CreatedAt); !got.Equal(reference.instant) {
			t.Errorf("%s: the API reads the converted row back as %s, want %s",
				reference.device, got.Format(time.RFC3339), reference.instant.Format(time.RFC3339))
		}
		encoded, err := json.Marshal(legacy)
		if err != nil {
			t.Fatalf("marshal the converted %s row: %v", reference.device, err)
		}
		want := fmt.Sprintf(`"created_at":"%s"`, reference.instant.Format(time.RFC3339))
		if !strings.Contains(string(encoded), want) {
			t.Errorf("%s: the converted row serializes as %s, want %s", reference.device, encoded, want)
		}

		var current model.LoginLog
		if err := db.First(&current, legacyBoundaryID+1+i).Error; err != nil {
			t.Fatalf("read the current %s row: %v", reference.device, err)
		}
		if got := time.Time(current.CreatedAt); !got.Equal(reference.instant) {
			t.Errorf("%s: the conversion changed the row outside the id boundary to %s, want %s",
				reference.device, got.Format(time.RFC3339), reference.instant.Format(time.RFC3339))
		}
	}
}
