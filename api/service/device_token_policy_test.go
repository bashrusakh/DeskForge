package service

import (
	"errors"
	"strconv"
	"testing"

	"rustdesk-server/api/model"
)

func deviceTokenCounts(t *testing.T, env *orgUsersServiceEnv) (int64, int64) {
	t.Helper()
	var tokens, audits int64
	if err := env.db.Model(&model.DeviceApiToken{}).Count(&tokens).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Model(&model.ServerAudit{}).
		Where("action = ?", model.ServerAuditActionDeviceTokenCreate).
		Count(&audits).Error; err != nil {
		t.Fatal(err)
	}
	return tokens, audits
}

func assertDeviceTokenCreateAudit(t *testing.T, env *orgUsersServiceEnv, token *model.DeviceApiToken,
	wantOrg uint, wantOperator *model.User) {
	t.Helper()
	var audit model.ServerAudit
	err := env.db.Where("action = ? AND object_id = ?", model.ServerAuditActionDeviceTokenCreate,
		strconv.FormatUint(uint64(token.Id), 10)).First(&audit).Error
	if err != nil {
		t.Fatalf("load create audit for token %d: %v", token.Id, err)
	}
	if audit.OrganizationId != wantOrg || audit.Result != model.ServerAuditResultSuccess ||
		audit.OperatorUserId != wantOperator.Id || audit.OperatorName != wantOperator.Username {
		t.Fatalf("create audit = %+v, want org %d operator %d/%q",
			audit, wantOrg, wantOperator.Id, wantOperator.Username)
	}
}

func assertDeviceTokenDenied(t *testing.T, env *orgUsersServiceEnv, name string,
	create func() (*model.DeviceApiToken, string, error)) {
	t.Helper()
	tokensBefore, auditsBefore := deviceTokenCounts(t, env)
	token, secret, err := create()
	tokensAfter, auditsAfter := deviceTokenCounts(t, env)
	if !errors.Is(err, ErrOrgContextDenied) || token != nil || secret != "" {
		t.Fatalf("%s: create = token %+v secret %q err %v, want ErrOrgContextDenied without token",
			name, token, secret, err)
	}
	if tokensAfter != tokensBefore || auditsAfter != auditsBefore {
		t.Fatalf("%s: denied create changed rows: tokens %d->%d audits %d->%d",
			name, tokensBefore, tokensAfter, auditsBefore, auditsAfter)
	}
}

func TestDeviceTokenCreatePolicyFlagOn(t *testing.T) {
	t.Run("CreateForScope global", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Policy Global Org A", 0)
		orgB := env.createOrg("Policy Global Org B", 0)
		admin := env.createUser("policy-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		operator := env.createUser("policy-global-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
		auditor := env.createUser("policy-global-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
		disabledAdmin := env.createUser("policy-disabled-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_DISABLED)
		orgAdmin := env.createUser("policy-global-test-org-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		orgMember := env.createUser("policy-global-test-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

		for _, tc := range []struct {
			name         string
			operator     *model.User
			wantOperator *model.User
		}{
			{"global admin", admin, admin},
			{"global operator", operator, operator},
			{"forged pointer uses persisted actor", &model.User{IdModel: model.IdModel{Id: admin.Id}, Username: "forged", Role: model.RoleAuditor, Status: model.COMMON_STATUS_DISABLED, OrganizationId: orgB.Id, OrgRole: model.OrgRoleMember}, admin},
		} {
			token, _, err := AllService.DeviceTokenService.CreateForScope(
				GlobalScope(), tc.name, []string{model.DeviceTokenScopeDevicesRead}, 0, tc.operator)
			if err != nil || token == nil {
				t.Fatalf("%s: create token = %+v err=%v", tc.name, token, err)
			}
			if token.OrganizationId != 0 || token.CreatedByUserId != tc.wantOperator.Id {
				t.Fatalf("%s: token org=%d creator=%d, want 0/%d",
					tc.name, token.OrganizationId, token.CreatedByUserId, tc.wantOperator.Id)
			}
			assertDeviceTokenCreateAudit(t, env, token, 0, tc.wantOperator)
		}
		for _, tc := range []struct {
			name     string
			operator *model.User
		}{
			{"nil operator", nil},
			{"nonexistent pointer", &model.User{IdModel: model.IdModel{Id: 999999}, Username: "ghost", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE}},
			{"auditor", auditor},
			{"disabled admin", disabledAdmin},
			{"organization member account", orgMember},
			{"forged org account claims global admin", &model.User{IdModel: model.IdModel{Id: orgAdmin.Id}, Username: "forged", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE}},
		} {
			tc := tc
			assertDeviceTokenDenied(t, env, tc.name, func() (*model.DeviceApiToken, string, error) {
				return AllService.DeviceTokenService.CreateForScope(
					GlobalScope(), "denied", []string{model.DeviceTokenScopeDevicesRead}, 0, tc.operator)
			})
		}
	})

	t.Run("CreateForScope organization", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Policy Scope Org A", 0)
		orgB := env.createOrg("Policy Scope Org B", 0)
		disabledOrg := env.createOrg("Policy Scope Disabled", 0)
		setTestOrgDisabled(t, env, disabledOrg.Id)
		admin := env.createUser("policy-scope-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		disabledAdmin := env.createUser("policy-scope-disabled-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_DISABLED)
		operator := env.createUser("policy-scope-global-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
		auditor := env.createUser("policy-scope-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
		orgAdminA := env.createUser("policy-scope-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		orgMemberA := env.createUser("policy-scope-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		orgAdminB := env.createUser("policy-scope-admin-b", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		disabledOrgAdminA := env.createUser("policy-scope-disabled-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_DISABLED)
		disabledOrgAdmin := env.createUser("policy-scope-disabled-org-admin", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		invalidOrgRole := env.createUser("policy-scope-invalid-org-role", model.RoleSelfService, orgA.Id, "owner", model.COMMON_STATUS_ENABLE)
		orgZeroAdmin := env.createUser("policy-scope-org-zero-admin", model.RoleSelfService, 0, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)

		for _, tc := range []struct {
			name         string
			operator     *model.User
			wantOperator *model.User
		}{
			{"global administrator", admin, admin},
			{"organization administrator", orgAdminA, orgAdminA},
			{"forged pointer uses persisted actor", &model.User{IdModel: model.IdModel{Id: orgAdminA.Id}, Username: "forged", Role: model.RoleAdmin, Status: model.COMMON_STATUS_DISABLED, OrganizationId: orgB.Id, OrgRole: model.OrgRoleMember}, orgAdminA},
		} {
			token, _, err := AllService.DeviceTokenService.CreateForScope(
				env.scope(orgA.Id), tc.name, []string{model.DeviceTokenScopeDevicesRead}, 0, tc.operator)
			if err != nil || token == nil {
				t.Fatalf("%s: create token = %+v err=%v", tc.name, token, err)
			}
			if token.OrganizationId != orgA.Id || token.CreatedByUserId != tc.wantOperator.Id {
				t.Fatalf("%s: token org=%d creator=%d, want %d/%d",
					tc.name, token.OrganizationId, token.CreatedByUserId, orgA.Id, tc.wantOperator.Id)
			}
			assertDeviceTokenCreateAudit(t, env, token, orgA.Id, tc.wantOperator)
		}
		for _, tc := range []struct {
			name     string
			scope    Scope
			operator *model.User
		}{
			{"nil operator", env.scope(orgA.Id), nil},
			{"nonexistent pointer", env.scope(orgA.Id), &model.User{IdModel: model.IdModel{Id: 999999}, Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE}},
			{"foreign organization admin", env.scope(orgA.Id), orgAdminB},
			{"global operator for organization", env.scope(orgA.Id), operator},
			{"auditor for organization", env.scope(orgA.Id), auditor},
			{"organization member", env.scope(orgA.Id), orgMemberA},
			{"disabled organization admin", env.scope(orgA.Id), disabledOrgAdminA},
			{"disabled global admin", env.scope(orgA.Id), disabledAdmin},
			{"disabled organization", env.scope(disabledOrg.Id), admin},
			{"disabled organization admin account", env.scope(disabledOrg.Id), disabledOrgAdmin},
			{"invalid org role", env.scope(orgA.Id), invalidOrgRole},
			{"organization zero admin", env.scope(orgA.Id), orgZeroAdmin},
			{"forged foreign pointer claims global admin", env.scope(orgB.Id), &model.User{IdModel: model.IdModel{Id: orgAdminA.Id}, Username: "forged", Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE, OrganizationId: orgB.Id}},
		} {
			tc := tc
			assertDeviceTokenDenied(t, env, tc.name, func() (*model.DeviceApiToken, string, error) {
				return AllService.DeviceTokenService.CreateForScope(
					tc.scope, "denied", []string{model.DeviceTokenScopeDevicesRead}, 0, tc.operator)
			})
		}
		if _, _, err := AllService.DeviceTokenService.CreateForScope(
			env.scope(99999), "missing-org", []string{model.DeviceTokenScopeDevicesRead}, 0, admin); !errors.Is(err, ErrOrgContextDenied) {
			t.Fatalf("missing organization CreateForScope error = %v, want ErrOrgContextDenied", err)
		}
	})

	t.Run("Create legacy", func(t *testing.T) {
		env := newDeviceOrgTestEnv(t)
		orgA := env.createOrg("Policy Legacy Org A", 0)
		orgB := env.createOrg("Policy Legacy Org B", 0)
		disabledOrg := env.createOrg("Policy Legacy Disabled", 0)
		setTestOrgDisabled(t, env, disabledOrg.Id)
		admin := env.createUser("policy-legacy-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
		operator := env.createUser("policy-legacy-global-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
		auditor := env.createUser("policy-legacy-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
		disabledAdmin := env.createUser("policy-legacy-disabled-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_DISABLED)
		orgAdminA := env.createUser("policy-legacy-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		orgMemberA := env.createUser("policy-legacy-member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		disabledOrgAdminA := env.createUser("policy-legacy-disabled-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_DISABLED)
		orgAdminDisabledOrg := env.createUser("policy-legacy-org-admin-disabled-org", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		invalidRole := env.createUser("policy-legacy-invalid-role", "invalid", orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		orgZeroAdmin := env.createUser("policy-legacy-org-zero-admin", model.RoleSelfService, 0, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		demoted := env.createUser("policy-legacy-demoted", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		if err := env.db.Model(&model.User{}).Where("id = ?", demoted.Id).
			Update("org_role", model.OrgRoleMember).Error; err != nil {
			t.Fatal(err)
		}
		deleted := env.createUser("policy-legacy-deleted", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
		if err := env.db.Delete(&model.User{}, deleted.Id).Error; err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name         string
			operator     *model.User
			wantOrg      uint
			wantOperator *model.User
		}{
			{"global admin", admin, 0, admin},
			{"global operator", operator, 0, operator},
			{"organization admin", orgAdminA, orgA.Id, orgAdminA},
			{"forged pointer uses persisted actor", &model.User{IdModel: model.IdModel{Id: orgAdminA.Id}, Username: "forged", Role: model.RoleAdmin, Status: model.COMMON_STATUS_DISABLED, OrganizationId: orgB.Id, OrgRole: model.OrgRoleMember}, orgA.Id, orgAdminA},
		} {
			token, _, err := AllService.DeviceTokenService.Create(
				tc.name, []string{model.DeviceTokenScopeDevicesRead}, 0, tc.operator)
			if err != nil || token == nil {
				t.Fatalf("%s: create token = %+v err=%v", tc.name, token, err)
			}
			if token.OrganizationId != tc.wantOrg || token.CreatedByUserId != tc.wantOperator.Id {
				t.Fatalf("%s: token org=%d creator=%d, want %d/%d",
					tc.name, token.OrganizationId, token.CreatedByUserId, tc.wantOrg, tc.wantOperator.Id)
			}
			assertDeviceTokenCreateAudit(t, env, token, tc.wantOrg, tc.wantOperator)
		}
		for _, tc := range []struct {
			name     string
			operator *model.User
		}{
			{"nil operator", nil},
			{"nonexistent pointer", &model.User{IdModel: model.IdModel{Id: 999999}, Role: model.RoleAdmin, Status: model.COMMON_STATUS_ENABLE}},
			{"auditor", auditor},
			{"disabled global admin", disabledAdmin},
			{"organization member", orgMemberA},
			{"disabled organization admin", disabledOrgAdminA},
			{"organization disabled admin account", orgAdminDisabledOrg},
			{"invalid role", invalidRole},
			{"organization zero admin", orgZeroAdmin},
			{"demoted org admin", &model.User{IdModel: model.IdModel{Id: demoted.Id}, Username: demoted.Username, Role: model.RoleSelfService, OrganizationId: orgA.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}},
			{"deleted account pointer", &model.User{IdModel: model.IdModel{Id: deleted.Id}, Username: deleted.Username, Role: model.RoleSelfService, OrganizationId: orgA.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}},
			{"forged member pointer", &model.User{IdModel: model.IdModel{Id: orgMemberA.Id}, Username: "forged", Role: model.RoleSelfService, OrganizationId: orgA.Id, OrgRole: model.OrgRoleAdmin, Status: model.COMMON_STATUS_ENABLE}},
		} {
			tc := tc
			assertDeviceTokenDenied(t, env, tc.name, func() (*model.DeviceApiToken, string, error) {
				return AllService.DeviceTokenService.Create(
					"denied", []string{model.DeviceTokenScopeDevicesRead}, 0, tc.operator)
			})
		}
	})
}

func TestDeviceTokenCreatePolicyFlagOffPreservesLegacy(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	env.cfg.App.OrganizationsEnabled = false
	org := env.createOrg("Policy Flag Off Org", 0)

	unpersisted := &model.User{IdModel: model.IdModel{Id: 77}, Username: "unpersisted",
		Role: model.RoleAuditor, Status: model.COMMON_STATUS_DISABLED}
	token, _, err := AllService.DeviceTokenService.Create(
		"legacy-create", []string{model.DeviceTokenScopeDevicesRead}, 0, unpersisted)
	if err != nil || token == nil || token.OrganizationId != 0 || token.CreatedByUserId != 77 {
		t.Fatalf("flag-off Create unpersisted = %+v err=%v", token, err)
	}
	assertDeviceTokenCreateAudit(t, env, token, 0, unpersisted)

	nilToken, _, err := AllService.DeviceTokenService.Create(
		"legacy-nil", []string{model.DeviceTokenScopeDevicesRead}, 0, nil)
	if err != nil || nilToken == nil || nilToken.OrganizationId != 0 || nilToken.CreatedByUserId != 0 {
		t.Fatalf("flag-off Create nil = %+v err=%v", nilToken, err)
	}
	var nilAudit model.ServerAudit
	if err := env.db.Where("action = ? AND object_id = ?", model.ServerAuditActionDeviceTokenCreate,
		strconv.FormatUint(uint64(nilToken.Id), 10)).First(&nilAudit).Error; err != nil {
		t.Fatal(err)
	}
	if nilAudit.OperatorUserId != 0 || nilAudit.OperatorName != "" {
		t.Fatalf("flag-off nil operator audit = %+v, want system attribution", nilAudit)
	}

	scopeToken, _, err := AllService.DeviceTokenService.CreateForScope(
		env.scope(org.Id), "legacy-scope", []string{model.DeviceTokenScopeDevicesRead}, 0, unpersisted)
	if err != nil || scopeToken == nil || scopeToken.OrganizationId != org.Id || scopeToken.CreatedByUserId != 77 {
		t.Fatalf("flag-off CreateForScope = %+v err=%v", scopeToken, err)
	}
	globalToken, _, err := AllService.DeviceTokenService.CreateForScope(
		GlobalScope(), "legacy-scope-global", []string{model.DeviceTokenScopeDevicesRead}, 0, nil)
	if err != nil || globalToken == nil || globalToken.OrganizationId != 0 || globalToken.CreatedByUserId != 0 {
		t.Fatalf("flag-off CreateForScope global = %+v err=%v", globalToken, err)
	}
}
