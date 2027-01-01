package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestStage6OrgRolesAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			org := env.createOrg("Stage6 Roles", 10)
			otherOrg := env.createOrg("Stage6 Other", 10)
			enabled := model.COMMON_STATUS_ENABLE
			disabled := model.COMMON_STATUS_DISABLED
			aAdmin := env.createUser("s6-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, enabled)
			aOperator := env.createUser("s6-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, enabled)
			aAuditor := env.createUser("s6-auditor", model.RoleSelfService, org.Id, model.OrgRoleAuditor, enabled)
			aMember := env.createUser("s6-member", model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
			env.createUser("s6-disabled-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, disabled)
			env.createUser("s6-disabled-auditor", model.RoleSelfService, org.Id, model.OrgRoleAuditor, disabled)
			staff := env.createUser("s6-staff", model.RoleAdmin, org.Id, model.OrgRoleAdmin, enabled)
			foreign := env.createUser("s6-foreign", model.RoleSelfService, otherOrg.Id, model.OrgRoleMember, enabled)
			zero := env.createUser("s6-zero", model.RoleSelfService, 0, model.OrgRoleMember, enabled)
			scope := env.scope(org.Id)

			list, err := ListOrgUsersChecked(db, scope, 1, 100, nil)
			if err != nil || list.Total != 6 || len(list.Users) != 6 {
				t.Fatalf("org list = %+v err=%v, want 6 members", list, err)
			}
			seen := map[uint]bool{}
			for _, user := range list.Users {
				seen[user.Id] = true
			}
			for _, user := range []*model.User{aAdmin, aOperator, aAuditor, aMember} {
				if !seen[user.Id] {
					t.Fatalf("org list missing %q: %+v", user.Username, list.Users)
				}
				detail, err := OrgUserByIdInScope(db, scope, user.Id)
				if err != nil || detail == nil || detail.Id != user.Id {
					t.Fatalf("detail %q = %+v err=%v", user.Username, detail, err)
				}
			}
			for _, excluded := range []*model.User{staff, foreign, zero} {
				if seen[excluded.Id] {
					t.Fatalf("org list included %q", excluded.Username)
				}
				if got, err := OrgUserByIdInScope(db, scope, excluded.Id); !errors.Is(err, gorm.ErrRecordNotFound) || got != nil {
					t.Fatalf("detail %q = %+v err=%v, want not found", excluded.Username, got, err)
				}
			}
			dashboard, err := OrgDashboardForScope(db, scope)
			if err != nil || dashboard.TotalUsers != 6 || dashboard.EnabledUsers != 4 || dashboard.DisabledUsers != 2 {
				t.Fatalf("dashboard = %+v err=%v", dashboard, err)
			}
			status, err := OrgLicenseStatusForScope(db, scope)
			if err != nil || status.SeatsUsed != 4 || status.Usage[model.LicenseQuotaUsers] != 6 {
				t.Fatalf("license status = %+v err=%v", status, err)
			}
		})
	}
}
