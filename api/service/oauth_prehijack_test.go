package service

import (
	"testing"

	"rustdesk-server/api/model"
)

func requireStoredUserEmailAndThird(t *testing.T, env *orgUsersServiceEnv, userID uint, openID, wantEmail string) {
	t.Helper()
	var user model.User
	if err := env.db.First(&user, userID).Error; err != nil || user.Email != wantEmail {
		t.Fatalf("stored user %d email=%q err=%v, want %q", userID, user.Email, err, wantEmail)
	}
	requireOauthUserThirdEmail(t, env, openID, wantEmail)
}

func TestOAuthFlagOnUnverifiedEmailPreHijackChain(t *testing.T) {
	t.Run("unverified claim cannot capture verified link to local account", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		createOauthTestProvider(t, env)
		seeded := env.createUser("victim-local", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setOAuthLDAPUserProfile(t, env, seeded, "victim@example.com", "Victim Local")

		err, attacker := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-attacker", Username: "attacker", Email: "Victim@Example.com", Name: "Attacker",
		}, "github")
		if err != nil || attacker == nil || attacker.Id == 0 || attacker.Id == seeded.Id {
			t.Fatalf("unverified attacker provisioning err=%v user=%+v seeded=%d", err, attacker, seeded.Id)
		}
		requireStoredUserEmailAndThird(t, env, attacker.Id, "open-attacker", "")
		requireOAuthLDAPUserUnchanged(t, env, seeded)

		before := countAllOrgUsers(t, env.db)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-victim", Username: "victim", Email: "Victim@Example.com", Name: "Victim",
			VerifiedEmail: true,
		}, "github")
		if err != nil || linked == nil || linked.Id != seeded.Id {
			t.Fatalf("verified victim link err=%v user=%+v want seeded %d", err, linked, seeded.Id)
		}
		if countAllOrgUsers(t, env.db) != before {
			t.Fatal("verified victim link created a duplicate account")
		}
		requireStoredUserEmailAndThird(t, env, seeded.Id, "open-victim", "victim@example.com")
		requireStoredUserEmailAndThird(t, env, attacker.Id, "open-attacker", "")
	})

	t.Run("verified login without local account creates separate account", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		createOauthTestProvider(t, env)
		err, attacker := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-claim", Username: "claimant", Email: "owner@example.com", Name: "Claimant",
		}, "github")
		if err != nil || attacker == nil || attacker.Id == 0 {
			t.Fatalf("unverified claim provisioning err=%v user=%+v", err, attacker)
		}
		requireStoredUserEmailAndThird(t, env, attacker.Id, "open-claim", "")

		err, owner := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-owner", Username: "owner", Email: "Owner@Example.com", Name: "Owner",
			VerifiedEmail: true,
		}, "github")
		if err != nil || owner == nil || owner.Id == attacker.Id || owner.OrganizationId != defaultOrg.Id {
			t.Fatalf("verified owner provisioning err=%v user=%+v attacker=%d", err, owner, attacker.Id)
		}
		requireStoredUserEmailAndThird(t, env, owner.Id, "open-owner", "owner@example.com")
		requireStoredUserEmailAndThird(t, env, attacker.Id, "open-claim", "")
	})

	t.Run("verified LDAP login provisions directory account instead of attacker", func(t *testing.T) {
		srv := newFakeLDAPServer(t, false, fakeLDAPUser{
			dn: "uid=ldap-owner,dc=example,dc=com", uid: "ldap-owner", mail: "directory@example.com",
			givenName: "Directory", sn: "Owner",
		})
		env, defaultOrg := newOAuthLDAPEnv(t, srv)
		err, attacker := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-claim", Username: "ldap-claimant", Email: "directory@example.com", Name: "LDAP Claimant",
		}, "github")
		if err != nil || attacker == nil || attacker.Id == 0 {
			t.Fatalf("unverified LDAP claim provisioning err=%v user=%+v", err, attacker)
		}
		requireStoredUserEmailAndThird(t, env, attacker.Id, "open-ldap-claim", "")

		err, directory := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-ldap-owner", Username: "ldap-owner", Email: "directory@example.com", Name: "LDAP Owner",
			VerifiedEmail: true,
		}, "github")
		if err != nil || directory == nil || directory.Id == attacker.Id || directory.Username != "ldap-owner" ||
			directory.Email != "directory@example.com" || directory.OrganizationId != defaultOrg.Id {
			t.Fatalf("verified LDAP provisioning err=%v user=%+v attacker=%d", err, directory, attacker.Id)
		}
		requireStoredUserEmailAndThird(t, env, directory.Id, "open-ldap-owner", "directory@example.com")
		requireStoredUserEmailAndThird(t, env, attacker.Id, "open-ldap-claim", "")
	})
}
