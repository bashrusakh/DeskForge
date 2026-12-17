package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

func TestProductChangeRequiresCurrentAdminRecentSessionAndAtomicAudit(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ProductSetting{}, &model.User{}, &model.UserToken{}, &model.ServerCmdAudit{}); err != nil { t.Fatal(err) }
	baseline := config.Config{Admin: config.Admin{Title: "Fallback"}}
	s := NewProductSettings(db, baseline, func(string) string { return "" })
	cfg := baseline
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	admin, ordinary := true, false
	for _, user := range []*model.User{
		{IdModel: model.IdModel{Id: 1}, Username: "admin", IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE},
		{IdModel: model.IdModel{Id: 2}, Username: "ordinary", IsAdmin: &ordinary, Status: model.COMMON_STATUS_ENABLE},
	} {
		if err := db.Create(user).Error; err != nil { t.Fatal(err) }
	}
	now := time.Now()
	for _, session := range []model.UserToken{
		{UserId: 1, Token: "fresh", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Unix()},
		{UserId: 1, Token: "old", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Add(-time.Hour).Unix()},
		{UserId: 1, Token: "expired", ExpiredAt: now.Add(-time.Second).Unix(), AuthenticatedAt: now.Unix()},
		{UserId: 2, Token: "ordinary", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Unix()},
	} {
		if err := db.Create(&session).Error; err != nil { t.Fatal(err) }
	}
	for _, tc := range []struct {
		id uint
		token string
		want error
	}{
		{1, "old", ErrRecentLogin}, {1, "expired", ErrRecentLogin},
		{1, "missing", ErrRecentLogin}, {2, "ordinary", ErrProductSettingDenied},
	} {
		if err := s.Change(tc.id, tc.token, "192.0.2.1", "admin.title", json.RawMessage(`"New title"`), false); !errors.Is(err, tc.want) {
			t.Fatalf("unexpected authorization result: %v", err)
		}
	}
	t.Setenv("SECRET_ENCRYPTION_KEY", "")
	if err := s.Change(1, "fresh", "192.0.2.1", "app.require-admin-mfa", json.RawMessage(`true`), false); !errors.Is(err, ErrProductSettingInvalid) { t.Fatalf("MFA without encryption key: %v", err) }
	if err := s.Change(1, "fresh", "192.0.2.1", "admin.title", json.RawMessage(`"New title"`), false); err != nil { t.Fatal(err) }
	if cfg.Admin.Title != "Fallback" { t.Fatal("write changed running configuration") }
	var audit []model.ServerCmdAudit
	if err := db.Find(&audit).Error; err != nil { t.Fatal(err) }
	if len(audit) != 1 || audit[0].UserId != 1 || !strings.Contains(audit[0].Params, "admin.title") ||
		strings.Contains(audit[0].Params, "New title") || strings.Contains(audit[0].Params, "fresh") {
		t.Fatalf("unexpected audit records: %+v", audit)
	}
	if err := db.Migrator().DropTable(&model.ServerCmdAudit{}); err != nil { t.Fatal(err) }
	if err := s.Change(1, "fresh", "192.0.2.1", "admin.title", nil, true); err == nil { t.Fatal("reset succeeded without audit") }
	var row model.ProductSetting
	if err := db.First(&row, "name = ?", "admin.title").Error; err != nil || row.Value != `"New title"` { t.Fatalf("audit failure did not roll back reset: %+v %v", row, err) }
	if err := db.AutoMigrate(&model.ServerCmdAudit{}); err != nil { t.Fatal(err) }
	if err := s.Change(1, "fresh", "192.0.2.1", "admin.title", nil, true); err != nil { t.Fatal(err) }
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.Admin.Title != "Fallback" { t.Fatal("reset did not restore fallback") }
	if err := db.Model(&model.User{}).Where("id = ?", 1).Update("is_admin", false).Error; err != nil { t.Fatal(err) }
	if err := s.Change(1, "fresh", "192.0.2.1", "admin.title", json.RawMessage(`"Denied"`), false); !errors.Is(err, ErrProductSettingDenied) { t.Fatalf("demoted admin retained write access: %v", err) }
}
