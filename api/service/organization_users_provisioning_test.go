package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func newOrgUsersProvisioningEnv(t *testing.T, enabled bool) (*orgUsersServiceEnv, *model.Organization) {
	t.Helper()
	env := newOrgUsersFileEnv(t)
	env.cfg.App.OrganizationsEnabled = enabled
	defaultOrg := env.createOrg("Default Org", 0)
	env.createOrg("Second Org", 0)
	return env, defaultOrg
}

func newOrgUsersProvisioningNonOneEnv(t *testing.T, enabled bool) (*orgUsersServiceEnv, *model.Organization) {
	t.Helper()
	env := newOrgUsersFileEnv(t)
	env.cfg.App.OrganizationsEnabled = enabled
	if err := env.db.Create(&model.Group{Name: "Filler", Type: model.GroupTypeShare}).Error; err != nil {
		t.Fatal(err)
	}
	defaultOrg := env.createOrg("Default Org", 0)
	env.createOrg("Second Org", 0)
	return env, defaultOrg
}

func TestOrgUserProvisioningHelperAndProvisioningPaths(t *testing.T) {
	t.Run("helper default organization seat quota expiry and rollback", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		defaultGroup, err := DefaultGroupIdFor(env.db, defaultOrg.Id)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).Update("seat_limit", 1).Error; err != nil {
			t.Fatal(err)
		}
		var callbackSeen bool
		created, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{
			Username: "provisioned", Email: "p@example.com", Nickname: "Provisioned", Remark: "note",
			AfterCreate: func(tx *gorm.DB, user *model.User) error {
				callbackSeen = true
				var count int64
				if err := tx.Model(&model.User{}).Where("id = ?", user.Id).Count(&count).Error; err != nil {
					return err
				}
				if count != 1 {
					return errors.New("created user not visible in provisioning transaction")
				}
				return nil
			},
		})
		if err != nil {
			t.Fatalf("provision default user: %v", err)
		}
		if !callbackSeen || created.OrganizationId != defaultOrg.Id || created.OrgRole != model.OrgRoleMember ||
			created.Role != model.RoleSelfService || created.GroupId != defaultGroup ||
			created.Status != model.COMMON_STATUS_ENABLE || created.Password != "" {
			t.Fatalf("provisioned user = %+v callback=%v", created, callbackSeen)
		}
		if _, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{Username: "over-seat"}); !errors.Is(err, ErrOrgSeatLimitExceeded) {
			t.Fatalf("provision over seat limit error = %v", err)
		}
		if env.userCount("over-seat") != 0 {
			t.Fatal("over-seat provisioning stored a user")
		}
		disabled, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{
			Username: "provisioned-disabled", Status: model.COMMON_STATUS_DISABLED,
		})
		if err != nil || disabled.Status != model.COMMON_STATUS_DISABLED {
			t.Fatalf("disabled provisioning = %+v err=%v", disabled, err)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).Update("seat_limit", 0).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{Username: "provisioned"}); !errors.Is(err, ErrOrgUserUsernameExists) {
			t.Fatalf("duplicate provisioning error = %v", err)
		}
		before := countAllOrgUsers(t, env.db)
		env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(before)}
		if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		if _, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{Username: "over-quota"}); !errors.Is(err, ErrOrgUsersQuotaExceeded) {
			t.Fatalf("provision over quota error = %v", err)
		}
		if env.userCount("over-quota") != 0 {
			t.Fatal("over-quota provisioning stored a user")
		}
		env.cfg.License.FreeQuotas = nil
		if err := env.svc.SetProfile(model.LicenseProfileOff, true); err != nil {
			t.Fatal(err)
		}
		rollbackName := "callback-rollback"
		if _, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{
			Username: rollbackName,
			AfterCreate: func(*gorm.DB, *model.User) error {
				return errors.New("dependent failed")
			},
		}); err == nil {
			t.Fatal("provisioning succeeded despite after-create failure")
		}
		if env.userCount(rollbackName) != 0 {
			t.Fatal("after-create failure did not roll back user")
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).
			Update("status", model.OrganizationStatusDisabled).Error; err != nil {
			t.Fatal(err)
		}
		if _, err := ProvisionDefaultOrgUser(env.db, DefaultOrgUserProvisionInput{Username: "disabled-org"}); !errors.Is(err, ErrOrganizationDisabled) {
			t.Fatalf("disabled default org provisioning error = %v", err)
		}
	})

	t.Run("LDAP flag on default org admin group ignored and existing sync preserves role", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		defaultGroup, err := DefaultGroupIdFor(env.db, defaultOrg.Id)
		if err != nil {
			t.Fatal(err)
		}
		env.cfg.Ldap.User.AdminGroup = "cn=admins,dc=example"
		env.cfg.Ldap.User.Sync = true
		created, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "ldap-admin-new", Email: "ldap-new@example.com",
			FirstName: "Ldap", LastName: "New", Enabled: true,
			MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil {
			t.Fatalf("LDAP new user provisioning: %v", err)
		}
		if created.OrganizationId != defaultOrg.Id || created.OrgRole != model.OrgRoleMember ||
			created.Role != model.RoleSelfService || created.GroupId != defaultGroup ||
			created.Status != model.COMMON_STATUS_ENABLE || created.Password != "" {
			t.Fatalf("LDAP created user = %+v", created)
		}
		existing := env.createUser("ldap-existing", model.RoleSelfService, defaultOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		env.addToken(existing, "existing-ldap-token")
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).
			Update("seat_limit", countOrgSeatsMust(t, env.db, defaultOrg.Id)).Error; err != nil {
			t.Fatal(err)
		}
		updated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "ldap-existing", Email: "changed@example.com", Enabled: true,
			MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil {
			t.Fatalf("LDAP existing sync at seat limit: %v", err)
		}
		if updated.Role != model.RoleSelfService || updated.OrgRole != model.OrgRoleAdmin ||
			updated.OrganizationId != defaultOrg.Id || updated.Email != "changed@example.com" ||
			updated.Status != model.COMMON_STATUS_ENABLE {
			t.Fatalf("LDAP existing sync changed role/org or failed update: %+v", updated)
		}
		env.cfg.Ldap.User.AdminGroup = "cn=admins,dc=example"
		if _, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "ldap-over-seat", Enabled: true, MemberOf: []string{"cn=admins,dc=example"},
		}); !IsEntitlementError(err) || !errors.Is(err, ErrOrgSeatLimitExceeded) {
			t.Fatalf("LDAP over-seat error = %v", err)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).Update("seat_limit", 0).Error; err != nil {
			t.Fatal(err)
		}
		before := countAllOrgUsers(t, env.db)
		env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(before)}
		if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		if _, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "ldap-over-quota", Enabled: true,
		}); !IsEntitlementError(err) || !errors.Is(err, ErrOrgUsersQuotaExceeded) {
			t.Fatalf("LDAP over-quota error = %v", err)
		}
		env.cfg.License.FreeQuotas = nil
		env.now = time.Now().UTC()
		env.configureLicense(model.LicenseFeatureIDs(), nil, env.now.Add(-time.Hour), env.now.Add(-time.Minute))
		env.now = env.now.Add(30 * 24 * time.Hour)
		if _, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "ldap-expired", Enabled: true,
		}); !errors.Is(err, ErrOrgLicenseExpired) {
			t.Fatalf("LDAP expired license error = %v", err)
		}
		if env.userCount("ldap-over-seat") != 0 || env.userCount("ldap-over-quota") != 0 || env.userCount("ldap-expired") != 0 {
			t.Fatal("rejected LDAP provisioning created users")
		}
	})

	t.Run("LDAP flag on existing sync preserves local block at seat limit", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		env.cfg.Ldap.User.Sync = true
		actor := env.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		env.createUser("seat-one", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		env.createUser("seat-two", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		blocked := env.createUser("ldap-blocked", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		env.addToken(blocked, "blocked-token")
		if _, err := UpdateOrgUserStatusAudited(env.db, actor.Id, env.scope(defaultOrg.Id), OrgUserStatusInput{
			Id: blocked.Id, Status: model.COMMON_STATUS_DISABLED,
		}); err != nil {
			t.Fatalf("disable blocked LDAP member: %v", err)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).
			Update("seat_limit", 2).Error; err != nil {
			t.Fatal(err)
		}
		usersBefore := countAllOrgUsers(t, env.db)
		tokensBefore := orgUsersCountRows(t, env.db, &model.UserToken{}, "")
		auditsBefore := len(env.auditRows(0, ""))

		updated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: blocked.Username, Email: "ldap-blocked@example.com",
			FirstName: "Directory", LastName: "Blocked", Enabled: true,
		})
		if err != nil || updated == nil {
			t.Fatalf("LDAP sync of blocked member err=%v user=%+v", err, updated)
		}
		if updated.Status != model.COMMON_STATUS_DISABLED ||
			updated.Role != model.RoleSelfService || updated.OrgRole != model.OrgRoleMember ||
			updated.OrganizationId != defaultOrg.Id || updated.Email != "ldap-blocked@example.com" ||
			updated.Nickname != "Directory Blocked" {
			t.Fatalf("LDAP sync lifted block or changed membership: %+v", updated)
		}
		var stored model.User
		if err := env.db.First(&stored, blocked.Id).Error; err != nil ||
			stored.Status != model.COMMON_STATUS_DISABLED ||
			stored.Role != model.RoleSelfService || stored.OrgRole != model.OrgRoleMember ||
			stored.OrganizationId != defaultOrg.Id || stored.Email != "ldap-blocked@example.com" ||
			stored.Nickname != "Directory Blocked" {
			t.Fatalf("stored after LDAP sync = %+v err=%v", stored, err)
		}
		if seats := countOrgSeatsMust(t, env.db, defaultOrg.Id); seats != 2 {
			t.Fatalf("LDAP sync seats = %d, want 2", seats)
		}
		if countAllOrgUsers(t, env.db) != usersBefore ||
			orgUsersCountRows(t, env.db, &model.UserToken{}, "") != tokensBefore ||
			len(env.auditRows(0, "")) != auditsBefore {
			t.Fatal("LDAP sync of blocked member changed users, tokens or audit")
		}

		// Directory disable must not locally disable an enabled account either.
		enabled := env.createUser("ldap-enabled-profile", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		env.addToken(enabled, "enabled-token")
		updated, err = (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: enabled.Username, Email: "ldap-enabled@example.com", Enabled: false,
		})
		if err != nil || updated == nil || updated.Status != model.COMMON_STATUS_ENABLE ||
			updated.Email != "ldap-enabled@example.com" {
			t.Fatalf("LDAP sync disabled local account: %+v err=%v", updated, err)
		}
		if orgUsersCountRows(t, env.db, &model.UserToken{}, "user_id = ?", enabled.Id) != 1 {
			t.Fatal("LDAP sync revoked enabled account token")
		}
	})

	t.Run("LDAP flag off preserves legacy provisioning and sync", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, false)
		env.cfg.Ldap.User.AdminGroup = "cn=admins,dc=example"
		created, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "legacy-ldap-admin", Enabled: true, MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil {
			t.Fatalf("legacy LDAP provisioning: %v", err)
		}
		if created.Role != model.RoleAdmin || created.OrganizationId != 0 || created.OrgRole != "" || created.GroupId != 1 {
			t.Fatalf("legacy LDAP user = %+v", created)
		}
		existing := env.createUser("legacy-existing", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		env.cfg.Ldap.User.Sync = true
		updated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: existing.Username, Enabled: true, MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil || updated.Role != model.RoleAdmin || updated.OrganizationId != 0 {
			t.Fatalf("legacy LDAP sync = %+v err=%v", updated, err)
		}
		legacyDisabled := env.createUser("legacy-ldap-disabled", model.RoleSelfService, 0, "", model.COMMON_STATUS_DISABLED)
		enabledAgain, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: legacyDisabled.Username, Enabled: true,
		})
		if err != nil || enabledAgain.Status != model.COMMON_STATUS_ENABLE {
			t.Fatalf("legacy LDAP sync status = %+v err=%v, want enabled", enabledAgain, err)
		}
	})

	t.Run("OAuth flag on default org user third and rejections", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		defaultGroup, err := DefaultGroupIdFor(env.db, defaultOrg.Id)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-1", Username: "oauth-one", Email: "", Name: "OAuth One", Picture: "pic",
		}, "github")
		if err != nil || created == nil || created.Id == 0 {
			t.Fatalf("OAuth flag-on provisioning err=%v user=%+v", err, created)
		}
		if created.OrganizationId != defaultOrg.Id || created.OrgRole != model.OrgRoleMember ||
			created.Role != model.RoleSelfService || created.GroupId != defaultGroup ||
			created.Nickname != "OAuth One" || created.Avatar != "pic" || created.Password != "" {
			t.Fatalf("OAuth created user = %+v", created)
		}
		var third model.UserThird
		if err := env.db.Where("op = ? AND open_id = ?", "github", "open-1").First(&third).Error; err != nil ||
			third.UserId != created.Id {
			t.Fatalf("OAuth UserThird = %+v err=%v", third, err)
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).
			Update("seat_limit", countOrgSeatsMust(t, env.db, defaultOrg.Id)).Error; err != nil {
			t.Fatal(err)
		}
		err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-2", Username: "oauth-two", Name: "OAuth Two",
		}, "github")
		if !IsEntitlementError(err) || !errors.Is(err, ErrOrgSeatLimitExceeded) || user != nil {
			t.Fatalf("OAuth over-seat err=%v user=%+v", err, user)
		}
		if env.userCount("oauth-two") != 0 {
			t.Fatal("OAuth over-seat stored a user")
		}
		if orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", "open-2") != 0 {
			t.Fatal("OAuth over-seat stored a UserThird")
		}
		if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).Update("seat_limit", 0).Error; err != nil {
			t.Fatal(err)
		}
		before := countAllOrgUsers(t, env.db)
		env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(before)}
		if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
			t.Fatal(err)
		}
		err, _ = AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-3", Username: "oauth-three", Name: "OAuth Three",
		}, "github")
		if !IsEntitlementError(err) || !errors.Is(err, ErrOrgUsersQuotaExceeded) {
			t.Fatalf("OAuth over-quota err=%v", err)
		}
		if env.userCount("oauth-three") != 0 {
			t.Fatal("OAuth over-quota stored a user")
		}
		env.cfg.License.FreeQuotas = nil
		env.now = time.Now().UTC()
		env.configureLicense(model.LicenseFeatureIDs(), nil, env.now.Add(-time.Hour), env.now.Add(-time.Minute))
		env.now = env.now.Add(30 * 24 * time.Hour)
		err, _ = AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-4", Username: "oauth-four",
		}, "github")
		if !errors.Is(err, ErrOrgLicenseExpired) {
			t.Fatalf("OAuth expired license err=%v", err)
		}
		if env.userCount("oauth-four") != 0 {
			t.Fatal("OAuth expired license stored a user")
		}
	})

	t.Run("OAuth flag on email link validation", func(t *testing.T) {
		createProvider := func(t *testing.T, env *orgUsersServiceEnv) {
			t.Helper()
			if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
				t.Fatal(err)
			}
		}
		t.Run("same default org valid member links", func(t *testing.T) {
			env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
			createProvider(t, env)
			existing := env.createUser("existing-email-user", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			if err := env.db.Model(existing).Update("email", "existing@example.com").Error; err != nil {
				t.Fatal(err)
			}
			before := countAllOrgUsers(t, env.db)
			err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{
				OpenId: "open-existing-email", Username: "oauth-existing", Email: " Existing@Example.com ",
				VerifiedEmail: true,
			}, "github")
			if err != nil || user == nil || user.Id != existing.Id {
				t.Fatalf("OAuth same-default-org email link err=%v user=%+v", err, user)
			}
			if countAllOrgUsers(t, env.db) != before || env.userCount("oauth-existing") != 0 {
				t.Fatal("OAuth same-default-org email link created a new user")
			}
			var linked model.UserThird
			if err := env.db.Where("op = ? AND open_id = ?", "github", "open-existing-email").First(&linked).Error; err != nil ||
				linked.UserId != existing.Id {
				t.Fatalf("OAuth same-default-org link third=%+v err=%v", linked, err)
			}
		})
		t.Run("cross org global invalid and ambiguous candidates reject without writes", func(t *testing.T) {
			env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
			secondOrg := &model.Organization{}
			if err := env.db.Where("name = ?", "Second Org").First(secondOrg).Error; err != nil {
				t.Fatal(err)
			}
			createProvider(t, env)
			targets := []*model.User{
				env.createUser("other-org-email", model.RoleSelfService, secondOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE),
				env.createUser("global-staff-email", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE),
				env.createUser("unscoped-email", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE),
				env.createUser("invalid-member-email", model.RoleSelfService, defaultOrg.Id, "", model.COMMON_STATUS_ENABLE),
			}
			emails := []string{"other@example.com", "staff@example.com", "unscoped@example.com", "invalid@example.com"}
			for i, target := range targets {
				if err := env.db.Model(target).Updates(map[string]any{"email": emails[i], "nickname": "keep"}).Error; err != nil {
					t.Fatal(err)
				}
				target.Email, target.Nickname = emails[i], "keep"
			}
			dupA := env.createUser("ambiguous-a", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			dupB := env.createUser("ambiguous-b", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			for _, dup := range []*model.User{dupA, dupB} {
				if err := env.db.Model(dup).Update("email", "ambiguous@example.com").Error; err != nil {
					t.Fatal(err)
				}
			}
			allEmails := append(emails, "ambiguous@example.com")
			beforeUsers := countAllOrgUsers(t, env.db)
			beforeThirds := orgUsersCountRows(t, env.db, &model.UserThird{}, "")
			for i, email := range allEmails {
				openID := fmt.Sprintf("open-reject-%d", i)
				err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{
					OpenId: openID, Username: fmt.Sprintf("oauth-reject-%d", i), Email: strings.ToUpper(email),
					VerifiedEmail: true,
				}, "github")
				if !errors.Is(err, ErrOauthEmailLinkRejected) || user != nil {
					t.Fatalf("OAuth email rejection %q err=%v user=%+v", email, err, user)
				}
				for _, secret := range []string{email, "other-org-email", "global-staff-email", "invalid-member-email"} {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("OAuth rejection leaked %q: %v", secret, err)
					}
				}
				if orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", openID) != 0 {
					t.Fatalf("rejected OAuth link %q wrote UserThird", email)
				}
			}
			if countAllOrgUsers(t, env.db) != beforeUsers || orgUsersCountRows(t, env.db, &model.UserThird{}, "") != beforeThirds {
				t.Fatal("rejected OAuth email links changed users or UserThird rows")
			}
			for _, target := range targets {
				var stored model.User
				if err := env.db.First(&stored, target.Id).Error; err != nil ||
					stored.Email != target.Email || stored.Nickname != target.Nickname ||
					stored.Role != target.Role || stored.Status != target.Status ||
					stored.OrganizationId != target.OrganizationId || stored.OrgRole != target.OrgRole {
					t.Fatalf("rejected OAuth candidate changed target=%+v stored=%+v err=%v", target, stored, err)
				}
			}
		})
		t.Run("disabled or missing default organization rejects", func(t *testing.T) {
			env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
			createProvider(t, env)
			member := env.createUser("disabled-org-email", model.RoleSelfService, defaultOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			if err := env.db.Model(member).Update("email", "disabled-org@example.com").Error; err != nil {
				t.Fatal(err)
			}
			if err := env.db.Model(&model.Organization{}).Where("id = ?", defaultOrg.Id).
				Update("status", model.OrganizationStatusDisabled).Error; err != nil {
				t.Fatal(err)
			}
			beforeUsers := countAllOrgUsers(t, env.db)
			err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{
				OpenId: "open-disabled-org", Username: "oauth-disabled-org", Email: "disabled-org@example.com",
				VerifiedEmail: true,
			}, "github")
			if !errors.Is(err, ErrOauthEmailLinkRejected) || user != nil ||
				countAllOrgUsers(t, env.db) != beforeUsers ||
				orgUsersCountRows(t, env.db, &model.UserThird{}, "open_id = ?", "open-disabled-org") != 0 {
				t.Fatalf("disabled default org rejection err=%v user=%+v", err, user)
			}

			missing := newOrgUsersFileEnv(t)
			missing.cfg.App.OrganizationsEnabled = true
			createProvider(t, missing)
			if err := missing.db.Create(&model.Group{Name: "Foreign", OrganizationId: 99, Type: model.GroupTypeDefault}).Error; err != nil {
				t.Fatal(err)
			}
			if got := AllService.GroupService.DefaultGroupId(); got != 0 {
				t.Fatalf("legacy DefaultGroupId with missing default org = %d, want 0", got)
			}
			candidate := missing.createUser("missing-org-email", model.RoleSelfService, 99, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			if err := missing.db.Model(candidate).Update("email", "missing-org@example.com").Error; err != nil {
				t.Fatal(err)
			}
			beforeMissing := countAllOrgUsers(t, missing.db)
			err, user = AllService.UserService.RegisterByOauth(&model.OauthUser{
				OpenId: "open-missing-org", Username: "oauth-missing-org", Email: "missing-org@example.com",
				VerifiedEmail: true,
			}, "github")
			if !errors.Is(err, ErrOauthEmailLinkRejected) || user != nil ||
				countAllOrgUsers(t, missing.db) != beforeMissing ||
				orgUsersCountRows(t, missing.db, &model.UserThird{}, "") != 0 {
				t.Fatalf("missing default org rejection err=%v user=%+v", err, user)
			}
		})
		t.Run("LDAP directory email match validates org before sync", func(t *testing.T) {
			env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
			secondOrg := &model.Organization{}
			if err := env.db.Where("name = ?", "Second Org").First(secondOrg).Error; err != nil {
				t.Fatal(err)
			}
			env.cfg.Ldap.User.Sync = true
			foreign := env.createUser("ldap-foreign", model.RoleSelfService, secondOrg.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			if err := env.db.Model(foreign).Updates(map[string]any{"email": "before@example.com", "nickname": "Before"}).Error; err != nil {
				t.Fatal(err)
			}
			foreign.Email, foreign.Nickname = "before@example.com", "Before"
			global := env.createUser("ldap-global", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			if err := env.db.Model(global).Updates(map[string]any{"email": "global-before@example.com", "nickname": "GlobalBefore"}).Error; err != nil {
				t.Fatal(err)
			}
			global.Email, global.Nickname = "global-before@example.com", "GlobalBefore"
			for _, tc := range []struct {
				username string
				target   *model.User
			}{
				{"ldap-foreign", foreign},
				{"ldap-global", global},
			} {
				_, err := (&UserService{}).resolveOauthEmailTarget(env.db, &LdapUser{
					Username: tc.username, Email: "dir@example.com", FirstName: "Dir", LastName: "Changed", Enabled: true,
				}, "lookup@example.com")
				if !errors.Is(err, ErrOauthEmailLinkRejected) {
					t.Fatalf("LDAP candidate %s rejection err=%v", tc.username, err)
				}
				var stored model.User
				if err := env.db.First(&stored, tc.target.Id).Error; err != nil ||
					stored.Email != tc.target.Email || stored.Nickname != tc.target.Nickname ||
					stored.Role != tc.target.Role || stored.OrganizationId != tc.target.OrganizationId ||
					stored.OrgRole != tc.target.OrgRole || stored.Status != tc.target.Status {
					t.Fatalf("LDAP rejected candidate %s changed stored=%+v err=%v", tc.username, stored, err)
				}
			}
			valid := env.createUser("ldap-valid", model.RoleSelfService, defaultOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_DISABLED)
			if err := env.db.Model(valid).Updates(map[string]any{"email": "valid-before@example.com", "nickname": "Before"}).Error; err != nil {
				t.Fatal(err)
			}
			synced, err := (&UserService{}).resolveOauthEmailTarget(env.db, &LdapUser{
				Username: valid.Username, Email: "valid-after@example.com", FirstName: "Dir", LastName: "Valid", Enabled: true,
			}, "lookup@example.com")
			if err != nil || synced == nil || synced.Id != valid.Id || synced.Email != "valid-after@example.com" ||
				synced.Nickname != "Dir Valid" || synced.Status != model.COMMON_STATUS_DISABLED ||
				synced.Role != model.RoleSelfService || synced.OrganizationId != defaultOrg.Id || synced.OrgRole != model.OrgRoleAdmin {
				t.Fatalf("LDAP valid candidate sync=%+v err=%v", synced, err)
			}
		})
	})

	t.Run("OAuth flag on UserThird failure rolls back user", func(t *testing.T) {
		env, _ := newOrgUsersProvisioningEnv(t, true)
		if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}
		const callbackName = "test:oauth_third_failure"
		if err := env.db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table == "user_thirds" {
				tx.AddError(errors.New("third create failed"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Create().Remove(callbackName) })
		before := countAllOrgUsers(t, env.db)
		err, user := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-rollback", Username: "oauth-rollback",
		}, "github")
		if err == nil || user != nil {
			t.Fatalf("OAuth third failure err=%v user=%+v", err, user)
		}
		if countAllOrgUsers(t, env.db) != before || env.userCount("oauth-rollback") != 0 {
			t.Fatal("OAuth third failure did not roll back user")
		}
	})

	t.Run("OAuth flag off preserves legacy provisioning", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, false)
		if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}
		err, created := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-legacy", Username: "oauth-legacy",
		}, "github")
		if err != nil || created == nil || created.Id == 0 {
			t.Fatalf("legacy OAuth provisioning err=%v user=%+v", err, created)
		}
		if created.OrganizationId != 0 || created.OrgRole != "" ||
			created.GroupId != AllService.GroupService.DefaultGroupId() {
			t.Fatalf("legacy OAuth user = %+v defaultGroup=%d", created, AllService.GroupService.DefaultGroupId())
		}
		if created.OrganizationId == defaultOrg.Id {
			t.Fatal("legacy OAuth user attributed to default organization")
		}
		var third model.UserThird
		if err := env.db.Where("op = ? AND open_id = ?", "github", "open-legacy").First(&third).Error; err != nil ||
			third.UserId != created.Id {
			t.Fatalf("legacy OAuth third=%+v err=%v", third, err)
		}
	})
	t.Run("flag on provisioning uses DefaultGroupIdFor non-one group", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningNonOneEnv(t, true)
		defaultGroup, err := DefaultGroupIdFor(env.db, defaultOrg.Id)
		if err != nil || defaultGroup == 1 {
			t.Fatalf("DefaultGroupIdFor non-one fixture = %d err=%v", defaultGroup, err)
		}
		if got := AllService.GroupService.DefaultGroupId(); got != defaultGroup {
			t.Fatalf("legacy DefaultGroupId flag on = %d, want default org group %d", got, defaultGroup)
		}
		env.cfg.Ldap.User.AdminGroup = "cn=admins,dc=example"
		ldapCreated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "ldap-non-one", Email: "ldap@example.com", FirstName: "Ldap", LastName: "Admin",
			Enabled: true, MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil || ldapCreated.OrganizationId != defaultOrg.Id || ldapCreated.OrgRole != model.OrgRoleMember ||
			ldapCreated.Role != model.RoleSelfService || ldapCreated.GroupId != defaultGroup {
			t.Fatalf("LDAP flag on non-one group user = %+v err=%v", ldapCreated, err)
		}
		ldapDisabled, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "ldap-disabled-admin", Email: "ldap-disabled@example.com", Enabled: false,
			MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil || ldapDisabled.Status != model.COMMON_STATUS_DISABLED ||
			ldapDisabled.Role != model.RoleSelfService || ldapDisabled.OrgRole != model.OrgRoleMember ||
			ldapDisabled.OrganizationId != defaultOrg.Id || ldapDisabled.GroupId != defaultGroup {
			t.Fatalf("LDAP flag on disabled attribute user = %+v err=%v", ldapDisabled, err)
		}
		if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}
		oauthErr, oauthCreated := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-non-one", Username: "oauth-non-one", Name: "OAuth NonOne", Picture: "pic",
		}, "github")
		if oauthErr != nil || oauthCreated.OrganizationId != defaultOrg.Id ||
			oauthCreated.OrgRole != model.OrgRoleMember || oauthCreated.Role != model.RoleSelfService ||
			oauthCreated.GroupId != defaultGroup || oauthCreated.Avatar != "pic" {
			t.Fatalf("OAuth flag on non-one group user = %+v err=%v", oauthCreated, oauthErr)
		}
		registered, err := AllService.UserService.RegisterChecked(" Register-Non-One ", "reg@example.com", "register-pass", model.COMMON_STATUS_ENABLE)
		if err != nil || registered.Username != "register-non-one" || registered.OrganizationId != defaultOrg.Id ||
			registered.OrgRole != model.OrgRoleMember || registered.Role != model.RoleSelfService ||
			registered.GroupId != defaultGroup || registered.Email != "reg@example.com" ||
			registered.Status != model.COMMON_STATUS_ENABLE {
			t.Fatalf("RegisterChecked flag on non-one group user = %+v err=%v", registered, err)
		}
		if ok, _, err := utils.VerifyPassword(registered.Password, "register-pass"); err != nil || !ok {
			t.Fatalf("RegisterChecked stored password invalid: ok=%v err=%v", ok, err)
		}
		beforeRegister := countAllOrgUsers(t, env.db)
		if _, err := AllService.UserService.RegisterChecked("register-non-one", "dup@example.com", "register-pass", model.COMMON_STATUS_ENABLE); err == nil ||
			countAllOrgUsers(t, env.db) != beforeRegister {
			t.Fatalf("RegisterChecked duplicate error=%v", err)
		}
		disabledRegister, err := AllService.UserService.RegisterChecked(
			"register-disabled", "disabled-register@example.com", "", model.COMMON_STATUS_DISABLED)
		if err != nil || disabledRegister.Status != model.COMMON_STATUS_DISABLED || disabledRegister.Password != "" ||
			disabledRegister.GroupId != defaultGroup || disabledRegister.OrganizationId != defaultOrg.Id ||
			disabledRegister.OrgRole != model.OrgRoleMember || disabledRegister.Role != model.RoleSelfService {
			t.Fatalf("RegisterChecked disabled empty-password user = %+v err=%v", disabledRegister, err)
		}
	})

	t.Run("LDAP flag on profile sync failure propagates and preserves state", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningEnv(t, true)
		env.cfg.Ldap.User.Sync = true
		target := env.createUser("ldap-sync-fail", model.RoleSelfService, defaultOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_DISABLED)
		if err := env.db.Model(target).Updates(map[string]any{"email": "before@example.com", "nickname": "Before"}).Error; err != nil {
			t.Fatal(err)
		}
		const callbackName = "test:ldap_profile_sync_failure"
		if err := env.db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table == "users" {
				tx.AddError(errors.New("profile update failed"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.db.Callback().Update().Remove(callbackName) })
		updated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: target.Username, Email: "after@example.com", FirstName: "After", LastName: "Sync", Enabled: true,
		})
		if updated != nil || !errors.Is(err, ErrLdapProfileSyncFailed) {
			t.Fatalf("LDAP sync failure updated=%+v err=%v", updated, err)
		}
		var stored model.User
		if err := env.db.First(&stored, target.Id).Error; err != nil ||
			stored.Username != target.Username || stored.Email != "before@example.com" || stored.Nickname != "Before" ||
			stored.Status != model.COMMON_STATUS_DISABLED || stored.Role != model.RoleSelfService ||
			stored.OrgRole != model.OrgRoleAdmin || stored.OrganizationId != defaultOrg.Id {
			t.Fatalf("LDAP sync failure changed stored user=%+v err=%v", stored, err)
		}
	})

	t.Run("flag off non-one default group preserves legacy role and org", func(t *testing.T) {
		env, defaultOrg := newOrgUsersProvisioningNonOneEnv(t, false)
		defaultGroup, err := DefaultGroupIdFor(env.db, defaultOrg.Id)
		if err != nil || defaultGroup == 1 {
			t.Fatalf("DefaultGroupIdFor non-one fixture = %d err=%v", defaultGroup, err)
		}
		env.cfg.Ldap.User.AdminGroup = "cn=admins,dc=example"
		ldapCreated, err := (&LdapService{}).mapToLocalUser(&env.cfg.Ldap, &LdapUser{
			Username: "legacy-non-one-ldap", Enabled: true, MemberOf: []string{"cn=admins,dc=example"},
		})
		if err != nil || ldapCreated.Role != model.RoleAdmin || ldapCreated.OrganizationId != 0 ||
			ldapCreated.OrgRole != "" || ldapCreated.GroupId != defaultGroup {
			t.Fatalf("LDAP flag off non-one group user = %+v err=%v", ldapCreated, err)
		}
		if err := env.db.Create(&model.Oauth{Op: "github", OauthType: "github"}).Error; err != nil {
			t.Fatal(err)
		}
		existing := env.createUser("legacy-link", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
		if err := env.db.Model(existing).Update("email", "legacy-link@example.com").Error; err != nil {
			t.Fatal(err)
		}
		before := countAllOrgUsers(t, env.db)
		linkErr, linked := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-legacy-link", Username: "oauth-legacy-link", Email: "Legacy-Link@Example.com",
		}, "github")
		if linkErr != nil || linked == nil || linked.Id != existing.Id || countAllOrgUsers(t, env.db) != before {
			t.Fatalf("legacy OAuth email link err=%v user=%+v", linkErr, linked)
		}
		oauthErr, oauthCreated := AllService.UserService.RegisterByOauth(&model.OauthUser{
			OpenId: "open-legacy-non-one", Username: "oauth-legacy-non-one", Name: "Legacy OAuth",
		}, "github")
		if oauthErr != nil || oauthCreated.OrganizationId != 0 || oauthCreated.OrgRole != "" ||
			oauthCreated.GroupId != defaultGroup {
			t.Fatalf("OAuth flag off non-one group user = %+v err=%v", oauthCreated, oauthErr)
		}
		registered, err := AllService.UserService.RegisterChecked("legacy-register-non-one", "legacy-reg@example.com", "legacy-pass", model.COMMON_STATUS_ENABLE)
		if err != nil || registered.OrganizationId != 0 || registered.OrgRole != "" ||
			registered.GroupId != defaultGroup || registered.Role != model.RoleSelfService {
			t.Fatalf("RegisterChecked flag off non-one group user = %+v err=%v", registered, err)
		}
		if ok, _, err := utils.VerifyPassword(registered.Password, "legacy-pass"); err != nil || !ok {
			t.Fatalf("RegisterChecked flag off stored password invalid: ok=%v err=%v", ok, err)
		}
	})
}

func countOrgSeatsMust(t *testing.T, db *gorm.DB, orgID uint) int64 {
	t.Helper()
	count, err := countOrgSeats(db, orgID)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestRegisterCheckedSurfacesEntitlementRejections(t *testing.T) {
	env, _ := newOrgUsersProvisioningEnv(t, false)
	env.createUser("existing-register", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	before := countAllOrgUsers(t, env.db)
	env.cfg.License.FreeQuotas = map[string]uint64{model.LicenseQuotaUsers: uint64(before)}
	if err := env.svc.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}
	u, err := AllService.UserService.RegisterChecked("register-over", "over@example.com", "password", model.COMMON_STATUS_ENABLE)
	if u != nil || !IsEntitlementError(err) || orgUserErrorCode(err) != EntitlementCodeQuota {
		t.Fatalf("RegisterChecked over quota user=%+v err=%v", u, err)
	}
	if env.userCount("register-over") != 0 {
		t.Fatal("over-quota registration stored a user")
	}
	if AllService.UserService.Register("register-wrapper", "w@example.com", "password", model.COMMON_STATUS_ENABLE) != nil {
		t.Fatal("legacy Register wrapper returned a user on quota rejection")
	}
}
