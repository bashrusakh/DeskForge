package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func mustNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func prepareIsolatedStartup(t *testing.T, seed func(*gorm.DB)) string {
	t.Helper()
	root := t.TempDir()
	resources, err := filepath.Abs(filepath.Join("..", "resources"))
	mustNoError(t, err)
	mustNoError(t, os.MkdirAll(filepath.Join(root, "data"), 0700))
	if seed != nil {
		db, err := gorm.Open(sqlite.Open(filepath.Join(root, "data", "rustdeskapi.db")), &gorm.Config{})
		mustNoError(t, err)
		seed(db)
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
	configPath := filepath.Join(root, "config.yaml")
	configYAML := fmt.Sprintf("gorm:\n  type: sqlite\n  max-idle-conns: 1\n  max-open-conns: 1\ngin:\n  resources-path: %q\nlogger:\n  level: error\njwt:\n  key: test-jwt-key\nrustdesk:\n  key-file: %q\n",
		resources, filepath.Join(root, "missing.pub"))
	mustNoError(t, os.WriteFile(configPath, []byte(configYAML), 0600))

	previousDB, previousLogger, previousConfig := global.DB, global.Logger, global.Config
	previousConfigPath := global.ConfigPath
	previousJwt, previousLock := global.Jwt, global.Lock
	previousLocalizer, previousValidator := global.Localizer, global.Validator
	previousServiceConfig, previousServiceDB := service.Config, service.DB
	previousServiceLogger, previousServiceJwt := service.Logger, service.Jwt
	previousServiceLock, previousServiceAll := service.Lock, service.AllService
	t.Cleanup(func() {
		if global.DB != nil && global.DB != previousDB {
			if sqlDB, err := global.DB.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
		viper.Reset()
		global.DB, global.Logger, global.Config = previousDB, previousLogger, previousConfig
		global.ConfigPath = previousConfigPath
		global.Jwt, global.Lock = previousJwt, previousLock
		global.Localizer, global.Validator = previousLocalizer, previousValidator
		service.New(previousServiceConfig, previousServiceDB, previousServiceLogger, previousServiceJwt, previousServiceLock)
		service.AllService = previousServiceAll
		rootCmd.SetArgs(nil)
	})
	t.Setenv("SECRET_ENCRYPTION_KEY", "")
	t.Setenv("DESKFORGE_DOMAIN", "")
	t.Setenv("DESKFORGE_WS_PROXY", "")
	t.Setenv("DESKFORGE_MANAGED_API", "")
	t.Setenv("DESKFORGE_NATIVE_STARTUP", "")
	viper.Reset()
	t.Chdir(root)
	return configPath
}

func countCredentialMigrationMarkers(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	// Count only the credential migration's marker: other one-time data
	// migrations (for example the peer GUID projection) share the table.
	mustNoError(t, db.Model(&model.DataMigration{}).
		Where("name = ?", "legacy-credentials-v1").Count(&count).Error)
	return count
}

// migrationMarkerNames snapshots every completed one-time data migration so a
// restart can be checked for rewrites without hard-coding the current set.
func migrationMarkerNames(t *testing.T, db *gorm.DB) string {
	t.Helper()
	var names []string
	mustNoError(t, db.Model(&model.DataMigration{}).Order("name").Pluck("name", &names).Error)
	return strings.Join(names, ",")
}

func rawCredentialColumn(t *testing.T, db *gorm.DB, table, column string, id uint) string {
	t.Helper()
	var value string
	mustNoError(t, db.Table(table).Select(column).Where("id = ?", id).Row().Scan(&value))
	return value
}

func TestFreshInstallCompletesCredentialMigration(t *testing.T) {
	global.ConfigPath = prepareIsolatedStartup(t, nil)
	mustNoError(t, InitGlobal(false))
	var latest model.Version
	mustNoError(t, global.DB.Last(&latest).Error)
	if latest.Version != DatabaseVersion {
		t.Fatalf("latest database version = %d, want %d", latest.Version, DatabaseVersion)
	}
	if countCredentialMigrationMarkers(t, global.DB) != 0 {
		t.Fatal("schema initialization recorded credential migration completion")
	}
	mustNoError(t, service.MigrateLegacyCredentials(global.DB))
	if countCredentialMigrationMarkers(t, global.DB) != 1 {
		t.Fatal("credential migration did not record completion")
	}
	var admin model.User
	mustNoError(t, global.DB.Where("username = ?", "admin").First(&admin).Error)
}

func TestDatabaseAutoUpdateVersion290CredentialMigration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		legacy bool
	}{
		{"uncompleted legacy migration", true},
		{"already migrated", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
			var db *gorm.DB
			var seededToken string
			mustNoError(t, runStartupGate(t, func(seeded *gorm.DB) {
				db = seeded
				mustNoError(t, seeded.AutoMigrate(&model.Version{}, &model.GithubBuildConfig{}))
				mustNoError(t, seeded.Create(&model.Version{Version: 290}).Error)
				seededToken = "legacy-pat"
				if !tc.legacy {
					var err error
					seededToken, err = utils.EncryptSecret("existing-pat")
					mustNoError(t, err)
				}
				mustNoError(t, seeded.Session(&gorm.Session{SkipHooks: true}).
					Create(&model.GithubBuildConfig{Token: seededToken}).Error)
			}))
			var latest model.Version
			mustNoError(t, db.Last(&latest).Error)
			if latest.Version != DatabaseVersion || !db.Migrator().HasTable(&model.DataMigration{}) {
				t.Fatal("schema migration did not upgrade version and create marker table")
			}
			if rawCredentialColumn(t, db, "github_build_configs", "token", 1) != seededToken ||
				countCredentialMigrationMarkers(t, db) != 0 {
				t.Fatal("schema migration applied credential conversion or recorded completion")
			}
			mustNoError(t, service.MigrateLegacyCredentials(db))
			migrated := rawCredentialColumn(t, db, "github_build_configs", "token", 1)
			if tc.legacy && (!utils.IsEncryptedSecret(migrated) || migrated == seededToken) {
				t.Fatal("legacy credential was not encrypted")
			}
			if !tc.legacy && migrated != seededToken {
				t.Fatal("idempotent migration changed existing ciphertext")
			}
			if countCredentialMigrationMarkers(t, db) != 1 {
				t.Fatal("credential migration did not record completion")
			}
			t.Setenv(utils.SecretEncryptionKeyEnv, "")
			mustNoError(t, service.MigrateLegacyCredentials(db))
			if rawCredentialColumn(t, db, "github_build_configs", "token", 1) != migrated {
				t.Fatal("completed migration rescanned or changed stored ciphertext")
			}
		})
	}
}

func TestRecoveryCommandSkipsBlockedCredentialMigration(t *testing.T) {
	configPath := prepareIsolatedStartup(t, func(db *gorm.DB) {
		mustNoError(t, db.AutoMigrate(&model.Version{}, &model.GithubBuildConfig{}, &model.ProductSetting{}))
		mustNoError(t, db.Create(&model.Version{Version: 290}).Error)
		raw := db.Session(&gorm.Session{SkipHooks: true})
		mustNoError(t, raw.Create(&model.GithubBuildConfig{Token: "legacy-pat"}).Error)
		mustNoError(t, raw.Create(&model.ProductSetting{Name: "ldap.bind-password", Value: "enc:v1:not-valid"}).Error)
	})
	rootCmd.SetArgs([]string{"--config", configPath, "reset-product-setting", "all"})
	mustNoError(t, rootCmd.Execute())
	if countCredentialMigrationMarkers(t, global.DB) != 0 ||
		rawCredentialColumn(t, global.DB, "github_build_configs", "token", 1) != "legacy-pat" {
		t.Fatal("recovery command applied or changed credential migration data")
	}
	var settings int64
	mustNoError(t, global.DB.Model(&model.ProductSetting{}).Count(&settings).Error)
	if settings != 0 {
		t.Fatal("recovery command did not reset product settings")
	}
	var latest model.Version
	mustNoError(t, global.DB.Last(&latest).Error)
	if latest.Version != DatabaseVersion {
		t.Fatal("recovery command did not complete schema upgrade")
	}
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	mustNoError(t, service.MigrateLegacyCredentials(global.DB))
	if countCredentialMigrationMarkers(t, global.DB) != 1 ||
		!utils.IsEncryptedSecret(rawCredentialColumn(t, global.DB, "github_build_configs", "token", 1)) {
		t.Fatal("server startup retry did not complete credential migration")
	}
}
