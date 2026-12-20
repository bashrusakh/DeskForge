package main

import (
	apilogger "rustdesk-server/api/lib/logger"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

// Cross-engine integration tests are opt-in like the Redis tests: each engine
// runs only when its DSN is set and skips otherwise. The DSN must name a
// disposable database: the tests drop the tables this API creates so every run
// starts from a fresh schema. See api/README.md for example DSNs.
const (
	mysqlTestDSNEnv      = "DESKFORGE_TEST_MYSQL_DSN"
	postgresqlTestDSNEnv = "DESKFORGE_TEST_POSTGRES_DSN"
)

// engineTest is one supported non-SQLite engine and how production opens it.
type engineTest struct {
	name      string
	env       string
	dialector func(dsn string) gorm.Dialector
}

func engineTests() []engineTest {
	return []engineTest{
		{
			name: "mysql",
			env:  mysqlTestDSNEnv,
			dialector: func(dsn string) gorm.Dialector {
				// DefaultStringSize mirrors orm.NewMysql: untagged strings
				// become varchar(256), the shape migration 295 (originally 288) widens.
				return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
			},
		},
		{
			name: "postgresql",
			env:  postgresqlTestDSNEnv,
			dialector: func(dsn string) gorm.Dialector {
				return postgres.Open(dsn)
			},
		},
	}
}

// openEngineTestDB opens one engine from its opt-in DSN and resets this
// schema's tables so the run starts fresh.
func openEngineTestDB(t *testing.T, engine engineTest) *gorm.DB {
	t.Helper()
	dsn := os.Getenv(engine.env)
	if dsn == "" {
		t.Skipf("%s integration test skipped: %s is unset", engine.name, engine.env)
	}
	db, err := gorm.Open(engine.dialector(dsn), &gorm.Config{
		// Mirrors the production ORM configuration.
		DisableForeignKeyConstraintWhenMigrating: true,
		Logger:                                   gormlogger.Discard,
	})
	if err != nil {
		t.Fatalf("open %s: %v", engine.name, err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("%s sql.DB: %v", engine.name, err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	resetEngineSchema(t, db)
	return db
}

// resetEngineSchema drops every table this API can create, so a run never
// depends on leftovers from an earlier one. The DSN is a disposable test
// database; unrelated tables are left alone.
func resetEngineSchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	tables := append(allModels(), &legacyAuditFile{})
	// Reverse creation order: harmless here because the production
	// configuration creates no foreign keys, but safe if one exists.
	for i := len(tables) - 1; i >= 0; i-- {
		if err := db.Migrator().DropTable(tables[i]); err != nil {
			t.Fatalf("drop %T: %v", tables[i], err)
		}
	}
}

// runStartupMigration executes the real production migration gate
// (migrateSchemaAndRecordVersion over the production model list) and asserts
// that DatabaseVersion is recorded exactly once.
func runStartupMigration(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := migrateSchemaAndRecordVersion(db, DatabaseVersion, migrateAllModels); err != nil {
		t.Fatalf("startup migration: %v", err)
	}
	var versions []model.Version
	if err := db.Find(&versions).Error; err != nil {
		t.Fatalf("read database versions: %v", err)
	}
	if len(versions) != 1 || versions[0].Version != DatabaseVersion {
		t.Fatalf("database versions = %#v, want one version %d", versions, DatabaseVersion)
	}
}

// useServiceDB points the service package at the engine under test and
// discards its logs; the previous globals are restored after the test.
func useServiceDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	prevDB, prevLogger := service.DB, service.Logger
	log := apilogger.Discard()
	service.DB = db
	service.Logger = log
	t.Cleanup(func() { service.DB, service.Logger = prevDB, prevLogger })
}

// boundedAuditInfoJSON builds a valid file-list document of exactly size bytes,
// the shape the request layer stores at AuditInfoMaxLen.
func boundedAuditInfoJSON(size int) string {
	const prefix = `{"files":[{"name":"`
	const suffix = `"}]}`
	return prefix + strings.Repeat("i", size-len(prefix)-len(suffix)) + suffix
}

func timeModelAt(at time.Time) model.TimeModel {
	return model.TimeModel{CreatedAt: custom_types.AutoTime(at), UpdatedAt: custom_types.AutoTime(at)}
}

// TestDatabaseEnginesMigration runs the real startup migration gate against a
// fresh MySQL and PostgreSQL schema. It covers the pre-295 (originally 288) audit table with
// the MySQL-ish varchar(256) shape and an existing row (the case that only
// matters on MySQL), the widening to text, the recorded DatabaseVersion and a
// bounded audit row round-trip.
func TestDatabaseEnginesMigration(t *testing.T) {
	for _, engine := range engineTests() {
		t.Run(engine.name, func(t *testing.T) {
			db := openEngineTestDB(t, engine)

			// A pre-295 (originally 288) install: the audit table has the narrow shape and
			// already holds a row the migration must preserve.
			if err := db.AutoMigrate(&legacyAuditFile{}); err != nil {
				t.Fatalf("create legacy audit table: %v", err)
			}
			created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			legacy := &legacyAuditFile{
				FromPeer: "from-peer", Info: `{"files":[]}`, Path: "/legacy/path",
				PeerId: "peer", Uuid: "uuid", Ip: "192.0.2.1", FromName: "from-name",
				CreatedAt: created, UpdatedAt: created,
			}
			if err := db.Create(legacy).Error; err != nil {
				t.Fatalf("seed legacy audit row: %v", err)
			}
			for _, name := range []string{"info", "path"} {
				if got := auditColumnTypes(t, db, &legacyAuditFile{})[name]; got == "text" {
					t.Fatalf("legacy %s column is already text (%q); the widening assertion would not discriminate", name, got)
				}
			}

			runStartupMigration(t, db)

			// The pre-migration row survives the column widening.
			var got model.AuditFile
			if err := db.First(&got, legacy.Id).Error; err != nil {
				t.Fatalf("migrated row lost: %v", err)
			}
			if got.PeerId != legacy.PeerId || got.FromPeer != legacy.FromPeer ||
				got.Info != legacy.Info || got.Path != legacy.Path || got.FromName != legacy.FromName {
				t.Fatalf("migrated row = %+v, want fields of %+v", got, legacy)
			}
			if createdTime := time.Time(got.CreatedAt); !createdTime.Equal(created) {
				t.Fatalf("created_at = %v, want %v preserved", createdTime, created)
			}

			// The storage itself is widened on every engine.
			types := auditColumnTypes(t, db, &model.AuditFile{})
			for _, name := range []string{"info", "path"} {
				if types[name] != "text" {
					t.Fatalf("%s column type = %q, want text (got %#v)", name, types[name], types)
				}
			}

			// A row at the request-side bounds round-trips byte for byte.
			info := boundedAuditInfoJSON(4096)
			path := strings.Repeat("p", 1024)
			atBounds := &model.AuditFile{
				PeerId: "peer", FromPeer: "from-peer", FromName: "from-name",
				Ip: "192.0.2.1", Uuid: "uuid", Info: info, Path: path,
			}
			if err := db.Create(atBounds).Error; err != nil {
				t.Fatalf("insert row at request bounds: %v", err)
			}
			var reread model.AuditFile
			if err := db.First(&reread, atBounds.Id).Error; err != nil {
				t.Fatalf("re-read row at request bounds: %v", err)
			}
			if reread.Info != info || reread.Path != path {
				t.Fatalf("stored lengths = info %d, path %d; want %d, %d",
					len(reread.Info), len(reread.Path), len(info), len(path))
			}
		})
	}
}

// TestDatabaseEnginesBoundedQueries runs the representative database paths of
// this change against a real MySQL/PostgreSQL server: bounded pagination
// (OFFSET/LIMIT), batch delete by IN list and the retention purge's bounded
// select-then-delete.
func TestDatabaseEnginesBoundedQueries(t *testing.T) {
	for _, engine := range engineTests() {
		t.Run(engine.name, func(t *testing.T) {
			db := openEngineTestDB(t, engine)
			runStartupMigration(t, db)
			useServiceDB(t, db)

			svc := &service.AuditService{}
			now := time.Now()
			ids := make([]uint, 0, 25)
			for i := 0; i < 25; i++ {
				row := &model.AuditFile{
					PeerId:    fmt.Sprintf("peer-%02d", i),
					Info:      `{"files":[]}`,
					Path:      fmt.Sprintf("/path/%02d", i),
					TimeModel: timeModelAt(now),
				}
				if err := db.Create(row).Error; err != nil {
					t.Fatalf("seed audit file %d: %v", i, err)
				}
				ids = append(ids, row.Id)
			}

			// Bounded pagination: three pages cover every row exactly once,
			// so OFFSET is the engine's real offset, not a repeated window.
			pages := make([]*model.AuditFileList, 0, 3)
			for page := uint(1); page <= 3; page++ {
				res, err := svc.AuditFileListChecked(page, 10, nil)
				if err != nil {
					t.Fatalf("page %d: %v", page, err)
				}
				pages = append(pages, res)
			}
			if pages[0].Total != 25 || pages[1].Total != 25 || pages[2].Total != 25 {
				t.Fatalf("page totals = %d/%d/%d, want 25", pages[0].Total, pages[1].Total, pages[2].Total)
			}
			if got := []int{len(pages[0].AuditFiles), len(pages[1].AuditFiles), len(pages[2].AuditFiles)}; got[0] != 10 || got[1] != 10 || got[2] != 5 {
				t.Fatalf("page rows = %v, want [10 10 5]", got)
			}
			seen := make(map[uint]bool, len(ids))
			for _, page := range pages {
				for _, row := range page.AuditFiles {
					if seen[row.Id] {
						t.Fatalf("id %d served on more than one page", row.Id)
					}
					seen[row.Id] = true
				}
			}
			if len(seen) != len(ids) {
				t.Fatalf("paged ids = %d, want %d", len(seen), len(ids))
			}

			// The requested page size is clamped, not honored in full.
			capped, err := svc.AuditFileListChecked(1, model.MaxPageSize+1, nil)
			if err != nil {
				t.Fatalf("capped page: %v", err)
			}
			if capped.PageSize != int64(model.MaxPageSize) {
				t.Fatalf("page size = %d, want clamped %d", capped.PageSize, model.MaxPageSize)
			}

			// Batch delete by IN list: only the listed ids go.
			deleteIDs := []uint{pages[0].AuditFiles[0].Id, pages[0].AuditFiles[4].Id, pages[2].AuditFiles[0].Id}
			if err := svc.BatchDeleteAuditFile(deleteIDs); err != nil {
				t.Fatalf("batch delete: %v", err)
			}
			var remaining int64
			if err := db.Model(&model.AuditFile{}).Count(&remaining).Error; err != nil {
				t.Fatalf("count after batch delete: %v", err)
			}
			if remaining != 22 {
				t.Fatalf("rows after batch delete = %d, want 22", remaining)
			}
			for _, id := range deleteIDs {
				var count int64
				if err := db.Model(&model.AuditFile{}).Where("id = ?", id).Count(&count).Error; err != nil {
					t.Fatalf("count deleted id %d: %v", id, err)
				}
				if count != 0 {
					t.Fatalf("batch delete kept id %d", id)
				}
			}
			// A row from another page is certainly not in the IN list.
			survivorID := pages[1].AuditFiles[0].Id
			var survivor model.AuditFile
			if err := db.First(&survivor, survivorID).Error; err != nil {
				t.Fatalf("batch delete removed unlisted id %d: %v", survivorID, err)
			}

			// Retention purge: bounded select-then-delete batches. A small
			// batch size forces several rounds.
			if err := db.Where("1 = 1").Delete(&model.AuditFile{}).Error; err != nil {
				t.Fatalf("clear audit files: %v", err)
			}
			if err := db.Where("1 = 1").Delete(&model.AuditConn{}).Error; err != nil {
				t.Fatalf("clear audit conns: %v", err)
			}
			now = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
			old := now.Add(-31 * 24 * time.Hour)
			recent := now.Add(-29 * 24 * time.Hour)
			boundary := now.Add(-30 * 24 * time.Hour) // cutoff itself is kept (strict <)
			for _, at := range []time.Time{old, old, old, recent, boundary} {
				if err := db.Create(&model.AuditFile{PeerId: "retention", TimeModel: timeModelAt(at)}).Error; err != nil {
					t.Fatalf("seed retention audit file: %v", err)
				}
			}
			for _, at := range []time.Time{old, recent} {
				if err := db.Create(&model.AuditConn{TimeModel: timeModelAt(at)}).Error; err != nil {
					t.Fatalf("seed retention audit conn: %v", err)
				}
			}
			maintenance := service.StartMaintenance(service.MaintenanceOptions{
				AuditRetentionDays: 30,
				BatchSize:          2,
				MaxBatches:         100,
				Now:                func() time.Time { return now },
			})
			maintenance.Stop()

			for label, check := range map[string]struct {
				dest any
				want int64
			}{
				"audit_file": {dest: &model.AuditFile{}, want: 2},
				"audit_conn": {dest: &model.AuditConn{}, want: 1},
			} {
				var count int64
				if err := db.Model(check.dest).Count(&count).Error; err != nil {
					t.Fatalf("count %s after retention: %v", label, err)
				}
				if count != check.want {
					t.Fatalf("%s rows after retention = %d, want %d (old rows purged, recent and cutoff kept)", label, count, check.want)
				}
			}

			// Peer projection sync: the batched presence write is a CASE over
			// row_id, so it must produce the changed values on every engine.
			// Several rows with distinct expected values (both directions of
			// the online flag) make a mis-paired CASE branch fail, which one
			// row could not.
			presenceChecks := []struct {
				id     string
				guid   string
				uuid   string
				online bool
				seen   int64
			}{
				{id: "sync-peer-a", guid: fmt.Sprintf("%032x", 0x51), uuid: fmt.Sprintf("%032x", 0x1501), online: true, seen: 42},
				{id: "sync-peer-b", guid: fmt.Sprintf("%032x", 0x52), uuid: fmt.Sprintf("%032x", 0x1502), online: false, seen: 7},
				{id: "sync-peer-c", guid: fmt.Sprintf("%032x", 0x53), uuid: fmt.Sprintf("%032x", 0x1503), online: true, seen: 1_700_000_123},
			}
			registrations := make(engineRegistrationSource, 0, len(presenceChecks))
			for _, check := range presenceChecks {
				guid := check.guid
				peer := model.Peer{
					Id: check.id, Uuid: check.uuid,
					Guid: &guid, MatchState: model.PeerMatchStateMatched,
					// Opposite of the registration so every row changes.
					HbbsOnline: !check.online,
					HbbsStatus: statusPtr(0), HbbsStatusAt: 1_700_000_000,
				}
				if err := db.Create(&peer).Error; err != nil {
					t.Fatalf("seed sync peer %s: %v", check.id, err)
				}
				registrations = append(registrations, service.PeerRegistration{
					Guid: check.guid, Id: check.id, Uuid: check.uuid,
					Online: check.online, LastSeen: check.seen,
				})
			}
			report, err := service.SyncPeerProjection(db, registrations)
			if err != nil {
				t.Fatalf("peer projection sync: %v", err)
			}
			if report.Presence != len(presenceChecks) || report.Updated != 0 {
				t.Fatalf("sync report = %+v, want %d batched presence changes", report, len(presenceChecks))
			}
			for _, check := range presenceChecks {
				var saved model.Peer
				if err := db.Where("id = ?", check.id).First(&saved).Error; err != nil {
					t.Fatalf("reload sync peer %s: %v", check.id, err)
				}
				if saved.LastHbbsSeen != check.seen || saved.HbbsOnline != check.online {
					t.Fatalf(
						"peer %s presence = seen %d online %v, want the batched values %d/%v",
						check.id, saved.LastHbbsSeen, saved.HbbsOnline, check.seen, check.online,
					)
				}
			}
		})
	}
}

// engineRegistrationSource is the minimal RegistrationSource and
// RegistrationLookup the cross-engine sync check needs.
type engineRegistrationSource []service.PeerRegistration

func (s engineRegistrationSource) ListRegistrations() ([]service.PeerRegistration, error) {
	return s, nil
}

func (s engineRegistrationSource) GetRegistration(guid string) (*service.PeerRegistration, error) {
	for _, registration := range s {
		if registration.Guid == guid {
			found := registration
			return &found, nil
		}
	}
	return nil, service.ErrPeerNotFound
}

func statusPtr(status int) *int {
	return &status
}
