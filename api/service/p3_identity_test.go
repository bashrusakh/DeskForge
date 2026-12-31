package service

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"

	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func p3ForEachEngine(t *testing.T, fn func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, engine string)) {
	t.Helper()
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			previousJwt := Jwt
			Jwt = jwt.NewJwt("p3-identity-jwt", time.Hour)
			t.Cleanup(func() { Jwt = previousJwt })
			fn(t, env, db, spec.name)
		})
	}
}

func p3LoadUser(t *testing.T, db *gorm.DB, id uint) model.User {
	t.Helper()
	var user model.User
	if err := db.First(&user, id).Error; err != nil {
		t.Fatalf("load user %d: %v", id, err)
	}
	return user
}

func p3RequireIdentity(t *testing.T, db *gorm.DB, id uint, email string, eligible bool) model.User {
	t.Helper()
	user := p3LoadUser(t, db, id)
	if user.Email != email || user.EmailLinkEligible != eligible {
		t.Fatalf("user %d email=%q eligible=%v, want %q/%v", id, user.Email, user.EmailLinkEligible, email, eligible)
	}
	if !eligible {
		if user.EmailKey != nil {
			t.Fatalf("user %d ineligible email_key = %q, want NULL", id, *user.EmailKey)
		}
	} else if key := CanonicalIdentityKey(email); key == nil {
		if user.EmailKey != nil {
			t.Fatalf("user %d empty email key = %q, want NULL", id, *user.EmailKey)
		}
	} else if user.EmailKey == nil || *user.EmailKey != *key {
		t.Fatalf("user %d email_key = %v, want %q", id, user.EmailKey, *key)
	}
	return user
}

func p3SeedUser(t *testing.T, env *orgUsersServiceEnv, username string, role model.Role, orgID uint, orgRole string, status model.StatusCode, email string, eligible bool) *model.User {
	t.Helper()
	user := &model.User{
		Username: username, Role: role, OrganizationId: orgID, OrgRole: orgRole,
		Status: status, Email: email, UsernameKey: CanonicalIdentityKey(username),
		EmailLinkEligible: eligible,
	}
	if eligible {
		user.EmailKey = CanonicalIdentityKey(email)
	}
	if err := env.db.Create(user).Error; err != nil {
		t.Fatalf("seed user %q: %v", username, err)
	}
	return user
}

func p3RequireLoginLogOrg(t *testing.T, db *gorm.DB, tokenID, orgID uint) {
	t.Helper()
	var log model.LoginLog
	if err := db.Where("user_token_id = ?", tokenID).Order("id desc").First(&log).Error; err != nil {
		t.Fatalf("load login log for token %d: %v", tokenID, err)
	}
	if log.OrganizationId != orgID {
		t.Fatalf("login log organization_id = %d, want %d", log.OrganizationId, orgID)
	}
}

func TestP3CanonicalIdentityLookupAcrossEngines(t *testing.T) {
	p3ForEachEngine(t, func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, _ string) {
		orgA := env.createOrg("P3 Canon A", 0)
		orgB := env.createOrg("P3 Canon B", 0)
		actor := env.createUser("p3-canon-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

		created, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{
			Username: " Alice ", Email: "Alice@Example.com", Password: "secret-pass",
		})
		if err != nil {
			t.Fatalf("create canonical user: %v", err)
		}
		if created.Username != "alice" {
			t.Fatalf("formatted username = %q, want alice", created.Username)
		}
		stored := p3LoadUser(t, db, created.Id)
		if stored.UsernameKey == nil || *stored.UsernameKey != *CanonicalIdentityKey("alice") {
			t.Fatalf("username_key = %v", stored.UsernameKey)
		}
		for _, variant := range []string{"alice", "Alice", " ALICE ", " alice "} {
			if got := AllService.UserService.InfoByUsernamePassword(variant, "secret-pass"); got.Id != created.Id {
				t.Fatalf("login %q = %d, want %d", variant, got.Id, created.Id)
			}
		}
		if got := AllService.UserService.InfoByUsernamePassword("alice", "wrong"); got.Id != 0 {
			t.Fatal("wrong password authenticated canonical user")
		}

		jose, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{
			Username: " José ", Email: "jose@example.com", Password: "secret-pass",
		})
		if err != nil {
			t.Fatalf("create unicode user: %v", err)
		}
		for _, variant := range []string{"José", "Jose\u0301", " JOSÉ "} {
			if got := AllService.UserService.InfoByUsernamePassword(variant, "secret-pass"); got.Id != jose.Id {
				t.Fatalf("unicode login %q = %d, want %d", variant, got.Id, jose.Id)
			}
		}

		if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgB.Id), OrgUserCreateInput{Username: "ALICE"}); !errors.Is(err, ErrOrgUserUsernameExists) {
			t.Fatalf("cross-org canonical duplicate error = %v", err)
		}
		if err := db.Create(&model.User{Username: "alice-db", UsernameKey: CanonicalIdentityKey("alice")}).Error; !isDuplicateKeyError(err) {
			t.Fatalf("duplicate username_key insert error = %v", err)
		}
		if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgB.Id), OrgUserCreateInput{Username: "orgb-same-email", Email: "alice@example.com"}); err != nil {
			t.Fatalf("same email in another org: %v", err)
		}
		if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{Username: "orga-dup-email", Email: "ALICE@example.com"}); !errors.Is(err, ErrOrgUserEmailExists) {
			t.Fatalf("same org email duplicate error = %v", err)
		}

		// The email_key index is non-unique: historical duplicates keep the
		// same key in one organization and are rejected as ambiguous by OAuth.
		dupA := p3SeedUser(t, env, "hist-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "hist@example.com", true)
		dupB := p3SeedUser(t, env, "hist-b", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "hist@example.com", true)
		if dupA.EmailKey == nil || dupB.EmailKey == nil || *dupA.EmailKey != *dupB.EmailKey {
			t.Fatalf("non-unique duplicate email keys = %v / %v", dupA.EmailKey, dupB.EmailKey)
		}
	})
}

func TestP3EmailEligibilityMatrixAcrossEngines(t *testing.T) {
	p3ForEachEngine(t, func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, _ string) {
		defaultOrg := env.createOrg("P3 Matrix Default", 0)
		env.createOrg("P3 Matrix Second", 0)
		actor := env.createUser("p3-matrix-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		if err := db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}

		adminCreated := &model.User{Username: "p3-admin-created", Email: "Admin@Example.com", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE}
		if err := AllService.UserService.CreateAdmin(adminCreated); err != nil {
			t.Fatalf("admin create: %v", err)
		}
		p3RequireIdentity(t, db, adminCreated.Id, "Admin@Example.com", true)

		orgUser, err := CreateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserCreateInput{
			Username: "p3-org-user", Email: "Org@Example.com", Nickname: "Before",
		})
		if err != nil {
			t.Fatalf("org user create: %v", err)
		}
		p3RequireIdentity(t, db, orgUser.Id, "Org@Example.com", true)
		updated, err := UpdateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserUpdateInput{
			Id: orgUser.Id, Email: strPtr("org-updated@example.com"), Nickname: strPtr("After"),
		})
		if err != nil || updated == nil {
			t.Fatalf("org user update: %v", err)
		}
		p3RequireIdentity(t, db, orgUser.Id, "org-updated@example.com", true)

		if err := AllService.UserService.UpdateProfile(orgUser.Id, "Self", "self-edit@example.com"); err != nil {
			t.Fatalf("update profile: %v", err)
		}
		p3RequireIdentity(t, db, orgUser.Id, "self-edit@example.com", false)
		if err := AllService.UserService.UpdateAdmin(&model.User{
			IdModel: orgUser.IdModel, Username: orgUser.Username, GroupId: orgUser.GroupId,
			Status: model.COMMON_STATUS_ENABLE, Role: model.RoleSelfService,
		}, strPtr("admin-updated@example.com"), strPtr("Admin Edit"), nil); err != nil {
			t.Fatalf("update admin: %v", err)
		}
		p3RequireIdentity(t, db, orgUser.Id, "admin-updated@example.com", true)
		if _, err := UpdateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserUpdateInput{
			Id: orgUser.Id, Username: strPtr("p3-org-renamed"),
		}); err != nil {
			t.Fatalf("org user username update: %v", err)
		}
		renamed := p3LoadUser(t, db, orgUser.Id)
		if renamed.UsernameKey == nil || *renamed.UsernameKey != *CanonicalIdentityKey("p3-org-renamed") || !renamed.EmailLinkEligible {
			t.Fatalf("org user username update keys = %+v", renamed)
		}

		emptyUser, err := CreateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserCreateInput{
			Username: "p3-empty-email", Email: "   ",
		})
		if err != nil {
			t.Fatalf("empty email create: %v", err)
		}
		emptyStored := p3RequireIdentity(t, db, emptyUser.Id, "   ", true)
		if emptyStored.EmailKey != nil {
			t.Fatalf("empty admin email key = %q, want NULL", *emptyStored.EmailKey)
		}

		env.cfg.Ldap.User.AdminGroup = "cn=admins,dc=example"
		ldapNew, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "p3-ldap-new", Email: "ldap-new@example.com", FirstName: "Ldap", LastName: "New",
			Enabled: true, MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil {
			t.Fatalf("ldap provision: %v", err)
		}
		if ldapNew.Role != model.RoleSelfService || ldapNew.OrgRole != model.OrgRoleMember || ldapNew.OrganizationId != defaultOrg.Id {
			t.Fatalf("ldap provisioned user = %+v", ldapNew)
		}
		p3RequireIdentity(t, db, ldapNew.Id, "ldap-new@example.com", true)
		env.cfg.Ldap.User.Sync = true
		ldapSynced, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "p3-ldap-new", Email: "ldap-synced@example.com", Enabled: true,
		})
		if err != nil {
			t.Fatalf("ldap sync: %v", err)
		}
		p3RequireIdentity(t, db, ldapSynced.Id, "ldap-synced@example.com", true)

		err, verified := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "p3-verified", Username: "p3-oauth-verified", Email: "Verified@Example.com", VerifiedEmail: true,
		}, "github")
		if err != nil || verified == nil {
			t.Fatalf("verified oauth provision: %v", err)
		}
		p3RequireIdentity(t, db, verified.Id, "verified@example.com", true)
		err, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "p3-verified-link", Username: "p3-oauth-link", Email: "admin-updated@example.com", VerifiedEmail: true,
		}, "github")
		if err != nil || linked == nil || linked.Id != orgUser.Id {
			t.Fatalf("verified oauth link err=%v user=%+v", err, linked)
		}
		p3RequireIdentity(t, db, orgUser.Id, "admin-updated@example.com", true)

		err, unverified := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "p3-unverified", Username: "p3-oauth-unverified", Email: "Unverified@Example.com",
		}, "github")
		if err != nil || unverified == nil {
			t.Fatalf("unverified oauth provision: %v", err)
		}
		p3RequireIdentity(t, db, unverified.Id, "unverified@example.com", false)
		if err := EnsureIdentityKeys(db); err != nil {
			t.Fatalf("ensure identity keys: %v", err)
		}
		p3RequireIdentity(t, db, unverified.Id, "unverified@example.com", false)
		before := countAllOrgUsers(t, db)
		err, afterRestart := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "p3-verified-after-unverified", Username: "p3-oauth-after", Email: "unverified@example.com", VerifiedEmail: true,
		}, "github")
		if err != nil || afterRestart == nil || afterRestart.Id == unverified.Id || countAllOrgUsers(t, db) != before+1 {
			t.Fatalf("unverified account became linkable after restart: err=%v user=%+v", err, afterRestart)
		}
		p3RequireIdentity(t, db, afterRestart.Id, "unverified@example.com", true)

		if err := AllService.UserService.UpdateProfile(orgUser.Id, "Self Again", "self-again@example.com"); err != nil {
			t.Fatal(err)
		}
		p3RequireIdentity(t, db, orgUser.Id, "self-again@example.com", false)

		// Flag-off writes still maintain hidden identity columns.
		env.cfg.App.OrganizationsEnabled = false
		offUser, err := AllService.UserService.RegisterChecked("p3-off-register", "Off@Example.com", "password", model.COMMON_STATUS_ENABLE)
		if err != nil {
			t.Fatalf("flag-off register: %v", err)
		}
		offStored := p3RequireIdentity(t, db, offUser.Id, "Off@Example.com", false)
		if offStored.UsernameKey == nil || *offStored.UsernameKey != *CanonicalIdentityKey("p3-off-register") {
			t.Fatalf("flag-off username_key = %v", offStored.UsernameKey)
		}
		offAdmin := &model.User{Username: "p3-off-admin", Email: "OffAdmin@Example.com", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE}
		if err := AllService.UserService.CreateAdmin(offAdmin); err != nil {
			t.Fatalf("flag-off admin create: %v", err)
		}
		p3RequireIdentity(t, db, offAdmin.Id, "OffAdmin@Example.com", true)
		if err := AllService.UserService.UpdateProfile(offUser.Id, "Off Self", "off-self@example.com"); err != nil {
			t.Fatalf("flag-off update profile: %v", err)
		}
		p3RequireIdentity(t, db, offUser.Id, "off-self@example.com", false)
	})
}

func TestP3OauthDecisionTableAcrossEngines(t *testing.T) {
	p3ForEachEngine(t, func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, _ string) {
		defaultOrg := env.createOrg("P3 OAuth Default", 0)
		otherOrg := env.createOrg("P3 OAuth Other", 0)
		env.createUser("p3-oauth-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		if err := db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}
		bind := func(user *model.User, openID string) {
			third := &model.UserThird{UserId: user.Id, Op: "github", OauthUser: model.OauthUser{OpenId: openID}}
			if err := db.Create(third).Error; err != nil {
				t.Fatalf("bind %s: %v", openID, err)
			}
		}

		bound := p3SeedUser(t, env, "p3-oauth-bound", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "bound@example.com", true)
		bind(bound, "p3-open-bound")
		err, got := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "p3-open-bound", Email: "different@example.com", VerifiedEmail: true}, "github")
		if err != nil || got == nil || got.Id != bound.Id {
			t.Fatalf("existing binding login err=%v user=%+v", err, got)
		}

		disabledBound := p3SeedUser(t, env, "p3-oauth-bound-disabled", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED, "bound-disabled@example.com", true)
		bind(disabledBound, "p3-open-bound-disabled")
		foreignBound := p3SeedUser(t, env, "p3-oauth-bound-foreign", model.RoleSelfService, otherOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "bound-foreign@example.com", true)
		bind(foreignBound, "p3-open-bound-foreign")
		staffBound := p3SeedUser(t, env, "p3-oauth-bound-staff", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE, "bound-staff@example.com", true)
		bind(staffBound, "p3-open-bound-staff")
		for _, openID := range []string{"p3-open-bound-disabled", "p3-open-bound-foreign", "p3-open-bound-staff"} {
			err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: openID}, "github")
			if !errors.Is(err, ErrOauthLoginDenied) || user != nil {
				t.Fatalf("invalid binding %s err=%v user=%+v", openID, err, user)
			}
		}

		target := p3SeedUser(t, env, "p3-oauth-target", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "link@example.com", true)
		err, got = AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "p3-open-link", Email: "LINK@Example.com", VerifiedEmail: true}, "github")
		if err != nil || got == nil || got.Id != target.Id {
			t.Fatalf("verified link err=%v user=%+v", err, got)
		}

		p3SeedUser(t, env, "p3-oauth-disabled", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED, "disabled-link@example.com", true)
		before := countAllOrgUsers(t, db)
		err, got = AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "p3-open-disabled", Email: "disabled-link@example.com", VerifiedEmail: true}, "github")
		if !errors.Is(err, ErrOauthLoginDenied) || got != nil || countAllOrgUsers(t, db) != before || orgUsersCountRows(t, db, &model.UserThird{}, "open_id = ?", "p3-open-disabled") != 0 {
			t.Fatalf("disabled link err=%v user=%+v", err, got)
		}

		p3SeedUser(t, env, "p3-oauth-amb-a", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "ambig@example.com", true)
		p3SeedUser(t, env, "p3-oauth-amb-b", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "ambig@example.com", true)
		before = countAllOrgUsers(t, db)
		err, got = AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "p3-open-ambig", Email: "ambig@example.com", VerifiedEmail: true}, "github")
		if !errors.Is(err, ErrOauthLoginDenied) || got != nil || countAllOrgUsers(t, db) != before || orgUsersCountRows(t, db, &model.UserThird{}, "open_id = ?", "p3-open-ambig") != 0 {
			t.Fatalf("ambiguous link err=%v user=%+v", err, got)
		}

		otherTarget := p3SeedUser(t, env, "p3-oauth-other-target", model.RoleSelfService, otherOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "other-link@example.com", true)
		before = countAllOrgUsers(t, db)
		err, got = AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "p3-open-other", Username: "p3-oauth-other", Email: "other-link@example.com", VerifiedEmail: true}, "github")
		if err != nil || got == nil || got.Id == otherTarget.Id || got.OrganizationId != defaultOrg.Id ||
			countAllOrgUsers(t, db) != before+1 || !got.EmailLinkEligible || got.EmailKey == nil {
			t.Fatalf("other-org link err=%v user=%+v", err, got)
		}

		staffTarget := p3SeedUser(t, env, "p3-oauth-staff-target", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE, "staff-link@example.com", true)
		before = countAllOrgUsers(t, db)
		err, got = AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "p3-open-staff", Username: "p3-oauth-staff", Email: "staff-link@example.com", VerifiedEmail: true}, "github")
		if err != nil || got == nil || got.Id == staffTarget.Id || got.OrganizationId != defaultOrg.Id || countAllOrgUsers(t, db) != before+1 {
			t.Fatalf("global staff link err=%v user=%+v", err, got)
		}

		before = countAllOrgUsers(t, db)
		err, unverified := AllService.UserService.RegisterByOauth(&model.OauthUser{OpenId: "p3-open-unverified", Username: "p3-oauth-new-unverified", Email: "new-unverified@example.com"}, "github")
		if err != nil || unverified == nil || unverified.OrganizationId != defaultOrg.Id || !validOrganizationRole(unverified.OrgRole) ||
			unverified.EmailLinkEligible || unverified.EmailKey != nil || countAllOrgUsers(t, db) != before+1 {
			t.Fatalf("unverified provision err=%v user=%+v", err, unverified)
		}

		before = countAllOrgUsers(t, db)
		start := make(chan struct{})
		results := make(chan struct {
			err  error
			user *model.User
		}, 2)
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{
					OpenId: "p3-open-race", Username: "p3-oauth-race", Email: "race@example.com",
				}, "github")
				results <- struct {
					err  error
					user *model.User
				}{err, user}
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		var raceUserID uint
		for result := range results {
			if result.err != nil || result.user == nil || result.user.Id == 0 {
				t.Fatalf("concurrent first login err=%v user=%+v", result.err, result.user)
			}
			if raceUserID == 0 {
				raceUserID = result.user.Id
			} else if result.user.Id != raceUserID {
				t.Fatalf("concurrent first logins returned different users %d / %d", raceUserID, result.user.Id)
			}
		}
		if countAllOrgUsers(t, db) != before+1 || orgUsersCountRows(t, db, &model.UserThird{}, "op = ? AND open_id = ?", "github", "p3-open-race") != 1 {
			t.Fatal("concurrent first login created duplicate user or binding")
		}
	})
}

func TestP3LdapIdentityAcrossEngines(t *testing.T) {
	p3ForEachEngine(t, func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, _ string) {
		defaultOrg := env.createOrg("P3 Ldap Default", 0)
		otherOrg := env.createOrg("P3 Ldap Other", 0)
		actor := env.createUser("p3-ldap-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		defaultGroup, err := DefaultGroupIdFor(db, defaultOrg.Id)
		if err != nil {
			t.Fatal(err)
		}
		env.cfg.Ldap.User.AdminGroup = "cn=admins,dc=example"

		created, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "P3-Ldap-Own", Email: "ldap-own@example.com", FirstName: "Ldap", LastName: "Own",
			Enabled: true, MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil {
			t.Fatalf("ldap provision: %v", err)
		}
		if created.Role != model.RoleSelfService || created.OrgRole != model.OrgRoleMember ||
			created.OrganizationId != defaultOrg.Id || created.GroupId != defaultGroup ||
			!created.EmailLinkEligible || created.EmailKey == nil {
			t.Fatalf("ldap provisioned user = %+v", created)
		}
		looked, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "  p3-ldap-own ", Enabled: true})
		if err != nil || looked.Id != created.Id {
			t.Fatalf("canonical ldap lookup err=%v user=%+v", err, looked)
		}
		if err := validateLdapLoginUser(db, looked); err != nil {
			t.Fatalf("enabled default-org ldap user rejected: %v", err)
		}

		other := p3SeedUser(t, env, "other-ldap", model.RoleSelfService, otherOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "other-ldap@example.com", true)
		staff := p3SeedUser(t, env, "global-ldap", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE, "global-ldap@example.com", true)
		localPw, err := CreateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserCreateInput{
			Username: "local-ldap", Email: "local-ldap@example.com", Password: "local-pass",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name string
			user *model.User
		}{
			{"other org", other},
			{"global staff", staff},
			{"local password", localPw},
		} {
			if _, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: tc.user.Username, Enabled: true}); !errors.Is(err, ErrLdapLocalAccountConflict) {
				t.Fatalf("%s ldap mapping error = %v", tc.name, err)
			}
		}
		disabled, err := CreateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserCreateInput{
			Username: "disabled-ldap", Email: "disabled-ldap@example.com", Status: intPtr(int(model.COMMON_STATUS_DISABLED)),
		})
		if err != nil {
			t.Fatal(err)
		}
		disabledMapped, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "DISABLED-LDAP", Enabled: true})
		if err != nil || disabledMapped.Id != disabled.Id {
			t.Fatalf("disabled ldap mapping err=%v user=%+v", err, disabledMapped)
		}
		if err := validateLdapLoginUser(db, disabledMapped); !errors.Is(err, ErrLdapUserDisabled) {
			t.Fatalf("disabled ldap login error = %v", err)
		}

		p3SeedUser(t, env, "foreign-ldap", model.RoleSelfService, otherOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE, "foreign-ldap@example.com", true)
		before := countAllOrgUsers(t, db)
		if _, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "FOREIGN-LDAP", Enabled: true}); !errors.Is(err, ErrLdapLocalAccountConflict) {
			t.Fatalf("other-org canonical ldap login error = %v", err)
		}
		if countAllOrgUsers(t, db) != before {
			t.Fatal("rejected ldap login created a user")
		}

		// A canonical collision group (both keys NULL) blocks new LDAP provisioning.
		if err := db.Create(&model.User{
			Username: "collide", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id,
			OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.User{
			Username: " collide ", Role: model.RoleSelfService, OrganizationId: defaultOrg.Id,
			OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := EnsureIdentityKeys(db); err != nil {
			t.Fatal(err)
		}
		before = countAllOrgUsers(t, db)
		if _, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{Username: "COLLIDE", Enabled: true}); !errors.Is(err, ErrLdapCreateUserFailed) {
			t.Fatalf("canonical collision ldap provisioning error = %v", err)
		}
		if countAllOrgUsers(t, db) != before {
			t.Fatal("canonical collision ldap provisioning created a user")
		}

		syncUser, err := CreateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserCreateInput{
			Username: "sync-ldap", Email: "before-sync@example.com", Nickname: "Before",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserCreateInput{
			Username: "sync-owner", Email: "taken-sync@example.com",
		}); err != nil {
			t.Fatal(err)
		}
		env.cfg.Ldap.User.Sync = true
		got, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "sync-ldap", Email: "taken-sync@example.com", FirstName: "After", LastName: "Change", Enabled: true,
		})
		if err != nil || got == nil || got.Id != syncUser.Id || got.Email != "before-sync@example.com" || got.Nickname != "Before" {
			t.Fatalf("ldap sync conflict err=%v user=%+v", err, got)
		}
		p3RequireIdentity(t, db, syncUser.Id, "before-sync@example.com", true)
		if err := validateLdapLoginUser(db, got); err != nil {
			t.Fatalf("ldap login failed after sync conflict: %v", err)
		}
		synced, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "sync-ldap", Email: "after-sync@example.com", FirstName: "After", LastName: "Change", Enabled: true,
		})
		if err != nil || synced.Email != "after-sync@example.com" || synced.Nickname != "After Change" {
			t.Fatalf("ldap sync err=%v user=%+v", err, synced)
		}
		p3RequireIdentity(t, db, syncUser.Id, "after-sync@example.com", true)
	})
}

func p3RunLoginDisableRace(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, actor *model.User, label string, maxConns int) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(maxConns)
	defer sqlDB.SetMaxOpenConns(4)
	org := env.createOrg("P3 Race "+label, 0)
	user, err := CreateOrgUserAudited(db, actor.Id, env.scope(org.Id), OrgUserCreateInput{
		Username: label + "-user", Password: "secret-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	loginErr := make(chan error, 1)
	disableErr := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		u := AllService.UserService.InfoByUsernamePassword(user.Username, "secret-pass")
		if u.Id == 0 {
			loginErr <- errors.New("login lookup failed")
			return
		}
		_, _, err := AllService.UserService.BeginLogin(u, &model.LoginLog{Client: model.LoginLogClientApp})
		loginErr <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		disabled := model.OrganizationStatusDisabled
		_, err := UpdateOrganizationAudited(db, actor, OrganizationUpdateInput{Id: org.Id, Status: &disabled})
		disableErr <- err
	}()
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s login/disable deadlock with MaxOpenConns=%d", label, maxConns)
	}
	if err := <-disableErr; err != nil {
		t.Fatalf("%s disable error: %v", label, err)
	}
	if err := <-loginErr; err != nil && !errors.Is(err, ErrOrganizationDisabled) {
		t.Fatalf("%s login error = %v", label, err)
	}
	var orgRow model.Organization
	if err := db.First(&orgRow, org.Id).Error; err != nil || orgRow.Status != model.OrganizationStatusDisabled {
		t.Fatalf("%s org status = %+v err=%v", label, orgRow, err)
	}
	if tokens := orgUsersCountRows(t, db, &model.UserToken{}, "user_id = ?", user.Id); tokens != 0 {
		t.Fatalf("%s retained %d session(s) after disable", label, tokens)
	}
}

func TestP3LoginOrganizationLockAndAttributionAcrossEngines(t *testing.T) {
	p3ForEachEngine(t, func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, engine string) {
		t.Setenv("SECRET_ENCRYPTION_KEY", "p3-login-test-key")
		defaultOrg := env.createOrg("P3 Login Default", 0)
		otherOrg := env.createOrg("P3 Login Other", 0)
		actor := env.createUser("p3-login-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		if err := db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}
		user, err := CreateOrgUserAudited(db, actor.Id, env.scope(defaultOrg.Id), OrgUserCreateInput{
			Username: "p3-login-user", Email: "p3-login@example.com", Password: "secret-pass",
		})
		if err != nil {
			t.Fatal(err)
		}

		login := AllService.UserService.InfoByUsernamePassword("P3-Login-User", "secret-pass")
		if login.Id != user.Id {
			t.Fatalf("canonical password login = %+v", login)
		}
		token, challenge, err := AllService.UserService.BeginLogin(login, &model.LoginLog{Client: model.LoginLogClientApp})
		if err != nil || token == nil || challenge != "" {
			t.Fatalf("password login err=%v token=%v challenge=%q", err, token, challenge)
		}
		p3RequireLoginLogOrg(t, db, token.Id, defaultOrg.Id)

		key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: user.Username})
		if err != nil {
			t.Fatal(err)
		}
		encrypted, err := utils.EncryptSecret(key.Secret())
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.User{}).Where("id = ?", user.Id).Update("mfa_secret", encrypted).Error; err != nil {
			t.Fatal(err)
		}
		mfaUser := AllService.UserService.InfoByUsernamePassword("p3-login-user", "secret-pass")
		mfaToken, mfaChallenge, err := AllService.UserService.BeginLogin(mfaUser, &model.LoginLog{Client: model.LoginLogClientApp})
		if err != nil || mfaToken != nil || mfaChallenge == "" {
			t.Fatalf("MFA first factor err=%v token=%v challenge=%q", err, mfaToken, mfaChallenge)
		}
		code, err := totp.GenerateCode(key.Secret(), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		_, finished, err := AllService.UserService.FinishLogin(mfaChallenge, code)
		if err != nil || finished == nil {
			t.Fatalf("MFA finish err=%v token=%v", err, finished)
		}
		p3RequireLoginLogOrg(t, db, finished.Id, defaultOrg.Id)

		err, oauthUser := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "p3-login-oauth", Username: "p3-login-oauth",
		}, "github")
		if err != nil || oauthUser == nil {
			t.Fatalf("oauth provision for login: %v", err)
		}
		oauthToken, oauthChallenge, err := AllService.UserService.BeginLoginWithInheritedAuth(oauthUser, &model.LoginLog{
			Client: model.LoginLogClientApp, Type: model.LoginLogTypeOauth,
		}, nil, 0)
		if err != nil || oauthToken == nil || oauthChallenge != "" {
			t.Fatalf("oauth login err=%v token=%v challenge=%q", err, oauthToken, oauthChallenge)
		}
		p3RequireLoginLogOrg(t, db, oauthToken.Id, defaultOrg.Id)

		ldapUser, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "p3-login-ldap", Email: "p3-login-ldap@example.com", Enabled: true,
		})
		if err != nil || validateLdapLoginUser(db, ldapUser) != nil {
			t.Fatalf("ldap login user err=%v user=%+v", err, ldapUser)
		}
		ldapToken, ldapChallenge, err := AllService.UserService.BeginLogin(ldapUser, &model.LoginLog{Client: model.LoginLogClientApp})
		if err != nil || ldapToken == nil || ldapChallenge != "" {
			t.Fatalf("ldap login err=%v token=%v challenge=%q", err, ldapToken, ldapChallenge)
		}
		p3RequireLoginLogOrg(t, db, ldapToken.Id, defaultOrg.Id)

		staff := &model.User{Username: "p3-login-staff", Password: "staff-pass", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE}
		if err := AllService.UserService.CreateAdmin(staff); err != nil {
			t.Fatal(err)
		}
		staffLogin := AllService.UserService.InfoByUsernamePassword("p3-login-staff", "staff-pass")
		staffToken, _, err := AllService.UserService.BeginLogin(staffLogin, &model.LoginLog{Client: model.LoginLogClientWebAdmin})
		if err != nil || staffToken == nil {
			t.Fatalf("global staff login err=%v token=%v", err, staffToken)
		}
		p3RequireLoginLogOrg(t, db, staffToken.Id, 0)

		disabledOrgUser, err := CreateOrgUserAudited(db, actor.Id, env.scope(otherOrg.Id), OrgUserCreateInput{
			Username: "p3-disabled-login", Password: "secret-pass",
		})
		if err != nil {
			t.Fatal(err)
		}
		disabled := model.OrganizationStatusDisabled
		if _, err := UpdateOrganizationAudited(db, actor, OrganizationUpdateInput{Id: otherOrg.Id, Status: &disabled}); err != nil {
			t.Fatal(err)
		}
		tokensBefore := orgUsersCountRows(t, db, &model.UserToken{}, "user_id = ?", disabledOrgUser.Id)
		logsBefore := orgUsersCountRows(t, db, &model.LoginLog{}, "user_id = ?", disabledOrgUser.Id)
		if _, _, err := AllService.UserService.BeginLogin(disabledOrgUser, &model.LoginLog{Client: model.LoginLogClientApp}); !errors.Is(err, ErrOrganizationDisabled) {
			t.Fatalf("disabled org login error = %v", err)
		}
		if orgUsersCountRows(t, db, &model.UserToken{}, "user_id = ?", disabledOrgUser.Id) != tokensBefore ||
			orgUsersCountRows(t, db, &model.LoginLog{}, "user_id = ?", disabledOrgUser.Id) != logsBefore {
			t.Fatal("disabled org login issued session or login log")
		}

		if engine != "sqlite" {
			lockedOrg := env.createOrg("P3 Locked Org", 0)
			if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(lockedOrg.Id), OrgUserCreateInput{Username: "p3-lock-user", Password: "secret-pass"}); err != nil {
				t.Fatal(err)
			}
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatal(tx.Error)
			}
			if _, err := LockOrganizationForUpdate(tx, lockedOrg.Id); err != nil {
				t.Fatal(err)
			}
			if err := tx.Model(&model.Organization{}).Where("id = ?", lockedOrg.Id).
				Update("status", model.OrganizationStatusDisabled).Error; err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				u := AllService.UserService.InfoByUsernamePassword("p3-lock-user", "secret-pass")
				_, _, err := AllService.UserService.BeginLogin(u, &model.LoginLog{Client: model.LoginLogClientApp})
				done <- err
			}()
			time.Sleep(150 * time.Millisecond)
			select {
			case err := <-done:
				t.Fatalf("login bypassed org SHARE while org UPDATE held: %v", err)
			default:
			}
			if err := tx.Commit().Error; err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, ErrOrganizationDisabled) {
					t.Fatalf("login after locked disable error = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("login did not resume after org lock release")
			}
		}

		p3RunLoginDisableRace(t, env, db, actor, "p3-multi", 4)
		p3RunLoginDisableRace(t, env, db, actor, "p3-single", 1)
	})
}

func TestP3IdentityAdminAndLegacyRestrictionsAcrossEngines(t *testing.T) {
	p3ForEachEngine(t, func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, _ string) {
		orgA := env.createOrg("P3 Admin Org A", 0)
		orgB := env.createOrg("P3 Admin Org B", 0)
		actor := env.createUser("p3-id-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)

		for _, tc := range []struct {
			name string
			user *model.User
			run  func(*model.User) error
		}{
			{"legacy omitted role", &model.User{Username: "p3-legacy-self", Email: "legacy@example.com", Status: model.COMMON_STATUS_ENABLE}, AllService.UserService.CreateAdmin},
			{"legacy self-service", &model.User{Username: "p3-legacy-self2", Role: model.RoleSelfService, Status: model.COMMON_STATUS_ENABLE}, AllService.UserService.CreateAdmin},
			{"public register service", &model.User{Username: "p3-legacy-self3", Status: model.COMMON_STATUS_ENABLE}, AllService.UserService.Create},
		} {
			err := tc.run(tc.user)
			if !errors.Is(err, ErrLegacySelfServiceCreate) || !strings.Contains(err.Error(), "/api/admin/org/users/create") {
				t.Fatalf("%s error = %v", tc.name, err)
			}
			if env.userCount(tc.user.Username) != 0 {
				t.Fatalf("%s stored a user", tc.name)
			}
		}
		if err := AllService.UserService.CreateAdmin(&model.User{
			Username: "p3-legacy-org", Role: model.RoleOperator, OrganizationId: orgA.Id, Status: model.COMMON_STATUS_ENABLE,
		}); !errors.Is(err, ErrLegacyOrganizationCreate) {
			t.Fatalf("legacy org assignment error = %v", err)
		}
		staff := &model.User{Username: "p3-legacy-staff", Email: "Staff@Example.com", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE}
		if err := AllService.UserService.CreateAdmin(staff); err != nil {
			t.Fatalf("legacy global staff create: %v", err)
		}
		p3RequireIdentity(t, db, staff.Id, "Staff@Example.com", true)
		if err := AllService.UserService.CreateAdmin(&model.User{
			Username: "p3-legacy-staff2", Email: "staff@example.com", Role: model.RoleOperator, Status: model.COMMON_STATUS_ENABLE,
		}); !errors.Is(err, ErrOrgUserEmailExists) {
			t.Fatalf("legacy admin duplicate email error = %v", err)
		}

		user1, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{Username: "p3-email-one", Email: "shared@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		p3RequireIdentity(t, db, user1.Id, "shared@example.com", true)
		if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{Username: "p3-email-dup", Email: "SHARED@example.com"}); !errors.Is(err, ErrOrgUserEmailExists) {
			t.Fatalf("org create duplicate email error = %v", err)
		}
		if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgB.Id), OrgUserCreateInput{Username: "p3-email-orgb", Email: "shared@example.com"}); err != nil {
			t.Fatalf("other-org same email create: %v", err)
		}
		if _, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgB.Id), OrgUserCreateInput{Username: "p3-email-orgb2", Email: "other-only@example.com"}); err != nil {
			t.Fatal(err)
		}
		user2, err := CreateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{Username: "p3-email-two", Email: "two@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := UpdateOrgUserAudited(db, actor.Id, env.scope(orgA.Id), OrgUserUpdateInput{Id: user2.Id, Email: strPtr("shared@example.com")}); !errors.Is(err, ErrOrgUserEmailExists) {
			t.Fatalf("org update duplicate email error = %v", err)
		}
		p3RequireIdentity(t, db, user2.Id, "two@example.com", true)
		if err := AllService.UserService.UpdateAdmin(&model.User{
			IdModel: user2.IdModel, Username: user2.Username, GroupId: user2.GroupId,
			Status: model.COMMON_STATUS_ENABLE, Role: model.RoleSelfService,
		}, strPtr("shared@example.com"), nil, nil); !errors.Is(err, ErrOrgUserEmailExists) {
			t.Fatalf("legacy admin update duplicate email error = %v", err)
		}
		p3RequireIdentity(t, db, user2.Id, "two@example.com", true)

		if err := AllService.UserService.UpdateProfile(user2.Id, "Self", "shared@example.com"); !errors.Is(err, ErrEmailAlreadyInUse) {
			t.Fatalf("updateCurrent same-org conflict error = %v", err)
		}
		p3RequireIdentity(t, db, user2.Id, "two@example.com", true)
		if err := AllService.UserService.UpdateProfile(user2.Id, "Self", "other-only@example.com"); err != nil {
			t.Fatalf("updateCurrent other-org email: %v", err)
		}
		updated := p3RequireIdentity(t, db, user2.Id, "other-only@example.com", false)
		if updated.Nickname != "Self" {
			t.Fatalf("updateCurrent nickname = %q", updated.Nickname)
		}

		// Flag-on legacy demotion of an organization-0 global staff account to
		// self-service is refused without a row change; flag-off preserves the
		// legacy demotion contract.
		if err := AllService.UserService.UpdateAdmin(&model.User{
			IdModel: staff.IdModel, Role: model.RoleSelfService,
		}, nil, nil, nil); !errors.Is(err, ErrGlobalStaffOrganizationRequired) {
			t.Fatalf("flag-on global staff self-service demotion error = %v", err)
		}
		if stored := p3LoadUser(t, db, staff.Id); stored.Role != model.RoleOperator || stored.OrganizationId != 0 {
			t.Fatalf("refused demotion changed staff = %+v", stored)
		}
		env.cfg.App.OrganizationsEnabled = false
		if err := AllService.UserService.UpdateAdmin(&model.User{
			IdModel: staff.IdModel, Role: model.RoleSelfService,
		}, nil, nil, nil); err != nil {
			t.Fatalf("flag-off global staff self-service demotion: %v", err)
		}
		if stored := p3LoadUser(t, db, staff.Id); stored.Role != model.RoleSelfService || stored.OrganizationId != 0 {
			t.Fatalf("flag-off demoted staff = %+v", stored)
		}
	})
}
