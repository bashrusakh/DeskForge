package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type expectedHotPathIndex struct {
	name    string
	model   any
	columns []string
}

var expectedHotPathIndexes = []expectedHotPathIndex{
	{"idx_login_logs_created_at", &model.LoginLog{}, []string{"created_at"}},
	{"idx_login_logs_deleted_created_at", &model.LoginLog{}, []string{"is_deleted", "created_at"}},
	{"idx_login_logs_user_deleted_created_at", &model.LoginLog{}, []string{"user_id", "is_deleted", "created_at"}},
	{"idx_audit_conns_created_at", &model.AuditConn{}, []string{"created_at"}},
	{"idx_audit_conns_guid_conn_close", &model.AuditConn{}, []string{"registration_guid", "conn_id", "close_time"}},
	{"idx_audit_files_created_at", &model.AuditFile{}, []string{"created_at"}},
	{"idx_server_cmd_audits_created_at", &model.ServerCmdAudit{}, []string{"created_at"}},
	{"idx_user_tokens_expired_at", &model.UserToken{}, []string{"expired_at"}},
	{"idx_mfa_challenges_expires_at", &model.MFAChallenge{}, []string{"expires_at"}},
	{"idx_ab_rules_type_to_rule", &model.AddressBookCollectionRule{}, []string{"type", "to_id", "rule"}},
	{"idx_ab_rules_type_coll_to", &model.AddressBookCollectionRule{}, []string{"type", "collection_id", "to_id"}},
	{"idx_ab_rules_user_collection", &model.AddressBookCollectionRule{}, []string{"user_id", "collection_id"}},
	{"idx_peers_user_assignment", &model.Peer{}, []string{"user_id", "assignment_state"}},
	{"idx_peers_last_online_time", &model.Peer{}, []string{"last_online_time"}},
}

// Fields that gained a composite index keep their previous single-column
// indexes, so fresh schemas must still create them.
var preservedIndexes = []expectedHotPathIndex{
	{"idx_audit_conns_conn_id", &model.AuditConn{}, []string{"conn_id"}},
	{"idx_audit_conns_registration_guid", &model.AuditConn{}, []string{"registration_guid"}},
	{"idx_address_book_collection_rules_collection_id", &model.AddressBookCollectionRule{}, []string{"collection_id"}},
	{"idx_peers_user_id", &model.Peer{}, []string{"user_id"}},
}

func assertHotPathIndexes(t *testing.T, db *gorm.DB, want bool) {
	t.Helper()
	for _, indexes := range [][]expectedHotPathIndex{expectedHotPathIndexes, preservedIndexes} {
		for _, index := range indexes {
			if got := db.Migrator().HasIndex(index.model, index.name); got != want {
				t.Fatalf("%T index %q present = %v, want %v", index.model, index.name, got, want)
			}
			if want && db.Dialector.Name() == "sqlite" {
				assertSQLiteIndexColumns(t, db, index)
			}
		}
	}
}

func assertSQLiteIndexColumns(t *testing.T, db *gorm.DB, index expectedHotPathIndex) {
	t.Helper()
	type indexColumn struct {
		Name string `gorm:"column:name"`
	}
	var rows []indexColumn
	if err := db.Raw("SELECT name FROM pragma_index_info(?) ORDER BY seqno", index.name).Scan(&rows).Error; err != nil {
		t.Fatalf("read columns for index %q: %v", index.name, err)
	}
	got := make([]string, 0, len(rows))
	for _, row := range rows {
		got = append(got, row.Name)
	}
	if !slices.Equal(got, index.columns) {
		t.Fatalf("index %q columns = %v, want %v", index.name, got, index.columns)
	}
}

// TestHotPathIndexesMigrateOnFreshAndExistingInstalls proves schema 311
// creates every intended index on a fresh install and restores them on an
// existing 310 installation whose tables lack them. The indexes only change
// access paths; no table, column or row is transformed.
func TestHotPathIndexesMigrateOnFreshAndExistingInstalls(t *testing.T) {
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

			// A fresh schema reaches the seeding branch of Migrate; point the
			// service package at this test database for it.
			previousServiceDB, previousServices := service.DB, service.AllService
			service.DB, service.AllService = db, &service.Service{}
			t.Cleanup(func() {
				service.DB, service.AllService = previousServiceDB, previousServices
			})

			t.Run("fresh", func(t *testing.T) {
				dropAllTestTables(t, db)
				if db.Migrator().HasTable(&model.Version{}) {
					t.Fatal("versions table exists before fresh migration")
				}
				mustNoError(t, runDatabaseAutoUpdateForEngine(t, db, tc.name))
				if got := latestVersion(t, db); got != DatabaseVersion {
					t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
				}
				assertHotPathIndexes(t, db, true)
			})

			t.Run("existing-310-missing-indexes", func(t *testing.T) {
				dropAllTestTables(t, db)
				mustNoError(t, runDatabaseAutoUpdateForEngine(t, db, tc.name))
				for _, index := range expectedHotPathIndexes {
					if db.Migrator().HasIndex(index.model, index.name) {
						mustNoError(t, db.Migrator().DropIndex(index.model, index.name))
					}
				}
				for _, index := range expectedHotPathIndexes {
					if db.Migrator().HasIndex(index.model, index.name) {
						t.Fatalf("index %q still exists after dropping it", index.name)
					}
				}
				for _, index := range preservedIndexes {
					if !db.Migrator().HasIndex(index.model, index.name) {
						t.Fatalf("preserved index %q was dropped", index.name)
					}
				}
				mustNoError(t, db.Where("id > 0").Delete(&model.Version{}).Error)
				mustNoError(t, db.Create(&model.Version{Version: 310}).Error)

				mustNoError(t, runDatabaseAutoUpdateForEngine(t, db, tc.name))
				if got := latestVersion(t, db); got != DatabaseVersion {
					t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
				}
				assertHotPathIndexes(t, db, true)
				mustNoError(t, ensureHotPathIndexes(db, DatabaseVersion))
			})
		})
	}
}
