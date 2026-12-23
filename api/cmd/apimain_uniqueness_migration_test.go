package main

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// Frozen pre-312 definitions so fixtures can seed duplicate rows without the
// current unique indexes, identity-key hook or identity_key column.
type addressBookCollectionRule311 struct {
	model.IdModel
	UserId       uint `gorm:"default:0;not null;"`
	CollectionId uint `gorm:"default:0;not null;index:idx_ab_rules_type_coll_to,priority:2"`
	Rule         int  `gorm:"default:0;not null;"`
	Type         int  `gorm:"default:1;not null;index:idx_ab_rules_type_coll_to,priority:1"`
	ToId         uint `gorm:"default:0;not null;index:idx_ab_rules_type_coll_to,priority:3"`
	model.TimeModel
}

func (addressBookCollectionRule311) TableName() string { return "address_book_collection_rules" }

type userToken311 struct {
	model.IdModel
	UserId     uint   `gorm:"default:0;not null;"`
	DeviceUuid string `gorm:"default:'';omitempty;"`
	Token      string `gorm:"default:'';not null;index"`
	model.TimeModel
}

func (userToken311) TableName() string { return "user_tokens" }

type serverCmdState311 struct {
	model.IdModel
	Target string `gorm:"size:16;index:idx_target_cmd;default:'';not null;"`
	Cmd    string `gorm:"size:64;index:idx_target_cmd;default:'';not null;"`
	Option string `gorm:"type:text;"`
	model.TimeModel
}

func (serverCmdState311) TableName() string { return "server_cmd_states" }

func seedUniquenessSchema311(t *testing.T, db *gorm.DB) {
	t.Helper()
	mustNoError(t, db.AutoMigrate(
		&model.Version{}, &addressBookCollectionRule311{}, &userToken311{},
		&shareRecord292{}, &serverCmdState311{},
	))
	mustNoError(t, db.Create(&model.Version{Version: 311}).Error)
}

func uniquenessRowCount(t *testing.T, db *gorm.DB, value any, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(value).Where(query, args...).Count(&count).Error; err != nil {
		t.Fatalf("count %T rows: %v", value, err)
	}
	return count
}

func assertUniquenessIndex(t *testing.T, db *gorm.DB, modelValue any, name string, wantUnique bool) {
	t.Helper()
	indexes, err := db.Migrator().GetIndexes(modelValue)
	mustNoError(t, err)
	for _, index := range indexes {
		if index.Name() != name {
			continue
		}
		if unique, ok := index.Unique(); !ok || unique != wantUnique {
			t.Fatalf("index %q unique = %v (reported %v), want %v", name, unique, ok, wantUnique)
		}
		return
	}
	t.Fatalf("index %q is missing", name)
}

func assertUniquenessIndexes(t *testing.T, db *gorm.DB, wantUnique bool) {
	t.Helper()
	assertUniquenessIndex(t, db, &model.AddressBookCollectionRule{}, model.AddressBookCollectionRuleUniqueIndex, wantUnique)
	assertUniquenessIndex(t, db, &model.UserToken{}, model.UserTokenTokenUniqueIndex, wantUnique)
	assertUniquenessIndex(t, db, &model.ShareRecord{}, model.ShareRecordTokenUniqueIndex, wantUnique)
	if wantUnique {
		assertUniquenessIndex(t, db, &model.ServerCmdState{}, model.ServerCmdStateIdentityKeyUniqueIndex, true)
	}
}

// TestUniquenessConstraintsMigration pins schema 312 on every configured
// engine: duplicate ACL rules/tokens/share tokens fail closed before any DDL,
// a clean 311 upgrade dedupes and backfills server_cmd_states keeping the
// highest id, fresh installs create all unique indexes, and retrying the
// migration is idempotent.
func TestUniquenessConstraintsMigration(t *testing.T) {
	engines := []struct {
		name string
		env  string
		open func(string) gorm.Dialector
	}{
		{"sqlite", "", func(string) gorm.Dialector { return sqlite.Open(":memory:") }},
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
			previousServiceDB, previousServices := service.DB, service.AllService
			service.DB, service.AllService = db, &service.Service{}
			t.Cleanup(func() { service.DB, service.AllService = previousServiceDB, previousServices })
			engineName := tc.name

			t.Run("preflight-fails-closed", func(t *testing.T) {
				cases := []struct {
					name  string
					rows  []any
					model any
					mark  string
					arg   any
				}{
					{
						"duplicate-acl-rules",
						[]any{
							&addressBookCollectionRule311{UserId: 1, CollectionId: 5, ToId: 9, Rule: 1, Type: 1},
							&addressBookCollectionRule311{UserId: 2, CollectionId: 5, ToId: 9, Rule: 3, Type: 1},
						},
						&addressBookCollectionRule311{}, "rule = ?", 3,
					},
					{
						"duplicate-user-tokens",
						[]any{
							&userToken311{UserId: 1, Token: "duplicate-token"},
							&userToken311{UserId: 2, Token: "duplicate-token"},
						},
						&userToken311{}, "user_id = ?", 2,
					},
					{
						"duplicate-share-tokens",
						[]any{
							&shareRecord292{UserId: 1, PeerId: "p1", ShareToken: "duplicate-share"},
							&shareRecord292{UserId: 2, PeerId: "p2", ShareToken: "duplicate-share"},
						},
						&shareRecord292{}, "peer_id = ?", "p2",
					},
				}
				for _, c := range cases {
					t.Run(c.name, func(t *testing.T) {
						dropAllTestTables(t, db)
						seedUniquenessSchema311(t, db)
						for _, row := range c.rows {
							mustNoError(t, db.Create(row).Error)
						}
						err := runDatabaseAutoUpdateForEngine(t, db, engineName)
						if err == nil || !strings.Contains(err.Error(), "duplicate") || !strings.Contains(err.Error(), "2") {
							t.Fatalf("migration error = %v, want fail-closed duplicate count", err)
						}
						if got := latestVersion(t, db); got != 311 {
							t.Fatalf("recorded version = %d, want 311", got)
						}
						if db.Migrator().HasColumn(&model.ServerCmdState{}, "identity_key") {
							t.Fatal("preflight failure ran DDL before failing")
						}
						if uniquenessRowCount(t, db, c.model, "1 = 1") != 2 ||
							uniquenessRowCount(t, db, c.model, c.mark, c.arg) != 1 {
							t.Fatal("preflight failure altered existing rows")
						}
					})
				}
			})

			t.Run("clean-upgrade-backfills-dedupes-and-retries", func(t *testing.T) {
				dropAllTestTables(t, db)
				seedUniquenessSchema311(t, db)
				cleanRows := []any{
					&addressBookCollectionRule311{UserId: 1, CollectionId: 5, ToId: 9, Rule: 2, Type: 1},
					&userToken311{UserId: 1, Token: "clean-token"},
					&shareRecord292{UserId: 1, PeerId: "p1", ShareToken: "clean-share"},
				}
				for _, row := range cleanRows {
					mustNoError(t, db.Create(row).Error)
				}
				idTarget, relayTarget := model.ServerCmdTargetIdServer, model.ServerCmdTargetRelayServer
				states := []serverCmdState311{
					{Target: idTarget, Cmd: "ml", Option: "Y"},
					{Target: idTarget, Cmd: "ml", Option: "N"},
					{Target: idTarget, Cmd: "relay-servers", Option: "a.example"},
					{Target: idTarget, Cmd: "rs", Option: "b.example"},
					{Target: relayTarget, Cmd: "Ba", Option: "192.0.2.1"},
					{Target: relayTarget, Cmd: "blocklist-add", Option: "192.0.2.1"},
					{Target: relayTarget, Cmd: "ba", Option: "192.0.2.1"},
					{Target: relayTarget, Cmd: "Br", Option: "192.0.2.2"},
					{Target: idTarget, Cmd: "custom-add", Option: "x"},
					{Target: idTarget, Cmd: "custom-add", Option: "x"},
					{Target: idTarget, Cmd: "Custom-add", Option: "x"},
					{Target: idTarget, Cmd: "legacy-remove", Option: "z"},
				}
				for i := range states {
					mustNoError(t, db.Create(&states[i]).Error)
				}
				assertUniquenessIndexes(t, db, false)
				mustNoError(t, runDatabaseAutoUpdateForEngine(t, db, engineName))
				if got := latestVersion(t, db); got != DatabaseVersion {
					t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
				}
				assertUniquenessIndexes(t, db, true)
				var rows []model.ServerCmdState
				mustNoError(t, db.Order("id asc").Find(&rows).Error)
				wantIDs := []uint{
					states[1].Id, states[3].Id, states[5].Id, states[6].Id,
					states[7].Id, states[9].Id, states[10].Id, states[11].Id,
				}
				gotIDs := make([]uint, 0, len(rows))
				for _, row := range rows {
					gotIDs = append(gotIDs, row.Id)
					if row.IdentityKey == nil || len(*row.IdentityKey) != 64 ||
						*row.IdentityKey != model.ServerCmdStateIdentityKey(row.Target, row.Cmd, row.Option) {
						t.Fatalf("row %d identity key = %v", row.Id, row.IdentityKey)
					}
				}
				if !slices.Equal(gotIDs, wantIDs) {
					t.Fatalf("surviving server_cmd_states ids = %v, want %v", gotIDs, wantIDs)
				}
				mustNoError(t, Migrate(DatabaseVersion))
				var again []model.ServerCmdState
				mustNoError(t, db.Order("id asc").Find(&again).Error)
				if !reflect.DeepEqual(again, rows) {
					t.Fatalf("idempotent retry changed server_cmd_states: %+v -> %+v", rows, again)
				}
				assertUniquenessIndexes(t, db, true)
			})

			t.Run("fresh-install", func(t *testing.T) {
				dropAllTestTables(t, db)
				mustNoError(t, runDatabaseAutoUpdateForEngine(t, db, engineName))
				if got := latestVersion(t, db); got != DatabaseVersion {
					t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
				}
				assertUniquenessIndexes(t, db, true)
				if !db.Migrator().HasColumn(&model.ServerCmdState{}, "identity_key") {
					t.Fatal("fresh server_cmd_states is missing identity_key")
				}
				svc := &service.ServerCmdService{}
				idTarget := model.ServerCmdTargetIdServer
				for i := 0; i < 2; i++ {
					mustNoError(t, svc.PersistCmd(idTarget, "custom-add", "value"))
				}
				var adds []model.ServerCmdState
				mustNoError(t, db.Where(&model.ServerCmdState{Target: idTarget, Cmd: "custom-add", Option: "value"}).Find(&adds).Error)
				if len(adds) != 1 || adds[0].IdentityKey == nil || len(*adds[0].IdentityKey) != 64 {
					t.Fatalf("fresh cross-engine add rows = %+v, want one with identity key", adds)
				}
				for _, option := range []string{"Y", "N"} {
					mustNoError(t, svc.PersistCmd(idTarget, "ml", option))
				}
				var replaces []model.ServerCmdState
				mustNoError(t, db.Where("target = ? AND cmd = ?", idTarget, "ml").Find(&replaces).Error)
				if len(replaces) != 1 || replaces[0].Option != "N" {
					t.Fatalf("fresh cross-engine replace rows = %+v, want one row with N", replaces)
				}
			})
		})
	}
}
