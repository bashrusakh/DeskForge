package service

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

func TestGetOauthProvidersFiltersLegacyRowsAcrossEngines(t *testing.T) {
	engines := []struct {
		name, env string
		open      func(*testing.T, string) gorm.Dialector
	}{
		{"sqlite", "", func(t *testing.T, _ string) gorm.Dialector {
			return sqlite.Open(filepath.Join(t.TempDir(), "oauth-visibility.db"))
		}},
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(_ *testing.T, dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", func(_ *testing.T, dsn string) gorm.Dialector { return postgres.Open(dsn) }},
	}
	for _, engine := range engines {
		t.Run(engine.name, func(t *testing.T) {
			dsn := ""
			if engine.env != "" {
				dsn = os.Getenv(engine.env)
				if dsn == "" {
					t.Skip("external test database not configured")
				}
			}
			db, err := gorm.Open(engine.open(t, dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent), DisableForeignKeyConstraintWhenMigrating: true})
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = sqlDB.Close() })
			if engine.name != "sqlite" && db.Migrator().HasTable(&model.Oauth{}) {
				if err := db.Migrator().DropTable(&model.Oauth{}); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.AutoMigrate(&model.Oauth{}); err != nil {
				t.Fatal(err)
			}
			previousDB := DB
			DB = db
			t.Cleanup(func() { DB = previousDB })
			rows := []model.Oauth{
				{Op: model.OauthTypeWebauth, OauthType: model.OauthTypeOidc},
				{Op: " WebAuth ", OauthType: model.OauthTypeOidc},
				{Op: "legacy-webauth-type", OauthType: model.OauthTypeWebauth},
				{Op: "legacy-invalid-type", OauthType: "unsupported"},
				{Op: "legacy-empty-type", OauthType: ""},
				{Op: model.OauthTypeGithub, OauthType: model.OauthTypeGithub},
			}
			if err := db.Create(&rows).Error; err != nil {
				t.Fatal(err)
			}
			got, err := (&OauthService{}).GetOauthProviders()
			if err != nil || len(got) != 1 || got[0] != model.OauthTypeGithub {
				t.Fatalf("%s providers = %#v err=%v, want [github]", engine.name, got, err)
			}
			var stored int64
			if err := db.Model(&model.Oauth{}).Count(&stored).Error; err != nil || stored != int64(len(rows)) {
				t.Fatalf("%s stored rows = %d err=%v, want %d", engine.name, stored, err, len(rows))
			}
		})
	}
}
