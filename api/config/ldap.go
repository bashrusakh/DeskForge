package config

type LdapUser struct {
	BaseDn          string `mapstructure:"base-dn"`           // The base DN of the user for searching
	EnableAttr      string `mapstructure:"enable-attr"`       // The attribute name of the user for enabling, in AD it is "userAccountControl", empty means no enable attribute, all users are enabled
	EnableAttrValue string `mapstructure:"enable-attr-value"` // The value of the enable attribute when the user is enabled. If you are using AD, just leave it random str, it will be ignored.
	Filter          string `mapstructure:"filter"`
	Username        string `mapstructure:"username"`
	Email           string `mapstructure:"email"`
	FirstName       string `mapstructure:"first-name"`
	LastName        string `mapstructure:"last-name"`
	Sync            bool   `mapstructure:"sync"`        // Will sync the user's information to the internal database
	AdminGroup      string `mapstructure:"admin-group"` // Which group is the admin group
	AllowGroup      string `mapstructure:"allow-group"` // Which group is allowed to login
}

type Ldap struct {
	Enable        bool     `mapstructure:"enable"`
	Url           string   `mapstructure:"url"`
	TlsCaFile     string   `mapstructure:"tls-ca-file"`
	TlsSkipVerify *bool    `mapstructure:"tls-skip-verify"` // nil and false both verify certificates
	BaseDn        string   `mapstructure:"base-dn"`
	BindDn        string   `mapstructure:"bind-dn"`
	BindPassword  string   `mapstructure:"bind-password"`
	User          LdapUser `mapstructure:"user"`
}

// SkipTLSVerification is the single effective certificate-verification policy.
func (l Ldap) SkipTLSVerification() bool {
	return l.TlsSkipVerify != nil && *l.TlsSkipVerify
}
