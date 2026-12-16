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
	Enable       bool   `mapstructure:"enable"`
	Url          string `mapstructure:"url"`
	TlsCaFile    string `mapstructure:"tls-ca-file"`
	TlsVerify    bool   `mapstructure:"tls-verify"`            // deprecated: use tls-skip-verify instead (inverted semantics)
	TlsSkipVerify *bool `mapstructure:"tls-skip-verify"`       // preferred: nil means "not set", fall back to deprecated TlsVerify
	BaseDn       string `mapstructure:"base-dn"`
	BindDn       string `mapstructure:"bind-dn"`
	BindPassword string `mapstructure:"bind-password"`
	User         LdapUser `mapstructure:"user"`
}
