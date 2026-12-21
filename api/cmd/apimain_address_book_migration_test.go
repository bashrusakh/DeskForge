package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
)

// addressBookBeforePeerIdentity is the frozen pre-308 schema of address_books:
// it has no unique index on the row identity, so a fixture can seed the
// duplicates the migration must collapse. Do not replace it with the current
// model: that would create the index and reject the fixture.
type addressBookBeforePeerIdentity struct {
	RowId            uint                  `gorm:"primaryKey"`
	Id               string                `gorm:"default:0;not null;index"`
	Username         string                `gorm:"default:'';not null;"`
	Password         string                `gorm:"type:text;not null;"`
	Hostname         string                `gorm:"default:'';not null;"`
	Alias            string                `gorm:"default:'';not null;"`
	Platform         string                `gorm:"default:'';not null;"`
	Tags             custom_types.AutoJson `gorm:"not null;"`
	Hash             string                `gorm:"type:text;not null;"`
	UserId           uint                  `gorm:"default:0;not null;index"`
	ForceAlwaysRelay bool                  `gorm:"default:0;not null;"`
	RdpPort          string                `gorm:"default:'';not null;"`
	RdpUsername      string                `gorm:"default:'';not null;"`
	Online           bool                  `gorm:"default:0;not null;"`
	LoginName        string                `gorm:"default:'';not null;"`
	SameServer       bool                  `gorm:"default:0;not null;"`
	CollectionId     uint                  `gorm:"default:0;not null;index"`
	model.TimeModel
}

func (addressBookBeforePeerIdentity) TableName() string { return "address_books" }

type addressBookCounts struct {
	rows            int64
	groups          int64
	duplicateGroups int64
}

func readAddressBookCounts(t *testing.T, db *gorm.DB) addressBookCounts {
	t.Helper()
	var counts addressBookCounts
	mustNoError(t, db.Model(&model.AddressBook{}).Count(&counts.rows).Error)
	mustNoError(t, db.Model(&model.AddressBook{}).
		Select("COUNT(*)").Group("user_id, collection_id, id").Count(&counts.groups).Error)
	mustNoError(t, db.Model(&model.AddressBook{}).
		Select("COUNT(*)").Group("user_id, collection_id, id").Having("COUNT(*) > 1").
		Count(&counts.duplicateGroups).Error)
	return counts
}

// dropAllTestTables makes each subtest independent of earlier runs against the
// same disposable database.
func dropAllTestTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	tables, err := db.Migrator().GetTables()
	mustNoError(t, err)
	for _, table := range tables {
		if table == "sqlite_sequence" {
			// SQLite's internal AUTOINCREMENT bookkeeping cannot be dropped.
			continue
		}
		mustNoError(t, db.Migrator().DropTable(table))
	}
}

// runDatabaseAutoUpdateForEngine runs the real startup gate with the GORM type
// of the engine under test, restoring process globals afterwards.
func runDatabaseAutoUpdateForEngine(t *testing.T, db *gorm.DB, engine string) error {
	t.Helper()
	previousDB, previousLogger, previousType := global.DB, global.Logger, global.Config.Gorm.Type
	global.DB = db
	global.Logger = slog.New(slog.DiscardHandler)
	switch engine {
	case "mysql":
		global.Config.Gorm.Type = config.TypeMysql
	case "postgresql":
		global.Config.Gorm.Type = config.TypePostgresql
	default:
		global.Config.Gorm.Type = config.TypeSqlite
	}
	t.Cleanup(func() {
		global.DB, global.Logger, global.Config.Gorm.Type = previousDB, previousLogger, previousType
	})
	return DatabaseAutoUpdate()
}

type addressBookIdentity struct {
	id           string
	userId       uint
	collectionId uint
}

// TestDatabaseAutoUpdateCollapsesDuplicateAddressBookPeers pins the 308
// migration: existing duplicate rows are collapsed deterministically to the
// highest row_id of each (user_id, collection_id, id) group before the unique
// index is created, on every configured engine. It runs from 305 (the PR's
// original base) and from 307 (origin/main's recorded version): a database
// already at 307 has recorded every earlier migration, so only a
// DatabaseVersion above 307 makes it enter Migrate once more and still get the
// dedupe and the unique index.
func TestDatabaseAutoUpdateCollapsesDuplicateAddressBookPeers(t *testing.T) {
	engines := []struct {
		name string
		env  string
		open func(string) gorm.Dialector
	}{
		{"sqlite", "", func(string) gorm.Dialector {
			return sqlite.Open(filepath.Join(t.TempDir(), "migration.db"))
		}},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", postgres.Open},
	}
	for _, tc := range engines {
		t.Run(tc.name, func(t *testing.T) {
			dsn := ""
			if tc.env != "" {
				dsn = os.Getenv(tc.env)
				if dsn == "" {
					t.Skip("external test database not configured")
				}
			}
			db, err := gorm.Open(tc.open(dsn), &gorm.Config{
				Logger:                                   gormlogger.Default.LogMode(gormlogger.Silent),
				DisableForeignKeyConstraintWhenMigrating: true,
			})
			if err != nil {
				t.Fatalf("open %s: %v", tc.name, err)
			}
			sqlDB, err := db.DB()
			mustNoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = sqlDB.Close() })
			for _, startVersion := range []uint{305, 307} {
				t.Run(fmt.Sprintf("from-%d", startVersion), func(t *testing.T) {
					dropAllTestTables(t, db)
					mustNoError(t, db.AutoMigrate(&model.Version{}, &addressBookBeforePeerIdentity{}))
					mustNoError(t, db.Create(&model.Version{Version: startVersion}).Error)

					// Ten legacy rows in five identities; four identities are duplicated.
					seeds := []addressBookBeforePeerIdentity{
						{Id: "peer-a", UserId: 1, CollectionId: 0, Alias: "a-1", Hash: "old-hash"},
						{Id: "peer-a", UserId: 1, CollectionId: 0, Alias: "a-2", Hash: "stale-hash"},
						{Id: "peer-a", UserId: 1, CollectionId: 0, Alias: "a-3", Hash: "survivor-hash"},
						{Id: "peer-a", UserId: 1, CollectionId: 5, Alias: "b-1"},
						{Id: "peer-a", UserId: 1, CollectionId: 5, Alias: "b-2"},
						{Id: "peer-c", UserId: 1, CollectionId: 0, Alias: "c-1"},
						{Id: "peer-a", UserId: 2, CollectionId: 0, Alias: "d-1"},
						{Id: "peer-a", UserId: 2, CollectionId: 0, Alias: "d-2"},
						{Id: "peer-e", UserId: 1, CollectionId: 0, Alias: "e-1"},
						{Id: "peer-e", UserId: 1, CollectionId: 0, Alias: "e-2"},
					}
					survivors := map[addressBookIdentity]uint{}
					for i := range seeds {
						mustNoError(t, db.Create(&seeds[i]).Error)
						identity := addressBookIdentity{seeds[i].Id, seeds[i].UserId, seeds[i].CollectionId}
						survivors[identity] = seeds[i].RowId // rows are inserted in order: the last one wins
					}
					if len(survivors) != 5 {
						t.Fatalf("fixture identities = %d, want 5", len(survivors))
					}
					before := readAddressBookCounts(t, db)
					if before.rows != 10 || before.groups != 5 || before.duplicateGroups != 4 {
						t.Fatalf("fixture rows=%d groups=%d duplicate groups=%d, want 10/5/4",
							before.rows, before.groups, before.duplicateGroups)
					}

					mustNoError(t, runDatabaseAutoUpdateForEngine(t, db, tc.name))

					after := readAddressBookCounts(t, db)
					if after.rows != 5 || after.groups != 5 || after.duplicateGroups != 0 {
						t.Fatalf("after migration rows=%d groups=%d duplicate groups=%d, want 5/5/0",
							after.rows, after.groups, after.duplicateGroups)
					}
					for identity, rowID := range survivors {
						var rows []model.AddressBook
						mustNoError(t, db.Where("id = ? AND user_id = ? AND collection_id = ?",
							identity.id, identity.userId, identity.collectionId).Find(&rows).Error)
						if len(rows) != 1 || rows[0].RowId != rowID {
							t.Fatalf("identity %+v kept %v, want exactly row %d", identity, rows, rowID)
						}
					}
					var survivor model.AddressBook
					mustNoError(t, db.First(&survivor, "alias = ?", "a-3").Error)
					if survivor.Hash != "survivor-hash" {
						t.Fatalf("survivor hash = %q, want survivor-hash", survivor.Hash)
					}
					if !db.Migrator().HasIndex(&model.AddressBook{}, model.AddressBookPeerUniqueIndex) {
						t.Fatalf("address_books is missing unique index %q", model.AddressBookPeerUniqueIndex)
					}
					if got := latestVersion(t, db); got != DatabaseVersion {
						t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
					}
					// The dedupe itself is idempotent even if it is entered again.
					mustNoError(t, dedupeAddressBookPeers(db, DatabaseVersion))
					if again := readAddressBookCounts(t, db); again != after {
						t.Fatalf("second dedupe changed the table: %+v -> %+v", after, again)
					}
				})
			}
		})
	}
}
