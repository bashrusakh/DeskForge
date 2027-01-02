package service

import (
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

// enableOrgInvariantFlag turns on the organization feature through both
// configuration mirrors consulted by the service gate. The org-users env
// cleanup restores both.
func enableOrgInvariantFlag(env *orgUsersServiceEnv) {
	env.t.Helper()
	env.cfg.App.OrganizationsEnabled = true
	global.Config.App.OrganizationsEnabled = true
}

// TestOrganizationRolePromotionClearsMembershipAcrossEngines pins the flag-on invariant:
// a member promoted to global staff can never retain organization_id/org_role,
// on either account write owner (admin form update and generic update).
func TestOrganizationRolePromotionClearsMembershipAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			org := env.createOrg("Role Invariant Org", 0)

			for _, role := range []model.Role{model.RoleOperator, model.RoleAdmin, model.RoleAuditor} {
				role := role
				t.Run(string(role)+" via UpdateAdmin", func(t *testing.T) {
					member := env.createUser("promote-admin-"+string(role),
						model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
					if err := AllService.UserService.UpdateAdmin(&model.User{
						IdModel: member.IdModel,
						Role:    role,
					}, nil, nil, nil); err != nil {
						t.Fatalf("UpdateAdmin promote to %s: %v", role, err)
					}
					stored := promotionLoadUser(t, env, member.Id)
					if stored.Role != role || stored.OrganizationId != 0 || stored.OrgRole != "" {
						t.Fatalf("promoted row = role=%s organization_id=%d org_role=%q; want %s with org 0/''",
							stored.Role, stored.OrganizationId, stored.OrgRole, role)
					}
				})
			}

			t.Run("via generic Update", func(t *testing.T) {
				member := env.createUser("promote-generic",
					model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
				if err := AllService.UserService.Update(&model.User{
					IdModel: member.IdModel,
					Role:    model.RoleOperator,
				}); err != nil {
					t.Fatalf("generic Update promote: %v", err)
				}
				stored := promotionLoadUser(t, env, member.Id)
				if stored.Role != model.RoleOperator || stored.OrganizationId != 0 || stored.OrgRole != "" {
					t.Fatalf("generic promoted row = role=%s organization_id=%d org_role=%q; want operator with org 0/''",
						stored.Role, stored.OrganizationId, stored.OrgRole)
				}
			})
		})
	}
}

// TestOrganizationRoleMetadataUpdateRepairsGlobalStaffMembershipAcrossEngines proves
// repair-on-write: an already inconsistent global-staff row (global role with
// lingering organization columns) is normalized by a metadata-only admin
// update that does not carry a role.
func TestOrganizationRoleMetadataUpdateRepairsGlobalStaffMembershipAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			org := env.createOrg("Role Repair Org", 0)
			corrupted := env.createUser("corrupted-global-admin",
				model.RoleAdmin, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)

			nickname := "Repaired Admin"
			if err := AllService.UserService.UpdateAdmin(&model.User{
				IdModel: corrupted.IdModel,
			}, nil, &nickname, nil); err != nil {
				t.Fatalf("metadata-only UpdateAdmin: %v", err)
			}
			stored := promotionLoadUser(t, env, corrupted.Id)
			if stored.Role != model.RoleAdmin || stored.Nickname != nickname ||
				stored.OrganizationId != 0 || stored.OrgRole != "" {
				t.Fatalf("repaired row = role=%s nickname=%q organization_id=%d org_role=%q; want admin with org 0/''",
					stored.Role, stored.Nickname, stored.OrganizationId, stored.OrgRole)
			}
		})
	}
}

// TestOrganizationRoleNormalizationFlagOffPreservesMembershipFieldsAcrossEngines pins the
// flag-off contract: the normalization helper is inactive, so legacy writes
// keep any pre-existing organization columns untouched.
func TestOrganizationRoleNormalizationFlagOffPreservesMembershipFieldsAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			env := newOrgUsersServiceEnv(t, db)
			org := env.createOrg("Flag Off Role Org", 0)
			member := env.createUser("flagoff-promote",
				model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

			if err := AllService.UserService.UpdateAdmin(&model.User{
				IdModel: member.IdModel,
				Role:    model.RoleOperator,
			}, nil, nil, nil); err != nil {
				t.Fatalf("flag-off UpdateAdmin promotion: %v", err)
			}
			stored := promotionLoadUser(t, env, member.Id)
			if stored.Role != model.RoleOperator ||
				stored.OrganizationId != org.Id || stored.OrgRole != model.OrgRoleMember {
				t.Fatalf("flag-off promotion changed membership fields: role=%s organization_id=%d org_role=%q",
					stored.Role, stored.OrganizationId, stored.OrgRole)
			}
		})
	}
}
