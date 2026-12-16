package service

import (
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

func TestConnectionOverridesAndLegacyProxyRedaction(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.ProductSetting{}); err != nil { t.Fatal(err) }
	base := config.Config{Proxy: config.Proxy{Host: "http://user:secret-canary@proxy.example.org:3128"}}
	s := NewProductSettings(db, base, func(k string) string { if k == "DESKFORGE_WS_PROXY" { return "1" }; return "" })
	cfg := base
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if !cfg.Rustdesk.GatewayEnabled() { t.Fatal("gateway ENV lost") }
	if err := s.Save("rustdesk.ws-proxy", json.RawMessage("false")); err != nil { t.Fatal(err) }
	if err := s.Save("proxy.host", json.RawMessage(`"http://other.example.org"`)); err == nil { t.Fatal("overrode deployment-owned authenticated proxy") }
	if err := s.Save("gin.trust-proxy", json.RawMessage(`"0.0.0.0/0"`)); err == nil { t.Fatal("accepted universal trust") }
	if err := s.Save("gin.trust-proxy", json.RawMessage(`"10.0.0.1, 10.1.0.0/24"`)); err != nil { t.Fatal(err) }
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	if cfg.Rustdesk.GatewayEnabled() || cfg.Gin.TrustProxy != "10.0.0.1, 10.1.0.0/24" { t.Fatal("connection override not applied") }
	status, err := s.Status()
	if err != nil { t.Fatal(err) }
	encoded, err := json.Marshal(status)
	if err != nil || strings.Contains(string(encoded), "secret-canary") { t.Fatal("legacy proxy credential leaked") }
	standalone := NewProductSettings(db, base, func(k string) string { if k == "DESKFORGE_DOMAIN" { return "desk.example.org" }; return "" })
	if err := standalone.Apply(&cfg); err != nil { t.Fatal(err) }
	if !cfg.Rustdesk.GatewayEnabled() { t.Fatal("standalone gateway disabled by stored override") }
	if err := standalone.Save("rustdesk.ws-proxy", json.RawMessage("false")); err == nil { t.Fatal("standalone gateway editable") }
}
