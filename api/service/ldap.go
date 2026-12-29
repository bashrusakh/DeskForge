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
	"sync"

	"github.com/go-ldap/ldap/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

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
	ErrLdapProfileSyncFailed    = errors.New("LdapProfileSyncFailed")
	ErrLdapPasswordNotMatch     = errors.New("PasswordNotMatch")
	ErrLdapLocalAccountConflict = errors.New("LDAP identity conflicts with a local-password account")
	ErrLdapAmbiguousAccount     = errors.New("LDAP identity matches multiple local accounts")
	ErrLdapUsernameConflict     = errors.New("LDAP username conflicts with an existing local account")
)

var errLdapIdentityChanged = errors.New("LDAP identity no longer matches the local account")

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
	return user, nil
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

// canonicalLdapUsername validates a directory username and returns its canonical
// form only when formatting changes case alone. Names that need non-case
// normalization (for example space removal) are not canonicalized.
func canonicalLdapUsername(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	username, err := validateOrgUsername(raw)
	if err != nil {
		return "", false
	}
	if username != strings.ToLower(raw) {
		return "", false
	}
	return username, true
}

// ldapUsernameLookupNames returns the directory usernames used to match local
// accounts. Only case-only canonicalization is a safe equivalence; when
// formatting would remove or rewrite non-case characters (for example spaces),
// only the raw directory username is used. Retaining the raw value finds legacy
// raw-cased accounts for reuse instead of duplication; callers seeing more than
// one match must fail closed.
func ldapUsernameLookupNames(raw string) []string {
	if raw == "" {
		return nil
	}
	names := make([]string, 0, 2)
	if canonical, ok := canonicalLdapUsername(raw); ok {
		names = append(names, canonical)
	}
	if len(names) == 0 || names[0] != raw {
		names = append(names, raw)
	}
	return names
}

func ldapUsernameTarget(raw string) string {
	if canonical, ok := canonicalLdapUsername(raw); ok {
		return canonical
	}
	return raw
}

// legacyLdapUsernameCanonical formats raw with the legacy pre-organization
// rules (including non-case formatting); invalid names are not canonical.
func legacyLdapUsernameCanonical(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	username, err := validateOrgUsername(raw)
	if err != nil {
		return "", false
	}
	return username, true
}

// legacyLdapUsernameLookupNames returns the legacy formatted and raw lookup names.
func legacyLdapUsernameLookupNames(raw string) []string {
	if raw == "" {
		return nil
	}
	names := make([]string, 0, 2)
	if canonical, ok := legacyLdapUsernameCanonical(raw); ok {
		names = append(names, canonical)
	}
	if len(names) == 0 || names[0] != raw {
		names = append(names, raw)
	}
	return names
}

func legacyLdapUsernameTarget(raw string) string {
	if canonical, ok := legacyLdapUsernameCanonical(raw); ok {
		return canonical
	}
	return raw
}

// ldapUserCreateMu serializes strict LDAP account creation within this
// process so the stripped-canonical conflict recheck and insert cannot
// interleave with a concurrent canonical LDAP creation.
var ldapUserCreateMu sync.Mutex

func ldapUsernameLookupQueryForNames(tx *gorm.DB, names []string) (*gorm.DB, bool) {
	if len(names) == 0 {
		return tx, false
	}
	return tx.Where("username IN ?", names), true
}

// ldapUsernameExactPredicate returns a dialect-aware equality predicate that
// compares the stored username byte-for-byte, case-sensitively and
// accent-sensitively, avoiding MySQL's accent-insensitive default collation.
func ldapUsernameExactPredicate(dialect string) string {
	switch dialect {
	case "mysql":
		return "CAST(username AS BINARY) = ?"
	case "postgres":
		return `username COLLATE "C" = ?`
	default:
		return "username = ?"
	}
}

func ldapUsernameExactQuery(tx *gorm.DB, raw string) (*gorm.DB, bool) {
	if raw == "" {
		return tx, false
	}
	return tx.Where(ldapUsernameExactPredicate(tx.Dialector.Name()), raw), true
}

// ldapUsernameLookupQuery restricts tx to local accounts matching the directory
// username under strict LDAP mapping rules. Case-only canonical names use the
// database collation via IN to preserve legacy case-variant matching; raw-only
// names require non-case formatting and use exact equality so collation folding
// cannot match a different account. It returns false when no lookup is needed.
func ldapUsernameLookupQuery(tx *gorm.DB, raw string) (*gorm.DB, bool) {
	if raw == "" {
		return tx, false
	}
	if _, canonical := canonicalLdapUsername(raw); !canonical {
		return ldapUsernameExactQuery(tx, raw)
	}
	return ldapUsernameLookupQueryForNames(tx, ldapUsernameLookupNames(raw))
}

// ldapUsernameStrippedConflict reports whether raw would be changed by
// non-case username formatting (for example space removal) and a local account
// matches the stripped canonical form. Such an account cannot be proven to
// belong to this directory identity for username-based LDAP login/sync, so
// those callers fail closed instead of reusing, refreshing or duplicating it.
// Comparison runs in Go with Unicode lowercasing so SQLite, MySQL and
// PostgreSQL agree and accent-insensitive collations cannot create false
// matches.
func ldapUsernameStrippedConflict(db *gorm.DB, raw string) (bool, error) {
	if db == nil || raw == "" {
		return false, nil
	}
	stripped := formatOrgUsername(raw)
	if stripped == "" || stripped == strings.ToLower(raw) {
		return false, nil
	}
	var usernames []string
	if err := db.Model(&model.User{}).Pluck("username", &usernames).Error; err != nil {
		return false, err
	}
	for _, username := range usernames {
		if strings.ToLower(username) == stripped {
			return true, nil
		}
	}
	return false, nil
}

// ldapUsernameMatchesLockedAccount re-evaluates the identified locked account
// against the same directory username predicate so OAuth link checks decide
// identity with the database collation rather than Go string equality.
func ldapUsernameMatchesLockedAccount(tx *gorm.DB, userID uint, raw string) (bool, error) {
	if userID == 0 {
		return false, nil
	}
	query, ok := ldapUsernameLookupQuery(
		tx.Clauses(clause.Locking{Strength: "UPDATE"}).Model(&model.User{}), raw)
	if !ok {
		return false, nil
	}
	var matched []model.User
	if err := query.Select("id").Where("id = ?", userID).Limit(1).Find(&matched).Error; err != nil {
		return false, err
	}
	return len(matched) == 1, nil
}

// syncLdapProfileUser validates one existing LDAP-mapped account and, when
// updateProfile is true, refreshes directory-owned profile fields in its own
// committed transaction. It never creates an account: a vanished or
// re-identified candidate fails, a local-password account is rejected, and
// canonical/raw username collisions fail closed. An exact raw-named account
// stays reusable when a separate stripped-canonical account exists.
func syncLdapProfileUser(userID uint, lu *LdapUser, updateProfile bool) (*model.User, error) {
	if userID == 0 || lu == nil {
		return nil, errors.New("LDAP profile sync: invalid target")
	}
	targetUsername := ldapUsernameTarget(lu.Username)
	_, canonical := canonicalLdapUsername(lu.Username)
	rawOnly := !canonical
	var synced *model.User
	err := DB.Transaction(func(tx *gorm.DB) error {
		if !rawOnly {
			conflict, err := ldapUsernameStrippedConflict(tx, lu.Username)
			if err != nil {
				return err
			}
			if conflict {
				return ErrLdapUsernameConflict
			}
		}
		query, ok := ldapUsernameLookupQuery(tx.Model(&model.User{}), lu.Username)
		if !ok {
			return errLdapIdentityChanged
		}
		// Lock only the known target row by primary key. The username predicate
		// is non-sargable for raw-only MySQL names, so it must not run under FOR UPDATE.
		var current model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, userID).Error; err != nil {
			return err
		}
		var rows []model.User
		if err := query.Order("id asc").Find(&rows).Error; err != nil {
			return err
		}
		matched := false
		for i := range rows {
			if rows[i].Id == current.Id {
				matched = true
				break
			}
		}
		if !matched {
			if rawOnly {
				conflict, err := ldapUsernameStrippedConflict(tx, lu.Username)
				if err != nil {
					return err
				}
				if conflict {
					return ErrLdapUsernameConflict
				}
			}
			return errLdapIdentityChanged
		}
		if len(rows) > 1 {
			return ErrLdapAmbiguousAccount
		}
		if current.Password != "" {
			return ErrLdapLocalAccountConflict
		}
		if updateProfile {
			if err := tx.Model(&current).Select("username", "email", "nickname").
				Updates(map[string]any{
					"username": targetUsername,
					"email":    lu.Email,
					"nickname": lu.Name(),
				}).Error; err != nil {
				return mapOrgUserDuplicateError(err)
			}
			current.Username = targetUsername
			current.Email = lu.Email
			current.Nickname = lu.Name()
		}
		synced = &current
		return nil
	})
	if err != nil {
		return nil, err
	}
	return synced, nil
}

// mapToLocalUser checks whether the user exists locally; if not, creates one.
// Username matching uses case-only canonicalization and fails closed on a
// stripped-canonical collision for username-based LDAP login/sync.
func (ls *LdapService) mapToLocalUser(cfg *config.Ldap, lu *LdapUser) (*model.User, error) {
	return ls.mapToLocalUserWithUsernameRules(cfg, lu, false)
}

// mapToLocalUserByEmail preserves the legacy formatted canonical lookup/target
// names for flag-off OAuth email-based LDAP mapping without the
// stripped-canonical conflict rejection applied to username-based login/sync.
func (ls *LdapService) mapToLocalUserByEmail(cfg *config.Ldap, lu *LdapUser) (*model.User, error) {
	return ls.mapToLocalUserWithUsernameRules(cfg, lu, true)
}

func (ls *LdapService) mapToLocalUserWithUsernameRules(cfg *config.Ldap, lu *LdapUser, legacyEmail bool) (*model.User, error) {
	userService := &UserService{}
	targetUsername := ldapUsernameTarget
	if legacyEmail {
		targetUsername = legacyLdapUsernameTarget
	}
	_, canonical := canonicalLdapUsername(lu.Username)
	rawOnly := !canonical
	var matches []model.User
	if legacyEmail {
		if query, ok := ldapUsernameLookupQueryForNames(DB.Model(&model.User{}), legacyLdapUsernameLookupNames(lu.Username)); ok {
			if err := query.Order("id asc").Find(&matches).Error; err != nil {
				return nil, err
			}
		}
	} else {
		if query, ok := ldapUsernameLookupQuery(DB.Model(&model.User{}), lu.Username); ok {
			if err := query.Order("id asc").Find(&matches).Error; err != nil {
				return nil, err
			}
		}
		if rawOnly && len(matches) == 0 {
			conflict, err := ldapUsernameStrippedConflict(DB, lu.Username)
			if err != nil {
				return nil, err
			}
			if conflict {
				return nil, ErrLdapUsernameConflict
			}
		}
	}
	if len(matches) > 1 {
		return nil, ErrLdapAmbiguousAccount
	}
	localUser := &model.User{}
	if len(matches) == 1 {
		localUser = &matches[0]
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
		newUser.Username = targetUsername(lu.Username)
		strictCreate := !legacyEmail
		if strictCreate {
			ldapUserCreateMu.Lock()
			defer ldapUserCreateMu.Unlock()
		}
		if organizationsFeatureEnabled() {
			input := DefaultOrgUserProvisionInput{
				Username: newUser.Username,
				Email:    newUser.Email,
				Nickname: newUser.Nickname,
				Status:   newUser.Status,
			}
			if strictCreate {
				input.BeforeCreate = func(tx *gorm.DB) error {
					conflict, err := ldapUsernameStrippedConflict(tx, lu.Username)
					if err != nil {
						return err
					}
					if conflict {
						return ErrLdapUsernameConflict
					}
					return nil
				}
			}
			created, err := ProvisionDefaultOrgUser(DB, input)
			if IsEntitlementError(err) {
				return nil, err
			}
			if errors.Is(err, ErrLdapUsernameConflict) {
				return nil, ErrLdapUsernameConflict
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
		groupID, err := legacyDefaultGroupID(DB)
		if err != nil {
			return nil, errors.Join(ErrLdapCreateUserFailed, err)
		}
		newUser.GroupId = groupID
		// A first-time LDAP sign-in provisions an account: it is a new
		// operation subject to the users quota. Existing LDAP users are
		// never blocked. The check and the insert share the quota lock so
		// two concurrent first logins cannot both pass it.
		err = license().WithQuotas([]string{model.LicenseQuotaUsers}, func() error {
			if strictCreate {
				conflict, err := ldapUsernameStrippedConflict(DB, lu.Username)
				if err != nil {
					return err
				}
				if conflict {
					return ErrLdapUsernameConflict
				}
			}
			return DB.Create(newUser).Error
		})
		if IsEntitlementError(err) {
			return nil, err
		}
		if errors.Is(err, ErrLdapUsernameConflict) {
			return nil, ErrLdapUsernameConflict
		}
		if err != nil {
			return nil, errors.Join(ErrLdapCreateUserFailed, err)
		}
		return userService.InfoByUsername(newUser.Username), nil
	}

	// If the user already exists and sync is enabled, update local info
	if cfg.User.Sync {
		if organizationsFeatureEnabled() {
			// Organization-mode sync refreshes only directory-owned profile
			// fields; local status, role and organization membership stay with
			// the locked account/organization workflows (block, seat, audit).
			// Profile fields are last-writer-wins under concurrent admin edits,
			// while membership state is never written by sync.
			synced, err := syncLdapProfileUser(localUser.Id, lu, true)
			if err != nil {
				if errors.Is(err, ErrLdapLocalAccountConflict) {
					return nil, ErrLdapLocalAccountConflict
				}
				if errors.Is(err, ErrLdapUsernameConflict) {
					return nil, ErrLdapUsernameConflict
				}
				return nil, errors.Join(ErrLdapProfileSyncFailed, err)
			}
			localUser = synced
		} else {
			originalUsername := localUser.Username
			originalEmail := localUser.Email
			originalNickname := localUser.Nickname
			originalRole := localUser.Role
			originalStatus := localUser.Status
			lu.ToUser(localUser) // merges LDAP data into the existing user
			if legacyEmail && rawOnly && originalUsername == lu.Username {
				// Preserve an existing raw-named local account instead of
				// renaming it to the legacy stripped canonical target, which
				// would then block strict username-based LDAP login.
				localUser.Username = originalUsername
			} else {
				localUser.Username = targetUsername(lu.Username)
			}
			// Directory membership owns the admin role, but it never overwrites
			// a locally assigned operator/auditor role: leaving the admin group
			// demotes an admin to self-service only.
			if isAdmin {
				localUser.Role = model.RoleAdmin
			} else if localUser.Role.IsAdmin() {
				localUser.Role = model.RoleSelfService
			}
			if err := userService.Update(localUser); err != nil {
				// If the update fails, revert to original data
				localUser.Username = originalUsername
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

// GetUserInfoByEmailLocal returns LDAP user info for the email and syncs the
// local user; flag-off OAuth keeps legacy canonical mapping, flag-on is strict.
func (ls *LdapService) GetUserInfoByEmailLocal(email string) (*model.User, error) {
	ldapUser, err := ls.GetUserInfoByEmailLdap(email)
	if err != nil {
		return &model.User{}, err
	}
	if organizationsFeatureEnabled() {
		return ls.mapToLocalUser(&Config.Ldap, ldapUser)
	}
	return ls.mapToLocalUserByEmail(&Config.Ldap, ldapUser)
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
