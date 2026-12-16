package service

import (
	"errors"
	"regexp"
	"strings"

	"github.com/go-ldap/ldap/v3"
	"rustdesk-server/api/config"
)

func ldapDN(value string) error {
	if err := plainText(2048, true)(value); err != nil { return err }
	if value == "" { return nil }
	if _, err := ldap.ParseDN(value); err != nil { return errors.New("invalid LDAP distinguished name") }
	return nil
}

var ldapAttributeName = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*|[0-9]+(\.[0-9]+)+)(;[A-Za-z0-9-]+)*$`)

func ldapAttribute(value string) error {
	if value == "" { return nil }
	if len(value) > 128 || !ldapAttributeName.MatchString(value) { return errors.New("invalid LDAP attribute name") }
	return nil
}

func ldapFilter(value string) error {
	if value == "" { return nil }
	if err := plainText(2048, false)(value); err != nil { return err }
	if _, err := ldap.CompileFilter(value); err != nil { return errors.New("invalid LDAP search filter") }
	return nil
}

func ldapProductFields() []productField {
	password := field("ldap.bind-password", "RUSTDESK_API_LDAP_BIND_PASSWORD", "ldap", false, func(c *config.Config) *string { return &c.Ldap.BindPassword }, func(v string) error {
		if len(v) > 2048 || strings.ContainsRune(v, 0) { return errors.New("invalid LDAP bind password") }
		return nil
	})
	password.secret = true
	return []productField{
		field("ldap.enable", "RUSTDESK_API_LDAP_ENABLE", "ldap", false, func(c *config.Config) *bool { return &c.Ldap.Enable }, nil),
		field("ldap.url", "RUSTDESK_API_LDAP_URL", "ldap", false, func(c *config.Config) *string { return &c.Ldap.Url }, endpoint(false, "ldap", "ldaps")),
		field("ldap.base-dn", "RUSTDESK_API_LDAP_BASE_DN", "ldap", false, func(c *config.Config) *string { return &c.Ldap.BaseDn }, ldapDN),
		field("ldap.bind-dn", "RUSTDESK_API_LDAP_BIND_DN", "ldap", false, func(c *config.Config) *string { return &c.Ldap.BindDn }, plainText(2048, true)),
		password,
		field("ldap.user.base-dn", "RUSTDESK_API_LDAP_USER_BASE_DN", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.BaseDn }, ldapDN),
		field("ldap.user.admin-group", "RUSTDESK_API_LDAP_USER_ADMIN_GROUP", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.AdminGroup }, ldapDN),
		field("ldap.user.allow-group", "RUSTDESK_API_LDAP_USER_ALLOW_GROUP", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.AllowGroup }, ldapDN),
		field("ldap.user.sync", "RUSTDESK_API_LDAP_USER_SYNC", "ldap", false, func(c *config.Config) *bool { return &c.Ldap.User.Sync }, nil),
		field("ldap.user.filter", "RUSTDESK_API_LDAP_USER_FILTER", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.Filter }, ldapFilter),
		field("ldap.user.username", "RUSTDESK_API_LDAP_USER_USERNAME", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.Username }, ldapAttribute),
		field("ldap.user.email", "RUSTDESK_API_LDAP_USER_EMAIL", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.Email }, ldapAttribute),
		field("ldap.user.first-name", "RUSTDESK_API_LDAP_USER_FIRST_NAME", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.FirstName }, ldapAttribute),
		field("ldap.user.last-name", "RUSTDESK_API_LDAP_USER_LAST_NAME", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.LastName }, ldapAttribute),
		field("ldap.user.enable-attr", "RUSTDESK_API_LDAP_USER_ENABLE_ATTR", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.EnableAttr }, ldapAttribute),
		field("ldap.user.enable-attr-value", "RUSTDESK_API_LDAP_USER_ENABLE_ATTR_VALUE", "ldap", false, func(c *config.Config) *string { return &c.Ldap.User.EnableAttrValue }, plainText(1024, true)),
	}
}

// Leave existing deployment-only LDAP configurations unchanged. Enabling or
// editing an enabled LDAP integration from the UI requires verified LDAPS;
// the existing LDAP client does not implement StartTLS. CA files and TLS
// verification policy remain host-managed.
func validateProductLDAP(cfg config.Ldap, sources map[string]string) error {
	if !cfg.Enable { return nil }
	managed := false
	for name, source := range sources {
		if strings.HasPrefix(name, "ldap.") && source == "override" { managed = true; break }
	}
	if !managed { return nil }
	if err := endpoint(false, "ldaps")(cfg.Url); err != nil {
		return errors.New("UI-managed LDAP requires an ldaps:// endpoint")
	}
	if (cfg.TlsSkipVerify != nil && *cfg.TlsSkipVerify) || (cfg.TlsSkipVerify == nil && !cfg.TlsVerify) {
		return errors.New("UI-managed LDAP requires TLS certificate verification")
	}
	if cfg.BaseDn == "" && cfg.User.BaseDn == "" { return errors.New("LDAP requires a search base DN") }
	for _, value := range []string{cfg.BaseDn, cfg.User.BaseDn, cfg.User.AdminGroup, cfg.User.AllowGroup} {
		if err := ldapDN(value); err != nil { return err }
	}
	if (cfg.BindDn == "") != (cfg.BindPassword == "") { return errors.New("LDAP bind name and password must both be set or both empty") }
	if err := ldapFilter(cfg.User.Filter); err != nil { return err }
	for _, value := range []string{cfg.User.Username, cfg.User.Email, cfg.User.FirstName, cfg.User.LastName, cfg.User.EnableAttr} {
		if err := ldapAttribute(value); err != nil { return err }
	}
	return nil
}
