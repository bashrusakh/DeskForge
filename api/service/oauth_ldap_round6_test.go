package service

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

func TestLdapCanonicalAccentedIdentityAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		env := stage4PortabilityEnv(t, db)
		env.cfg.Ldap.User.Sync = true
		org := env.createOrg("LDAP Accent "+name, 0)
		clearUsers := func() {
			testNoErr(t, db.Session(&gorm.Session{AllowGlobalUpdate: true}).Where("1 = 1").Delete(&model.User{}).Error, "clear users")
		}

		for _, tc := range []struct {
			name, localName, localEmail, localNickname, directoryName, wantName string
			legacy                                                              bool
		}{
			{"accent folded account not reused or renamed", "eloise", "local-eloise@example.com", "Local Eloise", "éloïse", "éloïse", false},
			{"legacy mapping rejects accent folded account", "eva", "local-eva@example.com", "Local Eva", "é va", "éva", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.legacy {
					prevEnvFlag, prevGlobalFlag := env.cfg.App.OrganizationsEnabled, global.Config.App.OrganizationsEnabled
					env.cfg.App.OrganizationsEnabled, global.Config.App.OrganizationsEnabled = false, false
					defer func() {
						env.cfg.App.OrganizationsEnabled, global.Config.App.OrganizationsEnabled = prevEnvFlag, prevGlobalFlag
					}()
				}
				clearUsers()
				localOrgID, localOrgRole := org.Id, model.OrgRoleMember
				if tc.legacy {
					localOrgID, localOrgRole = 0, ""
				}
				local := env.createUser(tc.localName, model.RoleSelfService, localOrgID, localOrgRole, model.COMMON_STATUS_ENABLE)
				setOAuthLDAPUserProfile(t, env, local, tc.localEmail, tc.localNickname)
				before := countAllOrgUsers(t, env.db)
				lu := &LdapUser{Username: tc.directoryName, Email: "dir-" + tc.localName + "@example.com", FirstName: "É", LastName: "Directory", Enabled: true}
				var user *model.User
				var err error
				if tc.legacy {
					user, err = (&LdapService{}).mapToLocalUserByEmail(&env.cfg.Ldap, lu)
				} else {
					user, err = (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, lu)
				}
				if name == "mysql" {
					exactCreated := err == nil && user != nil && user.Id != local.Id && user.Username == tc.wantName
					boundedFailure := user == nil && errors.Is(err, ErrLdapCreateUserFailed)
					testRequire(t, exactCreated || boundedFailure, "%s mysql err=%v user=%+v, want exact new account or bounded create failure", tc.name, err, user)
					wantCount := before
					if exactCreated {
						wantCount++
					}
					testRequire(t, countAllOrgUsers(t, env.db) == wantCount, "%s mysql count=%d want %d", tc.name, countAllOrgUsers(t, env.db), wantCount)
				} else {
					testRequire(t, err == nil && user != nil && user.Id != local.Id && user.Username == tc.wantName, "%s err=%v user=%+v local=%d, want new exact account", tc.name, err, user, local.Id)
					testRequire(t, countAllOrgUsers(t, env.db) == before+1, "%s count=%d want %d", tc.name, countAllOrgUsers(t, env.db), before+1)
				}
				requireOAuthLDAPUserUnchanged(t, env, local)
				if tc.legacy {
					return
				}
				synced, err := syncLdapProfileUser(local.Id, lu, true)
				testRequire(t, synced == nil && errors.Is(err, errLdapIdentityChanged), "accented sync against folded account sync=%+v err=%v, want identity changed", synced, err)
				requireOAuthLDAPUserUnchanged(t, env, local)
				matched, err := ldapUsernameMatchesLockedAccount(env.db, local.Id, lu.Username)
				testRequire(t, err == nil && !matched, "locked accented recheck matched folded account: matched=%v err=%v", matched, err)
			})
		}

		t.Run("case variant reuse and locked exact matcher", func(t *testing.T) {
			clearUsers()
			stored := env.createUser("ÉLOÏSE", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			setOAuthLDAPUserProfile(t, env, stored, "stored-eloise@example.com", "Stored Eloise")
			before := countAllOrgUsers(t, env.db)
			matched, err := ldapUsernameMatchesLockedAccount(env.db, stored.Id, "éloïse")
			testRequire(t, err == nil && matched, "locked case variant match=%v err=%v want true nil", matched, err)
			user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "ÉLOÏSE", Email: "dir-eloise@example.com", FirstName: "Éloïse", LastName: "Directory", Enabled: true})
			testRequire(t, err == nil && user != nil && user.Id == stored.Id && user.Username == "éloïse" && user.Email == "dir-eloise@example.com" && user.Nickname == "Éloïse Directory", "case variant reuse err=%v user=%+v want id=%d", err, user, stored.Id)
			testRequire(t, countAllOrgUsers(t, env.db) == before, "case variant reuse changed count")
		})
	})
}

func TestLdapCaseVariantCandidateRetrievalAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		env := stage4PortabilityEnv(t, db)
		env.cfg.Ldap.User.Sync = true
		org := env.createOrg("LDAP Case Retrieval "+name, 0)
		clearUsers := func() {
			testNoErr(t, db.Session(&gorm.Session{AllowGlobalUpdate: true}).Where("1 = 1").Delete(&model.User{}).Error, "clear users")
		}

		for _, tc := range []struct {
			name, stored, directory, wantUsername, email, first, last string
			legacy                                                    bool
		}{
			{"mixed-case ascii legacy account", "LEGACYUSER", "legacyuser", "legacyuser", "legacy-user@example.com", "Legacy", "User", false},
			{"mixed-case accented legacy account", "ÉLOÏSE", "éloïse", "éloïse", "eloise@example.com", "Éloïse", "Directory", false},
			{"flag-off formatted legacy account", "ALICE", "al ice", "alice", "alice@example.com", "Alice", "Legacy", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.legacy {
					prevEnvFlag, prevGlobalFlag := env.cfg.App.OrganizationsEnabled, global.Config.App.OrganizationsEnabled
					env.cfg.App.OrganizationsEnabled, global.Config.App.OrganizationsEnabled = false, false
					defer func() {
						env.cfg.App.OrganizationsEnabled, global.Config.App.OrganizationsEnabled = prevEnvFlag, prevGlobalFlag
					}()
				}
				clearUsers()
				orgID, orgRole := org.Id, model.OrgRoleMember
				if tc.legacy {
					orgID, orgRole = 0, ""
				}
				stored := env.createUser(tc.stored, model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
				setOAuthLDAPUserProfile(t, env, stored, "stale@example.com", "Before")
				before := countAllOrgUsers(t, env.db)
				lu := &LdapUser{Username: tc.directory, Email: tc.email, FirstName: tc.first, LastName: tc.last, Enabled: true}
				var user *model.User
				var err error
				if tc.legacy {
					user, err = (&LdapService{}).mapToLocalUserByEmail(&env.cfg.Ldap, lu)
				} else {
					user, err = (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, lu)
				}
				testRequire(t, err == nil && user != nil && user.Id == stored.Id, "%s: err=%v user=%+v want reused id=%d", tc.name, err, user, stored.Id)
				requireProfile := tc.first + " " + tc.last
				testRequire(t, user.Username == tc.wantUsername && user.Email == tc.email && user.Nickname == requireProfile, "%s: refreshed user=%+v want username=%q profile refreshed", tc.name, user, tc.wantUsername)
				var current model.User
				testNoErr(t, db.First(&current, stored.Id).Error, "load refreshed user")
				testRequire(t, current.Username == tc.wantUsername && current.Email == tc.email && current.Nickname == requireProfile, "%s: stored user=%+v want username=%q profile refreshed", tc.name, current, tc.wantUsername)
				testRequire(t, countAllOrgUsers(t, env.db) == before && env.userCount(tc.wantUsername) == 1, "%s: users=%d want %d and one %q", tc.name, countAllOrgUsers(t, env.db), before, tc.wantUsername)
			})
		}
	})
}

func TestLdapCaseVariantAmbiguityAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		if name == "mysql" {
			t.Skip("case-insensitive unique username index prevents storing case-variant duplicates")
		}
		env := stage4PortabilityEnv(t, db)
		env.cfg.Ldap.User.Sync = false
		org := env.createOrg("LDAP Case Ambiguity "+name, 0)
		first := env.createUser("Alice", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		second := env.createUser("ALICE", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, first, "first@example.com", "First")
		setOAuthLDAPUserProfile(t, env, second, "second@example.com", "Second")
		before := countAllOrgUsers(t, env.db)
		user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "alice", Email: "dir@example.com", FirstName: "Alice", LastName: "Ambiguous", Enabled: true})
		testRequire(t, user == nil && errors.Is(err, ErrLdapAmbiguousAccount), "ambiguous case variants err=%v user=%+v want ErrLdapAmbiguousAccount", err, user)
		testRequire(t, countAllOrgUsers(t, env.db) == before, "ambiguous case variants changed count")
		requireOAuthLDAPUserUnchanged(t, env, first)
		requireOAuthLDAPUserUnchanged(t, env, second)

		srv := newFakeLDAPServer(t, false, fakeLDAPUser{dn: "uid=alice,dc=example,dc=com", uid: "alice", mail: "ambiguous-oauth@example.com", givenName: "Alice", sn: "Ambiguous"})
		enableOauthTestLDAP(env, srv)
		createOauthTestProvider(t, env)
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		oauthErr, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "open-case-ambiguous", Username: "oauth-ambiguous", Email: "Ambiguous-OAuth@Example.com", Name: "OAuth Ambiguous", VerifiedEmail: true}, "github")
		testRequire(t, linked == nil && errors.Is(oauthErr, ErrOauthEmailLinkRejected), "ambiguous OAuth LDAP resolution err=%v user=%+v want ErrOauthEmailLinkRejected", oauthErr, linked)
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		testRequire(t, afterUsers == beforeUsers && afterThirds == beforeThirds, "ambiguous OAuth LDAP resolution wrote users=%d->%d thirds=%d->%d", beforeUsers, afterUsers, beforeThirds, afterThirds)
		requireOAuthLDAPUserUnchanged(t, env, first)
		requireOAuthLDAPUserUnchanged(t, env, second)
	})
}

func TestOAuthLdapCaseVariantCandidateReuseAcrossEngines(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{dn: "uid=legacyuser,dc=example,dc=com", uid: "legacyuser", mail: "ldap-case@example.com", givenName: "Legacy", sn: "User"})
		env := stage4PortabilityEnv(t, db)
		enableOauthTestLDAP(env, srv)
		createOauthTestProvider(t, env)
		org := env.createOrg("LDAP OAuth Case Reuse "+name, 0)
		stored := env.createUser("LEGACYUSER", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, stored, "stale-local@example.com", "Before")
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "open-case-reuse", Username: "oauth-case-reuse", Email: "LDAP-Case@Example.com", Name: "OAuth Case", VerifiedEmail: true}, "github")
		testRequire(t, err == nil && linked != nil && linked.Id == stored.Id, "OAuth LDAP case variant reuse err=%v user=%+v want %d", err, linked, stored.Id)
		testRequire(t, linked.Username == "legacyuser" && linked.Email == "ldap-case@example.com" && linked.Nickname == "Legacy User", "OAuth LDAP case variant refreshed user=%+v", linked)
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		testRequire(t, afterUsers == beforeUsers && afterThirds == beforeThirds+1, "OAuth LDAP case variant counts users=%d->%d thirds=%d->%d want unchanged users and one link", beforeUsers, afterUsers, beforeThirds, afterThirds)
		requireOauthUserThird(t, env, "open-case-reuse", stored.Id)
		var current model.User
		testNoErr(t, db.First(&current, stored.Id).Error, "load OAuth reused user")
		testRequire(t, current.Username == "legacyuser" && current.Email == "ldap-case@example.com" && current.Nickname == "Legacy User", "OAuth LDAP case variant stored user=%+v", current)
	})
}

func TestLdapMySQLCaseInsensitiveCollationFallbackScan(t *testing.T) {
	db := openTestMySQLEngine(t)
	for _, collation := range []string{"utf8mb4_general_ci", "utf8mb4_unicode_ci"} {
		t.Run(collation, func(t *testing.T) {
			var originalCharset, originalCollation string
			testNoErr(t, db.Raw("SELECT c.CHARACTER_SET_NAME, t.TABLE_COLLATION FROM information_schema.TABLES t JOIN information_schema.COLLATION_CHARACTER_SET_APPLICABILITY c ON c.COLLATION_NAME = t.TABLE_COLLATION WHERE t.TABLE_SCHEMA = DATABASE() AND t.TABLE_NAME = 'users'").Row().Scan(&originalCharset, &originalCollation), "read users table collation")
			testRequire(t, originalCharset != "" && originalCollation != "", "users table charset=%q collation=%q", originalCharset, originalCollation)
			testNoErr(t, db.Exec("ALTER TABLE users CONVERT TO CHARACTER SET utf8mb4 COLLATE "+collation).Error, "convert users table to "+collation)
			t.Cleanup(func() {
				_ = db.Exec("ALTER TABLE users CONVERT TO CHARACTER SET " + originalCharset + " COLLATE " + originalCollation).Error
			})
			reset := func(t *testing.T) {
				t.Helper()
				for _, value := range []any{&model.UserThird{}, &model.User{}, &model.Oauth{}} {
					if err := db.Session(&gorm.Session{AllowGlobalUpdate: true}).Where("1 = 1").Delete(value).Error; err != nil {
						t.Fatalf("clear %T: %v", value, err)
					}
				}
			}

			t.Run("canonical case variant reuse", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				env.cfg.Ldap.User.Sync = true
				org := env.createOrg("MySQL CI LDAP "+collation, 0)
				stored := env.createUser("ẞa", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				setOAuthLDAPUserProfile(t, env, stored, "stale-sharp@example.com", "Before")
				before := countAllOrgUsers(t, env.db)
				user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "ßa", Email: "sharp-s@example.com", FirstName: "Sharp", LastName: "S", Enabled: true})
				testRequire(t, err == nil && user != nil && user.Id == stored.Id && user.Username == "ßa" && user.Email == "sharp-s@example.com" && user.Nickname == "Sharp S", "%s sharp-S case reuse err=%v user=%+v want id=%d", collation, err, user, stored.Id)
				testRequire(t, countAllOrgUsers(t, env.db) == before && env.userCount("ßa") == 1, "%s sharp-S case reuse users=%d want %d and one ßa", collation, countAllOrgUsers(t, env.db), before)
			})

			t.Run("case variant ambiguity", func(t *testing.T) {
				reset(t)
				env := stage4PortabilityEnv(t, db)
				env.cfg.Ldap.User.Sync = false
				org := env.createOrg("MySQL CI Ambiguity "+collation, 0)
				first := env.createUser("ßa", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				second := env.createUser("ẞa", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
				setOAuthLDAPUserProfile(t, env, first, "first-sharp@example.com", "First")
				setOAuthLDAPUserProfile(t, env, second, "second-sharp@example.com", "Second")
				before := countAllOrgUsers(t, env.db)
				user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "ßa", Email: "dir-sharp@example.com", FirstName: "Sharp", LastName: "Ambiguous", Enabled: true})
				testRequire(t, user == nil && errors.Is(err, ErrLdapAmbiguousAccount), "%s ambiguous sharp-S variants err=%v user=%+v want ErrLdapAmbiguousAccount", collation, err, user)
				testRequire(t, countAllOrgUsers(t, env.db) == before, "%s ambiguous sharp-S variants changed count", collation)
				requireOAuthLDAPUserUnchanged(t, env, first)
				requireOAuthLDAPUserUnchanged(t, env, second)

				srv := newFakeLDAPServer(t, false, fakeLDAPUser{dn: "uid=ßa,dc=example,dc=com", uid: "ßa", mail: "sharp-oauth@example.com", givenName: "Sharp", sn: "Ambiguous"})
				enableOauthTestLDAP(env, srv)
				createOauthTestProvider(t, env)
				beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
				oauthErr, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "open-sharp-ambiguous", Username: "oauth-sharp", Email: "Sharp-OAuth@Example.com", Name: "OAuth Sharp", VerifiedEmail: true}, "github")
				testRequire(t, linked == nil && errors.Is(oauthErr, ErrOauthEmailLinkRejected), "%s ambiguous sharp-S OAuth LDAP resolution err=%v user=%+v want ErrOauthEmailLinkRejected", collation, oauthErr, linked)
				afterUsers, afterThirds := oauthLDAPCounts(t, env)
				testRequire(t, afterUsers == beforeUsers && afterThirds == beforeThirds, "%s ambiguous sharp-S OAuth LDAP resolution wrote users=%d->%d thirds=%d->%d", collation, beforeUsers, afterUsers, beforeThirds, afterThirds)
				requireOAuthLDAPUserUnchanged(t, env, first)
				requireOAuthLDAPUserUnchanged(t, env, second)
			})
		})
	}
}

func TestLdapMySQLBinaryCollationCaseVariantReuse(t *testing.T) {
	db := openTestMySQLEngine(t)
	env := stage4PortabilityEnv(t, db)
	env.cfg.Ldap.User.Sync = true
	org := env.createOrg("MySQL Binary LDAP", 0)
	var originalCharset, originalCollation string
	testNoErr(t, db.Raw("SELECT c.CHARACTER_SET_NAME, t.TABLE_COLLATION FROM information_schema.TABLES t JOIN information_schema.COLLATION_CHARACTER_SET_APPLICABILITY c ON c.COLLATION_NAME = t.TABLE_COLLATION WHERE t.TABLE_SCHEMA = DATABASE() AND t.TABLE_NAME = 'users'").Row().Scan(&originalCharset, &originalCollation), "read users table collation")
	testRequire(t, originalCharset != "" && originalCollation != "", "users table charset=%q collation=%q", originalCharset, originalCollation)
	testNoErr(t, db.Exec("ALTER TABLE users CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_bin").Error, "convert users table to utf8mb4_bin")
	t.Cleanup(func() {
		_ = db.Exec("ALTER TABLE users CONVERT TO CHARACTER SET " + originalCharset + " COLLATE " + originalCollation).Error
	})
	stored := env.createUser("LEGACYUSER", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, stored, "stale@example.com", "Before")
	before := countAllOrgUsers(t, env.db)
	user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "legacyuser", Email: "binary-case@example.com", FirstName: "Legacy", LastName: "User", Enabled: true})
	testRequire(t, err == nil && user != nil && user.Id == stored.Id && user.Username == "legacyuser" && user.Email == "binary-case@example.com" && user.Nickname == "Legacy User", "MySQL binary collation case reuse err=%v user=%+v want %d", err, user, stored.Id)
	testRequire(t, countAllOrgUsers(t, env.db) == before && env.userCount("legacyuser") == 1, "MySQL binary collation case reuse users=%d want %d", countAllOrgUsers(t, env.db), before)
}

func TestLdapLegacyOAuthCreationSharesStrictCreateSerialization(t *testing.T) {
	env, _, _ := round5ProvisioningEnv(t, false, false)
	strictPreInsert, legacyInitial := make(chan struct{}), make(chan struct{})
	releaseStrict, legacyRecheck := make(chan struct{}), make(chan struct{})
	var strictOnce, legacyRecheckOnce, releaseOnce sync.Once
	var legacyLookups atomic.Int32
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseStrict) }) })
	round4QueryAfter(t, env.db, "test:ldap_round6_creation_serialization", func(tx *gorm.DB) {
		if isTestLdapConflictScan(tx) {
			strictOnce.Do(func() {
				close(strictPreInsert)
				<-releaseStrict
			})
			return
		}
		if !isTestLdapCandidateLookup(tx) {
			return
		}
		sql := normalizeTestSQL(tx.Statement.SQL.String())
		if !strings.Contains(sql, "username in") {
			return
		}
		if legacyLookups.Add(1) == 1 {
			close(legacyInitial)
			<-strictPreInsert
			return
		}
		legacyRecheckOnce.Do(func() { close(legacyRecheck) })
	})
	type result struct {
		user *model.User
		err  error
	}
	legacyCh, strictCh := make(chan result, 1), make(chan result, 1)
	go func() {
		user, err := (&LdapService{}).mapToLocalUserByEmail(&env.cfg.Ldap, &LdapUser{Username: "al ice", Email: "legacy-create@example.com", FirstName: "Al", LastName: "Ice", Enabled: true})
		legacyCh <- result{user, err}
	}()
	go func() {
		user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "al ice", Email: "strict-create@example.com", FirstName: "Al", LastName: "Ice", Enabled: true})
		strictCh <- result{user, err}
	}()
	stage4WaitValue(t, strictPreInsert, "strict creation conflict scan")
	stage4WaitValue(t, legacyInitial, "legacy initial lookup")
	legacyEnteredEarly := false
	select {
	case <-legacyRecheck:
		legacyEnteredEarly = true
	case <-time.After(200 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(releaseStrict) })
	strictRes := stage4WaitValue(t, strictCh, "strict creation")
	legacyRes := stage4WaitValue(t, legacyCh, "legacy creation")
	testRequire(t, !legacyEnteredEarly, "legacy entered shared LDAP create critical section while strict creation held the lock")
	testRequire(t, strictRes.err == nil && strictRes.user != nil && strictRes.user.Username == "al ice", "strict raw creation err=%v user=%+v", strictRes.err, strictRes.user)
	testRequire(t, legacyRes.err == nil && legacyRes.user != nil && legacyRes.user.Id == strictRes.user.Id && legacyRes.user.Username == "al ice", "legacy creation after strict raw err=%v user=%+v want reused raw %d", legacyRes.err, legacyRes.user, strictRes.user.Id)
	testRequire(t, countAllOrgUsers(t, env.db) == 1 && env.userCount("al ice") == 1 && env.userCount("alice") == 0, "concurrent LDAP creation stored users=%d raw=%d canonical=%d want 1/1/0", countAllOrgUsers(t, env.db), env.userCount("al ice"), env.userCount("alice"))
}

func testNumericVars(vars []any) []int64 {
	var values []int64
	for _, v := range vars {
		if n, err := strconv.ParseInt(fmt.Sprint(v), 10, 64); err == nil {
			values = append(values, n)
		}
	}
	return values
}

func TestLdapStrippedConflictScanBatchedAndEarlyExit(t *testing.T) {
	env, orgID, orgRole := round5ProvisioningEnv(t, true, false)
	const total, conflictIndex = 600, 400
	users := make([]model.User, total)
	for i := range users {
		username := fmt.Sprintf("scan-pad-%04d", i)
		if i == conflictIndex {
			username = "alice"
		}
		users[i] = model.User{Username: username, Role: model.RoleSelfService, OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE}
	}
	testNoErr(t, env.db.Session(&gorm.Session{SkipHooks: true}).CreateInBatches(users, 100).Error, "seed scan users")
	before := countAllOrgUsers(t, env.db)
	queries := captureTestUserQueries(t, env.db)
	user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "al ice", Email: "raw-scan@example.com", FirstName: "Al", LastName: "Ice", Enabled: true})
	testRequire(t, user == nil && errors.Is(err, ErrLdapUsernameConflict), "batched conflict err=%v user=%+v want ErrLdapUsernameConflict", err, user)
	testRequire(t, countAllOrgUsers(t, env.db) == before && env.userCount("al ice") == 0, "batched conflict changed users")
	var scans []testUserQuery
	for _, q := range *queries {
		sql := normalizeTestSQL(q.sql)
		if !q.locked && strings.Contains(sql, "username") && strings.Contains(sql, "id > ?") && strings.Contains(sql, "limit") {
			scans = append(scans, q)
		}
	}
	testRequire(t, len(scans) >= 2, "stripped conflict scan not batched: %+v", scans)
	testScanLimit := func(sql string) int64 {
		_, after, ok := strings.Cut(sql, "limit ")
		if !ok {
			return 0
		}
		fields := strings.Fields(after)
		if len(fields) == 0 {
			return 0
		}
		value, _ := strconv.ParseInt(strings.Trim(fields[0], ";\""), 10, 64)
		return value
	}
	firstVars := testNumericVars(scans[0].vars)
	testRequire(t, len(firstVars) >= 1 && firstVars[0] == 0, "first scan vars=%v want keyset start 0", scans[0].vars)
	batch := testScanLimit(normalizeTestSQL(scans[0].sql))
	testRequire(t, batch > 0, "first scan batch=%d SQL=%q", batch, scans[0].sql)
	conflictID := int64(conflictIndex + 1)
	expectedScans := (conflictID + batch - 1) / batch
	totalBatches := (int64(total) + batch - 1) / batch
	testRequire(t, expectedScans >= 2 && expectedScans < totalBatches, "test seed conflict batch=%d totalBatches=%d lacks early-exit coverage", batch, totalBatches)
	testRequire(t, int64(len(scans)) == expectedScans, "stripped conflict scan batches=%d want %d (early exit); queries=%+v", len(scans), expectedScans, scans)
	for i, q := range scans {
		sql := normalizeTestSQL(q.sql)
		numeric := testNumericVars(q.vars)
		testRequire(t, strings.Contains(sql, "id > ?") && strings.Contains(sql, "order by id asc") && testScanLimit(sql) == batch, "scan batch %d SQL=%q limit=%d want keyset batch %d", i, q.sql, testScanLimit(sql), batch)
		testRequire(t, len(numeric) >= 1 && (i == 0 && numeric[0] == 0 || i > 0 && numeric[0] > 0), "scan batch %d vars=%v missing keyset id", i, q.vars)
	}
}

func openTestMySQLEngine(t *testing.T) *gorm.DB {
	t.Helper()
	for _, spec := range orgUsersCrossEngines() {
		if spec.name == "mysql" {
			if db, ok := openOrgUsersEngine(t, spec); ok {
				return db
			}
			t.Skip("DESKFORGE_TEST_MYSQL_DSN not configured")
		}
	}
	t.Fatal("mysql engine spec not found")
	return nil
}

func explainMySQLUsernameQuery(t *testing.T, db *gorm.DB, query string, args ...any) (string, string) {
	t.Helper()
	rows, err := db.Raw("EXPLAIN " + db.Dialector.Explain(query, args...)).Rows()
	testNoErr(t, err, "explain")
	defer rows.Close()
	cols, err := rows.Columns()
	testNoErr(t, err, "explain columns")
	values := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	testRequire(t, rows.Next(), "explain returned no rows")
	testNoErr(t, rows.Scan(ptrs...), "scan explain")
	byName := map[string]string{}
	for i, col := range cols {
		byName[strings.ToLower(col)] = values[i].String
	}
	return byName["type"], byName["key"]
}

func TestLdapMySQLIndexedLookupAndLockedRecheck(t *testing.T) {
	db := openTestMySQLEngine(t)
	env := stage4PortabilityEnv(t, db)
	org := env.createOrg("MySQL LDAP Index", 0)
	raw := env.createUser("e va", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	canonical := env.createUser("alice", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	queries := captureTestUserQueries(t, env.db)
	matched, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "e va", Email: "mysql-raw@example.com", FirstName: "E", LastName: "Va", Enabled: true})
	testRequire(t, err == nil && matched != nil && matched.Id == raw.Id, "mysql raw lookup err=%v user=%+v want %d", err, matched, raw.Id)
	matched, err = (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "Alice", Email: "mysql-case@example.com", FirstName: "Alice", LastName: "Case", Enabled: true})
	testRequire(t, err == nil && matched != nil && matched.Id == canonical.Id, "mysql canonical lookup err=%v user=%+v want %d", err, matched, canonical.Id)
	for _, q := range *queries {
		sql := normalizeTestSQL(q.sql)
		testRequire(t, !strings.Contains(sql, "cast(") && !strings.Contains(sql, "lower(username)") && !strings.Contains(sql, "collate"), "mysql lookup used non-sargable predicate: %q vars=%v", q.sql, q.vars)
	}
	testRequire(t, hasUserQuery(*queries, "e va", "username = "), "mysql raw lookup not username equality: %+v", *queries)
	testRequire(t, hasUserQuery(*queries, "Alice", "username in"), "mysql canonical lookup not username IN candidates: %+v", *queries)
	planType, planKey := explainMySQLUsernameQuery(t, db, "SELECT id FROM users WHERE username = ?", "e va")
	testRequire(t, planKey != "" && planType != "ALL" && planType != "index", "mysql equality EXPLAIN type=%q key=%q want indexed lookup", planType, planKey)
	planType, planKey = explainMySQLUsernameQuery(t, db, "SELECT id FROM users WHERE username IN (?, ?)", "alice", "Alice")
	testRequire(t, planKey != "" && planType != "ALL" && planType != "index", "mysql IN EXPLAIN type=%q key=%q want indexed lookup", planType, planKey)
	*queries = nil
	found, err := ldapUsernameMatchesLockedAccount(db, raw.Id, "e va")
	testRequire(t, err == nil && found, "mysql locked recheck match=%v err=%v want true nil", found, err)
	requireLockedUsersQueries(t, *queries, raw.Id, "mysql locked recheck", false)
}

func hasUserQuery(queries []testUserQuery, raw, sqlPart string) bool {
	for _, q := range queries {
		if slices.ContainsFunc(q.vars, func(v any) bool { return fmt.Sprint(v) == raw }) && strings.Contains(normalizeTestSQL(q.sql), sqlPart) {
			return true
		}
	}
	return false
}

func TestLdapMySQLLatin1StoredRawUsername(t *testing.T) {
	db := openTestMySQLEngine(t)
	env := stage4PortabilityEnv(t, db)
	org := env.createOrg("MySQL Latin1 LDAP", 0)
	var originalCharset, originalCollation string
	testNoErr(t, db.Raw("SELECT c.CHARACTER_SET_NAME, t.TABLE_COLLATION FROM information_schema.TABLES t JOIN information_schema.COLLATION_CHARACTER_SET_APPLICABILITY c ON c.COLLATION_NAME = t.TABLE_COLLATION WHERE t.TABLE_SCHEMA = DATABASE() AND t.TABLE_NAME = 'users'").Row().Scan(&originalCharset, &originalCollation), "read users table collation")
	testRequire(t, originalCharset != "" && originalCollation != "", "users table charset=%q collation=%q", originalCharset, originalCollation)
	testNoErr(t, db.Exec("ALTER TABLE users CONVERT TO CHARACTER SET latin1 COLLATE latin1_swedish_ci").Error, "convert users table to latin1")
	t.Cleanup(func() {
		_ = db.Exec("ALTER TABLE users CONVERT TO CHARACTER SET " + originalCharset + " COLLATE " + originalCollation).Error
	})
	local := env.createUser("é va", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, local, "latin1-stale@example.com", "Latin Before")
	var hexBytes string
	testNoErr(t, db.Raw("SELECT HEX(username) FROM users WHERE id = ?", local.Id).Row().Scan(&hexBytes), "read latin1 storage bytes")
	testRequire(t, hexBytes == "E9207661", "latin1 stored username HEX=%q want E9207661", hexBytes)
	env.cfg.Ldap.User.Sync = true
	before := countAllOrgUsers(t, env.db)
	queries := captureTestUserQueries(t, env.db)
	user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "é va", Email: "latin1-after@example.com", FirstName: "É", LastName: "Va", Enabled: true})
	testRequire(t, err == nil && user != nil && user.Id == local.Id && user.Username == "é va" && user.Email == "latin1-after@example.com" && user.Nickname == "É Va", "latin1 raw match err=%v user=%+v want reused id=%d", err, user, local.Id)
	testRequire(t, countAllOrgUsers(t, env.db) == before, "latin1 raw match changed user count")
	for _, q := range *queries {
		testRequire(t, !strings.Contains(normalizeTestSQL(q.sql), "cast("), "latin1 lookup used CAST BINARY: %q vars=%v", q.sql, q.vars)
	}
	testRequire(t, hasUserQuery(*queries, "é va", "username = "), "latin1 raw lookup not username equality: %+v", *queries)
	requireOAuthLDAPUserUnchanged(t, env, &model.User{Id: local.Id, Username: "é va", Email: "latin1-after@example.com", Nickname: "É Va", Role: model.RoleSelfService, OrganizationId: org.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE})
	found, err := ldapUsernameMatchesLockedAccount(db, local.Id, "é va")
	testRequire(t, err == nil && found, "latin1 locked recheck match=%v err=%v want true nil", found, err)
	folded, err := ldapUsernameMatchesLockedAccount(db, local.Id, "e va")
	testRequire(t, err == nil && !folded, "latin1 accent-folded locked recheck=%v err=%v want false nil", folded, err)
}

func TestOauthLinkLocksCandidatesByPrimaryKey(t *testing.T) {
	env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
	createOauthTestProvider(t, env)
	candidate := env.createUser("oauth-lock-candidate", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	testNoErr(t, env.db.Model(candidate).Update("email", "oauth-lock@example.com").Error, "set candidate email")
	queries := captureTestUserQueries(t, env.db)
	err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "open-lock-shape", Username: "oauth-lock", Email: "Oauth-Lock@Example.com", VerifiedEmail: true}, "github")
	testRequire(t, err == nil && linked != nil && linked.Id == candidate.Id, "valid OAuth link err=%v user=%+v want %d", err, linked, candidate.Id)
	requireLockedUsersQueries(t, *queries, candidate.Id, "OAuth link", true)
}
