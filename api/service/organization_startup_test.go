package service

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func TestOrganizationStartupNormalizesLegacyGlobalStaff(t *testing.T) {
	p3ForEachEngine(t, func(t *testing.T, env *orgUsersServiceEnv, db *gorm.DB, _ string) {
		defaultOrg := env.createOrg("Startup Default Org", 0)
		enabledOrg := env.createOrg("Startup Enabled Org", 0)
		disabledOrg := env.createOrg("Startup Disabled Org", 0)
		requireNoError(t, db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
			Update("status", model.OrganizationStatusDisabled).Error)
		groupFor := func(orgID uint) uint {
			id, err := DefaultGroupIdFor(db, orgID)
			requireNoError(t, err)
			return id
		}
		defaultGroup, enabledGroup, disabledGroup := groupFor(defaultOrg.Id), groupFor(enabledOrg.Id), groupFor(disabledOrg.Id)
		passwordHash, err := utils.EncryptPassword("legacy-staff-pass")
		requireNoError(t, err)
		seed := func(username string, role model.Role, orgID uint, orgRole string, groupID uint) *model.User {
			user := &model.User{
				Username: username, UsernameKey: CanonicalIdentityKey(username), Password: passwordHash,
				Role: role, OrganizationId: orgID, OrgRole: orgRole, GroupId: groupID, Status: model.COMMON_STATUS_ENABLE,
			}
			if err := db.Create(user).Error; err != nil {
				t.Fatalf("seed %s: %v", username, err)
			}
			return user
		}
		const missingOrgID, missingGroupID uint = 999999, 999999
		staff := []*model.User{
			seed("legacy-admin-missing", model.RoleAdmin, missingOrgID, model.OrgRoleAdmin, missingGroupID),
			seed("legacy-operator-enabled", model.RoleOperator, enabledOrg.Id, model.OrgRoleOperator, enabledGroup),
			seed("legacy-auditor-disabled", model.RoleAuditor, disabledOrg.Id, model.OrgRoleAuditor, disabledGroup),
			seed("legacy-admin-stale", model.RoleAdmin, 0, model.OrgRoleAdmin, defaultGroup),
			seed("legacy-operator-org-only", model.RoleOperator, enabledOrg.Id, "", enabledGroup),
		}
		members := []*model.User{
			seed("legacy-member-enabled", model.RoleSelfService, enabledOrg.Id, model.OrgRoleMember, enabledGroup),
			seed("legacy-member-disabled", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, disabledGroup),
		}

		login := AllService.UserService.InfoByUsernamePassword("legacy-admin-missing", "legacy-staff-pass")
		if login.Id != staff[0].Id {
			t.Fatalf("seeded legacy admin password lookup = %+v", login)
		}
		if _, _, err := AllService.UserService.BeginLogin(login, &model.LoginLog{Client: model.LoginLogClientApp}); !errors.Is(err, ErrOrganizationDisabled) {
			t.Fatalf("pre-normalization legacy admin login error = %v, want ErrOrganizationDisabled", err)
		}

		report, err := PrepareOrganizationStartup(db)
		if err != nil {
			t.Fatalf("PrepareOrganizationStartup: %v", err)
		}
		if report.NormalizedGlobalStaffUsers != int64(len(staff)) {
			t.Fatalf("normalized count = %d, want %d", report.NormalizedGlobalStaffUsers, len(staff))
		}
		assertNormalized := func() {
			for _, user := range staff {
				got := p3LoadUser(t, db, user.Id)
				if got.OrganizationId != 0 || got.OrgRole != "" || got.GroupId != user.GroupId {
					t.Fatalf("normalized %s = org %d role %q group %d, want 0/''/%d",
						user.Username, got.OrganizationId, got.OrgRole, got.GroupId, user.GroupId)
				}
			}
		}
		assertNormalized()
		for _, member := range members {
			got := p3LoadUser(t, db, member.Id)
			if got.OrganizationId != member.OrganizationId || got.OrgRole != member.OrgRole || got.GroupId != member.GroupId {
				t.Fatalf("self-service member changed: %+v", got)
			}
		}

		login = AllService.UserService.InfoByUsernamePassword("legacy-admin-missing", "legacy-staff-pass")
		token, challenge, err := AllService.UserService.BeginLogin(login, &model.LoginLog{Client: model.LoginLogClientApp})
		if err != nil || token == nil || challenge != "" {
			t.Fatalf("normalized password login err=%v token=%v challenge=%q", err, token, challenge)
		}
		p3RequireLoginLogOrg(t, db, token.Id, 0)

		stamp := time.Now().Add(-time.Minute).Unix()
		source := &model.UserToken{
			UserId: staff[1].Id, Token: "legacy-inherited-source", AuthenticatedAt: stamp,
			ExpiredAt: time.Now().Add(time.Hour).Unix(),
		}
		requireNoError(t, db.Create(source).Error)
		inherited, challenge, err := AllService.UserService.BeginLoginWithInheritedAuth(
			AllService.UserService.InfoById(staff[1].Id),
			&model.LoginLog{Client: model.LoginLogClientApp, Type: model.LoginLogTypeOauth}, &stamp, source.Id)
		if err != nil || inherited == nil || challenge != "" || inherited.AuthenticatedAt != stamp {
			t.Fatalf("inherited-auth login err=%v token=%v challenge=%q", err, inherited, challenge)
		}
		p3RequireLoginLogOrg(t, db, inherited.Id, 0)
		if _, err := AllService.UserService.ValidateOauthLinkedUser(staff[0].Id); !errors.Is(err, ErrOauthLoginDenied) {
			t.Fatalf("normalized global staff OAuth eligibility error = %v, want ErrOauthLoginDenied", err)
		}

		again, err := PrepareOrganizationStartup(db)
		if err != nil || again.NormalizedGlobalStaffUsers != 0 {
			t.Fatalf("second PrepareOrganizationStartup = %+v, %v; want 0 normalized", again, err)
		}
		assertNormalized()
		requireNoError(t, AllService.UserService.UpdateStatus(staff[1].Id, model.COMMON_STATUS_DISABLED))
		disabled := p3LoadUser(t, db, staff[1].Id)
		if disabled.Status != model.COMMON_STATUS_DISABLED || disabled.OrganizationId != 0 || disabled.OrgRole != "" {
			t.Fatalf("normalized operator after disable = %+v", disabled)
		}
	})
}

func TestOrganizationStartupFlagOffLeavesLegacyGlobalStaffUnchanged(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	legacy := &model.User{
		Username: "flagoff-legacy-admin", UsernameKey: CanonicalIdentityKey("flagoff-legacy-admin"),
		Role: model.RoleAdmin, OrganizationId: 999999, OrgRole: model.OrgRoleAdmin,
		GroupId: 777, Status: model.COMMON_STATUS_ENABLE,
	}
	requireNoError(t, env.db.Create(legacy).Error)
	report, err := PrepareOrganizationStartup(env.db)
	if err != nil {
		t.Fatalf("flag-off PrepareOrganizationStartup: %v", err)
	}
	if report.NormalizedGlobalStaffUsers != 0 {
		t.Fatalf("flag-off normalized count = %d, want 0", report.NormalizedGlobalStaffUsers)
	}
	stored := p3LoadUser(t, env.db, legacy.Id)
	if stored.OrganizationId != legacy.OrganizationId || stored.OrgRole != legacy.OrgRole || stored.GroupId != legacy.GroupId {
		t.Fatalf("flag-off startup changed legacy global staff: org %d role %q group %d",
			stored.OrganizationId, stored.OrgRole, stored.GroupId)
	}
}
