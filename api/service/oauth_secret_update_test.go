package service

import (
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/model"
)

func TestOauthUpdatePreservesRedactedSecret(t *testing.T) {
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
	saved := svc.InfoById(provider.Id)
	if saved.ClientSecret != "original-secret" || saved.ClientId != "new" { t.Fatal("metadata update lost credential") }
	raw, err := json.Marshal(saved)
	if err != nil || strings.Contains(string(raw), "original-secret") { t.Fatal("secret crossed response boundary") }
	update.ClientSecret = "rotated-secret"
	if err := svc.Update(update); err != nil { t.Fatal(err) }
	if svc.InfoById(provider.Id).ClientSecret != "rotated-secret" { t.Fatal("secret rotation failed") }
}
