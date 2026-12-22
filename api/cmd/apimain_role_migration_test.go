package main

import (
	"os"
	"path/filepath"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// legacyIsAdminUser is the pre-309 users table shape: the single admin flag.
type legacyIsAdminUser struct {
	Id       uint `gorm:"primaryKey"`
	Username string
	IsAdmin  bool
}

func (legacyIsAdminUser) TableName() string { return "users" }

// TestUserRoleMigrationReplacesIsAdmin runs the real schema-migration gate on a
// legacy users table: former admins must keep admin, everyone else becomes
// self-service, and the old column must be gone afterwards. The external
// engines come from the same test DSNs as the other migration tests and are
// skipped when those are not configured.
func TestUserRoleMigrationReplacesIsAdmin(t *testing.T) {
	engines := []struct {
		name string
		env  string
		open func(string) gorm.Dialector
	}{
		{"sqlite", "", func(string) gorm.Dialector {
			return sqlite.Open(filepath.Join(t.TempDir(), "role-migration.db"))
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
			dropAllTestTables(t, db)

			if err := db.AutoMigrate(&model.Version{}, &legacyIsAdminUser{}); err != nil {
				t.Fatalf("create legacy tables: %v", err)
			}
			legacy := []legacyIsAdminUser{
				{Username: "admin", IsAdmin: true},
				{Username: "ordinary", IsAdmin: false},
				{Username: "second-admin", IsAdmin: true},
			}
			for i := range legacy {
				if err := db.Create(&legacy[i]).Error; err != nil {
					t.Fatalf("seed legacy user: %v", err)
				}
			}

			if err := migrateSchemaAndRecordVersion(db, DatabaseVersion, func(db *gorm.DB) error {
				return db.AutoMigrate(&model.User{})
			}); err != nil {
				t.Fatalf("migrateSchemaAndRecordVersion() error = %v", err)
			}

			if db.Migrator().HasColumn(&model.User{}, "is_admin") {
				t.Fatal("legacy is_admin column remains after migration")
			}
			for _, tc := range []struct {
				username string
				want     model.Role
			}{
				{"admin", model.RoleAdmin},
				{"ordinary", model.RoleSelfService},
				{"second-admin", model.RoleAdmin},
			} {
				var got model.User
				if err := db.Where("username = ?", tc.username).First(&got).Error; err != nil {
					t.Fatalf("read migrated %s: %v", tc.username, err)
				}
				if got.Role != tc.want {
					t.Fatalf("%s role = %q, want %q", tc.username, got.Role, tc.want)
				}
			}
			if got := latestVersion(t, db); got != DatabaseVersion {
				t.Fatalf("recorded version = %d, want %d", got, DatabaseVersion)
			}
			// A retry after the version row exists must not touch anything: the
			// legacy column is gone, so the step is skipped.
			if err := migrateUserRoles(db, DatabaseVersion); err != nil {
				t.Fatalf("repeat role migration: %v", err)
			}
		})
	}
}
