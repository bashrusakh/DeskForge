package service

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

type ldapSyncUserQuery struct {
	sql    string
	vars   []interface{}
	locked bool
}

func captureLdapSyncUserQueries(t *testing.T, db *gorm.DB) *[]ldapSyncUserQuery {
	t.Helper()
	var queries []ldapSyncUserQuery
	const callbackName = "test:ldap_sync_capture_user_queries"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if lockTestTable(tx) == "users" {
			queries = append(queries, ldapSyncUserQuery{
				sql: tx.Statement.SQL.String(), vars: append([]interface{}(nil), tx.Statement.Vars...),
				locked: lockTestLocksUpdate(tx),
			})
		}
	}); err != nil {
		t.Fatalf("register LDAP sync query capture: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
	return &queries
}

var ldapSyncBindVarPattern = regexp.MustCompile(`\$[0-9]+`)

func normalizeLdapSyncSQL(sql string) string {
	sql = strings.ToLower(sql)
	sql = strings.NewReplacer("`", "", `"`, "", "\n", " ", "\t", " ").Replace(sql)
	return ldapSyncBindVarPattern.ReplaceAllString(sql, "?")
}

func requireLdapSyncLocksOnlyTargetPK(t *testing.T, queries []ldapSyncUserQuery, userID uint, label string) {
	t.Helper()
	locked := 0
	for _, q := range queries {
		if !q.locked {
			continue
		}
		locked++
		sql := normalizeLdapSyncSQL(q.sql)
		if !strings.Contains(sql, "id = ?") || strings.Contains(sql, "username") {
			t.Fatalf("%s locking users query must be PK-anchored without username predicate: sql=%q vars=%v", label, q.sql, q.vars)
		}
		foundID := false
		for _, value := range q.vars {
			foundID = foundID || fmt.Sprint(value) == fmt.Sprint(userID)
		}
		if !foundID {
			t.Fatalf("%s locking users query vars=%v missing target id %d", label, q.vars, userID)
		}
	}
	if locked == 0 {
		t.Fatalf("%s captured no locking users query", label)
	}
}

func syncRawLdapBesideCanonical(t *testing.T, env *orgUsersServiceEnv, orgID uint, orgRole, label string) {
	t.Helper()
	raw := env.createUser("al ice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	canonical := env.createUser("alice", model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, raw, "raw-before@example.com", "Raw Before")
	setOAuthLDAPUserProfile(t, env, canonical, "canonical-before@example.com", "Canonical Before")
	beforeUsers := countAllOrgUsers(t, env.db)
	queries := captureLdapSyncUserQueries(t, env.db)
	synced, err := syncLdapProfileUser(raw.Id, &LdapUser{
		Username: "al ice", Email: "raw-after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
	}, true)
	if err != nil || synced == nil || synced.Id != raw.Id || synced.Username != "al ice" ||
		synced.Email != "raw-after@example.com" || synced.Nickname != "Al Ice" {
		t.Fatalf("%s raw-only sync err=%v user=%+v want id=%d", label, err, synced, raw.Id)
	}
	raw.Email, raw.Nickname = "raw-after@example.com", "Al Ice"
	requireOAuthLDAPUserUnchanged(t, env, raw)
	requireOAuthLDAPUserUnchanged(t, env, canonical)
	if countAllOrgUsers(t, env.db) != beforeUsers {
		t.Fatalf("%s raw-only sync changed user count", label)
	}
	requireLdapSyncLocksOnlyTargetPK(t, *queries, raw.Id, label)
}

func TestLdapRawOnlySyncLockScopeAndValidation(t *testing.T) {
	const directoryUID = "al ice"
	t.Run("exact raw account reused beside canonical and locks target PK", func(t *testing.T) {
		env, orgID, orgRole := round5ProvisioningEnv(t, true, true)
		syncRawLdapBesideCanonical(t, env, orgID, orgRole, "raw-only sync")
	})
	for _, tc := range []struct {
		name, username string
		password       bool
		canonical      bool
		wantErr        error
	}{
		{"identity mismatch fails closed", "renamed-user", false, false, errLdapIdentityChanged},
		{"stripped canonical conflict fails closed", "other-user", false, true, ErrLdapUsernameConflict},
		{"local password conflict fails closed", directoryUID, true, false, ErrLdapLocalAccountConflict},
	} {
		tc := tc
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
				if err := env.db.Model(target).Update("password", "local-password-hash").Error; err != nil {
					t.Fatal(err)
				}
			}
			queries := captureLdapSyncUserQueries(t, env.db)
			synced, err := syncLdapProfileUser(target.Id, &LdapUser{
				Username: directoryUID, Email: "after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
			}, true)
			if synced != nil || !errors.Is(err, tc.wantErr) {
				t.Fatalf("sync=%+v err=%v, want %v", synced, err, tc.wantErr)
			}
			requireOAuthLDAPUserUnchanged(t, env, target)
			if canonical != nil {
				requireOAuthLDAPUserUnchanged(t, env, canonical)
			}
			requireLdapSyncLocksOnlyTargetPK(t, *queries, target.Id, tc.name)
		})
	}
	t.Run("missing account returns record not found", func(t *testing.T) {
		round5ProvisioningEnv(t, true, true)
		synced, err := syncLdapProfileUser(999999, &LdapUser{
			Username: directoryUID, Email: "after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
		}, true)
		if synced != nil || !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("missing target sync=%+v err=%v, want gorm.ErrRecordNotFound", synced, err)
		}
	})
}

func TestLdapRawOnlySyncPathsLockAndFailClosed(t *testing.T) {
	const directoryUID = "al ice"
	t.Run("LDAP login sync fails closed when identity changes", func(t *testing.T) {
		env, orgID, orgRole := round5ProvisioningEnv(t, true, true)
		raw := env.createUser(directoryUID, model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, raw, "before@example.com", "Before")
		injected := false
		const callbackName = "test:ldap_sync_login_rename_after_lookup"
		if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if injected || lockTestTable(tx) != "users" || lockTestLocksUpdate(tx) {
				return
			}
			sql := normalizeLdapSyncSQL(tx.Statement.SQL.String())
			if _, ok := tx.Statement.Dest.(*[]model.User); !ok || !strings.Contains(sql, "username") {
				return
			}
			injected = true
			if err := env.db.Model(&model.User{}).Where("id = ?", raw.Id).Update("username", "renamed-user").Error; err != nil {
				t.Errorf("rename LDAP sync target: %v", err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
		queries := captureLdapSyncUserQueries(t, env.db)
		updated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: directoryUID, Email: "after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
		})
		if !injected {
			t.Fatal("rename injection hook did not run")
		}
		if updated != nil || !errors.Is(err, ErrLdapProfileSyncFailed) || !errors.Is(err, errLdapIdentityChanged) {
			t.Fatalf("LDAP login changed identity updated=%+v err=%v, want profile sync failure wrapping identity change", updated, err)
		}
		raw.Username = "renamed-user"
		requireOAuthLDAPUserUnchanged(t, env, raw)
		requireLdapSyncLocksOnlyTargetPK(t, *queries, raw.Id, "LDAP login changed identity")
	})
	for _, tc := range []struct {
		name      string
		canonical bool
	}{
		{"OAuth resolve fails closed on changed identity", false},
		{"OAuth resolve fails closed on stripped conflict", true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			env, orgID, orgRole := round5ProvisioningEnv(t, true, true)
			raw := env.createUser(directoryUID, model.RoleSelfService, orgID, orgRole, model.COMMON_STATUS_ENABLE)
			setOAuthLDAPUserProfile(t, env, raw, "resolve-change@example.com", "Before")
			injected := false
			const callbackName = "test:ldap_sync_resolve_rename_after_lookup"
			if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if injected || lockTestTable(tx) != "users" || lockTestLocksUpdate(tx) {
					return
				}
				sql := normalizeLdapSyncSQL(tx.Statement.SQL.String())
				if _, ok := tx.Statement.Dest.(*[]model.User); !ok || !strings.Contains(sql, "username") {
					return
				}
				injected = true
				if err := env.db.Model(&model.User{}).Where("id = ?", raw.Id).Update("username", "other-user").Error; err != nil {
					t.Errorf("rename OAuth LDAP sync target: %v", err)
				}
				if tc.canonical {
					canonical := &model.User{
						Username: "alice", Role: model.RoleSelfService,
						OrganizationId: orgID, OrgRole: orgRole, Status: model.COMMON_STATUS_ENABLE,
					}
					if err := env.db.Create(canonical).Error; err != nil {
						t.Errorf("create stripped canonical account: %v", err)
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
			queries := captureLdapSyncUserQueries(t, env.db)
			target, err := (&UserService{}).resolveOauthEmailTarget(env.db, &LdapUser{
				Username: directoryUID, Email: "resolve-after@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
			}, "resolve-change@example.com")
			if !injected {
				t.Fatal("rename injection hook did not run")
			}
			if target != nil || !errors.Is(err, ErrOauthEmailLinkRejected) {
				t.Fatalf("OAuth resolve sync failure target=%+v err=%v, want ErrOauthEmailLinkRejected", target, err)
			}
			raw.Username = "other-user"
			requireOAuthLDAPUserUnchanged(t, env, raw)
			requireLdapSyncLocksOnlyTargetPK(t, *queries, raw.Id, tc.name)
		})
	}
}

func TestLdapRawOnlySyncLockScopeAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skipf("%s not configured", spec.env)
			}
			env := stage4PortabilityEnv(t, db)
			org := env.createOrg("LDAP Sync Lock Scope", 0)
			syncRawLdapBesideCanonical(t, env, org.Id, model.OrgRoleMember, spec.name)
		})
	}
}
