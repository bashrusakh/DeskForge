package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// TestSoftwareReleaseTableMigratesThroughStartupGate runs the production
// startup migration gate on installations that predate the approved
// software-release table. Schema 309 adds software_releases with its unique
// (channel, platform) identity and no data transform, so existing installations
// keep their behavior until an administrator approves a release. MySQL is
// included because assets_json holds up to 4 MiB and must migrate to LONGTEXT
// rather than the 64 KiB TEXT default.
func TestSoftwareReleaseTableMigratesThroughStartupGate(t *testing.T) {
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
			if err != nil {
				t.Fatalf("get %s handle: %v", tc.name, err)
			}
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = sqlDB.Close() })

			dropAllTestTables(t, db)
			if err := db.AutoMigrate(&model.Version{}); err != nil {
				t.Fatalf("create legacy schema: %v", err)
			}
			if err := db.Create(&model.Version{Version: DatabaseVersion - 1}).Error; err != nil {
				t.Fatalf("seed legacy version: %v", err)
			}
			if db.Migrator().HasTable(&model.SoftwareRelease{}) {
				t.Fatal("software_releases table exists before the startup gate")
			}

			if err := runDatabaseAutoUpdateForEngine(t, db, tc.name); err != nil {
				t.Fatalf("startup migration: %v", err)
			}
			if got := latestVersion(t, db); got != DatabaseVersion {
				t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
			}
			if !db.Migrator().HasTable(&model.SoftwareRelease{}) {
				t.Fatal("software_releases table was not created")
			}
			for _, column := range []string{
				"id", "channel", "platform", "app_name", "preset_id", "settings_fingerprint",
				"build_id", "version", "published_digest", "assets_json", "state",
				"approved_by_user_id", "approved_at", "revoked_by_user_id", "revoked_at",
				"revoke_reason", "created_at", "updated_at",
			} {
				if !db.Migrator().HasColumn(&model.SoftwareRelease{}, column) {
					t.Fatalf("software_releases is missing column %q", column)
				}
			}
			if !db.Migrator().HasIndex(&model.SoftwareRelease{}, model.SoftwareReleaseChannelIndex) {
				t.Fatal("software_releases is missing the channel/platform index")
			}
			columnTypes, err := db.Migrator().ColumnTypes(&model.SoftwareRelease{})
			if err != nil {
				t.Fatalf("read column types: %v", err)
			}
			assetsType := ""
			for _, column := range columnTypes {
				if column.Name() == "assets_json" {
					assetsType = strings.ToLower(column.DatabaseTypeName())
				}
			}
			if tc.name == "mysql" {
				if assetsType != "longtext" {
					t.Fatalf("assets_json column type = %q, want longtext on mysql", assetsType)
				}
			} else if !strings.Contains(assetsType, "text") {
				t.Fatalf("assets_json column type = %q, want a text type", assetsType)
			}

			row := &model.SoftwareRelease{
				Channel: "ChannelStable0001", Platform: "windows", BuildId: 7,
				AssetsJSON: "[]", State: model.SoftwareReleaseStateActive,
			}
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("insert release after migration: %v", err)
			}
			if err := db.Create(&model.SoftwareRelease{Channel: "ChannelStable0001", Platform: "windows"}).Error; err == nil {
				t.Fatal("a second release for the same channel and platform was accepted")
			}
			if err := db.Create(&model.SoftwareRelease{Channel: "ChannelStable0001", Platform: "linux"}).Error; err != nil {
				t.Fatalf("a release for another platform was rejected: %v", err)
			}
			var saved model.SoftwareRelease
			if err := db.First(&saved, row.Id).Error; err != nil {
				t.Fatalf("read release after migration: %v", err)
			}
			if saved.Channel != "ChannelStable0001" || saved.State != model.SoftwareReleaseStateActive {
				t.Fatalf("release after migration = %+v", saved)
			}
		})
	}
}
