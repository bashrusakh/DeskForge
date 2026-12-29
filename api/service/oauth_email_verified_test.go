package service

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func requireDefaultOrgOauthUser(t *testing.T, created *model.User, username, email, nickname, avatar string, orgID uint) {
	t.Helper()
	if created == nil || created.Id == 0 || created.Username != username || created.Email != email ||
		created.Nickname != nickname || created.Avatar != avatar || created.OrganizationId != orgID ||
		created.OrgRole != model.OrgRoleMember || created.Role != model.RoleSelfService ||
		created.Status != model.COMMON_STATUS_ENABLE || created.Password != "" {
		t.Fatalf("OAuth user = %+v, want username=%q email=%q nickname=%q avatar=%q org=%d", created, username, email, nickname, avatar, orgID)
	}
}

func requireOauthUserThird(t *testing.T, env *orgUsersServiceEnv, openID string, wantUserID uint) {
	t.Helper()
	var third model.UserThird
	if err := env.db.Where("op = ? AND open_id = ?", "github", openID).First(&third).Error; err != nil || third.UserId != wantUserID {
		t.Fatalf("OAuth UserThird open_id=%s = %+v err=%v, want user %d", openID, third, err, wantUserID)
	}
}

func requireOauthUserThirdEmail(t *testing.T, env *orgUsersServiceEnv, openID, wantEmail string) {
	t.Helper()
	var third model.UserThird
	if err := env.db.Where("op = ? AND open_id = ?", "github", openID).First(&third).Error; err != nil || third.Email != wantEmail {
		t.Fatalf("OAuth UserThird open_id=%s email=%q err=%v, want %q", openID, third.Email, err, wantEmail)
	}
}

func TestOAuthFlagOnUnverifiedEmailSkipsEmailLinkingAndLDAP(t *testing.T) {
	t.Run("local email match creates separate OAuth account", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		createOauthTestProvider(t, env)
		existing := env.createUser("existing-unverified-target", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "shared@example.com", "Existing Nickname")

		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-unverified-local", Username: "oauth-unverified-local",
			Email: "Shared@Example.com", Name: "OAuth Unverified", Picture: "pic",
		}, "github")
		if err != nil || created == nil || created.Id == existing.Id {
			t.Fatalf("unverified OAuth email err=%v user=%+v existing=%+v", err, created, existing)
		}
		requireDefaultOrgOauthUser(t, created, "oauth-unverified-local", "", "OAuth Unverified", "pic", defaultOrg.Id)
		requireOAuthLDAPUserUnchanged(t, env, existing)
		requireOauthUserThird(t, env, "open-unverified-local", created.Id)
		requireOauthUserThirdEmail(t, env, "open-unverified-local", "")
	})

	t.Run("unverified email skips failing LDAP email lookup", func(t *testing.T) {
		srv := newFakeLDAPServer(t, true)
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-unverified-ldap-fail", Username: "oauth-unverified-ldap",
			Email: "ldap-unverified@example.com", Name: "OAuth Unverified LDAP",
		}, "github")
		if err != nil {
			t.Fatalf("unverified OAuth LDAP failure err=%v user=%+v", err, created)
		}
		requireDefaultOrgOauthUser(t, created, "oauth-unverified-ldap", "", "OAuth Unverified LDAP", "", defaultOrg.Id)
		requireOauthUserThird(t, env, "open-unverified-ldap-fail", created.Id)
		requireOauthUserThirdEmail(t, env, "open-unverified-ldap-fail", "")
	})

	t.Run("unverified email skips LDAP profile refresh and local match", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=alice-ldap,dc=example,dc=com", uid: "alice-ldap", mail: "alice@example.com",
			givenName: "Alice", sn: "Updated",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("alice-ldap", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "stale@example.com", "Before")

		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-unverified-ldap-local", Username: "oauth-unverified-alice",
			Email: "Alice@Example.com", Name: "OAuth Alice", Picture: "pic",
		}, "github")
		if err != nil || created == nil || created.Id == existing.Id {
			t.Fatalf("unverified OAuth LDAP local match err=%v user=%+v existing=%+v", err, created, existing)
		}
		requireDefaultOrgOauthUser(t, created, "oauth-unverified-alice", "", "OAuth Alice", "pic", defaultOrg.Id)
		requireOAuthLDAPUserUnchanged(t, env, existing)
		requireOauthUserThird(t, env, "open-unverified-ldap-local", created.Id)
		requireOauthUserThirdEmail(t, env, "open-unverified-ldap-local", "")
	})
}

func TestOAuthFlagOnVerifiedEmailProvisionsLdapProfileAccount(t *testing.T) {
	t.Run("creates canonical LDAP account once and links UserThird", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=ldap-alice,dc=example,dc=com", uid: "ldap-alice", mail: "alice@example.com",
			givenName: "Alice", sn: "Directory",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		defaultGroup, err := DefaultGroupIdFor(env.db, defaultOrg.Id)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).Update("seat_limit", 1).Error; err != nil {
			t.Fatal(err)
		}
		oauthUser := &model.OauthUser{
			OpenId: "open-ldap-new", Username: "oauth-alice", Email: "Alice@Example.com",
			Name: "OAuth Alice", Picture: "pic", VerifiedEmail: true,
		}
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		err, created := AllService.UserService.RegisterByOauth(oauthUser, "github")
		if err != nil {
			t.Fatalf("LDAP profile OAuth provisioning err=%v user=%+v", err, created)
		}
		requireDefaultOrgOauthUser(t, created, "ldap-alice", "alice@example.com", "Alice Directory", "", defaultOrg.Id)
		if created.GroupId != defaultGroup {
			t.Fatalf("LDAP profile OAuth group = %d, want %d", created.GroupId, defaultGroup)
		}
		requireOauthUserThird(t, env, "open-ldap-new", created.Id)
		requireOauthUserThirdEmail(t, env, "open-ldap-new", "alice@example.com")
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers+1 || afterThirds != beforeThirds+1 || countOrgSeatsMust(t, env.db, defaultOrg.Id) != 1 {
			t.Fatalf("LDAP profile OAuth counts users=%d thirds=%d seat=%d", afterUsers, afterThirds, countOrgSeatsMust(t, env.db, defaultOrg.Id))
		}

		err, again := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-new", Username: "oauth-alice", Email: "Alice@Example.com",
			Name: "OAuth Alice", Picture: "pic", VerifiedEmail: true,
		}, "github")
		if err != nil || again == nil || again.Id != created.Id {
			t.Fatalf("repeat LDAP profile OAuth login err=%v user=%+v want %d", err, again, created.Id)
		}
		err, over := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-over-seat", Username: "oauth-over-seat", VerifiedEmail: true,
		}, "github")
		if !errors.Is(err, ErrOrgSeatLimitExceeded) || over != nil {
			t.Fatalf("LDAP profile OAuth over-seat err=%v user=%+v", err, over)
		}
		afterRepeatUsers, afterRepeatThirds := oauthLDAPCounts(t, env)
		if afterRepeatUsers != beforeUsers+1 || afterRepeatThirds != beforeThirds+1 || countOrgSeatsMust(t, env.db, defaultOrg.Id) != 1 {
			t.Fatal("repeat LDAP profile OAuth login created another user or seat")
		}
	})

	t.Run("sanitizes canonical LDAP username without LDAP suffix", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=Alice LDAP,dc=example,dc=com", uid: "Alice LDAP", mail: "alice.ldap@example.com",
			givenName: "Alice", sn: "Spaced",
		})
		_, defaultOrg := newOAuthLDAPEnv(t, srv)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-sanitize", Username: "oauth-sanitize", Email: "alice.ldap@example.com",
			Name: "OAuth Sanitize", VerifiedEmail: true,
		}, "github")
		if err != nil {
			t.Fatalf("sanitized LDAP profile OAuth err=%v user=%+v", err, created)
		}
		requireDefaultOrgOauthUser(t, created, "aliceldap", "alice.ldap@example.com", "Alice Spaced", "", defaultOrg.Id)
	})

	t.Run("canonical local username match refreshes existing member", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=Alice LDAP,dc=example,dc=com", uid: "Alice LDAP", mail: "collision@example.com",
			givenName: "Alice", sn: "Collision",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("aliceldap", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "local-owner@example.com", "Local Owner")
		beforeUsers := countAllOrgUsers(t, env.db)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-collision", Username: "oauth-collision", Email: "collision@example.com",
			Name: "OAuth Collision", VerifiedEmail: true,
		}, "github")
		if err != nil || linked == nil || linked.Id != existing.Id {
			t.Fatalf("canonical LDAP username match err=%v user=%+v want %d", err, linked, existing.Id)
		}
		if linked.Username != "aliceldap" || linked.Email != "collision@example.com" ||
			linked.Nickname != "Alice Collision" || linked.Status != model.COMMON_STATUS_ENABLE ||
			linked.Role != model.RoleSelfService || linked.OrganizationId != defaultOrg.Id ||
			linked.OrgRole != model.OrgRoleMember {
			t.Fatalf("canonical LDAP match refreshed user=%+v", linked)
		}
		if countAllOrgUsers(t, env.db) != beforeUsers {
			t.Fatal("canonical LDAP username match created a duplicate user")
		}
		requireOauthUserThird(t, env, "open-ldap-collision", existing.Id)
	})

	t.Run("local password username collision fails without takeover", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=Alice LDAP,dc=example,dc=com", uid: "Alice LDAP", mail: "collision@example.com",
			givenName: "Alice", sn: "Collision",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		existing := env.createUser("aliceldap", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "local-owner@example.com", "Local Owner")
		if err := env.db.Model(existing).Update("password", "local-password-hash").Error; err != nil {
			t.Fatal(err)
		}
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-collision-password", Username: "oauth-collision", Email: "collision@example.com",
			Name: "OAuth Collision", VerifiedEmail: true,
		}, "github")
		if !errors.Is(err, ErrLdapLocalAccountConflict) || created != nil {
			t.Fatalf("LDAP password username collision err=%v user=%+v, want ErrLdapLocalAccountConflict", err, created)
		}
		requireOAuthLDAPUserUnchanged(t, env, existing)
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers || afterThirds != beforeThirds {
			t.Fatal("LDAP password username collision wrote users or UserThird")
		}
	})

	t.Run("missing or invalid LDAP username rejects LDAP identity without writes", func(t *testing.T) {
		cases := []struct {
			key string
			uid string
		}{
			{key: "empty", uid: ""},
			{key: "short", uid: "x"},
			{key: "long", uid: strings.Repeat("a", 33)},
		}
		for _, tc := range cases {
			t.Run(tc.key, func(t *testing.T) {
				srv := newFakeLDAPServer(t, false, fakeLDAPUser{
					dn: "uid=invalid,dc=example,dc=com", uid: tc.uid, mail: "fallback@example.com",
					givenName: "Ldap", sn: "Fallback",
				})
				env, _ := newOAuthLDAPEnv(t, srv)
				openID := "open-ldap-fallback-" + tc.key
				beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
				err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
					OpenId: openID, Username: "oauth-fallback", Email: "fallback@example.com",
					Name: "OAuth Fallback", Picture: "pic", VerifiedEmail: true,
				}, "github")
				if !errors.Is(err, ErrOauthEmailLinkRejected) || created != nil {
					t.Fatalf("invalid LDAP username rejection err=%v user=%+v, want ErrOauthEmailLinkRejected", err, created)
				}
				afterUsers, afterThirds := oauthLDAPCounts(t, env)
				if afterUsers != beforeUsers || afterThirds != beforeThirds ||
					orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", openID) != 0 {
					t.Fatal("invalid LDAP username rejection wrote a user or UserThird")
				}
			})
		}
	})

	t.Run("directory email empty falls back to verified OAuth email", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=ldap-no-mail,dc=example,dc=com", uid: "ldap-no-mail", mail: "verified-fallback@example.com",
			givenName: "Ldap", sn: "NoMail", emptyMailAttr: true,
		})
		_, defaultOrg := newOAuthLDAPEnv(t, srv)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-empty-mail", Username: "oauth-empty-mail", Email: "Verified-Fallback@Example.com",
			Name: "OAuth Empty Mail", Picture: "pic", VerifiedEmail: true,
		}, "github")
		if err != nil {
			t.Fatalf("empty LDAP email fallback err=%v user=%+v", err, created)
		}
		requireDefaultOrgOauthUser(t, created, "ldap-no-mail", "verified-fallback@example.com", "Ldap NoMail", "", defaultOrg.Id)
	})

	t.Run("UserThird failure rolls back LDAP profile user and seat", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=ldap-rollback,dc=example,dc=com", uid: "ldap-rollback", mail: "rollback@example.com",
			givenName: "Ldap", sn: "Rollback",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		logBuf := captureOauthGlobalLogger(t)
		const secret = "LDAP_PROFILE_THIRD_INSERT_SECRET"
		const callbackName = "test:oauth_ldap_profile_third_failure"
		if err := env.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*model.UserThird); ok {
				_ = tx.AddError(errors.New(secret))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Create().Remove(callbackName) })
		beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
		beforeSeats := countOrgSeatsMust(t, env.db, defaultOrg.Id)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-rollback", Username: "oauth-ldap-rollback", Email: "rollback@example.com",
			Name: "OAuth LDAP Rollback", VerifiedEmail: true,
		}, "github")
		requireBoundedOauthFailure(t, err, created, logBuf, secret)
		afterUsers, afterThirds := oauthLDAPCounts(t, env)
		if afterUsers != beforeUsers || afterThirds != beforeThirds ||
			env.userCount("ldap-rollback") != 0 ||
			countOrgSeatsMust(t, env.db, defaultOrg.Id) != beforeSeats {
			t.Fatal("failed LDAP profile OAuth provisioning left a user, UserThird or seat")
		}
	})
}

func TestOAuthFlagOffLegacyUnverifiedEmailPreserved(t *testing.T) {
	t.Run("new account stores normalized unverified email", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		createOauthTestProvider(t, env)
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-legacy-unverified", Username: "oauth-legacy-unverified",
			Email: "LegacyUnverified@Example.com", Name: "Legacy Unverified",
		}, "github")
		if err != nil || created == nil || created.Id == 0 {
			t.Fatalf("flag-off unverified OAuth provisioning err=%v user=%+v", err, created)
		}
		requireStoredUserEmailAndThird(t, env, created.Id, "open-legacy-unverified", "legacyunverified@example.com")
	})

	t.Run("existing account email linking skips verified gate", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		createOauthTestProvider(t, env)
		existing := env.createUser("legacy-email-target", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, existing, "legacy-target@example.com", "Legacy Target")
		before := countAllOrgUsers(t, env.db)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-legacy-link", Username: "oauth-legacy-link",
			Email: "Legacy-Target@Example.com", Name: "Legacy Link",
		}, "github")
		if err != nil || linked == nil || linked.Id != existing.Id {
			t.Fatalf("flag-off unverified OAuth link err=%v user=%+v want %d", err, linked, existing.Id)
		}
		if countAllOrgUsers(t, env.db) != before {
			t.Fatal("flag-off unverified OAuth link created a duplicate user")
		}
		requireStoredUserEmailAndThird(t, env, existing.Id, "open-legacy-link", "legacy-target@example.com")
	})
}
