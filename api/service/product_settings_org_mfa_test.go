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
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

func TestOrgAdminMFAProductSettingFlagGateMutationAndAudit(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ProductSetting{}, &model.User{}, &model.UserToken{}, &model.ServerCmdAudit{}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []*model.User{
		{IdModel: model.IdModel{Id: 1}, Username: "admin", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE},
		{IdModel: model.IdModel{Id: 2}, Username: "ordinary", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE},
	} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for _, session := range []model.UserToken{
		{UserId: 1, Token: "fresh", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Unix()},
		{UserId: 1, Token: "old", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Add(-time.Hour).Unix()},
		{UserId: 2, Token: "ordinary", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Unix()},
	} {
		if err := db.Create(&session).Error; err != nil {
			t.Fatal(err)
		}
	}
	previousConfig, previousGlobal := Config, global.Config
	t.Cleanup(func() { Config, global.Config = previousConfig, previousGlobal })

	t.Setenv("SECRET_ENCRYPTION_KEY", "test-secret")
	offBaseline := config.Config{App: config.App{OrganizationsEnabled: false}}
	global.Config = offBaseline
	Config = &global.Config
	off := NewProductSettings(db, offBaseline, func(string) string { return "" })
	offCfg := offBaseline
	if err := off.Apply(&offCfg); err != nil {
		t.Fatal(err)
	}
	offStatus, err := off.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range offStatus {
		if row.Name == "app.require-org-admin-mfa" {
			t.Fatal("flag-off status exposed the organization MFA setting")
		}
	}
	offJSON, err := json.Marshal(offStatus)
	if err != nil || strings.Contains(string(offJSON), "app.require-org-admin-mfa") {
		t.Fatalf("flag-off status JSON exposed organization MFA: %s (%v)", offJSON, err)
	}
	if err := off.Change(1, "fresh", "192.0.2.1", "app.require-org-admin-mfa", json.RawMessage(`true`), false); !errors.Is(err, ErrProductSettingInvalid) {
		t.Fatalf("flag-off change error = %v", err)
	}
	if err := off.Save("app.require-org-admin-mfa", json.RawMessage(`true`)); err == nil {
		t.Fatal("flag-off save accepted the organization MFA setting")
	}
	if err := off.Reset("app.require-org-admin-mfa"); err == nil {
		t.Fatal("flag-off reset accepted the organization MFA setting")
	}

	onBaseline := config.Config{App: config.App{OrganizationsEnabled: true}}
	global.Config = onBaseline
	Config = &global.Config
	on := NewProductSettings(db, onBaseline, func(string) string { return "" })
	onCfg := onBaseline
	if err := on.Apply(&onCfg); err != nil {
		t.Fatal(err)
	}
	status, err := on.Status()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range status {
		if row.Name != "app.require-org-admin-mfa" {
			continue
		}
		found = true
		if row.Group != "security" || row.Environment != "RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA" ||
			row.Value != false || row.Source != "default" || row.Fallback != false ||
			row.Locked || row.Secret || row.Redacted {
			t.Fatalf("organization MFA catalog row = %+v", row)
		}
	}
	if !found {
		t.Fatal("flag-on status omitted the organization MFA setting")
	}
	onJSON, err := json.Marshal(status)
	if err != nil || !strings.Contains(string(onJSON), "app.require-org-admin-mfa") ||
		!strings.Contains(string(onJSON), `"environment":"RUSTDESK_API_APP_REQUIRE_ORG_ADMIN_MFA"`) {
		t.Fatalf("flag-on status JSON omitted organization MFA: %s (%v)", onJSON, err)
	}
	if err := on.Change(2, "ordinary", "192.0.2.1", "app.require-org-admin-mfa", json.RawMessage(`true`), false); !errors.Is(err, ErrProductSettingDenied) {
		t.Fatalf("non-admin mutation error = %v", err)
	}
	if err := on.Change(1, "old", "192.0.2.1", "app.require-org-admin-mfa", json.RawMessage(`true`), false); !errors.Is(err, ErrRecentLogin) {
		t.Fatalf("stale session mutation error = %v", err)
	}
	t.Setenv("SECRET_ENCRYPTION_KEY", "")
	if err := on.Change(1, "fresh", "192.0.2.1", "app.require-org-admin-mfa", json.RawMessage(`true`), false); !errors.Is(err, ErrProductSettingInvalid) || !strings.Contains(err.Error(), "organization administrator MFA") {
		t.Fatalf("missing encryption key mutation error = %v", err)
	}
	t.Setenv("SECRET_ENCRYPTION_KEY", "test-secret")
	var rows, audits int64
	if err := db.Model(&model.ProductSetting{}).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatalf("rejected mutations persisted rows: %d / %v", rows, err)
	}
	if err := db.Model(&model.ServerCmdAudit{}).Count(&audits).Error; err != nil || audits != 0 {
		t.Fatalf("rejected mutations wrote audits: %d / %v", audits, err)
	}
	if err := on.Change(1, "fresh", "192.0.2.1", "app.require-org-admin-mfa", json.RawMessage(`true`), false); err != nil {
		t.Fatal(err)
	}
	var audit model.ServerCmdAudit
	if err := db.First(&audit).Error; err != nil {
		t.Fatal(err)
	}
	if audit.UserId != 1 || !strings.Contains(audit.Params, "app.require-org-admin-mfa") ||
		strings.Contains(audit.Params, "fresh") || strings.Contains(audit.Params, "192.0.2.1") {
		t.Fatalf("mutation audit = %+v", audit)
	}
	status, err = on.Status()
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, row := range status {
		if row.Name == "app.require-org-admin-mfa" {
			found = true
			if row.Value != false || row.Desired != true || row.DesiredSource != "override" || !row.Saved || !row.Pending {
				t.Fatalf("saved organization MFA row = %+v", row)
			}
		}
	}
	if !found {
		t.Fatal("saved organization MFA row missing")
	}
	if err := on.Apply(&onCfg); err != nil {
		t.Fatal(err)
	}
	if !onCfg.App.RequireOrgAdminMFA {
		t.Fatal("saved organization MFA policy did not apply")
	}
	if err := on.Change(1, "fresh", "192.0.2.1", "app.require-org-admin-mfa", nil, true); err != nil {
		t.Fatal(err)
	}
	if err := on.Apply(&onCfg); err != nil {
		t.Fatal(err)
	}
	if onCfg.App.RequireOrgAdminMFA {
		t.Fatal("reset did not restore the organization MFA fallback")
	}
}
