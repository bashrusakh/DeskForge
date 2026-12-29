package service

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func round5UserTable(tx *gorm.DB) string {
	table := tx.Statement.Table
	if tx.Statement.Schema != nil {
		table = tx.Statement.Schema.Table
	}
	return table
}

type round5CapturedQuery struct {
	sql  string
	vars []interface{}
}

func captureRound5UserQueries(t *testing.T, db *gorm.DB) *[]round5CapturedQuery {
	t.Helper()
	var queries []round5CapturedQuery
	const callbackName = "test:round5_capture_ldap_user_queries"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if round5UserTable(tx) != "users" {
			return
		}
		if _, ok := tx.Statement.Dest.(*[]model.User); !ok {
			return
		}
		queries = append(queries, round5CapturedQuery{
			sql:  tx.Statement.SQL.String(),
			vars: append([]interface{}(nil), tx.Statement.Vars...),
		})
	}); err != nil {
		t.Fatalf("register user query capture: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
	return &queries
}

func round5VarsContain(vars []interface{}, want string) bool {
	for _, value := range vars {
		if s, ok := value.(string); ok && s == want {
			return true
		}
	}
	return false
}

func round5UsesInPredicate(sql string) bool {
	upper := strings.ToUpper(sql)
	return strings.Contains(upper, "IN (") || strings.Contains(upper, "IN(")
}

func round5FlagName(enabled bool) string {
	if enabled {
		return "flag on"
	}
	return "flag off"
}

func round5ProvisioningEnv(t *testing.T, enabled, sync bool) (*orgUsersServiceEnv, uint, string) {
	t.Helper()
	env, defaultOrg := newOrgUsersProvisioningEnv(t, enabled)
	env.cfg.Ldap.User.Sync = sync
	if !enabled {
		return env, 0, ""
	}
	return env, defaultOrg.Id, model.OrgRoleMember
}

func round5MapStrict(env *orgUsersServiceEnv, username, email, first, last string) (*model.User, error) {
	return (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
		Username: username, Email: email, FirstName: first, LastName: last, Enabled: true,
	})
}

func round5SQLContains(sql, filter string) bool {
	return strings.Contains(strings.ToLower(sql), strings.ToLower(filter))
}

func round5AssertExactQueries(t *testing.T, queries []round5CapturedQuery, raw, filter, label string) {
	t.Helper()
	for _, q := range queries {
		if !round5SQLContains(q.sql, filter) || !round5VarsContain(q.vars, raw) {
			continue
		}
		if round5UsesInPredicate(q.sql) {
			t.Fatalf("%s used IN collation: %s vars=%v", label, q.sql, q.vars)
		}
		if !strings.Contains(q.sql, "username = ?") {
			t.Fatalf("%s SQL = %s, want exact username = ? predicate", label, q.sql)
		}
		return
	}
	t.Fatalf("%s query not captured: %+v", label, queries)
}

func round5AssertInQuery(t *testing.T, queries []round5CapturedQuery, filter, label string) {
	t.Helper()
	for _, q := range queries {
		if !round5SQLContains(q.sql, filter) {
			continue
		}
		if !round5UsesInPredicate(q.sql) {
			t.Fatalf("%s SQL = %s, want IN collation predicate", label, q.sql)
		}
		return
	}
	t.Fatalf("%s query not captured: %+v", label, queries)
}

func TestFlagOffOauthLDAPLegacyEmailSyncPreservesRawLocalUsername(t *testing.T) {
	const directoryUID = "al ice"
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=al ice,dc=example,dc=com", uid: directoryUID,
		mail: "legacy-raw@example.com", givenName: "Al", sn: "Ice",
	})
	env, _ := newOAuthLDAPEnvWithFlag(t, srv, false)
	existing := env.createUser(directoryUID, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, existing, "stale-raw@example.com", "Before Raw")
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
		OpenId: "open-flag-off-raw-preserve", Username: "oauth-flag-off-raw-preserve",
		Email: "Legacy-Raw@Example.com", Name: "OAuth Raw Preserve",
	}, "github")
	if err != nil || linked == nil || linked.Id != existing.Id {
		t.Fatalf("flag-off OAuth LDAP raw email sync err=%v user=%+v want %d", err, linked, existing.Id)
	}
	if linked.Username != directoryUID || linked.Email != "legacy-raw@example.com" || linked.Nickname != "Al Ice" {
		t.Fatalf("flag-off OAuth LDAP raw email sync user=%+v, want raw username preserved and profile refreshed", linked)
	}
	var stored model.User
	if err := env.db.First(&stored, existing.Id).Error; err != nil ||
		stored.Username != directoryUID || stored.Email != "legacy-raw@example.com" ||
		stored.Nickname != "Al Ice" {
		t.Fatalf("stored after flag-off raw email sync user=%+v err=%v", stored, err)
	}
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	if afterUsers != beforeUsers || afterThirds != beforeThirds+1 {
		t.Fatalf("flag-off OAuth LDAP raw email sync counts users=%d->%d thirds=%d->%d, want unchanged users and one link",
			beforeUsers, afterUsers, beforeThirds, afterThirds)
	}
	requireOauthUserThird(t, env, "open-flag-off-raw-preserve", existing.Id)

	reused, err := (&LdapService{}).Authenticate(directoryUID, "directory-pass")
	if err != nil || reused == nil || reused.Id != existing.Id || reused.Username != directoryUID {
		t.Fatalf("strict LDAP login after flag-off raw email sync err=%v user=%+v want %d raw", err, reused, existing.Id)
	}
	if countAllOrgUsers(t, env.db) != afterUsers {
		t.Fatal("strict LDAP login after flag-off raw email sync created a duplicate")
	}
}

func TestLdapUnicodeStrippedConflictFailsClosed(t *testing.T) {
	const directoryUID = "Ä lice"
	env, orgID, orgRole := round5ProvisioningEnv(t, true, false)
	local := env.createUser("Älice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, local, "local-umlaut@example.com", "Local Umlaut")
	beforeUsers := countAllOrgUsers(t, env.db)
	user, err := round5MapStrict(env, directoryUID, "dir-umlaut@example.com", "Ä", "Lice")
	if user != nil || !errors.Is(err, ErrLdapUsernameConflict) {
		t.Fatalf("unicode raw-only LDAP mapping err=%v user=%+v, want ErrLdapUsernameConflict", err, user)
	}
	var stored model.User
	if err := env.db.First(&stored, local.Id).Error; err != nil ||
		stored.Username != "Älice" || stored.Email != "local-umlaut@example.com" ||
		stored.Nickname != "Local Umlaut" {
		t.Fatalf("unicode raw-only LDAP conflict changed local account: %+v err=%v", stored, err)
	}
	if countAllOrgUsers(t, env.db) != beforeUsers || env.userCount(directoryUID) != 0 || env.userCount("älice") != 0 {
		t.Fatalf("unicode raw-only LDAP conflict changed users=%d raw=%d stripped=%d, want %d/0/0",
			countAllOrgUsers(t, env.db), env.userCount(directoryUID), env.userCount("älice"), beforeUsers)
	}
}

func TestLdapRawUsernameReuseDespiteStrippedCanonicalAccount(t *testing.T) {
	const directoryUID = "al ice"
	for _, enabled := range []bool{true, false} {
		t.Run(round5FlagName(enabled), func(t *testing.T) {
			env, orgID, orgRole := round5ProvisioningEnv(t, enabled, true)
			raw := env.createUser(directoryUID, model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
			canonical := env.createUser("alice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
			setOAuthLDAPUserProfile(t, env, raw, "raw-before@example.com", "Raw Before")
			setOAuthLDAPUserProfile(t, env, canonical, "canonical-before@example.com", "Canonical Before")
			beforeUsers := countAllOrgUsers(t, env.db)
			user, err := round5MapStrict(env, directoryUID, "raw-after@example.com", "Al", "Ice")
			if err != nil || user == nil || user.Id != raw.Id || user.Username != directoryUID ||
				user.Email != "raw-after@example.com" || user.Nickname != "Al Ice" {
				t.Fatalf("strict raw LDAP reuse with canonical coexisting err=%v user=%+v want %d", err, user, raw.Id)
			}
			var storedCanonical model.User
			if err := env.db.First(&storedCanonical, canonical.Id).Error; err != nil ||
				storedCanonical.Username != "alice" || storedCanonical.Email != "canonical-before@example.com" ||
				storedCanonical.Nickname != "Canonical Before" {
				t.Fatalf("stripped canonical account changed: %+v err=%v", storedCanonical, err)
			}
			if countAllOrgUsers(t, env.db) != beforeUsers {
				t.Fatal("strict raw LDAP reuse created a duplicate")
			}
		})
	}
}

func TestLdapStrippedCanonicalInsertBetweenCheckAndRawCreate(t *testing.T) {
	const directoryUID = "al ice"
	for _, enabled := range []bool{true, false} {
		t.Run(round5FlagName(enabled), func(t *testing.T) {
			env, orgID, orgRole := round5ProvisioningEnv(t, enabled, true)
			var injected bool
			const callbackName = "test:ldap_round5_inject_canonical_after_conflict_check"
			if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if injected || round5UserTable(tx) != "users" {
					return
				}
				sql := strings.ToLower(tx.Statement.SQL.String())
				conflictCheck := false
				switch tx.Statement.Dest.(type) {
				case *[]string:
					conflictCheck = strings.Contains(sql, "username")
				case *[]model.User:
					conflictCheck = strings.Contains(sql, "lower(username)")
				}
				if !conflictCheck {
					return
				}
				injected = true
				canonical := &model.User{
					Username: "alice", Role: model.RoleSelfService,
					OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE,
				}
				if err := env.db.Create(canonical).Error; err != nil {
					t.Errorf("inject canonical account: %v", err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
			beforeUsers := countAllOrgUsers(t, env.db)
			first, firstErr := round5MapStrict(env, directoryUID, "raw-race@example.com", "Al", "Ice")
			if !injected {
				t.Fatal("injection hook did not run at the stripped-conflict check")
			}
			if env.userCount(directoryUID) > 0 {
				if firstErr != nil || first == nil || first.Username != directoryUID {
					t.Fatalf("raw account exists but first mapping failed: err=%v user=%+v", firstErr, first)
				}
				again, err := round5MapStrict(env, directoryUID, "raw-race@example.com", "Al", "Ice")
				if err != nil || again == nil || again.Id != first.Id || again.Username != directoryUID {
					t.Fatalf("raw account locked out after concurrent canonical insert: err=%v user=%+v", err, again)
				}
				if countAllOrgUsers(t, env.db) != beforeUsers+2 {
					t.Fatalf("raw+canonical user count=%d, want %d", countAllOrgUsers(t, env.db), beforeUsers+2)
				}
			} else {
				if !errors.Is(firstErr, ErrLdapUsernameConflict) || first != nil {
					t.Fatalf("raw creation without raw account err=%v user=%+v, want ErrLdapUsernameConflict", firstErr, first)
				}
				again, err := round5MapStrict(env, directoryUID, "raw-race@example.com", "Al", "Ice")
				if !errors.Is(err, ErrLdapUsernameConflict) || again != nil {
					t.Fatalf("canonical-only repeated raw mapping err=%v user=%+v, want ErrLdapUsernameConflict", err, again)
				}
				if countAllOrgUsers(t, env.db) != beforeUsers+1 {
					t.Fatalf("canonical-only user count=%d, want %d", countAllOrgUsers(t, env.db), beforeUsers+1)
				}
			}
			if env.userCount("alice") != 1 {
				t.Fatalf("canonical account count=%d, want 1", env.userCount("alice"))
			}
		})
	}
}

func TestLdapStrictCreateRechecksStrippedCanonicalConflict(t *testing.T) {
	const directoryUID = "al ice"
	canonicalUser := func(orgID uint, orgRole string) *model.User {
		return &model.User{
			Username: "alice", Role: model.RoleSelfService,
			OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE,
		}
	}
	t.Run("flag on", func(t *testing.T) {
		env, orgID, orgRole := round5ProvisioningEnv(t, true, true)
		injected := false
		const callbackName = "test:ldap_round5_inject_after_default_org_lock"
		if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if injected || lockTestTable(tx) != "organizations" || !lockTestLocksUpdate(tx) {
				return
			}
			injected = true
			canonical := canonicalUser(orgID, orgRole)
			if err := tx.Session(&gorm.Session{NewDB: true, SkipHooks: true}).Create(canonical).Error; err != nil {
				t.Errorf("inject canonical account in provisioning transaction: %v", err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
		beforeUsers := countAllOrgUsers(t, env.db)
		user, err := round5MapStrict(env, directoryUID, "raw-race@example.com", "Al", "Ice")
		if !injected {
			t.Fatal("injection hook did not run after the default organization lock")
		}
		if user != nil || !errors.Is(err, ErrLdapUsernameConflict) {
			t.Fatalf("flag-on strict creation with injected canonical err=%v user=%+v, want ErrLdapUsernameConflict", err, user)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers || env.userCount(directoryUID) != 0 || env.userCount("alice") != 0 {
			t.Fatalf("flag-on conflict users=%d raw=%d canonical=%d, want %d/0/0",
				countAllOrgUsers(t, env.db), env.userCount(directoryUID), env.userCount("alice"), beforeUsers)
		}
	})
	t.Run("flag off", func(t *testing.T) {
		env, _, _ := round5ProvisioningEnv(t, false, true)
		injected := false
		const callbackName = "test:ldap_round5_inject_before_quota_recheck"
		if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if injected || round5UserTable(tx) != "users" {
				return
			}
			if _, ok := tx.Statement.Dest.(*[]string); !ok || !round5SQLContains(tx.Statement.SQL.String(), "username") {
				return
			}
			injected = true
			if err := env.db.Create(canonicalUser(0, "")).Error; err != nil {
				t.Errorf("inject canonical account before quota recheck: %v", err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
		beforeUsers := countAllOrgUsers(t, env.db)
		user, err := round5MapStrict(env, directoryUID, "raw-race@example.com", "Al", "Ice")
		if !injected {
			t.Fatal("injection hook did not run before the quota recheck")
		}
		if user != nil || !errors.Is(err, ErrLdapUsernameConflict) {
			t.Fatalf("flag-off strict creation with injected canonical err=%v user=%+v, want ErrLdapUsernameConflict", err, user)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers+1 || env.userCount(directoryUID) != 0 || env.userCount("alice") != 1 {
			t.Fatalf("flag-off conflict users=%d raw=%d canonical=%d, want %d/0/1",
				countAllOrgUsers(t, env.db), env.userCount(directoryUID), env.userCount("alice"), beforeUsers+1)
		}
	})
}

func TestOauthEmailLinkRejectsStrippedConflictInjectedAfterResolve(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=al ice,dc=example,dc=com", uid: "al ice", mail: "alice-link-race@example.com",
		givenName: "Al", sn: "Ice",
	})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	env.cfg.Ldap.User.Sync = true
	raw := env.createUser("al ice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, raw, "alice-link-race@example.com", "Raw Before")
	directoryUser, err := (&LdapService{}).GetUserInfoByEmailLdap("alice-link-race@example.com")
	if err != nil {
		t.Fatalf("load LDAP directory user: %v", err)
	}
	target, err := (&UserService{}).resolveOauthEmailTarget(env.db, directoryUser, "alice-link-race@example.com")
	if err != nil || target == nil || target.Id != raw.Id {
		t.Fatalf("resolve raw LDAP candidate err=%v target=%+v want %d", err, target, raw.Id)
	}
	var rawAfterResolve model.User
	if err := env.db.First(&rawAfterResolve, raw.Id).Error; err != nil {
		t.Fatal(err)
	}
	canonical := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, canonical, "canonical-other@example.com", "Canonical")
	beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
	linked, err := (&UserService{}).linkOauthEmailTarget(
		&model.OauthUser{OpenId: "open-ldap-conflict-race", Username: "oauth-conflict-race",
			Email: "alice-link-race@example.com", VerifiedEmail: true},
		"github", "github", "alice-link-race@example.com", directoryUser, target,
	)
	if linked != nil || !errors.Is(err, ErrOauthEmailLinkRejected) {
		t.Fatalf("link after stripped-canonical injection err=%v user=%+v, want ErrOauthEmailLinkRejected", err, linked)
	}
	afterUsers, afterThirds := oauthLDAPCounts(t, env)
	if afterUsers != beforeUsers || afterThirds != beforeThirds ||
		orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", "open-ldap-conflict-race") != 0 {
		t.Fatal("stripped-conflict OAuth link rejection wrote users or UserThird")
	}
	var storedRaw model.User
	if err := env.db.First(&storedRaw, raw.Id).Error; err != nil ||
		storedRaw.Username != rawAfterResolve.Username || storedRaw.Email != rawAfterResolve.Email ||
		storedRaw.Nickname != rawAfterResolve.Nickname {
		t.Fatalf("stripped-conflict OAuth link rejection changed raw candidate: %+v err=%v", storedRaw, err)
	}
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
		if !ok {
			t.Fatalf("ldapUsernameLookupQuery(%q) returned no query", raw)
		}
		return query.Find(&rows)
	})
}

func TestLdapUsernameExactPredicateByDialect(t *testing.T) {
	env, _, _ := round5ProvisioningEnv(t, true, false)
	for _, tc := range []struct{ dialect, want string }{
		{"mysql", "CAST(username AS BINARY) = "},
		{"postgres", `COLLATE "C" = `},
		{"sqlite", "username = "},
	} {
		sql := round5LookupSQL(t, env.db, tc.dialect, "é va")
		if !strings.Contains(sql, tc.want) || round5UsesInPredicate(sql) {
			t.Fatalf("%s raw-only lookup SQL = %q, want %q without IN", tc.dialect, sql, tc.want)
		}
		if canonical := round5LookupSQL(t, env.db, tc.dialect, "Alice"); canonical == sql || !round5UsesInPredicate(canonical) {
			t.Fatalf("%s canonical case-only lookup SQL = %q, want IN collation predicate", tc.dialect, canonical)
		}
	}
}

func TestLdapRawOnlyLookupUsesExactEqualityPredicate(t *testing.T) {
	env, defaultOrg, _ := round5ProvisioningEnv(t, true, true)
	local := env.createUser("e va", model.RoleSelfService, defaultOrg, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, local, "local-eva@example.com", "Local E VA")
	queries := captureRound5UserQueries(t, env.db)
	beforeUsers := countAllOrgUsers(t, env.db)
	created, err := round5MapStrict(env, "é va", "dir-eva@example.com", "É", "Va")
	if err != nil || created == nil || created.Id == local.Id || created.Username != "é va" {
		t.Fatalf("strict raw-only accented lookup err=%v user=%+v local=%d, want new raw account", err, created, local.Id)
	}
	if countAllOrgUsers(t, env.db) != beforeUsers+1 {
		t.Fatalf("strict raw-only accented lookup user count=%d, want %d", countAllOrgUsers(t, env.db), beforeUsers+1)
	}
	var storedLocal model.User
	if err := env.db.First(&storedLocal, local.Id).Error; err != nil ||
		storedLocal.Username != "e va" || storedLocal.Email != "local-eva@example.com" ||
		storedLocal.Nickname != "Local E VA" {
		t.Fatalf("raw-only accented lookup matched/changed local e va: %+v err=%v", storedLocal, err)
	}
	round5AssertExactQueries(t, *queries, "é va", "order by", "raw-only lookup")

	*queries = nil
	matched, err := ldapUsernameMatchesLockedAccount(env.db, local.Id, "é va")
	if err != nil || matched {
		t.Fatalf("locked recheck for e va against é va = %v err=%v, want false nil", matched, err)
	}
	round5AssertExactQueries(t, *queries, "é va", "id = ?", "locked raw-only recheck")
	matchedRaw, err := ldapUsernameMatchesLockedAccount(env.db, created.Id, "é va")
	if err != nil || !matchedRaw {
		t.Fatalf("locked raw match = %v err=%v, want true nil", matchedRaw, err)
	}

	*queries = nil
	if _, err := ldapUsernameMatchesLockedAccount(env.db, local.Id, "Alice"); err != nil {
		t.Fatal(err)
	}
	round5AssertInQuery(t, *queries, "id = ?", "canonical case-only lookup")
}
