package service

import (
	"errors"
	"testing"

	"rustdesk-server/api/model"
)

func TestOAuthCanonicalLdapUsernameMatchesLdapLogin(t *testing.T) {
	t.Run("OAuth canonical provisioning followed by LDAP login reuses account", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "alice@example.com",
			givenName: "Alice", sn: "Directory",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-canonical-login", Username: "oauth-alice", Email: "Alice@Example.com",
			Name: "OAuth Alice", VerifiedEmail: true,
		}, "github")
		if err != nil || created == nil || created.Username != "alice" {
			t.Fatalf("OAuth canonical LDAP provisioning err=%v user=%+v", err, created)
		}
		beforeUsers, _ := oauthLDAPCounts(t, env)
		beforeSeats := countOrgSeatsMust(t, env.db, defaultOrg.Id)
		user, err := AllService.LdapService.Authenticate("Alice", "directory-pass")
		if err != nil || user == nil || user.Id != created.Id {
			t.Fatalf("LDAP login with raw uid err=%v user=%+v want %d", err, user, created.Id)
		}
		if user.Username != "alice" {
			t.Fatalf("LDAP login user = %+v, want canonical username", user)
		}
		afterUsers, _ := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers || countOrgSeatsMust(t, env.db, defaultOrg.Id) != beforeSeats {
			t.Fatal("LDAP login after OAuth canonical provisioning created a duplicate")
		}
		if env.userCount("Alice") != 0 || env.userCount("alice") != 1 {
			t.Fatalf("LDAP login stored raw/canonical counts Alice=%d alice=%d", env.userCount("Alice"), env.userCount("alice"))
		}
	})

	t.Run("existing raw local account is found and refreshed", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=LegacyUser,dc=example,dc=com", uid: "LegacyUser", mail: "legacy@example.com",
			givenName: "Legacy", sn: "User",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("LegacyUser", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "stale@example.com", "Before")
		beforeUsers := countAllOrgUsers(t, env.db)
		user, err := AllService.LdapService.Authenticate("LegacyUser", "directory-pass")
		if err != nil || user == nil || user.Id != existing.Id {
			t.Fatalf("LDAP raw legacy login err=%v user=%+v want %d", err, user, existing.Id)
		}
		if user.Username != "legacyuser" || user.Email != "legacy@example.com" || user.Nickname != "Legacy User" {
			t.Fatalf("raw legacy refresh user=%+v", user)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers || env.userCount("LegacyUser") != 0 || env.userCount("legacyuser") != 1 {
			t.Fatal("raw legacy LDAP login created a duplicate or did not canonicalize")
		}
	})

	t.Run("standard lowercase behavior unchanged", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=alice,dc=example,dc=com", uid: "alice", mail: "alice@example.com",
			givenName: "Alice", sn: "Lower",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		before := countAllOrgUsers(t, env.db)
		user, err := AllService.LdapService.Authenticate("alice", "directory-pass")
		if err != nil || user == nil || user.Username != "alice" ||
			user.OrganizationId != defaultOrg.Id || user.OrgRole != model.OrgRoleMember {
			t.Fatalf("standard lowercase LDAP login err=%v user=%+v", err, user)
		}
		if countAllOrgUsers(t, env.db) != before+1 {
			t.Fatal("standard lowercase LDAP login count mismatch")
		}
		again, err := AllService.LdapService.Authenticate("alice", "directory-pass")
		if err != nil || again == nil || again.Id != user.Id || countAllOrgUsers(t, env.db) != before+1 {
			t.Fatalf("repeat standard lowercase LDAP login err=%v user=%+v", err, again)
		}
	})

	t.Run("OAuth refresh finds raw legacy account and links it", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=LegacyOAuth,dc=example,dc=com", uid: "LegacyOAuth", mail: "legacy-oauth@example.com",
			givenName: "Legacy", sn: "OAuth",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("LegacyOAuth", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "stale-oauth@example.com", "Before")
		beforeUsers := countAllOrgUsers(t, env.db)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-raw-legacy", Username: "oauth-raw-legacy", Email: "Legacy-OAuth@Example.com",
			Name: "OAuth Raw Legacy", VerifiedEmail: true,
		}, "github")
		if err != nil || linked == nil || linked.Id != existing.Id {
			t.Fatalf("OAuth raw legacy refresh err=%v user=%+v want %d", err, linked, existing.Id)
		}
		if linked.Username != "legacyoauth" || linked.Email != "legacy-oauth@example.com" ||
			linked.Nickname != "Legacy OAuth" {
			t.Fatalf("OAuth raw legacy refreshed user=%+v", linked)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers {
			t.Fatal("OAuth raw legacy refresh created a duplicate user")
		}
		requireOauthUserThird(t, env, "open-raw-legacy", existing.Id)
	})

	t.Run("canonical and raw accounts both existing fail closed", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "alice.both@example.com",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		raw := env.createUser("Alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		canonical := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, raw, "raw@example.com", "Raw")
		setOAuthLDAPUserProfile(t, env, canonical, "canonical@example.com", "Canonical")
		beforeUsers := countAllOrgUsers(t, env.db)
		user, err := AllService.LdapService.Authenticate("Alice", "directory-pass")
		if user != nil || err == nil {
			t.Fatalf("ambiguous canonical/raw LDAP login err=%v user=%+v, want fail closed", err, user)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers {
			t.Fatal("ambiguous canonical/raw LDAP login changed user count")
		}
		requireOAuthLDAPUserUnchanged(t, env, raw)
		requireOAuthLDAPUserUnchanged(t, env, canonical)
	})

	t.Run("OAuth resolve rejects canonical and raw accounts both existing", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "both-oauth@example.com",
			givenName: "Alice", sn: "Both",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		raw := env.createUser("Alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		canonical := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, raw, "raw@example.com", "Raw")
		setOAuthLDAPUserProfile(t, env, canonical, "canonical@example.com", "Canonical")
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-canonical-ambiguous", Username: "oauth-ambiguous", Email: "both-oauth@example.com",
			Name: "OAuth Ambiguous", VerifiedEmail: true,
		}, "github")
		if !errors.Is(err, ErrOauthEmailLinkRejected) || linked != nil {
			t.Fatalf("ambiguous OAuth LDAP resolution err=%v user=%+v, want ErrOauthEmailLinkRejected", err, linked)
		}
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers || afterThirds != beforeThirds {
			t.Fatal("ambiguous OAuth LDAP resolution wrote users or UserThird")
		}
		requireOAuthLDAPUserUnchanged(t, env, raw)
		requireOAuthLDAPUserUnchanged(t, env, canonical)
	})

	t.Run("canonical match with local password is rejected", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=Alice,dc=example,dc=com", uid: "Alice", mail: "alice.pw@example.com",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		if err := env.db.Model(existing).Update("password", "local-password-hash").Error; err != nil {
			t.Fatal(err)
		}
		beforeUsers := countAllOrgUsers(t, env.db)
		user, err := AllService.LdapService.Authenticate("Alice", "directory-pass")
		if user != nil || !errors.Is(err, ErrLdapLocalAccountConflict) {
			t.Fatalf("canonical password conflict err=%v user=%+v, want ErrLdapLocalAccountConflict", err, user)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers || env.userCount("Alice") != 0 {
			t.Fatal("canonical password conflict created a duplicate account")
		}
	})

	t.Run("OAuth raw legacy password collision is rejected", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=LegacyPW,dc=example,dc=com", uid: "LegacyPW", mail: "legacy-pw@example.com",
			givenName: "Legacy", sn: "PW",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("LegacyPW", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "local-pw@example.com", "Before")
		if err := env.db.Model(existing).Update("password", "local-password-hash").Error; err != nil {
			t.Fatal(err)
		}
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-raw-pw", Username: "oauth-raw-pw", Email: "Legacy-PW@Example.com",
			Name: "OAuth Raw PW", VerifiedEmail: true,
		}, "github")
		if !errors.Is(err, ErrLdapLocalAccountConflict) || linked != nil {
			t.Fatalf("OAuth raw legacy password conflict err=%v user=%+v, want ErrLdapLocalAccountConflict", err, linked)
		}
		requireOAuthLDAPUserUnchanged(t, env, existing)
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers || afterThirds != beforeThirds {
			t.Fatal("OAuth raw legacy password conflict wrote users or UserThird")
		}
	})

	t.Run("flag off finds existing raw account and keeps lowercase behavior", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		env.cfg.Ldap.User.Sync = true
		existing := env.createUser("LegacyRaw", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		if err := env.db.Model(existing).Update("email", "before@example.com").Error; err != nil {
			t.Fatal(err)
		}
		before := countAllOrgUsers(t, env.db)
		updated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "LegacyRaw", Email: "after@example.com", FirstName: "Legacy", LastName: "Raw", Enabled: true,
		})
		if err != nil || updated == nil || updated.Id != existing.Id {
			t.Fatalf("flag off raw LDAP login err=%v user=%+v want %d", err, updated, existing.Id)
		}
		if updated.Username != "legacyraw" || updated.Email != "after@example.com" || updated.Nickname != "Legacy Raw" {
			t.Fatalf("flag off raw LDAP refresh user=%+v", updated)
		}
		if countAllOrgUsers(t, env.db) != before {
			t.Fatal("flag off raw LDAP login created a duplicate")
		}
		lower, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "lowercase", Email: "lower@example.com", FirstName: "Lower", LastName: "Case", Enabled: true,
		})
		if err != nil || lower == nil || lower.Username != "lowercase" || countAllOrgUsers(t, env.db) != before+1 {
			t.Fatalf("flag off lowercase LDAP login err=%v user=%+v", err, lower)
		}
	})
}
