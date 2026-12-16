package service

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

func TestManagedProductRestartRequiresPendingAuditedFreshAdmin(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.ProductSetting{}, &model.User{}, &model.UserToken{}, &model.ServerCmdAudit{}); err != nil { t.Fatal(err) }
	admin := true
	u := model.User{Username: "admin", IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(&u).Error; err != nil { t.Fatal(err) }
	now := time.Now()
	if err := db.Create(&model.UserToken{UserId:u.Id, Token:"fresh", ExpiredAt:now.Add(time.Hour).Unix(), AuthenticatedAt:now.Unix()}).Error; err != nil { t.Fatal(err) }
	baseline := config.Config{Admin:config.Admin{Title:"Original"}}
	s := NewProductSettings(db, baseline, func(k string) string { if k == "DESKFORGE_MANAGED_API" { return "1" }; return "" })
	cfg := baseline
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if err := s.RequestRestart(u.Id, "fresh", "127.0.0.1"); !errors.Is(err, ErrProductNoChanges) { t.Fatalf("no changes: %v",err) }
	if err := s.Change(u.Id, "fresh", "127.0.0.1", "admin.title", json.RawMessage(`"New"`), false); err != nil { t.Fatal(err) }
	if err := s.RequestRestart(u.Id, "missing", "127.0.0.1"); !errors.Is(err, ErrRecentLogin) { t.Fatalf("missing session: %v",err) }
	select { case <-s.RestartSignal(): t.Fatal("unauthorized restart"); default: }
	if err := s.RequestRestart(u.Id, "fresh", "127.0.0.1"); err != nil { t.Fatal(err) }
	select { case <-s.RestartSignal(): default: t.Fatal("no restart signal") }
	if err := s.Change(u.Id, "fresh", "127.0.0.1", "admin.title", nil, true); !errors.Is(err, ErrProductRestartPending) { t.Fatalf("write during restart: %v",err) }
	if cfg.Admin.Title != "Original" { t.Fatal("running configuration changed") }
	var count int64
	if err := db.Model(&model.ServerCmdAudit{}).Count(&count).Error; err != nil || count != 2 { t.Fatalf("audit count: %d %v",count,err) }
}
