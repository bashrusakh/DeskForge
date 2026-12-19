package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

func TestProductSettingsPrecedenceResetAndRestart(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ProductSetting{}); err != nil { t.Fatal(err) }
	baseline := config.Config{Admin: config.Admin{Title: "ENV title"}, App: config.App{WebClient: 1, ShowSwagger: 1, TokenExpire: time.Hour, RequireAdminMFA: true}}
	env := func(key string) string {
		if key == "RUSTDESK_API_ADMIN_TITLE" { return "ENV title" }
		return ""
	}
	s := NewProductSettings(db, baseline, env)
	cfg := baseline
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	var count int64
	if err := db.Model(&model.ProductSetting{}).Count(&count).Error; err != nil || count != 0 { t.Fatalf("startup imported baseline: %d %v", count, err) }
	if err := s.Save("admin.title", json.RawMessage(`"UI title"`)); err != nil { t.Fatal(err) }
	if err := s.Save("app.require-admin-mfa", json.RawMessage(`false`)); err != nil { t.Fatal(err) }
	if err := s.Save("app.web-client", json.RawMessage(`0`)); err != nil { t.Fatal(err) }
	if err := s.Save("app.show-swagger", json.RawMessage(`0`)); err != nil { t.Fatal(err) }
	if err := s.Save("app.token-expire", json.RawMessage(`"2h"`)); err != nil { t.Fatal(err) }
	if cfg.Admin.Title != "ENV title" || !cfg.App.RequireAdminMFA || cfg.App.WebClient != 1 || cfg.App.ShowSwagger != 1 { t.Fatal("save mutated live configuration") }
	status, err := s.Status()
	if err != nil { t.Fatal(err) }
	if status[0].Source != "env" || status[0].DesiredSource != "override" || !status[0].Pending || status[0].Fallback != "ENV title" { t.Fatalf("unexpected status: %+v", status[0]) }
	// A later restart sees new deployment fallback, but explicit overrides win.
	baseline.Admin.Title = "New ENV title"
	s = NewProductSettings(db, baseline, env)
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.Admin.Title != "UI title" || cfg.App.RequireAdminMFA || cfg.App.WebClient != 0 || cfg.App.ShowSwagger != 0 || cfg.App.TokenExpire != 2*time.Hour { t.Fatalf("overrides not applied") }
	if err := s.Reset("admin.title"); err != nil { t.Fatal(err) }
	if cfg.Admin.Title != "UI title" { t.Fatal("reset mutated live config") }
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.Admin.Title != "New ENV title" { t.Fatal("reset did not restore current fallback") }
	if err := s.Reset("all"); err != nil { t.Fatal(err) }
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if !cfg.App.RequireAdminMFA || cfg.App.WebClient != 1 || cfg.App.ShowSwagger != 1 || cfg.App.TokenExpire != time.Hour { t.Fatal("reset all did not restore defaults") }
}

func TestProductSettingsRejectInvalidAndLockStandalone(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ProductSetting{}); err != nil { t.Fatal(err) }
	baseline := config.Config{Rustdesk: config.Rustdesk{IdServer: "desk.example.org:21116"}, Jwt: config.Jwt{Key: "must-not-be-exposed"}}
	s := NewProductSettings(db, baseline, func(key string) string { if key == "DESKFORGE_DOMAIN" { return "desk.example.org" }; return "" })
	for name, raw := range map[string]string{"rustdesk.id-server": `"another.example.org:21116"`, "jwt.key": `"bad"`, "app.register": `null`, "app.web-client": `2`, "app.show-swagger": `2`, "app.token-expire": `"0s"`, "rustdesk.public-api-server": `"https://user:password@example.org"`} {
		if err := s.Save(name, json.RawMessage(raw)); err == nil { t.Fatalf("accepted %s", name) }
	}
	if err := db.Create(&model.ProductSetting{Name:"rustdesk.id-server", Value:`"old.example.org:21116"`}).Error; err != nil { t.Fatal(err) }
	cfg := baseline
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.Rustdesk.IdServer != baseline.Rustdesk.IdServer { t.Fatal("standalone override bypass") }
	status, err := s.Status()
	if err != nil { t.Fatal(err) }
	if !status[2].Locked || status[2].Source != "deployment" { t.Fatalf("standalone source lost: %+v", status[2]) }
	encoded, err := json.Marshal(status)
	if err != nil { t.Fatal(err) }
	if strings.Contains(string(encoded), "must-not-be-exposed") { t.Fatal("secret leaked in product status") }
	if err := db.Create(&model.ProductSetting{Name:"app.web-client", Value:`"invalid"`}).Error; err != nil { t.Fatal(err) }
	if err := s.Apply(&cfg); err == nil { t.Fatal("invalid stored setting silently ignored") }
	if cfg.Rustdesk.IdServer != baseline.Rustdesk.IdServer { t.Fatal("partial configuration applied") }
	if err := s.Reset("app.web-client"); err != nil { t.Fatal(err) }
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
}

func TestSwaggerProductSettingEnvironmentFallback(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ProductSetting{}); err != nil { t.Fatal(err) }
	baseline := config.Config{App: config.App{ShowSwagger: 0}}
	env := func(key string) string {
		if key == "RUSTDESK_API_APP_SHOW_SWAGGER" { return "0" }
		if key == "DESKFORGE_DOMAIN" { return "desk.example.org" }
		return ""
	}
	s := NewProductSettings(db, baseline, env)
	cfg := baseline
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.App.ShowSwagger != 0 { t.Fatal("explicit disabled fallback lost") }
	if err := s.Save("app.show-swagger", json.RawMessage(`1`)); err != nil { t.Fatal(err) }
	if cfg.App.ShowSwagger != 0 { t.Fatal("save changed active setting") }
	status, err := s.Status()
	if err != nil { t.Fatal(err) }
	found := false
	for _, row := range status {
		if row.Name != "app.show-swagger" { continue }
		found = true
		if row.Locked || !row.Pending || row.Value != 0 || row.Desired != 1 || row.Fallback != 0 || row.FallbackSource != "env" {
			t.Fatalf("unexpected Swagger setting status: %+v", row)
		}
	}
	if !found { t.Fatal("Swagger setting missing") }
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.App.ShowSwagger != 1 { t.Fatal("override did not win") }
	if err := s.Reset("app.show-swagger"); err != nil { t.Fatal(err) }
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.App.ShowSwagger != 0 { t.Fatal("reset did not restore disabled fallback") }
}

// A value from the deployment config file must not be labelled "default":
// the settings page shows the real source of each fallback.
func TestProductSettingsSourceLabels(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&model.ProductSetting{}); err != nil { t.Fatal(err) }

	baseline := config.Config{
		Admin: config.Admin{Title: "FILE title"},
		Gin:   config.Gin{TrustProxy: "10.0.0.0/8"},
		App:   config.App{ShowSwagger: 1},
	}
	env := func(key string) string {
		// Empty variables are absent, like Viper's AutomaticEnv.
		if key == "RUSTDESK_API_ADMIN_TITLE" { return "ENV title" }
		if key == "RUSTDESK_API_APP_SHOW_SWAGGER" { return "" }
		return ""
	}
	inFile := func(key string) bool {
		return key == "admin.title" || key == "gin.trust-proxy" || key == "app.show-swagger"
	}
	s := NewProductSettings(db, baseline, env, inFile)
	cfg := baseline
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	status, err := s.Status()
	if err != nil { t.Fatal(err) }
	want := map[string]string{
		"admin.title":       "env",
		"gin.trust-proxy":   "config",
		"app.show-swagger":  "config",
		"app.register":      "default",
	}
	for _, row := range status {
		expected, ok := want[row.Name]
		if !ok { continue }
		if row.Source != expected {
			t.Fatalf("%s source = %q, want %q", row.Name, row.Source, expected)
		}
	}
}
