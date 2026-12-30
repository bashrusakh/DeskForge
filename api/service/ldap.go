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

// ldapUsernameIdentity is the single deterministic identity model for a
// directory username across lookup, creation, sync and OAuth linking. Indexable
// username candidates are narrowed in SQL and, for case-folding identities,
// completed by a bounded keyset scan on every dialect and collation; every
// match decision is made in Go against the actual stored username so database
// collation and legacy storage encoding cannot fold accents, spaces or
// non-case variants.
type ldapUsernameIdentity struct {
	raw             string
	canonical       string
	canonicalValid  bool
	legacyFormatted string
	legacyValid     bool
}

func newLdapUsernameIdentity(raw string) ldapUsernameIdentity {
	id := ldapUsernameIdentity{raw: raw}
	if raw == "" {
		return id
	}
	id.canonical, id.canonicalValid = canonicalLdapUsername(raw)
	id.legacyFormatted, id.legacyValid = legacyLdapUsernameCanonical(raw)
	return id
}

// strictNames returns the indexable candidate names for strict mapping.
// Canonical case-only names include the canonical and raw forms so legacy
// raw-cased accounts are retrieved; raw-only names only retrieve the raw name.
func (id ldapUsernameIdentity) strictNames() []string {
	if id.raw == "" {
		return nil
	}
	if !id.canonicalValid {
		return []string{id.raw}
	}
	if id.canonical == id.raw {
		return []string{id.canonical}
	}
	return []string{id.canonical, id.raw}
}

func (id ldapUsernameIdentity) legacyNames() []string {
	if id.raw == "" {
		return nil
	}
	if !id.legacyValid {
		return []string{id.raw}
	}
	if id.legacyFormatted == id.raw {
		return []string{id.legacyFormatted}
	}
	return []string{id.legacyFormatted, id.raw}
}

func (id ldapUsernameIdentity) strictTarget() string {
	if id.canonicalValid {
		return id.canonical
	}
	return id.raw
}

func (id ldapUsernameIdentity) legacyTarget() string {
	if id.legacyValid {
		return id.legacyFormatted
	}
	return id.raw
}

// matchesStrict implements exact identity semantics: canonical case-only names
// match Unicode-lower exact without accent or space folding, while raw-only
// names require the exact stored byte string.
func (id ldapUsernameIdentity) matchesStrict(stored string) bool {
	if id.raw == "" {
		return false
	}
	if id.canonicalValid {
		return strings.ToLower(stored) == id.canonical
	}
	return stored == id.raw
}

// matchesLegacy preserves flag-off formatted/raw reuse with Unicode-lower
// exact matching for the formatted canonical name and byte equality for the
// raw name, without allowing accent-folded takeover.
func (id ldapUsernameIdentity) matchesLegacy(stored string) bool {
	if id.raw == "" {
		return false
	}
	if id.legacyValid && strings.ToLower(stored) == id.legacyFormatted {
		return true
	}
	return stored == id.raw
}

// ldapUsernameLookupNames returns the directory usernames used to retrieve
// strict candidate accounts. Retaining the raw value finds legacy raw-cased
// accounts for reuse; callers seeing more than one exact match must fail closed.
func ldapUsernameLookupNames(raw string) []string {
	return newLdapUsernameIdentity(raw).strictNames()
}

func ldapUsernameTarget(raw string) string {
	return newLdapUsernameIdentity(raw).strictTarget()
}

// ldapUserCreateMu serializes all LDAP account creation paths within this
// process so the exact-candidate recheck, stripped-canonical conflict recheck
// and insert cannot interleave across strict logins and flag-off OAuth mapping.
var ldapUserCreateMu sync.Mutex

const ldapUsernameScanBatch = 128

type ldapUsernameScanRow struct {
	Id       uint
	Username string
}

// ldapUsernameCandidateQuery builds an indexable username predicate. The
// database collation may return a superset of exact candidates; callers filter
// matches in Go with the identity matcher.
func ldapUsernameCandidateQuery(tx *gorm.DB, names []string) (*gorm.DB, bool) {
	switch len(names) {
	case 0:
		return tx, false
	case 1:
		return tx.Where("username = ?", names[0]), true
	default:
		return tx.Where("username IN ?", names), true
	}
}

// ldapUsernameLookupQuery returns the indexable strict candidate query for raw.
func ldapUsernameLookupQuery(tx *gorm.DB, raw string) (*gorm.DB, bool) {
	if raw == "" {
		return tx, false
	}
	return ldapUsernameCandidateQuery(tx, ldapUsernameLookupNames(raw))
}

// ldapUsernameCaseScanNeeded reports whether an indexable candidate query can
// miss a stored username accepted by the exact Go matcher. Raw-only identities
// compare exact stored bytes, which equality cannot miss. Case-folding
// identities need the fallback scan on every dialect and collation: MySQL
// case-insensitive collations do not equate every case pair Go folds, such as
// ß and ẞ in utf8mb4_general_ci and utf8mb4_unicode_ci.
func ldapUsernameCaseScanNeeded(id ldapUsernameIdentity, legacy bool) bool {
	if legacy {
		return id.legacyValid
	}
	return id.canonicalValid
}

func findLdapUsernameCandidates(tx *gorm.DB, id ldapUsernameIdentity, legacy bool) ([]model.User, error) {
	match := id.matchesStrict
	var query *gorm.DB
	var ok bool
	if legacy {
		match = id.matchesLegacy
		query, ok = ldapUsernameCandidateQuery(tx.Model(&model.User{}), id.legacyNames())
	} else {
		query, ok = ldapUsernameLookupQuery(tx.Model(&model.User{}), id.raw)
	}
	if !ok {
		return nil, nil
	}
	var rows []model.User
	if err := query.Order("id asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	matched := make([]model.User, 0, len(rows))
	matchedIDs := make(map[uint]struct{}, len(rows))
	for i := range rows {
		if match(rows[i].Username) {
			matched = append(matched, rows[i])
			matchedIDs[rows[i].Id] = struct{}{}
		}
	}
	if len(matched) > 1 {
		return matched, nil
	}
	if !ldapUsernameCaseScanNeeded(id, legacy) {
		return matched, nil
	}
	// The indexed query cannot prove every accepted case variant is present.
	// Keyset-batch the primary key and stop as soon as a second exact match
	// proves ambiguity, so callers fail closed without holding all usernames.
	var lastID uint
	for {
		var scanRows []ldapUsernameScanRow
		if err := tx.Model(&model.User{}).
			Select("id", "username").
			Where("id > ?", lastID).
			Order("id asc").
			Limit(ldapUsernameScanBatch).
			Find(&scanRows).Error; err != nil {
			return nil, err
		}
		if len(scanRows) == 0 {
			return matched, nil
		}
		for i := range scanRows {
			if _, seen := matchedIDs[scanRows[i].Id]; seen {
				continue
			}
			if !match(scanRows[i].Username) {
				continue
			}
			var candidate model.User
			err := tx.First(&candidate, scanRows[i].Id).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !match(candidate.Username) {
				continue
			}
			matchedIDs[candidate.Id] = struct{}{}
			matched = append(matched, candidate)
			if len(matched) > 1 {
				return matched, nil
			}
		}
		lastID = scanRows[len(scanRows)-1].Id
		if len(scanRows) < ldapUsernameScanBatch {
			return matched, nil
		}
	}
}

// ldapUsernameStrippedConflict reports whether raw would be changed by
// non-case username formatting (for example space removal) and a local account
// matches the stripped canonical form. Such an account cannot be proven to
// belong to this directory identity for username-based LDAP creation, so those
// callers fail closed instead of duplicating it. The scan is keyset-batched by
// id: each query holds only one batch of rows in memory, and the scan exits
// early on conflict, but callers may still hold locks while it traverses every
// batch.
func ldapUsernameStrippedConflict(db *gorm.DB, raw string) (bool, error) {
	if db == nil || raw == "" {
		return false, nil
	}
	stripped := formatOrgUsername(raw)
	if stripped == "" || stripped == strings.ToLower(raw) {
		return false, nil
	}
	var lastID uint
	for {
		var rows []model.User
		if err := db.Model(&model.User{}).
			Select("id", "username").
			Where("id > ?", lastID).
			Order("id asc").
			Limit(ldapUsernameScanBatch).
			Find(&rows).Error; err != nil {
			return false, err
		}
		if len(rows) == 0 {
			return false, nil
		}
		for i := range rows {
			if strings.ToLower(rows[i].Username) == stripped {
				return true, nil
			}
		}
		lastID = rows[len(rows)-1].Id
		if len(rows) < ldapUsernameScanBatch {
			return false, nil
		}
	}
}

// validateLdapAccountIdentity verifies a known account against the strict
// identity without writing. When requireStrippedClear is true, any
// stripped-canonical conflict fails even for an exact raw match (OAuth link);
// login and sync only reject that conflict when no exact match exists.
func validateLdapAccountIdentity(tx *gorm.DB, current *model.User, id ldapUsernameIdentity, requireStrippedClear bool) error {
	if current == nil || !id.matchesStrict(current.Username) {
		if !id.canonicalValid {
			conflict, err := ldapUsernameStrippedConflict(tx, id.raw)
			if err != nil {
				return err
			}
			if conflict {
				return ErrLdapUsernameConflict
			}
		}
		return errLdapIdentityChanged
	}
	rows, err := findLdapUsernameCandidates(tx, id, false)
	if err != nil {
		return err
	}
	if len(rows) > 1 {
		return ErrLdapAmbiguousAccount
	}
	if requireStrippedClear {
		conflict, err := ldapUsernameStrippedConflict(tx, id.raw)
		if err != nil {
			return err
		}
		if conflict {
			return ErrLdapUsernameConflict
		}
	}
	if current.Password != "" {
		return ErrLdapLocalAccountConflict
	}
	return nil
}

func applyLdapProfileRefresh(tx *gorm.DB, current *model.User, id ldapUsernameIdentity, lu *LdapUser) error {
	targetUsername := id.strictTarget()
	if err := tx.Model(current).Select("username", "email", "nickname").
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
	return nil
}

// ldapUsernameMatchesLockedAccount locks the known account by primary key only
// and applies the same exact identity matcher, avoiding any non-sargable
// username predicate under FOR UPDATE.
func ldapUsernameMatchesLockedAccount(tx *gorm.DB, userID uint, raw string) (bool, error) {
	if userID == 0 || raw == "" {
		return false, nil
	}
	var target model.User
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&target, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return newLdapUsernameIdentity(raw).matchesStrict(target.Username), nil
}

// syncLdapProfileUser validates one existing LDAP-mapped account and, when
// updateProfile is true, refreshes directory-owned profile fields in its own
// committed transaction. It locks only the known target by primary key and
// applies exact Go matching; an exact raw-named account stays reusable when a
// separate stripped-canonical account exists, while a local-password or
// re-identified account fails closed.
func syncLdapProfileUser(userID uint, lu *LdapUser, updateProfile bool) (*model.User, error) {
	if userID == 0 || lu == nil {
		return nil, errors.New("LDAP profile sync: invalid target")
	}
	id := newLdapUsernameIdentity(lu.Username)
	var synced *model.User
	err := DB.Transaction(func(tx *gorm.DB) error {
		var current model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, userID).Error; err != nil {
			return err
		}
		if err := validateLdapAccountIdentity(tx, &current, id, false); err != nil {
			return err
		}
		if updateProfile {
			if err := applyLdapProfileRefresh(tx, &current, id, lu); err != nil {
				return err
			}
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
// Username matching uses the shared exact LDAP identity model and fails closed
// on a stripped-canonical collision when creating an account.
func (ls *LdapService) mapToLocalUser(cfg *config.Ldap, lu *LdapUser) (*model.User, error) {
	return ls.mapToLocalUserWithUsernameRules(cfg, lu, false)
}

// mapToLocalUserByEmail preserves the legacy formatted canonical lookup and
// target names for flag-off OAuth email-based LDAP mapping while sharing the
// exact creation serialization and stripped-canonical conflict recheck.
func (ls *LdapService) mapToLocalUserByEmail(cfg *config.Ldap, lu *LdapUser) (*model.User, error) {
	return ls.mapToLocalUserWithUsernameRules(cfg, lu, true)
}

func (ls *LdapService) mapToLocalUserWithUsernameRules(cfg *config.Ldap, lu *LdapUser, legacyEmail bool) (*model.User, error) {
	if lu == nil {
		return nil, errors.New("LDAP user mapping: invalid directory user")
	}
	userService := &UserService{}
	id := newLdapUsernameIdentity(lu.Username)
	targetUsername := id.strictTarget()
	if legacyEmail {
		targetUsername = id.legacyTarget()
	}
	rawOnly := !id.canonicalValid
	matches, err := findLdapUsernameCandidates(DB, id, legacyEmail)
	if err != nil {
		return nil, err
	}
	var isAdmin bool
	isAdminReady := false
	if len(matches) == 0 {
		// Every LDAP creation path shares this critical section and rechecks
		// the exact candidates plus stripped-canonical conflict before insert.
		isAdmin = ls.isUserAdmin(cfg, lu)
		isAdminReady = true
		var created *model.User
		ldapUserCreateMu.Lock()
		matches, err = findLdapUsernameCandidates(DB, id, legacyEmail)
		if err == nil && len(matches) == 0 {
			created, err = ls.createLdapLocalUser(cfg, lu, id, targetUsername, isAdmin)
		}
		ldapUserCreateMu.Unlock()
		if err != nil {
			return nil, err
		}
		if created != nil {
			return created, nil
		}
		if len(matches) == 0 {
			return nil, ErrLdapCreateUserFailed
		}
	}
	if len(matches) > 1 {
		return nil, ErrLdapAmbiguousAccount
	}
	localUser := &matches[0]
	// A directory identity must not silently take over a locally managed
	// password account, including the recovery administrator. This also
	// protects the LDAP mapping path used during first OAuth association.
	if localUser.Password != "" {
		return nil, ErrLdapLocalAccountConflict
	}
	if !isAdminReady {
		isAdmin = ls.isUserAdmin(cfg, lu)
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
				localUser.Username = targetUsername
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

// createLdapLocalUser inserts the local account for a directory identity while
// the caller holds ldapUserCreateMu. The stripped-canonical conflict is
// rechecked in the same transaction/quota section immediately before insert.
func (ls *LdapService) createLdapLocalUser(cfg *config.Ldap, lu *LdapUser, id ldapUsernameIdentity, targetUsername string, isAdmin bool) (*model.User, error) {
	userService := &UserService{}
	newUser := lu.ToUser(nil)
	newUser.Username = targetUsername
	if organizationsFeatureEnabled() {
		input := DefaultOrgUserProvisionInput{
			Username: newUser.Username,
			Email:    newUser.Email,
			Nickname: newUser.Nickname,
			Status:   newUser.Status,
			BeforeCreate: func(tx *gorm.DB) error {
				conflict, err := ldapUsernameStrippedConflict(tx, id.raw)
				if err != nil {
					return err
				}
				if conflict {
					return ErrLdapUsernameConflict
				}
				return nil
			},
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
	// operation subject to the users quota. Existing LDAP users are never
	// blocked. The check and the insert share the quota lock so two
	// concurrent first logins cannot both pass it.
	err = license().WithQuotas([]string{model.LicenseQuotaUsers}, func() error {
		conflict, err := ldapUsernameStrippedConflict(DB, id.raw)
		if err != nil {
			return err
		}
		if conflict {
			return ErrLdapUsernameConflict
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
