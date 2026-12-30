package service

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

type testUserQuery struct {
	sql    string
	vars   []any
	locked bool
}

func captureTestUserQueries(t *testing.T, db *gorm.DB) *[]testUserQuery {
	var queries []testUserQuery
	round4QueryAfter(t, db, "test:capture_user_queries", func(tx *gorm.DB) {
		if lockTestTable(tx) == "users" {
			queries = append(queries, testUserQuery{sql: tx.Statement.SQL.String(), vars: append([]any(nil), tx.Statement.Vars...), locked: lockTestLocksUpdate(tx)})
		}
	})
	return &queries
}

func assertTestExactLookup(t *testing.T, queries []testUserQuery, raw, filter, label string) {
	t.Helper()
	idx := slices.IndexFunc(queries, func(q testUserQuery) bool {
		return strings.Contains(strings.ToLower(q.sql), strings.ToLower(filter)) && slices.Contains(q.vars, any(raw))
	})
	testRequire(t, idx >= 0, "%s query not captured: %+v", label, queries)
	q := queries[idx]
	lower := strings.ToLower(q.sql)
	testRequire(t, !strings.Contains(strings.ToUpper(q.sql), "IN (") && !strings.Contains(strings.ToUpper(q.sql), "IN("), "%s used IN collation: %s vars=%v", label, q.sql, q.vars)
	testRequire(t, strings.Contains(lower, "username = ?"), "%s SQL = %s, want candidate username = ? predicate", label, q.sql)
	testRequire(t, !strings.Contains(lower, "cast(") && !strings.Contains(lower, "lower(username)") && !strings.Contains(lower, "collate"), "%s SQL = %s, want indexable username predicate without cast/lower/collate", label, q.sql)
}

func isTestLdapConflictScan(tx *gorm.DB) bool {
	if lockTestTable(tx) != "users" || lockTestLocksUpdate(tx) {
		return false
	}
	if _, ok := tx.Statement.Dest.(*[]model.User); !ok {
		return false
	}
	sql := normalizeTestSQL(tx.Statement.SQL.String())
	return strings.Contains(sql, "id > ?") && strings.Contains(sql, "limit") && strings.Contains(sql, "username") && !strings.Contains(sql, "username = ?")
}

func isTestLdapCandidateLookup(tx *gorm.DB) bool {
	if lockTestTable(tx) != "users" || lockTestLocksUpdate(tx) || isTestLdapConflictScan(tx) {
		return false
	}
	if _, ok := tx.Statement.Dest.(*[]model.User); !ok {
		return false
	}
	sql := normalizeTestSQL(tx.Statement.SQL.String())
	return strings.Contains(sql, "username") && !strings.Contains(sql, "lower(email)")
}

var round5FlagNames = map[bool]string{true: "flag on", false: "flag off"}

func round5ProvisioningEnv(t *testing.T, enabled, sync bool) (*orgUsersServiceEnv, uint, string) {
	env, defaultOrg := newOrgUsersProvisioningEnv(t, enabled)
	env.cfg.Ldap.User.Sync = sync
	if !enabled {
		return env, 0, ""
	}
	return env, defaultOrg.Id, model.OrgRoleMember
}

func injectStrippedCanonical(t *testing.T, tx *gorm.DB, orgID uint, orgRole string) {
	t.Helper()
	testNoErr(t, tx.Session(&gorm.Session{NewDB: true, SkipHooks: true}).Create(&model.User{
		Username: "alice", Role: model.RoleSelfService, OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE,
	}).Error, "inject canonical account")
}

func TestFlagOffOauthLDAPLegacyEmailSyncPreservesRawLocalUsername(t *testing.T) {
	const directoryUID = "al ice"
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{dn: "uid=al ice,dc=example,dc=com", uid: directoryUID, mail: "legacy-raw@example.com", givenName: "Al", sn: "Ice"})
	env, _ := newOAuthLDAPEnvWithFlag(t, srv, false)
	existing := env.createUser(directoryUID, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, existing, "stale-raw@example.com", "Before Raw")
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "open-flag-off-raw-preserve", Username: "oauth-flag-off-raw-preserve", Email: "Legacy-Raw@Example.com", Name: "OAuth Raw Preserve"}, "github")
	testRequire(t, err == nil && linked != nil && linked.Id == existing.Id, "flag-off OAuth LDAP raw email sync err=%v user=%+v want %d", err, linked, existing.Id)
	testRequire(t, linked.Username == directoryUID && linked.Email == "legacy-raw@example.com" && linked.Nickname == "Al Ice", "flag-off OAuth LDAP raw email sync user=%+v, want raw username preserved and profile refreshed", linked)
	existing.Email, existing.Nickname = "legacy-raw@example.com", "Al Ice"
	requireOAuthLDAPUserUnchanged(t, env, existing)
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	testRequire(t, afterUsers == beforeUsers && afterThirds == beforeThirds+1, "flag-off OAuth LDAP raw email sync counts users=%d->%d thirds=%d->%d, want unchanged users and one link", beforeUsers, afterUsers, beforeThirds, afterThirds)
	requireOauthUserThird(t, env, "open-flag-off-raw-preserve", existing.Id)
	reused, err := (&LdapService{}).Authenticate(directoryUID, "directory-pass")
	testRequire(t, err == nil && reused != nil && reused.Id == existing.Id && reused.Username == directoryUID, "strict LDAP login after flag-off raw email sync err=%v user=%+v want %d raw", err, reused, existing.Id)
	testRequire(t, countAllOrgUsers(t, env.db) == afterUsers, "strict LDAP login after flag-off raw email sync created a duplicate")
}

func TestLdapUnicodeStrippedConflictFailsClosed(t *testing.T) {
	const directoryUID = "Ä lice"
	env, orgID, orgRole := round5ProvisioningEnv(t, true, false)
	local := env.createUser("Älice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, local, "local-umlaut@example.com", "Local Umlaut")
	beforeUsers := countAllOrgUsers(t, env.db)
	user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: directoryUID, Email: "dir-umlaut@example.com", FirstName: "Ä", LastName: "Lice", Enabled: true})
	testRequire(t, user == nil && errors.Is(err, ErrLdapUsernameConflict), "unicode raw-only LDAP mapping err=%v user=%+v, want ErrLdapUsernameConflict", err, user)
	requireOAuthLDAPUserUnchanged(t, env, local)
	testRequire(t, countAllOrgUsers(t, env.db) == beforeUsers && env.userCount(directoryUID) == 0 && env.userCount("älice") == 0, "unicode raw-only LDAP conflict changed users=%d raw=%d stripped=%d, want %d/0/0", countAllOrgUsers(t, env.db), env.userCount(directoryUID), env.userCount("älice"), beforeUsers)
}

func TestLdapRawUsernameReuseDespiteStrippedCanonicalAccount(t *testing.T) {
	const directoryUID = "al ice"
	for _, enabled := range []bool{true, false} {
		t.Run(round5FlagNames[enabled], func(t *testing.T) {
			env, orgID, orgRole := round5ProvisioningEnv(t, enabled, true)
			raw := env.createUser(directoryUID, model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
			canonical := env.createUser("alice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
			setOAuthLDAPUserProfile(t, env, raw, "raw-before@example.com", "Raw Before")
			setOAuthLDAPUserProfile(t, env, canonical, "canonical-before@example.com", "Canonical Before")
			beforeUsers := countAllOrgUsers(t, env.db)
			user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: directoryUID, Email: "raw-after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true})
			testRequire(t, err == nil && user != nil && user.Id == raw.Id && user.Username == directoryUID && user.Email == "raw-after@example.com" && user.Nickname == "Al Ice", "strict raw LDAP reuse with canonical coexisting err=%v user=%+v want %d", err, user, raw.Id)
			requireOAuthLDAPUserUnchanged(t, env, canonical)
			testRequire(t, countAllOrgUsers(t, env.db) == beforeUsers, "strict raw LDAP reuse created a duplicate")
		})
	}
}

func TestLdapStrictCreateRechecksStrippedCanonicalConflict(t *testing.T) {
	const directoryUID = "al ice"
	for _, tc := range []struct {
		name           string
		enabled        bool
		injectAt       string
		expectConflict bool
		canonicalDelta int64
	}{
		{"insert canonical between conflict check and raw create flag on", true, "scan", false, 0},
		{"insert canonical between conflict check and raw create flag off", false, "scan", false, 0},
		{"provisioning lock recheck flag on", true, "lock", true, 0},
		{"quota recheck flag off", false, "quota", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, orgID, orgRole := round5ProvisioningEnv(t, tc.enabled, true)
			injected, lookups := false, 0
			round4QueryAfter(t, env.db, "test:ldap_round5_inject", func(tx *gorm.DB) {
				if injected {
					return
				}
				switch tc.injectAt {
				case "scan":
					if !isTestLdapConflictScan(tx) {
						return
					}
				case "lock":
					if lockTestTable(tx) != "organizations" || !lockTestLocksUpdate(tx) {
						return
					}
				case "quota":
					if !isTestLdapCandidateLookup(tx) {
						return
					}
					lookups++
					if lookups < 2 {
						return
					}
				}
				injected = true
				if tc.injectAt == "quota" {
					testNoErr(t, env.db.Create(&model.User{Username: "alice", Role: model.RoleSelfService, OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE}).Error, "inject canonical account before quota recheck")
				} else {
					injectStrippedCanonical(t, tx, orgID, orgRole)
				}
			})
			beforeUsers := countAllOrgUsers(t, env.db)
			mapping := &LdapUser{Username: directoryUID, Email: "raw-race@example.com", FirstName: "Al", LastName: "Ice", Enabled: true}
			first, firstErr := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, mapping)
			testRequire(t, injected, "injection hook did not run")
			if tc.expectConflict {
				testRequire(t, first == nil && errors.Is(firstErr, ErrLdapUsernameConflict), "strict creation with injected canonical err=%v user=%+v, want ErrLdapUsernameConflict", firstErr, first)
				testRequire(t, countAllOrgUsers(t, env.db) == beforeUsers+tc.canonicalDelta && env.userCount(directoryUID) == 0 && env.userCount("alice") == tc.canonicalDelta, "strict creation counts users=%d raw=%d canonical=%d, want %d/0/%d", countAllOrgUsers(t, env.db), env.userCount(directoryUID), env.userCount("alice"), beforeUsers+tc.canonicalDelta, tc.canonicalDelta)
				return
			}
			again, againErr := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, mapping)
			if env.userCount(directoryUID) > 0 {
				testRequire(t, firstErr == nil && first != nil && first.Username == directoryUID, "raw account exists but first mapping failed: err=%v user=%+v", firstErr, first)
				testRequire(t, againErr == nil && again != nil && again.Id == first.Id && again.Username == directoryUID, "raw account locked out after concurrent canonical insert: err=%v user=%+v", againErr, again)
				testRequire(t, countAllOrgUsers(t, env.db) == beforeUsers+2, "raw+canonical user count=%d, want %d", countAllOrgUsers(t, env.db), beforeUsers+2)
			} else {
				testRequire(t, errors.Is(firstErr, ErrLdapUsernameConflict) && first == nil, "raw creation without raw account err=%v user=%+v, want ErrLdapUsernameConflict", firstErr, first)
				testRequire(t, errors.Is(againErr, ErrLdapUsernameConflict) && again == nil, "canonical-only repeated raw mapping err=%v user=%+v, want ErrLdapUsernameConflict", againErr, again)
				testRequire(t, countAllOrgUsers(t, env.db) == beforeUsers+1, "canonical-only user count=%d, want %d", countAllOrgUsers(t, env.db), beforeUsers+1)
			}
			testRequire(t, env.userCount("alice") == 1, "canonical account count=%d, want 1", env.userCount("alice"))
		})
	}
}

func TestOauthEmailLinkRejectsStrippedConflictInjectedAfterResolve(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{dn: "uid=al ice,dc=example,dc=com", uid: "al ice", mail: "alice-link-race@example.com", givenName: "Al", sn: "Ice"})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	raw := env.createUser("al ice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, raw, "alice-link-race@example.com", "Raw Before")
	directoryUser, err := (&LdapService{}).GetUserInfoByEmailLdap("alice-link-race@example.com")
	testNoErr(t, err, "load LDAP directory user")
	target, err := (&UserService{}).resolveOauthEmailTarget(env.db, directoryUser, "alice-link-race@example.com")
	testRequire(t, err == nil && target != nil && target.Id == raw.Id, "resolve raw LDAP candidate err=%v target=%+v want %d", err, target, raw.Id)
	requireOAuthLDAPUserUnchanged(t, env, raw)
	canonical := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, canonical, "canonical-other@example.com", "Canonical")
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	linked, err := (&UserService{}).linkOauthEmailTarget(&model.OauthUser{OpenId: "open-ldap-conflict-race", Username: "oauth-conflict-race", Email: "alice-link-race@example.com", VerifiedEmail: true}, "github", "github", "alice-link-race@example.com", directoryUser, target)
	testRequire(t, linked == nil && errors.Is(err, ErrOauthEmailLinkRejected), "link after stripped-canonical injection err=%v user=%+v, want ErrOauthEmailLinkRejected", err, linked)
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	testRequire(t, afterUsers == beforeUsers && afterThirds == beforeThirds && orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", "open-ldap-conflict-race") == 0, "stripped-conflict OAuth link rejection wrote users or UserThird")
	requireOAuthLDAPUserUnchanged(t, env, raw)
	requireOAuthLDAPUserUnchanged(t, env, canonical)
}

type round5Dialect struct {
	gorm.Dialector
	name string
}

func (d round5Dialect) Name() string { return d.name }

func round5LookupSQL(t *testing.T, base *gorm.DB, dialect, raw string) string {
	t.Helper()
	db := base.Session(&gorm.Session{DryRun: true, NewDB: true})
	db.Dialector = round5Dialect{Dialector: base.Dialector, name: dialect}
	var rows []model.User
	return db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		query, ok := ldapUsernameLookupQuery(tx.Model(&model.User{}), raw)
		testRequire(t, ok, "ldapUsernameLookupQuery(%q) returned no query", raw)
		return query.Find(&rows)
	})
}

func TestLdapUsernameExactPredicateByDialect(t *testing.T) {
	env, _, _ := round5ProvisioningEnv(t, true, false)
	for _, dialect := range []string{"mysql", "postgres", "sqlite"} {
		sql := round5LookupSQL(t, env.db, dialect, "é va")
		lowerSQL := strings.ToLower(sql)
		testRequire(t, strings.Contains(lowerSQL, "username = ") && !strings.Contains(lowerSQL, "cast(") && !strings.Contains(lowerSQL, "lower(username)") && !strings.Contains(lowerSQL, "collate") && !strings.Contains(strings.ToUpper(sql), "IN (") && !strings.Contains(strings.ToUpper(sql), "IN("), "%s raw-only lookup SQL = %q, want indexable username equality without IN/cast/lower/collate", dialect, sql)
		canonical := round5LookupSQL(t, env.db, dialect, "Alice")
		lowerCanonical := strings.ToLower(canonical)
		testRequire(t, canonical != sql && (strings.Contains(strings.ToUpper(canonical), "IN (") || strings.Contains(strings.ToUpper(canonical), "IN(")) && !strings.Contains(lowerCanonical, "cast(") && !strings.Contains(lowerCanonical, "lower(username)") && !strings.Contains(lowerCanonical, "collate"), "%s canonical case-only lookup SQL = %q, want indexable IN candidates without cast/lower/collate", dialect, canonical)
	}
}

func TestLdapRawOnlyLookupUsesExactEqualityPredicate(t *testing.T) {
	env, defaultOrg, _ := round5ProvisioningEnv(t, true, true)
	local := env.createUser("e va", model.RoleSelfService, defaultOrg, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, local, "local-eva@example.com", "Local E VA")
	queries := captureTestUserQueries(t, env.db)
	beforeUsers := countAllOrgUsers(t, env.db)
	created, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "é va", Email: "dir-eva@example.com", FirstName: "É", LastName: "Va", Enabled: true})
	testRequire(t, err == nil && created != nil && created.Id != local.Id && created.Username == "é va", "strict raw-only accented lookup err=%v user=%+v local=%d, want new raw account", err, created, local.Id)
	testRequire(t, countAllOrgUsers(t, env.db) == beforeUsers+1, "strict raw-only accented lookup user count=%d, want %d", countAllOrgUsers(t, env.db), beforeUsers+1)
	requireOAuthLDAPUserUnchanged(t, env, local)
	assertTestExactLookup(t, *queries, "é va", "order by", "raw-only lookup")
	checkLocked := func(userID uint, raw string, want bool, label string) {
		*queries = nil
		matched, err := ldapUsernameMatchesLockedAccount(env.db, userID, raw)
		testRequire(t, err == nil && matched == want, "%s = %v err=%v, want %v", label, matched, err, want)
		requireLockedUsersQueries(t, *queries, userID, label, false)
	}
	checkLocked(local.Id, "é va", false, "locked raw-only recheck")
	checkLocked(created.Id, "é va", true, "locked raw-only match")
	checkLocked(local.Id, "Alice", false, "locked canonical recheck")
}
