package service

import (
	"encoding/json"
	"strings"
	"testing"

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
