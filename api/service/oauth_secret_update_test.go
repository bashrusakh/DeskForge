package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestOauthUpdatePreservesRedactedSecret(t *testing.T) {
	t.Setenv("SECRET_ENCRYPTION_KEY", "oauth-test-key")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.Oauth{}); err != nil { t.Fatal(err) }
	previous := DB
	DB = db
	defer func(){ DB = previous }()
	svc := &OauthService{}
	provider := &model.Oauth{OauthType: model.OauthTypeGithub, ClientId: "old", ClientSecret: "original-secret"}
	if err := svc.Create(provider); err != nil { t.Fatal(err) }
	update := &model.Oauth{IdModel: provider.IdModel, OauthType: model.OauthTypeGithub, ClientId: "new"}
	if err := svc.Update(update); err != nil { t.Fatal(err) }
	saved, err := svc.InfoById(provider.Id)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ClientSecret != "original-secret" || saved.ClientId != "new" { t.Fatal("metadata update lost credential") }
	raw, err := json.Marshal(saved)
	if err != nil || strings.Contains(string(raw), "original-secret") { t.Fatal("secret crossed response boundary") }
	update.ClientSecret = "rotated-secret"
	if err := svc.Update(update); err != nil { t.Fatal(err) }
	saved, err = svc.InfoById(provider.Id)
	if err != nil || saved.ClientSecret != "rotated-secret" {
		t.Fatal("secret rotation failed")
	}
	var stored string
	if err := db.Table("oauths").Select("client_secret").Where("id = ?", provider.Id).Row().Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, "enc:v1:") || strings.Contains(stored, "rotated-secret") {
		t.Fatal("OAuth secret is not protected at rest")
	}
}

func TestOauthLookupDistinguishesReadFailures(t *testing.T) {
	t.Setenv("SECRET_ENCRYPTION_KEY", "oauth-test-key")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Oauth{}); err != nil {
		t.Fatal(err)
	}
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
	svc := &OauthService{}
	provider := &model.Oauth{OauthType: model.OauthTypeGithub, ClientId: "client", ClientSecret: "original-secret"}
	if err := svc.Create(provider); err != nil {
		t.Fatal(err)
	}
	if row, err := svc.InfoById(provider.Id + 1); row != nil || !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("missing provider was not distinguished")
	}
	if row, err := svc.InfoByOp("missing"); row != nil || !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("missing provider was not distinguished")
	}
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"missing key", ""},
		{"wrong key", "incorrect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SECRET_ENCRYPTION_KEY", tc.key)
			if row, err := svc.InfoById(provider.Id); row != nil || err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatal("failed decryption was masked or returned partial provider")
			}
			if row, err := svc.InfoByOp(provider.Op); row != nil || err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatal("failed decryption was masked or returned partial provider")
			}
			if err, row, cfg, p := svc.GetOauthConfig(provider.Op); err == nil || err.Error() != "failed to load OAuth provider" || row != nil || cfg != nil || p != nil {
				t.Fatal("OAuth configuration did not fail closed")
			}
			if err, user := svc.Callback("test-code", "", provider.Op, ""); err == nil || user != nil {
				t.Fatal("OAuth callback accepted an unreadable credential")
			}
			if row, err := svc.MetadataById(provider.Id); err != nil || row == nil || row.Id != provider.Id || row.ClientSecret != "" {
				t.Fatal("metadata lookup by ID depended on credentials")
			}
			if row, err := svc.MetadataByOp(provider.Op); err != nil || row == nil || row.Id != provider.Id || row.ClientSecret != "" {
				t.Fatal("metadata lookup by op depended on credentials")
			}
		})
	}
	if err := db.Migrator().DropTable(&model.Oauth{}); err != nil {
		t.Fatal(err)
	}
	if row, err := svc.InfoById(provider.Id); row != nil || err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("database failure was masked")
	}
	if row, err := svc.InfoByOp(provider.Op); row != nil || err == nil || errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("database failure was masked")
	}
}
