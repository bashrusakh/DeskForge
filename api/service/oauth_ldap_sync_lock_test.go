package service

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func requireLockedUsersQueries(t *testing.T, queries []testUserQuery, userID uint, label string, allowIn bool) {
	t.Helper()
	locked := 0
	for _, q := range queries {
		if !q.locked {
			continue
		}
		locked++
		sql := normalizeTestSQL(q.sql)
		pk := strings.Contains(sql, "id = ?") || allowIn && strings.Contains(sql, "id in")
		testRequire(t, pk && !strings.Contains(sql, "username") && !strings.Contains(sql, "lower("), "%s locking users query must be PK-anchored without username predicate: sql=%q vars=%v", label, q.sql, q.vars)
		testRequire(t, slices.ContainsFunc(q.vars, func(v any) bool { return fmt.Sprint(v) == fmt.Sprint(userID) }), "%s locking users query vars=%v missing target id %d", label, q.vars, userID)
	}
	testRequire(t, locked != 0, "%s captured no locking users query", label)
}

func syncRawLdapBesideCanonical(t *testing.T, env *orgUsersServiceEnv, orgID uint, orgRole, label string) {
	raw := env.createUser("al ice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	canonical := env.createUser("alice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, raw, "raw-before@example.com", "Raw Before")
	setOAuthLDAPUserProfile(t, env, canonical, "canonical-before@example.com", "Canonical Before")
	beforeUsers := countAllOrgUsers(t, env.db)
	queries := captureTestUserQueries(t, env.db)
	synced, err := syncLdapProfileUser(raw.Id, &LdapUser{Username: "al ice", Email: "raw-after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true}, true)
	testRequire(t, err == nil && synced != nil && synced.Id == raw.Id && synced.Username == "al ice" && synced.Email == "raw-after@example.com" && synced.Nickname == "Al Ice", "%s raw-only sync err=%v user=%+v want id=%d", label, err, synced, raw.Id)
	raw.Email, raw.Nickname = "raw-after@example.com", "Al Ice"
	requireOAuthLDAPUserUnchanged(t, env, raw)
	requireOAuthLDAPUserUnchanged(t, env, canonical)
	testRequire(t, countAllOrgUsers(t, env.db) == beforeUsers, "%s raw-only sync changed user count", label)
	requireLockedUsersQueries(t, *queries, raw.Id, label, false)
}

func TestLdapRawOnlySyncLockScopeAndValidation(t *testing.T) {
	const directoryUID = "al ice"
	t.Run("exact raw account reused beside canonical and locks target PK", func(t *testing.T) {
		forEachOrgUsersEngine(t, func(t *testing.T, name string, db *gorm.DB) {
			env := stage4PortabilityEnv(t, db)
			org := env.createOrg("LDAP Sync Lock Scope", 0)
			syncRawLdapBesideCanonical(t, env, org.Id, model.OrgRoleMember, name)
		})
	})
	for _, tc := range []struct {
		name, username      string
		password, canonical bool
		wantErr             error
	}{
		{"identity mismatch fails closed", "renamed-user", false, false, errLdapIdentityChanged},
		{"stripped canonical conflict fails closed", "other-user", false, true, ErrLdapUsernameConflict},
		{"local password conflict fails closed", directoryUID, true, false, ErrLdapLocalAccountConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, orgID, orgRole := round5ProvisioningEnv(t, true, true)
			target := env.createUser(tc.username, model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
			setOAuthLDAPUserProfile(t, env, target, "before@example.com", "Before")
			var canonical *model.User
			if tc.canonical {
				canonical = env.createUser("alice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
				setOAuthLDAPUserProfile(t, env, canonical, "canonical-before@example.com", "Canonical Before")
			}
			if tc.password {
				testNoErr(t, env.db.Model(target).Update("password", "local-password-hash").Error, "set local password")
			}
			queries := captureTestUserQueries(t, env.db)
			synced, err := syncLdapProfileUser(target.Id, &LdapUser{Username: directoryUID, Email: "after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true}, true)
			testRequire(t, synced == nil && errors.Is(err, tc.wantErr), "sync=%+v err=%v, want %v", synced, err, tc.wantErr)
			requireOAuthLDAPUserUnchanged(t, env, target)
			if canonical != nil {
				requireOAuthLDAPUserUnchanged(t, env, canonical)
			}
			requireLockedUsersQueries(t, *queries, target.Id, tc.name, false)
		})
	}
	t.Run("missing account returns record not found", func(t *testing.T) {
		round5ProvisioningEnv(t, true, true)
		synced, err := syncLdapProfileUser(999999, &LdapUser{Username: directoryUID, Email: "after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true}, true)
		testRequire(t, synced == nil && errors.Is(err, gorm.ErrRecordNotFound), "missing target sync=%+v err=%v, want gorm.ErrRecordNotFound", synced, err)
	})
}

func injectLdapRenameAfterLookup(t *testing.T, env *orgUsersServiceEnv, name string, rawID uint, newName string, canonical bool, orgID uint, orgRole string) func() bool {
	injected := false
	round4QueryAfter(t, env.db, name, func(tx *gorm.DB) {
		if injected || lockTestTable(tx) != "users" || lockTestLocksUpdate(tx) {
			return
		}
		if _, ok := tx.Statement.Dest.(*[]model.User); !ok || !strings.Contains(normalizeTestSQL(tx.Statement.SQL.String()), "username") {
			return
		}
		injected = true
		testNoErr(t, env.db.Model(&model.User{}).Where("id = ?", rawID).Update("username", newName).Error, "rename LDAP sync target")
		if canonical {
			testNoErr(t, env.db.Create(&model.User{Username: "alice", Role: model.RoleSelfService, OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE}).Error, "create stripped canonical account")
		}
	})
	return func() bool { return injected }
}

func TestLdapRawOnlySyncPathsLockAndFailClosed(t *testing.T) {
	const directoryUID = "al ice"
	for _, tc := range []struct {
		name, newName, profileEmail, targetEmail, label string
		login, canonical                                bool
	}{
		{"LDAP login sync fails closed when identity changes", "renamed-user", "before@example.com", "after@example.com", "LDAP login changed identity", true, false},
		{"OAuth resolve fails closed on changed identity", "other-user", "resolve-change@example.com", "resolve-after@example.com", "OAuth resolve fails closed on changed identity", false, false},
		{"OAuth resolve fails closed on stripped conflict", "other-user", "resolve-change@example.com", "resolve-after@example.com", "OAuth resolve fails closed on stripped conflict", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, orgID, orgRole := round5ProvisioningEnv(t, true, true)
			raw := env.createUser(directoryUID, model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
			setOAuthLDAPUserProfile(t, env, raw, tc.profileEmail, "Before")
			injected := injectLdapRenameAfterLookup(t, env, "test:ldap_sync_"+tc.newName+"_rename", raw.Id, tc.newName, tc.canonical, orgID, orgRole)
			queries := captureTestUserQueries(t, env.db)
			if tc.login {
				updated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: directoryUID, Email: tc.targetEmail, FirstName: "Al", LastName: "Ice", Enabled: true})
				testRequire(t, updated == nil && errors.Is(err, ErrLdapProfileSyncFailed) && errors.Is(err, errLdapIdentityChanged), "LDAP login changed identity updated=%+v err=%v, want profile sync failure wrapping identity change", updated, err)
			} else {
				target, err := (&UserService{}).resolveOauthEmailTarget(env.db, &LdapUser{Username: directoryUID, Email: tc.targetEmail, FirstName: "Al", LastName: "Ice", Enabled: true}, tc.profileEmail)
				testRequire(t, target == nil && errors.Is(err, ErrOauthEmailLinkRejected), "OAuth resolve failure target=%+v err=%v, want ErrOauthEmailLinkRejected", target, err)
			}
			testRequire(t, injected(), "rename injection hook did not run")
			raw.Username = tc.newName
			requireOAuthLDAPUserUnchanged(t, env, raw)
			if tc.login {
				requireLockedUsersQueries(t, *queries, raw.Id, tc.label, false)
			} else {
				for _, q := range *queries {
					testRequire(t, !q.locked, "%s OAuth resolve must be read-only but locked users: %q vars=%v", tc.label, q.sql, q.vars)
				}
			}
		})
	}
}
