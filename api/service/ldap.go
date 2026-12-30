package service

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/go-ldap/ldap/v3"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

var (
	ErrUrlParseFailed           = errors.New("UrlParseFailed")
	ErrFileReadFailed           = errors.New("FileReadFailed")
	ErrLdapNotEnabled           = errors.New("LdapNotEnabled")
	ErrLdapUserDisabled         = errors.New("UserDisabledAtLdap")
	ErrLdapUserNotFound         = errors.New("UserNotFound")
	ErrLdapMailNotMatch         = errors.New("MailNotMatch")
	ErrLdapConnectFailed        = errors.New("LdapConnectFailed")
	ErrLdapSearchFailed         = errors.New("LdapSearchRequestFailed")
	ErrLdapTlsFailed            = errors.New("LdapStartTLSFailed")
	ErrLdapBindService          = errors.New("LdapBindServiceFailed")
	ErrLdapBindFailed           = errors.New("LdapBindFailed")
	ErrLdapToLocalUserFailed    = errors.New("LdapToLocalUserFailed")
	ErrLdapCreateUserFailed     = errors.New("LdapCreateUserFailed")
	ErrLdapPasswordNotMatch     = errors.New("PasswordNotMatch")
	ErrLdapLocalAccountConflict = errors.New("LDAP identity conflicts with a local-password account")
)

// LdapService is responsible for LDAP authentication and user synchronization.
type LdapService struct {
}

// LdapUser represents the user attributes retrieved from LDAP.
type LdapUser struct {
	Dn              string
	Username        string
	Email           string
	FirstName       string
	LastName        string
	MemberOf        []string
	EnableAttrValue string
	Enabled         bool
}

// Name returns the full name of an LDAP user.
func (lu *LdapUser) Name() string {
	return fmt.Sprintf("%s %s", lu.FirstName, lu.LastName)
}

// ToUser merges the LdapUser data into a provided *model.User.
// If 'u' is nil, it creates and returns a new *model.User.
func (lu *LdapUser) ToUser(u *model.User) *model.User {
	if u == nil {
		u = &model.User{}
	}
	u.Username = lu.Username
	u.Email = lu.Email
	u.Nickname = lu.Name()
	if lu.Enabled {
		u.Status = model.COMMON_STATUS_ENABLE
	} else {
		u.Status = model.COMMON_STATUS_DISABLED
	}
	return u
}

// connectAndBind creates an LDAP connection, optionally starts TLS, and then binds using the provided credentials.
func (ls *LdapService) connectAndBind(cfg *config.Ldap, username, password string) (*ldap.Conn, error) {
	// Reject unauthenticated simple bind (non-empty DN + empty password): RFC 4513
	// §5.1.2 — many servers treat it as an anonymous bind that "succeeds" without
	// verifying credentials. Fail before opening a connection. (A fully anonymous
	// bind with both DN and password empty is still permitted.)
	if username != "" && password == "" {
		return nil, ErrLdapBindService
	}
	u, err := url.Parse(cfg.Url)
	if err != nil {
		return nil, errors.Join(ErrUrlParseFailed, err)
	}

	var conn *ldap.Conn
	if u.Scheme == "ldaps" {
		// WARNING: InsecureSkipVerify: true is not recommended for production
		tlsConfig := &tls.Config{InsecureSkipVerify: cfg.SkipTLSVerification()}
		if cfg.TlsCaFile != "" {
			caCert, err := os.ReadFile(cfg.TlsCaFile)
			if err != nil {
				return nil, errors.Join(ErrFileReadFailed, err)
			}
			caCertPool := x509.NewCertPool()
			if !caCertPool.AppendCertsFromPEM(caCert) {
				return nil, errors.Join(ErrLdapTlsFailed, errors.New("failed to append CA certificate"))
			}
			tlsConfig.RootCAs = caCertPool
		}
		conn, err = ldap.DialURL(cfg.Url, ldap.DialWithTLSConfig(tlsConfig))
	} else {
		conn, err = ldap.DialURL(cfg.Url)
	}

	if err != nil {
		return nil, errors.Join(ErrLdapConnectFailed, err)
	}

	// Bind as the "service" user
	if err = conn.Bind(username, password); err != nil {
		fmt.Println("Bind failed")
		conn.Close()
		return nil, errors.Join(ErrLdapBindService, err)
	}
	return conn, nil
}

// connectAndBindAdmin creates an LDAP connection, optionally starts TLS, and then binds using the admin credentials.
func (ls *LdapService) connectAndBindAdmin(cfg *config.Ldap) (*ldap.Conn, error) {
	return ls.connectAndBind(cfg, cfg.BindDn, cfg.BindPassword)
}

// verifyCredentials checks the provided username and password against LDAP.
func (ls *LdapService) verifyCredentials(cfg *config.Ldap, username, password string) error {
	ldapConn, err := ls.connectAndBind(cfg, username, password)
	if err != nil {
		return ErrLdapPasswordNotMatch
	}
	defer ldapConn.Close()
	return nil
}

// Authenticate checks the provided username and password against LDAP.
// Returns the corresponding *model.User if successful, or an error if not.
func (ls *LdapService) Authenticate(username, password string) (*model.User, error) {
	if password == "" {
		return nil, ErrLdapPasswordNotMatch
	}
	ldapUser, err := ls.GetUserInfoByUsernameLdap(username)
	if err != nil {
		return nil, err
	}
	if !ldapUser.Enabled {
		return nil, ErrLdapUserDisabled
	}
	cfg := &Config.Ldap

	// Skip allow-group check for admins
	isAdmin := ls.isUserAdmin(cfg, ldapUser)

	// non-admins only check if allow-group is configured
	if !isAdmin && cfg.User.AllowGroup != "" {
		if !ls.isUserInGroup(cfg, ldapUser, cfg.User.AllowGroup) {
			return nil, errors.New("user not in allowed group")
		}
	}

	err = ls.verifyCredentials(cfg, ldapUser.Dn, password)
	if err != nil {
		return nil, err
	}
	user, err := ls.mapToLocalUser(cfg, ldapUser)
	if err != nil {
		return nil, errors.Join(ErrLdapToLocalUserFailed, err)
	}
	if organizationsFeatureEnabled() {
		if err := validateLdapLoginUser(DB, user); err != nil {
			return nil, err
		}
	}
	return user, nil
}

func validateLdapLoginUser(db *gorm.DB, user *model.User) error {
	if user == nil || user.Id == 0 {
		return ErrLdapUserNotFound
	}
	if user.Status != model.COMMON_STATUS_ENABLE {
		return ErrLdapUserDisabled
	}
	if user.Role != model.RoleSelfService || !validOrganizationRole(user.OrgRole) || user.Password != "" {
		return ErrLdapLocalAccountConflict
	}
	defaultOrg, err := defaultOrganization(db)
	if err != nil || user.OrganizationId != defaultOrg.Id {
		return ErrLdapLocalAccountConflict
	}
	if _, err := loadEnabledOrganization(db, user.OrganizationId); err != nil {
		return err
	}
	return nil
}

// isUserInGroup checks if the user is a member of the specified group. by_sw
func (ls *LdapService) isUserInGroup(cfg *config.Ldap, ldapUser *LdapUser, groupDN string) bool {
	// Check "memberOf" directly
	if len(ldapUser.MemberOf) > 0 {
		for _, group := range ldapUser.MemberOf {
			if strings.EqualFold(group, groupDN) {
				return true
			}
		}
	}

	// For "member" attribute, perform a reverse search on the group
	member := "member"
	userDN := ldap.EscapeFilter(ldapUser.Dn)
	groupDN = ldap.EscapeFilter(groupDN)
	groupFilter := fmt.Sprintf("(%s=%s)", member, userDN)

	// Create the LDAP search request
	groupSearchRequest := ldap.NewSearchRequest(
		groupDN,
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		0,     // Unlimited search results
		0,     // No time limit
		false, // Return both attributes and DN
		groupFilter,
		[]string{"dn"},
		nil,
	)

	// Perform the group search
	groupResult, err := ls.searchResult(cfg, groupSearchRequest)
	if err != nil {
		return false
	}

	// If any results are returned, the user is part of the group
	return len(groupResult.Entries) > 0
}

// mapToLocalUser checks whether the user exists locally; if not, creates one.
// If the user exists and Ldap.Sync is enabled, it updates local info.
func (ls *LdapService) mapToLocalUser(cfg *config.Ldap, lu *LdapUser) (*model.User, error) {
	userService := &UserService{}
	localUser := &model.User{}
	flagOn := organizationsFeatureEnabled()
	var defaultOrg *model.Organization
	if flagOn {
		key := CanonicalIdentityKey(lu.Username)
		if key == nil {
			return nil, ErrLdapLocalAccountConflict
		}
		var matches []model.User
		if err := DB.Where("username_key = ?", *key).Limit(2).Find(&matches).Error; err != nil {
			return nil, err
		}
		if len(matches) > 1 {
			return nil, ErrLdapLocalAccountConflict
		}
		if len(matches) == 1 {
			localUser = &matches[0]
		}
		org, err := defaultOrganization(DB)
		if err != nil {
			return nil, err
		}
		defaultOrg = org
		if localUser.Id != 0 {
			if localUser.Role != model.RoleSelfService || localUser.OrganizationId != defaultOrg.Id ||
				!validOrganizationRole(localUser.OrgRole) {
				return nil, ErrLdapLocalAccountConflict
			}
		}
	} else {
		if err := DB.Where("username = ?", lu.Username).First(localUser).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	// A directory identity must not silently take over a locally managed
	// password account, including the recovery administrator. This also
	// protects the LDAP mapping path used during first OAuth association.
	if localUser.Id != 0 && localUser.Password != "" {
		return nil, ErrLdapLocalAccountConflict
	}
	isAdmin := ls.isUserAdmin(cfg, lu)
	// If the user doesn't exist in local DB, create a new one
	if localUser.Id == 0 {
		newUser := lu.ToUser(nil)
		if flagOn {
			created, err := ProvisionDefaultOrgUser(DB, DefaultOrgUserProvisionInput{
				Username:          newUser.Username,
				Email:             newUser.Email,
				Nickname:          newUser.Nickname,
				Status:            newUser.Status,
				EmailLinkEligible: true,
			})
			if IsEntitlementError(err) {
				return nil, err
			}
			if err != nil {
				return nil, errors.Join(ErrLdapCreateUserFailed, err)
			}
			return created, nil
		}
		// Typically, you don‌t store LDAP user passwords locally.
		// If needed, you can set a random password here.
		newUser.Role = model.RoleSelfService
		if isAdmin {
			newUser.Role = model.RoleAdmin
		}
		newUser.GroupId = 1
		// A first-time LDAP sign-in provisions an account: it is a new
		// operation subject to the users quota. Existing LDAP users are
		// never blocked. The quota check and insert share one guarded
		// transaction so two concurrent first logins cannot both pass it.
		err := withGlobalQuotaMutation(DB, func(tx *gorm.DB, ent Entitlements) error {
			if err := checkQuotaUnitsTx(ent, tx, map[string]uint64{model.LicenseQuotaUsers: 1}); err != nil {
				return err
			}
			if err := applyIdentityForCreate(tx, newUser, true); err != nil {
				return err
			}
			return tx.Create(newUser).Error
		})
		if IsEntitlementError(err) {
			return nil, err
		}
		if err != nil {
			return nil, errors.Join(ErrLdapCreateUserFailed, err)
		}
		return userService.InfoByUsername(lu.Username), nil
	}

	// If the user already exists and sync is enabled, update local info
	if cfg.User.Sync {
		if flagOn {
			// Organization-mode sync refreshes profile fields only; local
			// status, role and organization membership stay with the locked
			// account/organization workflows (block, seat, audit). A key or
			// email conflict keeps the previous profile and does not break
			// sign-in.
			nickname := lu.Name()
			if err := userService.UpdateLdapProfile(localUser.Id, lu.Username, lu.Email, nickname); err == nil {
				localUser.Username = lu.Username
				if lu.Email != "" {
					localUser.Email = lu.Email
				}
				localUser.Nickname = nickname
				localUser.UsernameKey = CanonicalIdentityKey(lu.Username)
				localUser.EmailLinkEligible = true
				localUser.EmailKey = CanonicalIdentityKey(localUser.Email)
			} else if Logger != nil {
				Logger.Warn("LDAP profile sync skipped due to identity conflict")
			}
		} else {
			originalEmail := localUser.Email
			originalNickname := localUser.Nickname
			originalRole := localUser.Role
			originalStatus := localUser.Status
			lu.ToUser(localUser) // merges LDAP data into the existing user
			// Directory membership owns the admin role, but it never overwrites
			// a locally assigned operator/auditor role: leaving the admin group
			// demotes an admin to self-service only.
			if isAdmin {
				localUser.Role = model.RoleAdmin
			} else if localUser.Role.IsAdmin() {
				localUser.Role = model.RoleSelfService
			}
			if err := userService.updateLdapSyncedAccount(localUser); err != nil {
				// If the update fails, revert to original data
				localUser.Email = originalEmail
				localUser.Nickname = originalNickname
				localUser.Role = originalRole
				localUser.Status = originalStatus
			}
		}
	}

	return localUser, nil
}

// IsUsernameExists checks if a username exists in LDAP (can be useful for local registration checks).
func (ls *LdapService) IsUsernameExists(username string) bool {

	cfg := &Config.Ldap
	if !cfg.Enable {
		return false
	}
	sr, err := ls.usernameSearchResult(cfg, username)
	if err != nil {
		return false
	}
	return len(sr.Entries) > 0
}

// IsEmailExists checks if an email exists in LDAP (can be useful for local registration checks).
func (ls *LdapService) IsEmailExists(email string) bool {
	cfg := &Config.Ldap
	if !cfg.Enable {
		return false
	}
	sr, err := ls.emailSearchResult(cfg, email)
	if err != nil {
		return false
	}
	return len(sr.Entries) > 0
}

// GetUserInfoByUsernameLdap returns the user info from LDAP for the given username.
func (ls *LdapService) GetUserInfoByUsernameLdap(username string) (*LdapUser, error) {
	cfg := &Config.Ldap
	if !cfg.Enable {
		return nil, ErrLdapNotEnabled
	}
	sr, err := ls.usernameSearchResult(cfg, username)
	if err != nil {
		return nil, errors.Join(ErrLdapSearchFailed, err)
	}
	if len(sr.Entries) != 1 {
		return nil, ErrLdapUserNotFound
	}
	return ls.userResultToLdapUser(cfg, sr.Entries[0]), nil
}

// GetUserInfoByEmailLdap returns the user info from LDAP for the given email.
func (ls *LdapService) GetUserInfoByEmailLdap(email string) (*LdapUser, error) {
	cfg := &Config.Ldap
	if !cfg.Enable {
		return nil, ErrLdapNotEnabled
	}
	sr, err := ls.emailSearchResult(cfg, email)
	if err != nil {
		return nil, errors.Join(ErrLdapSearchFailed, err)
	}
	if len(sr.Entries) != 1 {
		return nil, ErrLdapUserNotFound
	}
	return ls.userResultToLdapUser(cfg, sr.Entries[0]), nil
}

// GetUserInfoByEmailLocal returns the user info from LDAP for the given email. if the user exists, it will synchronize the user information to local database.
func (ls *LdapService) GetUserInfoByEmailLocal(email string) (*model.User, error) {
	ldapUser, err := ls.GetUserInfoByEmailLdap(email)
	if err != nil {
		return &model.User{}, err
	}
	return ls.mapToLocalUser(&Config.Ldap, ldapUser)
}

// usernameSearchResult returns the search result for the given username.
func (ls *LdapService) usernameSearchResult(cfg *config.Ldap, username string) (*ldap.SearchResult, error) {
	// Build the combined filter for the username
	filter := ls.filterField(ls.fieldUsername(cfg), username)
	// Create the *ldap.SearchRequest
	searchRequest := ls.buildUserSearchRequest(cfg, filter)
	return ls.searchResult(cfg, searchRequest)
}

// emailSearchResult returns the search result for the given email.
func (ls *LdapService) emailSearchResult(cfg *config.Ldap, email string) (*ldap.SearchResult, error) {
	filter := ls.filterField(ls.fieldEmail(cfg), email)
	searchRequest := ls.buildUserSearchRequest(cfg, filter)
	return ls.searchResult(cfg, searchRequest)
}

func (ls *LdapService) searchResult(cfg *config.Ldap, searchRequest *ldap.SearchRequest) (*ldap.SearchResult, error) {
	ldapConn, err := ls.connectAndBindAdmin(cfg)
	if err != nil {
		return nil, err
	}
	defer ldapConn.Close()
	return ldapConn.Search(searchRequest)
}

// buildUserSearchRequest constructs an LDAP SearchRequest for users given a filter.
func (ls *LdapService) buildUserSearchRequest(cfg *config.Ldap, filter string) *ldap.SearchRequest {
	baseDn := ls.baseDnUser(cfg) // user-specific base DN, or fallback
	filterConfig := cfg.User.Filter
	if filterConfig == "" {
		filterConfig = "(cn=*)"
	}

	// Combine the default filter with our field filter, e.g. (&(cn=*)(uid=jdoe))
	combinedFilter := fmt.Sprintf("(&%s%s)", filterConfig, filter)

	attributes := ls.buildUserAttributes(cfg)

	return ldap.NewSearchRequest(
		baseDn,
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		0,     // unlimited search results
		0,     // no server-side time limit
		false, // typesOnly
		combinedFilter,
		attributes,
		nil,
	)
}

// buildUserAttributes returns the list of attributes we want from LDAP user searches.
func (ls *LdapService) buildUserAttributes(cfg *config.Ldap) []string {
	return []string{
		"dn",
		ls.fieldUsername(cfg),
		ls.fieldEmail(cfg),
		ls.fieldFirstName(cfg),
		ls.fieldLastName(cfg),
		ls.fieldMemberOf(),
		ls.fieldUserEnableAttr(cfg),
	}
}

// userResultToLdapUser maps an *ldap.Entry to our LdapUser struct.
func (ls *LdapService) userResultToLdapUser(cfg *config.Ldap, entry *ldap.Entry) *LdapUser {
	lu := &LdapUser{
		Dn:              entry.DN,
		Username:        entry.GetAttributeValue(ls.fieldUsername(cfg)),
		Email:           entry.GetAttributeValue(ls.fieldEmail(cfg)),
		FirstName:       entry.GetAttributeValue(ls.fieldFirstName(cfg)),
		LastName:        entry.GetAttributeValue(ls.fieldLastName(cfg)),
		MemberOf:        entry.GetAttributeValues(ls.fieldMemberOf()),
		EnableAttrValue: entry.GetAttributeValue(ls.fieldUserEnableAttr(cfg)),
	}
	// Check if the user is enabled based on the LDAP configuration
	ls.isUserEnabled(cfg, lu)
	return lu
}

// filterField helps build simple attribute filters, e.g. (uid=username).
func (ls *LdapService) filterField(field, value string) string {
	return fmt.Sprintf("(%s=%s)", field, ldap.EscapeFilter(value))
}

// fieldUsername returns the configured username attribute or "uid" if not set.
func (ls *LdapService) fieldUsername(cfg *config.Ldap) string {
	if cfg.User.Username == "" {
		return "uid"
	}
	return cfg.User.Username
}

// fieldEmail returns the configured email attribute or "mail" if not set.
func (ls *LdapService) fieldEmail(cfg *config.Ldap) string {
	if cfg.User.Email == "" {
		return "mail"
	}
	return cfg.User.Email
}

// fieldFirstName returns the configured first name attribute or "givenName" if not set.
func (ls *LdapService) fieldFirstName(cfg *config.Ldap) string {
	if cfg.User.FirstName == "" {
		return "givenName"
	}
	return cfg.User.FirstName
}

// fieldLastName returns the configured last name attribute or "sn" if not set.
func (ls *LdapService) fieldLastName(cfg *config.Ldap) string {
	if cfg.User.LastName == "" {
		return "sn"
	}
	return cfg.User.LastName
}

func (ls *LdapService) fieldMemberOf() string {
	return "memberOf"
}

func (ls *LdapService) fieldUserEnableAttr(cfg *config.Ldap) string {
	if cfg.User.EnableAttr == "" {
		return "userAccountControl"
	}
	return cfg.User.EnableAttr
}

// baseDnUser returns the user-specific base DN or the global base DN if none is set.
func (ls *LdapService) baseDnUser(cfg *config.Ldap) string {
	if cfg.User.BaseDn == "" {
		return cfg.BaseDn
	}
	return cfg.User.BaseDn
}

// isUserAdmin checks if the user is a member of the admin group.
func (ls *LdapService) isUserAdmin(cfg *config.Ldap, ldapUser *LdapUser) bool {
	// Check if the admin group is configured
	adminGroup := cfg.User.AdminGroup
	if adminGroup == "" {
		return false
	}

	// Check "memberOf" directly
	if len(ldapUser.MemberOf) > 0 {
		for _, group := range ldapUser.MemberOf {
			if strings.EqualFold(group, adminGroup) {
				return true
			}
		}
		return false
	}

	// For "member" attribute, perform a reverse search on the group
	member := "member"
	userDN := ldap.EscapeFilter(ldapUser.Dn)
	adminGroupDn := ldap.EscapeFilter(adminGroup)
	groupFilter := fmt.Sprintf("(%s=%s)", member, userDN)

	// Create the LDAP search request
	groupSearchRequest := ldap.NewSearchRequest(
		adminGroupDn,
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		0,     // Unlimited search results
		0,     // No time limit
		false, // Return both attributes and DN
		groupFilter,
		[]string{"dn"},
		nil,
	)

	// Perform the group search
	groupResult, err := ls.searchResult(cfg, groupSearchRequest)
	if err != nil {
		return false
	}

	// If any results are returned, the user is part of the admin group
	if len(groupResult.Entries) > 0 {
		return true
	}
	return false

}

// isUserEnabled checks if the user is enabled based on the LDAP configuration.
// If no enable attribute or value is set, all users are considered enabled by default.
func (ls *LdapService) isUserEnabled(cfg *config.Ldap, ldapUser *LdapUser) bool {
	// Retrieve the enable attribute and expected value from the configuration
	enableAttr := cfg.User.EnableAttr
	enableAttrValue := cfg.User.EnableAttrValue

	// If no enable attribute or value is configured, consider all users as enabled
	if enableAttr == "" || enableAttrValue == "" {
		ldapUser.Enabled = true
		return true
	}

	// Normalize the enable attribute for comparison
	enableAttr = strings.ToLower(enableAttr)

	// Handle Active Directory's userAccountControl attribute
	if enableAttr == "useraccountcontrol" {
		// Parse the userAccountControl value
		userAccountControl, err := strconv.Atoi(ldapUser.EnableAttrValue)
		if err != nil {
			fmt.Printf("[ERROR] Invalid userAccountControl value: %v\n", err)
			ldapUser.Enabled = false
			return false
		}

		// Account is disabled if the ACCOUNTDISABLE flag (0x2) is set
		const ACCOUNTDISABLE = 0x2
		ldapUser.Enabled = userAccountControl&ACCOUNTDISABLE == 0
		return ldapUser.Enabled
	}

	// For other attributes, perform a direct comparison with the expected value
	ldapUser.Enabled = ldapUser.EnableAttrValue == enableAttrValue
	return ldapUser.Enabled
}
