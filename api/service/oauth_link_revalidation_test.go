package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestOauthEmailLinkRevalidatesResolvedTarget(t *testing.T) {
	secondOrg := func(t *testing.T, env *orgUsersServiceEnv) *model.Organization {
		t.Helper()
		var org model.Organization
		if err := env.db.Where("name = ?", "Second Org").First(&org).Error; err != nil {
			t.Fatal(err)
		}
		return &org
	}
	mutations := []struct {
		name   string
		mutate func(t *testing.T, env *orgUsersServiceEnv, candidate *model.User, defaultOrg, otherOrg *model.Organization) error
	}{
		{
			name: "email changes",
			mutate: func(_ *testing.T, env *orgUsersServiceEnv, candidate *model.User, _, _ *model.Organization) error {
				return env.db.Model(&model.User{}).Where("id = ?", candidate.Id).
					Update("email", "moved-away@example.com").Error
			},
		},
		{
			name: "role changes",
			mutate: func(_ *testing.T, env *orgUsersServiceEnv, candidate *model.User, _, _ *model.Organization) error {
				return env.db.Model(&model.User{}).Where("id = ?", candidate.Id).
					Update("role", model.RoleAdmin).Error
			},
		},
		{
			name: "organization changes",
			mutate: func(_ *testing.T, env *orgUsersServiceEnv, candidate *model.User, _, otherOrg *model.Organization) error {
				return env.db.Model(&model.User{}).Where("id = ?", candidate.Id).
					Update("organization_id", otherOrg.Id).Error
			},
		},
		{
			name: "default organization disabled",
			mutate: func(_ *testing.T, env *orgUsersServiceEnv, _ *model.User, defaultOrg, _ *model.Organization) error {
				return env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).
					Update("status", model.OrganizationStatusDisabled).Error
			},
		},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
			createOauthTestProvider(t, env)
			otherOrg := secondOrg(t, env)
			candidate := env.createUser("oauth-race-candidate", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			if err := env.db.Model(candidate).Update("email", "oauth-race@example.com").Error; err != nil {
				t.Fatal(err)
			}
			const callbackName = "test:oauth_link_resolve_race"
			var mutated bool
			var mutateErr error
			if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				table := tx.Statement.Table
				if tx.Statement.Schema != nil {
					table = tx.Statement.Schema.Table
				}
				if table != "organizations" || mutated {
					return
				}
				mutated = true
				mutateErr = tc.mutate(t, env, candidate, defaultOrg, otherOrg)
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = env.db.Callback().Query().Remove(callbackName) })
			beforeUsers, beforeThirds := oauthLDAPCounts(t, env)
			err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
				OpenId: "open-race-link", Username: "oauth-race", Email: "oauth-race@example.com",
				VerifiedEmail: true,
			}, "github")
			if !mutated {
				t.Fatal("test mutation hook did not run during resolution")
			}
			if mutateErr != nil {
				t.Fatalf("simulate admin update: %v", mutateErr)
			}
			if !errors.Is(err, ErrOauthEmailLinkRejected) || linked != nil {
				t.Fatalf("OAuth link after admin change err=%v user=%+v, want ErrOauthEmailLinkRejected", err, linked)
			}
			if err.Error() != ErrOauthEmailLinkRejected.Error() {
				t.Fatalf("OAuth rejection error = %q, want fixed %q", err.Error(), ErrOauthEmailLinkRejected.Error())
			}
			afterUsers, afterThirds := oauthLDAPCounts(t, env)
			if afterUsers != beforeUsers || afterThirds != beforeThirds {
				t.Fatal("OAuth link race rejection wrote users or UserThird")
			}
		})
	}
}

func TestOauthEmailLinkValidTargetStillLinks(t *testing.T) {
	env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
	createOauthTestProvider(t, env)
	candidate := env.createUser("oauth-valid-candidate", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	if err := env.db.Model(candidate).Update("email", "oauth-valid@example.com").Error; err != nil {
		t.Fatal(err)
	}
	beforeUsers := countAllOrgUsers(t, env.db)
	err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
		OpenId: "open-valid-link", Username: "oauth-valid", Email: "Oauth-Valid@Example.com",
		VerifiedEmail: true,
	}, "github")
	if err != nil || linked == nil || linked.Id != candidate.Id {
		t.Fatalf("valid OAuth email link err=%v user=%+v want %d", err, linked, candidate.Id)
	}
	if countAllOrgUsers(t, env.db) != beforeUsers {
		t.Fatal("valid OAuth email link created a user")
	}
	var third model.UserThird
	if err := env.db.Where("op = ? AND open_id = ?", "github", "open-valid-link").First(&third).Error; err != nil ||
		third.UserId != candidate.Id {
		t.Fatalf("valid OAuth link UserThird=%+v err=%v", third, err)
	}
}

func TestOauthLDAPProfileRefreshCommitsBeforeLinkInsert(t *testing.T) {
	srv := newFakeLDAPServer(t, false, fakeLDAPUser{
		dn: "uid=alice-ldap,dc=example,dc=com", uid: "alice-ldap", mail: "alice@example.com",
		givenName: "Alice", sn: "Updated",
	})
	env, defaultOrg := newOAuthLDAPEnv(t, srv)
	existing := env.createUser("alice-ldap", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	setOAuthLDAPUserProfile(t, env, existing, "stale@example.com", "Before")
	logBuf := captureOauthGlobalLogger(t)
	const secret = "THIRD_INSERT_SECRET_AFTER_LDAP_REFRESH"
	const callbackName = "test:oauth_ldap_link_insert_failure"
	if err := env.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*model.UserThird); ok {
			_ = tx.AddError(errors.New(secret))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.db.Callback().Create().Remove(callbackName) })
	beforeUsers := countAllOrgUsers(t, env.db)
	err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
		OpenId: "open-ldap-link-fail", Username: "oauth-alice", Email: "Alice@Example.com", Name: "OAuth Alice",
		VerifiedEmail: true,
	}, "github")
	requireBoundedOauthFailure(t, err, linked, logBuf, secret)
	var stored model.User
	if err := env.db.First(&stored, existing.Id).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Username != "alice-ldap" || stored.Email != "alice@example.com" || stored.Nickname != "Alice Updated" ||
		stored.Role != model.RoleSelfService || stored.OrganizationId != defaultOrg.Id ||
		stored.OrgRole != model.OrgRoleMember || stored.Status != model.COMMON_STATUS_ENABLE {
		t.Fatalf("committed LDAP profile refresh lost after failed link: %+v", stored)
	}
	if countAllOrgUsers(t, env.db) != beforeUsers {
		t.Fatal("failed OAuth LDAP link changed user count")
	}
	if orgUsersCountRows(t, env.db, &model.UserThird{}, "op = ? AND open_id = ?", "github", "open-ldap-link-fail") != 0 {
		t.Fatal("failed OAuth LDAP link wrote UserThird")
	}
}
