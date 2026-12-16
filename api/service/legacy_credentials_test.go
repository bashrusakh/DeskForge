package service

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func newCredentialMigrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	return newSecretPersistenceDB(t, &model.GithubBuildConfig{}, &model.Oauth{},
		&model.CustomBuild{}, &model.CustomPreset{}, &model.User{}, &model.UserToken{},
		&model.ProductSetting{}, &model.DataMigration{})
}

func credentialMigrationMarkerCount(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.DataMigration{}).Count(&count).Error; err != nil {
		t.Fatal("count credential migration markers")
	}
	return count
}

func TestMigrateLegacyCredentialsMixedRowsAndRestart(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "original-installation-key")
	db := newCredentialMigrationDB(t)
	encrypted, err := utils.EncryptSecret("existing-payload")
	if err != nil {
		t.Fatal(err)
	}
	seed, err := utils.EncryptSecret("existing-mfa-seed")
	if err != nil {
		t.Fatal(err)
	}
	ldap, err := utils.EncryptSecret(`"existing-bind-password"`)
	if err != nil {
		t.Fatal(err)
	}
	legacyJSON := `{"permanent_password":"legacy-secret","custom_txt":"opaque-old-value"}`
	canonicalJSON := `{"enable_audio":true}`
	raw := db.Session(&gorm.Session{SkipHooks: true})
	for _, record := range []any{
		&model.GithubBuildConfig{IdModel: model.IdModel{Id: 1}, Token: "legacy-pat", PayloadKey: encrypted},
		&model.Oauth{Op: "github", ClientSecret: "legacy-oauth"},
		&model.CustomBuild{CustomJson: legacyJSON},
		&model.CustomBuild{CustomJson: canonicalJSON},
		&model.CustomPreset{UserId: 1, Name: "legacy", CustomJson: legacyJSON},
		&model.User{Username: "existing", MFASecret: seed, MFARecovery: "existing-digests"},
		&model.UserToken{UserId: 1, Token: "existing-session"},
		&model.ProductSetting{Name: "ldap.bind-password", Value: ldap},
	} {
		if err := raw.Create(record).Error; err != nil {
			t.Fatal("seed migration fixture")
		}
	}
	if err := db.First(&model.GithubBuildConfig{}, 1).Error; err == nil {
		t.Fatal("legacy plaintext read before migration succeeded")
	}
	if err := MigrateLegacyCredentials(db); err != nil {
		t.Fatal(err)
	}
	tokenBefore := readCredentialColumn(t, db, "github_build_configs", "token", 1)
	customBefore := readCredentialColumn(t, db, "custom_builds", "custom_json", 1)
	oauthBefore := readCredentialColumn(t, db, "oauths", "client_secret", 1)
	for _, stored := range []string{tokenBefore, customBefore, oauthBefore, readCredentialColumn(t, db, "custom_presets", "custom_json", 1)} {
		if !utils.IsEncryptedSecret(stored) {
			t.Fatal("legacy secret was not encrypted")
		}
	}
	if err := MigrateLegacyCredentials(db); err != nil {
		t.Fatal(err)
	}
	if got := credentialMigrationMarkerCount(t, db); got != 1 {
		t.Fatalf("completion markers = %d, want 1", got)
	}
	if tokenBefore != readCredentialColumn(t, db, "github_build_configs", "token", 1) ||
		customBefore != readCredentialColumn(t, db, "custom_builds", "custom_json", 1) ||
		oauthBefore != readCredentialColumn(t, db, "oauths", "client_secret", 1) ||
		encrypted != readCredentialColumn(t, db, "github_build_configs", "payload_key", 1) ||
		canonicalJSON != readCredentialColumn(t, db, "custom_builds", "custom_json", 2) ||
		seed != readCredentialColumn(t, db, "users", "mfa_secret", 1) ||
		"existing-digests" != readCredentialColumn(t, db, "users", "mfa_recovery", 1) ||
		"existing-session" != readCredentialColumn(t, db, "user_tokens", "token", 1) {
		t.Fatal("migration changed existing ciphertext, nonsecret JSON, MFA state or session")
	}
	var setting model.ProductSetting
	if err := db.First(&setting, "name = ?", "ldap.bind-password").Error; err != nil || setting.Value != ldap {
		t.Fatal("migration changed LDAP override")
	}
	var cfg model.GithubBuildConfig
	var oauth model.Oauth
	var build model.CustomBuild
	var preset model.CustomPreset
	if db.First(&cfg, 1).Error != nil || cfg.Token != "legacy-pat" || cfg.PayloadKey != "existing-payload" ||
		db.First(&oauth, 1).Error != nil || oauth.ClientSecret != "legacy-oauth" ||
		db.First(&build, 1).Error != nil || build.CustomJson != legacyJSON ||
		db.First(&preset, 1).Error != nil || preset.CustomJson != legacyJSON {
		t.Fatal("migration lost a credential or changed legacy JSON")
	}
	// A completed migration must short-circuit before touching stored
	// credentials, even when the key is absent and a row would fail a scan.
	t.Setenv(utils.SecretEncryptionKeyEnv, "")
	if err := db.Table("github_build_configs").Where("id = ?", 1).
		UpdateColumn("token", "late-plaintext").Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyCredentials(db); err != nil {
		t.Fatalf("completed migration rescanned credentials: %v", err)
	}
	if readCredentialColumn(t, db, "github_build_configs", "token", 1) != "late-plaintext" ||
		credentialMigrationMarkerCount(t, db) != 1 {
		t.Fatal("completed migration rescanned or changed stored credentials")
	}
}

func TestMigrateLegacyCredentialsFailuresRollback(t *testing.T) {
	for _, name := range []string{"missing key", "wrong key", "malformed ciphertext", "malformed custom JSON", "unknown encoding", "plaintext MFA", "plaintext LDAP", "database failure"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(utils.SecretEncryptionKeyEnv, "original")
			db := newCredentialMigrationDB(t)
			raw := db.Session(&gorm.Session{SkipHooks: true})
			cfg := &model.GithubBuildConfig{Token: "legacy-pat"}
			if err := raw.Create(cfg).Error; err != nil {
				t.Fatal("seed legacy credential")
			}
			var build string
			switch name {
			case "missing key":
				t.Setenv(utils.SecretEncryptionKeyEnv, "")
			case "wrong key":
				var err error
				build, err = utils.EncryptSecret(`{"permanent_password":"secret"}`)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv(utils.SecretEncryptionKeyEnv, "wrong")
			case "malformed ciphertext":
				build = "enc:v1:not-valid"
			case "malformed custom JSON":
				build = "not-valid-json-secret"
			case "unknown encoding":
				build = "enc:v2:unknown"
			case "plaintext MFA":
				if err := raw.Create(&model.User{Username: "bad", MFASecret: "bad-mfa-secret"}).Error; err != nil {
					t.Fatal("seed MFA")
				}
			case "plaintext LDAP":
				if err := raw.Create(&model.ProductSetting{Name: "ldap.bind-password", Value: "bad-ldap-secret"}).Error; err != nil {
					t.Fatal("seed LDAP")
				}
			case "database failure":
				if err := db.Exec("CREATE TRIGGER reject_marker BEFORE INSERT ON data_migrations BEGIN SELECT RAISE(ABORT, 'database failure'); END").Error; err != nil {
					t.Fatal(err)
				}
				build = `{"permanent_password":"secret"}`
			}
			if build != "" {
				if err := raw.Create(&model.CustomBuild{CustomJson: build}).Error; err != nil {
					t.Fatal("seed invalid build")
				}
			}
			err := MigrateLegacyCredentials(db)
			if err == nil || strings.Contains(err.Error(), "legacy-pat") ||
				strings.Contains(err.Error(), "bad-mfa-secret") || strings.Contains(err.Error(), "bad-ldap-secret") ||
				strings.Contains(err.Error(), "not-valid-json-secret") {
				t.Fatal("migration did not return a redacted failure")
			}
			if name == "missing key" {
				var keyErr *utils.SecretEncryptionKeyError
				if !errors.As(err, &keyErr) {
					t.Fatal("missing key did not return typed error")
				}
			}
			if readCredentialColumn(t, db, "github_build_configs", "token", cfg.Id) != "legacy-pat" {
				t.Fatal("failed migration partially committed")
			}
			if build != "" && readCredentialColumn(t, db, "custom_builds", "custom_json", 1) != build {
				t.Fatal("failed migration changed stored build")
			}
			if got := credentialMigrationMarkerCount(t, db); got != 0 {
				t.Fatalf("failed migration recorded %d completion marker(s)", got)
			}
			if name != "database failure" {
				return
			}
			if err := db.Exec("DROP TRIGGER reject_marker").Error; err != nil {
				t.Fatal(err)
			}
			if err := MigrateLegacyCredentials(db); err != nil {
				t.Fatalf("retry after rollback failed: %v", err)
			}
			if stored := readCredentialColumn(t, db, "github_build_configs", "token", cfg.Id); !utils.IsEncryptedSecret(stored) {
				t.Fatal("retry did not encrypt the legacy credential")
			}
			if stored := readCredentialColumn(t, db, "custom_builds", "custom_json", 1); !utils.IsEncryptedSecret(stored) {
				t.Fatal("retry did not encrypt the legacy custom JSON")
			}
			if got := credentialMigrationMarkerCount(t, db); got != 1 {
				t.Fatalf("completion markers = %d, want 1 after retry", got)
			}
		})
	}
}

func TestMigrateLegacyCredentialsEmptyWithoutKey(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "")
	db := newCredentialMigrationDB(t)
	if err := db.Create(&model.CustomBuild{CustomJson: `{"enable_audio":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigrateLegacyCredentials(db); err != nil {
		t.Fatal(err)
	}
}

func readCredentialColumn(t *testing.T, db *gorm.DB, table, column string, id uint) string {
	t.Helper()
	var value string
	if err := db.Table(table).Select(column).Where("id = ?", id).Row().Scan(&value); err != nil {
		t.Fatal("read credential fixture")
	}
	return value
}

// Exercise a page boundary and legacy values that cannot be classified as
// canonical non-secret JSON, without losing their original representation.
func TestMigrateLegacyCredentialsMultipleBatches(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db := newCredentialMigrationDB(t)
	const legacy = `{"permanent_password":"first","permanent_password":""}`
	for i := 0; i < 130; i++ {
		if err := db.Session(&gorm.Session{SkipHooks: true}).Create(&model.CustomBuild{CustomJson: legacy}).Error; err != nil {
			t.Fatal("seed batch")
		}
	}
	if err := MigrateLegacyCredentials(db); err != nil {
		t.Fatal(err)
	}
	for i := uint(1); i <= 130; i++ {
		stored := readCredentialColumn(t, db, "custom_builds", "custom_json", i)
		plain, err := utils.DecryptSecret(stored)
		if err != nil || plain != legacy {
			t.Fatalf("batch row %d not preserved", i)
		}
	}
}
