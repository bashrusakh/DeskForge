package service

import (
	"errors"
	"testing"

	"rustdesk-server/api/model"
)

func TestLdapUsernameCanonicalizationOnlyAllowsCaseChanges(t *testing.T) {
	if got, ok := canonicalLdapUsername("al ice"); ok || got != "" {
		t.Fatalf("canonicalLdapUsername(\"al ice\") = %q, %v; want false", got, ok)
	}
	if got, ok := canonicalLdapUsername("Alice"); !ok || got != "alice" {
		t.Fatalf("canonicalLdapUsername(\"Alice\") = %q, %v; want alice, true", got, ok)
	}
	names := ldapUsernameLookupNames("al ice")
	if len(names) != 1 || names[0] != "al ice" {
		t.Fatalf("ldapUsernameLookupNames(\"al ice\") = %v, want raw only", names)
	}
	names = ldapUsernameLookupNames("Alice")
	if len(names) != 2 || names[0] != "alice" || names[1] != "Alice" {
		t.Fatalf("ldapUsernameLookupNames(\"Alice\") = %v, want canonical and raw", names)
	}
	if got := ldapUsernameTarget("al ice"); got != "al ice" {
		t.Fatalf("ldapUsernameTarget(\"al ice\") = %q, want raw", got)
	}
	if got := ldapUsernameTarget("Alice"); got != "alice" {
		t.Fatalf("ldapUsernameTarget(\"Alice\") = %q, want canonical", got)
	}
}

func TestLdapSpaceUsernameDoesNotReuseCanonicalAccount(t *testing.T) {
	const directoryUID = "al ice"
	newSpaceEnv := func(t *testing.T, mail string) (*orgUsersServiceEnv, *model.Organization) {
		t.Helper()
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=al ice,dc=example,dc=com", uid: directoryUID, mail: mail,
			givenName: "Al", sn: "Ice",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		return env, defaultOrg
	}

	t.Run("LDAP login fails closed for canonical-only local account", func(t *testing.T) {
		env, defaultOrg := newSpaceEnv(t, "directory-alice@example.com")
		alice := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, alice, "local-alice@example.com", "Local Alice")
		beforeUsers := countAllOrgUsers(t, env.db)
		user, err := (&LdapService{}).Authenticate(directoryUID, "directory-pass")
		if err == nil || user != nil || !errors.Is(err, ErrLdapToLocalUserFailed) {
			t.Fatalf("space-uid LDAP login err=%v user=%+v, want bounded failure without user", err, user)
		}
		var stored model.User
		if err := env.db.First(&stored, alice.Id).Error; err != nil ||
			stored.Username != "alice" || stored.Email != "local-alice@example.com" ||
			stored.Nickname != "Local Alice" {
			t.Fatalf("space-uid LDAP login changed canonical local account: %+v err=%v", stored, err)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers || env.userCount(directoryUID) != 0 {
			t.Fatalf("space-uid LDAP login changed users=%d raw=%d, want %d and 0",
				countAllOrgUsers(t, env.db), env.userCount(directoryUID), beforeUsers)
		}
	})

	t.Run("OAuth verified email link ignores stripped-canonical conflict", func(t *testing.T) {
		env, defaultOrg := newSpaceEnv(t, "alice@example.com")
		alice := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, alice, "alice@example.com", "Local Alice")
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-space-link", Username: "oauth-space-link",
			Email: "Alice@Example.com", Name: "OAuth Space", VerifiedEmail: true,
		}, "github")
		if err != nil || linked == nil || linked.Id != alice.Id {
			t.Fatalf("space-uid OAuth linking err=%v user=%+v want %d", err, linked, alice.Id)
		}
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers || afterThirds != beforeThirds+1 {
			t.Fatalf("space-uid OAuth linking counts users=%d->%d thirds=%d->%d, want unchanged users and one link",
				beforeUsers, afterUsers, beforeThirds, afterThirds)
		}
		var stored model.User
		if err := env.db.First(&stored, alice.Id).Error; err != nil ||
			stored.Username != "alice" || stored.Email != "alice@example.com" || stored.Nickname != "Local Alice" {
			t.Fatalf("space-uid OAuth linking changed canonical local account: %+v err=%v", stored, err)
		}
		requireOauthUserThird(t, env, "open-space-link", alice.Id)
	})

	t.Run("flag off LDAP collision fails closed for canonical-only local account", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		alice := env.createUser("alice", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, alice, "local-alice@example.com", "Local Alice")
		beforeUsers := countAllOrgUsers(t, env.db)
		user, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: directoryUID, Email: "directory-alice@example.com",
			FirstName: "Al", LastName: "Ice", Enabled: true,
		})
		if user != nil || !errors.Is(err, ErrLdapUsernameConflict) {
			t.Fatalf("flag-off space-uid LDAP login err=%v user=%+v, want ErrLdapUsernameConflict", err, user)
		}
		var stored model.User
		if err := env.db.First(&stored, alice.Id).Error; err != nil ||
			stored.Username != "alice" || stored.Email != "local-alice@example.com" ||
			stored.Nickname != "Local Alice" {
			t.Fatalf("flag-off space-uid LDAP login changed canonical local account: %+v err=%v", stored, err)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers || env.userCount(directoryUID) != 0 {
			t.Fatalf("flag-off space-uid LDAP login changed users=%d raw=%d, want %d and 0",
				countAllOrgUsers(t, env.db), env.userCount(directoryUID), beforeUsers)
		}
	})

	t.Run("OAuth new LDAP account with space username rejects bounded", func(t *testing.T) {
		env, _ := newSpaceEnv(t, "new-space@example.com")
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-space-new", Username: "oauth-space-new",
			Email: "New-Space@Example.com", Name: "OAuth Space New", VerifiedEmail: true,
		}, "github")
		if !errors.Is(err, ErrOauthEmailLinkRejected) || created != nil {
			t.Fatalf("space-uid OAuth provisioning err=%v user=%+v, want ErrOauthEmailLinkRejected", err, created)
		}
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers || afterThirds != beforeThirds {
			t.Fatalf("space-uid OAuth provisioning wrote users=%d->%d thirds=%d->%d",
				beforeUsers, afterUsers, beforeThirds, afterThirds)
		}
	})

	t.Run("sync fails closed for canonical-only local account", func(t *testing.T) {
		env, defaultOrg := newSpaceEnv(t, "directory-sync@example.com")
		alice := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, alice, "local-sync@example.com", "Local Sync")
		synced, err := syncLdapProfileUser(alice.Id, &LdapUser{
			Username: directoryUID, Email: "directory-sync@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
		}, true)
		if err == nil || synced != nil {
			t.Fatalf("sync space username to canonical-only account synced=%+v err=%v, want fail closed", synced, err)
		}
		var stored model.User
		if err := env.db.First(&stored, alice.Id).Error; err != nil ||
			stored.Username != "alice" || stored.Email != "local-sync@example.com" || stored.Nickname != "Local Sync" {
			t.Fatalf("failed sync changed canonical account: %+v err=%v", stored, err)
		}
	})

	t.Run("locked account predicate rejects canonical-only row", func(t *testing.T) {
		env, defaultOrg := newSpaceEnv(t, "directory-match@example.com")
		alice := env.createUser("alice", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		matched, err := ldapUsernameMatchesLockedAccount(env.db, alice.Id, directoryUID)
		if err != nil || matched {
			t.Fatalf("canonical-only locked match = %v, %v; want false nil", matched, err)
		}
		raw := env.createUser(directoryUID, model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		matched, err = ldapUsernameMatchesLockedAccount(env.db, raw.Id, directoryUID)
		if err != nil || !matched {
			t.Fatalf("raw locked match = %v, %v; want true nil", matched, err)
		}
	})

	t.Run("raw-named local account matches and repeats", func(t *testing.T) {
		env, defaultOrg := newSpaceEnv(t, "raw-space@example.com")
		beforeUsers := countAllOrgUsers(t, env.db)
		created, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: directoryUID, Email: "raw-space@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
		})
		if err != nil || created == nil || created.Username != directoryUID || created.OrganizationId != defaultOrg.Id {
			t.Fatalf("raw space LDAP provisioning user=%+v err=%v", created, err)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers+1 {
			t.Fatalf("raw space LDAP provisioning count=%d want %d", countAllOrgUsers(t, env.db), beforeUsers+1)
		}
		again, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: directoryUID, Email: "raw-space@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
		})
		if err != nil || again == nil || again.Id != created.Id || again.Username != directoryUID ||
			countAllOrgUsers(t, env.db) != beforeUsers+1 {
			t.Fatalf("repeat raw space LDAP login user=%+v err=%v", again, err)
		}
	})

	t.Run("flag off raw space username is created and reused", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		beforeUsers := countAllOrgUsers(t, env.db)
		created, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: directoryUID, Email: "raw-space@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
		})
		if err != nil || created == nil || created.Username != directoryUID {
			t.Fatalf("flag-off raw space LDAP provisioning user=%+v err=%v", created, err)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers+1 {
			t.Fatalf("flag-off raw space LDAP provisioning count=%d want %d", countAllOrgUsers(t, env.db), beforeUsers+1)
		}
		again, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: directoryUID, Email: "raw-space@example.com", FirstName: "Al", LastName: "Ice", Enabled: true,
		})
		if err != nil || again == nil || again.Id != created.Id || again.Username != directoryUID ||
			countAllOrgUsers(t, env.db) != beforeUsers+1 {
			t.Fatalf("flag-off repeat raw space LDAP login user=%+v err=%v", again, err)
		}
	})
}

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

func TestFlagOffOauthLDAPEmailLinkPreservesLegacyCanonicalAccount(t *testing.T) {
	for _, tc := range []struct {
		name, uid, canonical string
	}{
		{"space removal", "Alice LDAP", "aliceldap"},
		{"space name", "al ice", "alice"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeLDAPServer(t, false, fakeLDAPUser{
				dn: "uid=" + tc.uid + ",dc=example,dc=com", uid: tc.uid,
				mail: "legacy-oauth@example.com", givenName: "Dir", sn: "User",
			})
			env, _ := newOAuthLDAPEnvWithFlag(t, srv, false)
			existing := env.createUser(tc.canonical, model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
			setOAuthLDAPUserProfile(t, env, existing, "legacy-oauth@example.com", "Before")
			beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
			err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
				OpenId: "open-legacy-email-link", Username: "oauth-legacy-email-link",
				Email: "Legacy-OAuth@Example.com", Name: "OAuth Legacy",
			}, "github")
			if err != nil || linked == nil || linked.Id != existing.Id {
				t.Fatalf("flag-off OAuth LDAP legacy email link err=%v user=%+v want %d", err, linked, existing.Id)
			}
			if linked.Username != tc.canonical || linked.Email != "legacy-oauth@example.com" ||
				linked.Nickname != "Dir User" || linked.Role != model.RoleSelfService ||
				linked.Status != model.COMMON_STATUS_ENABLE {
				t.Fatalf("flag-off OAuth LDAP legacy email refresh user=%+v", linked)
			}
			afterUsers, afterThirds := oauthLDAPCounts(t, env)
			if afterUsers != beforeUsers || afterThirds != beforeThirds+1 {
				t.Fatalf("flag-off OAuth LDAP legacy email counts users=%d->%d thirds=%d->%d, want unchanged users and one link",
					beforeUsers, afterUsers, beforeThirds, afterThirds)
			}
			requireOauthUserThird(t, env, "open-legacy-email-link", existing.Id)
		})
	}
}

func TestFlagOffOauthLDAPEmailProvisioningUsesLegacyCanonicalUsername(t *testing.T) {
	for _, tc := range []struct {
		name, uid, mail, givenName, sn, wantUsername string
	}{
		{"formatted canonical", "Alice LDAP", "legacy-new@example.com", "Alice", "New", "aliceldap"},
		{"invalid raw fallback", "x", "legacy-invalid@example.com", "Raw", "Fallback", "x"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeLDAPServer(t, false, fakeLDAPUser{
				dn: "uid=" + tc.uid + ",dc=example,dc=com", uid: tc.uid, mail: tc.mail,
				givenName: tc.givenName, sn: tc.sn,
			})
			env, _ := newOAuthLDAPEnvWithFlag(t, srv, false)
			beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
			err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
				OpenId: "open-legacy-email-new", Username: "oauth-legacy-email-new",
				Email: tc.mail, Name: "OAuth Legacy New",
			}, "github")
			if err != nil || created == nil || created.Id == 0 {
				t.Fatalf("flag-off OAuth LDAP legacy email provision err=%v user=%+v", err, created)
			}
			if created.Username != tc.wantUsername || created.Email != tc.mail ||
				created.Nickname != tc.givenName+" "+tc.sn || created.OrganizationId != 0 ||
				created.OrgRole != "" || created.Role != model.RoleSelfService {
				t.Fatalf("flag-off OAuth LDAP legacy email provision user=%+v", created)
			}
			afterUsers, afterThirds := oauthLDAPCounts(t, env)
			if afterUsers != beforeUsers+1 || afterThirds != beforeThirds+1 {
				t.Fatalf("flag-off OAuth LDAP legacy email provision counts users=%d->%d thirds=%d->%d",
					beforeUsers, afterUsers, beforeThirds, afterThirds)
			}
			requireOauthUserThird(t, env, "open-legacy-email-new", created.Id)
		})
	}
}
