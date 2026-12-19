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
	"rustdesk-server/api/utils"
)

func TestLDAPProductPasswordEncryptionAndPrecedence(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.ProductSetting{}); err != nil { t.Fatal(err) }
	base := config.Config{Ldap:config.Ldap{BindPassword:"fallback-canary"}}
	s := NewProductSettings(db, base, func(string) string { return "" })
	cfg := base
	if err := s.Apply(&cfg); err != nil { t.Fatal(err) }
	t.Setenv("SECRET_ENCRYPTION_KEY", "")
	if err := s.Save("ldap.bind-password", json.RawMessage(`"secret-canary"`)); err == nil { t.Fatal("saved secret without encryption key") }
	t.Setenv("SECRET_ENCRYPTION_KEY", "test-key")
	if err := s.Save("ldap.bind-password", json.RawMessage(`"secret-canary"`)); err != nil { t.Fatal(err) }
	var row model.ProductSetting
	if err := db.First(&row, "name = ?", "ldap.bind-password").Error; err != nil { t.Fatal(err) }
	if !utils.IsEncryptedSecret(row.Value) || strings.Contains(row.Value,"secret-canary") { t.Fatal("plaintext secret stored") }
	status, err := s.Status()
	if err != nil { t.Fatal(err) }
	encoded, err := json.Marshal(status)
	if err != nil || strings.Contains(string(encoded),"secret-canary") || strings.Contains(string(encoded),"fallback-canary") || strings.Contains(string(encoded),"enc:v1:") { t.Fatal("secret leaked") }
	found := false
	for _, item := range status {
		if item.Name == "ldap.bind-password" {
			found = item.Secret && item.Pending && item.Saved && item.Desired == true
		}
	}
	if !found { t.Fatal("write-only secret status lost") }
	if err := s.Apply(&cfg); err != nil || cfg.Ldap.BindPassword != "secret-canary" { t.Fatal("saved secret not applied") }
	t.Setenv("SECRET_ENCRYPTION_KEY", "wrong-key")
	if err := s.Apply(&cfg); err == nil { t.Fatal("wrong key silently accepted") }
	if err := s.Reset("ldap.bind-password"); err != nil { t.Fatal(err) }
	if err := s.Apply(&cfg); err != nil || cfg.Ldap.BindPassword != "fallback-canary" { t.Fatal("reset failed to restore deployment fallback") }
}

func TestLDAPProductValidation(t *testing.T) {
	skip := false
	cfg := config.Ldap{Enable:true,Url:"ldap://ldap.example.org",BaseDn:"dc=example,dc=org",TlsSkipVerify:&skip}
	if err := validateProductLDAP(cfg,map[string]string{}); err != nil { t.Fatal("legacy configuration changed") }
	sources := map[string]string{"ldap.enable":"override"}
	if err := validateProductLDAP(cfg,sources); err == nil { t.Fatal("plaintext LDAP accepted") }
	cfg.Url = "ldaps://ldap.example.org"
	if err := validateProductLDAP(cfg,sources); err != nil { t.Fatal(err) }
	cfg.TlsSkipVerify = nil
	if err := validateProductLDAP(cfg, sources); err != nil { t.Fatal("default verification rejected", err) }
	cfg.TlsSkipVerify = &skip
	skip = true
	if err := validateProductLDAP(cfg,sources); err == nil { t.Fatal("unverified TLS accepted") }
	skip = false
	cfg.BindDn = "cn=service,dc=example,dc=org"
	if err := validateProductLDAP(cfg,sources); err == nil { t.Fatal("unauthenticated bind accepted") }
	cfg.Enable = false
	if err := validateProductLDAP(cfg,sources); err != nil { t.Fatal("disabled LDAP cannot be edited") }
	if ldapAttribute("uid)(objectClass=*") == nil || ldapDN("not a DN") == nil || ldapFilter("bad filter") == nil { t.Fatal("invalid LDAP mapping accepted") }
}

func TestLDAPCannotMapLocalPasswordAccount(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&model.User{}); err != nil { t.Fatal(err) }
	previous := DB
	DB = db
	t.Cleanup(func(){ DB = previous })
	admin := true
	if err := db.Create(&model.User{Username:"admin",Password:"local-hash",IsAdmin:&admin}).Error; err != nil { t.Fatal(err) }
	_, err = (&LdapService{}).mapToLocalUser(&config.Ldap{}, &LdapUser{Username:"admin",Enabled:true})
	if err != ErrLdapLocalAccountConflict { t.Fatalf("local account mapped: %v",err) }
}

// LDAP administration is the commercial ldap feature, so a Free installation
// neither lists nor saves ldap.* product settings, while ordinary settings and
// LDAP sign-in configuration keep working. A Pro license granting ldap
// restores administration.
func TestLDAPProductAdministrationRequiresLDAPFeature(t *testing.T) {
	env := newLicenseTestEnv(t)
	if err := env.db.AutoMigrate(&model.ProductSetting{}, &model.User{}, &model.UserToken{},
		&model.ServerCmdAudit{}, &model.Peer{}); err != nil { t.Fatal(err) }
	previousServices := AllService
	t.Cleanup(func() { AllService = previousServices })
	AllService = &Service{LicenseService: env.svc}

	settings := NewProductSettings(env.db, config.Config{}, func(string) string { return "" })
	cfg := config.Config{}
	if err := settings.Apply(&cfg); err != nil { t.Fatal(err) }

	admin := true
	user := &model.User{Username: "admin", IsAdmin: &admin, Status: model.COMMON_STATUS_ENABLE}
	if err := env.db.Create(user).Error; err != nil { t.Fatal(err) }
	now := time.Now()
	session := &model.UserToken{UserId: user.Id, Token: "fresh", ExpiredAt: now.Add(time.Hour).Unix(), AuthenticatedAt: now.Unix()}
	if err := env.db.Create(session).Error; err != nil { t.Fatal(err) }

	// Free tier: commercial mode is on without a license.
	env.enableProfile(t, model.LicenseProfileSelfHosted)
	env.svc.invalidate()
	status, err := settings.Status()
	if err != nil { t.Fatal(err) }
	for _, item := range status {
		if strings.HasPrefix(item.Name, "ldap.") {
			t.Fatalf("Free tier exposed LDAP setting %q", item.Name)
		}
	}
	for _, name := range []string{"ldap.enable", "ldap.url", "ldap.user.filter"} {
		err := settings.Change(user.Id, "fresh", "192.0.2.1", name, json.RawMessage(`"ldaps://ldap.example.org"`), false)
		var rejection *EntitlementError
		if !errors.As(err, &rejection) || rejection.EntitlementCode() != EntitlementCodeFeature {
			t.Fatalf("Free tier LDAP save %q error = %v, want a feature rejection", name, err)
		}
	}
	// Resetting is administration too.
	if err := settings.Change(user.Id, "fresh", "192.0.2.1", "ldap.enable", nil, true); !IsEntitlementError(err) {
		t.Fatalf("Free tier LDAP reset error = %v, want a feature rejection", err)
	}
	// A non-LDAP setting still saves, and deployment LDAP configuration still
	// applies at startup (sign-in is never gated).
	if err := settings.Change(user.Id, "fresh", "192.0.2.1", "admin.title", json.RawMessage(`"New title"`), false); err != nil {
		t.Fatalf("non-LDAP save failed: %v", err)
	}
	deployment := NewProductSettings(env.db, config.Config{Ldap: config.Ldap{
		Enable: true, Url: "ldaps://ldap.example.org", BaseDn: "dc=example,dc=org",
	}}, func(string) string { return "" })
	applied := config.Config{}
	if err := deployment.Apply(&applied); err != nil || !applied.Ldap.Enable {
		t.Fatalf("deployment LDAP configuration did not apply: enable=%v error=%v", applied.Ldap.Enable, err)
	}

	// A Pro license granting ldap restores administration.
	payload := env.validPayload()
	payload.Features = []string{model.LicenseFeatureLDAP}
	env.importValid(t, payload)
	env.svc.invalidate()
	if err := settings.Change(user.Id, "fresh", "192.0.2.1", "ldap.url", json.RawMessage(`"ldaps://ldap.example.org"`), false); err != nil {
		t.Fatalf("licensed LDAP save failed: %v", err)
	}
	status, err = settings.Status()
	if err != nil { t.Fatal(err) }
	found := false
	for _, item := range status {
		if item.Name == "ldap.url" { found = true }
	}
	if !found { t.Fatal("licensed install did not list ldap.url") }
}
