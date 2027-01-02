package service

import (
	"errors"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newAccessLockEnv(t *testing.T) *orgUsersServiceEnv {
	t.Helper()
	env := newOrgUsersMemoryEnv(t)
	if err := env.db.AutoMigrate(&model.UserGroupRule{}); err != nil {
		t.Fatalf("migrate user group rules: %v", err)
	}
	enableOrgInvariantFlag(env)
	return env
}

// TestAccessCreatorsLockOrganizationAgainstOutOfBandDelete reproduces the
// hard-delete/create race deterministically: the organization row is removed
// directly (bypassing DeleteOrganizationAudited, so its groups and device
// groups remain), the exact orphan state a racing delete can leave between
// cleanup and commit. Both access creators must fail on the organization
// FOR UPDATE lock instead of inserting orphan rows.
func TestAccessCreatorsLockOrganizationAgainstOutOfBandDelete(t *testing.T) {
	env := newAccessLockEnv(t)
	operator := env.createUser("access-lock-operator",
		model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	access := &AccessService{}

	t.Run("user group rule", func(t *testing.T) {
		org := env.createOrg("Lock Rule Org", 0)
		groups := organizationDeleteGroups(t, env.db, org.Id)

		if err := env.db.Delete(&model.Organization{}, org.Id).Error; err != nil {
			t.Fatalf("direct organization delete: %v", err)
		}
		_, err := access.CreateUserGroupRule(groups[0].Id, groups[1].Id, operator)
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("CreateUserGroupRule error = %v, want gorm.ErrRecordNotFound", err)
		}
		if got := orgUsersCountRows(t, env.db, &model.UserGroupRule{},
			"from_group_id = ? AND to_group_id = ?", groups[0].Id, groups[1].Id); got != 0 {
			t.Fatalf("orphan user group rules = %d, want 0", got)
		}
		if got := orgUsersCountRows(t, env.db, &model.ServerAudit{},
			"action = ?", model.ServerAuditActionUserGroupRuleCreate); got != 0 {
			t.Fatalf("rejected rule create audits = %d, want 0", got)
		}
	})

	t.Run("device group grant", func(t *testing.T) {
		org := env.createOrg("Lock Grant Org", 0)
		groups := organizationDeleteGroups(t, env.db, org.Id)
		deviceGroup := &model.DeviceGroup{OrganizationId: org.Id, Name: "orphan devices"}
		if err := env.db.Create(deviceGroup).Error; err != nil {
			t.Fatalf("create device group: %v", err)
		}

		if err := env.db.Delete(&model.Organization{}, org.Id).Error; err != nil {
			t.Fatalf("direct organization delete: %v", err)
		}
		_, err := access.CreateDeviceGroupGrant(
			deviceGroup.Id, model.GranteeTypeGroup, groups[0].Id, operator)
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("CreateDeviceGroupGrant error = %v, want gorm.ErrRecordNotFound", err)
		}
		if got := orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{},
			"device_group_id = ? AND grantee_type = ? AND grantee_id = ?",
			deviceGroup.Id, model.GranteeTypeGroup, groups[0].Id); got != 0 {
			t.Fatalf("orphan device group grants = %d, want 0", got)
		}
		if got := orgUsersCountRows(t, env.db, &model.ServerAudit{},
			"action = ?", model.ServerAuditActionDeviceGroupGrantCreate); got != 0 {
			t.Fatalf("rejected grant create audits = %d, want 0", got)
		}
	})
}

// TestAccessCreatorsWithoutOrganizationFlagDoNotLock pins flag-off behavior:
// the organization existence lock is only taken while organizations are
// enabled, so legacy access creation against organization-tagged groups keeps
// working exactly as before even if the organization row is absent.
func TestAccessCreatorsWithoutOrganizationFlagDoNotLock(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	if err := env.db.AutoMigrate(&model.UserGroupRule{}); err != nil {
		t.Fatalf("migrate user group rules: %v", err)
	}
	operator := env.createUser("access-lock-flagoff-operator",
		model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	access := &AccessService{}

	org := env.createOrg("Flag Off Access Org", 0)
	groups := organizationDeleteGroups(t, env.db, org.Id)
	deviceGroup := &model.DeviceGroup{OrganizationId: org.Id, Name: "flag-off devices"}
	if err := env.db.Create(deviceGroup).Error; err != nil {
		t.Fatalf("create device group: %v", err)
	}
	if err := env.db.Delete(&model.Organization{}, org.Id).Error; err != nil {
		t.Fatalf("direct organization delete: %v", err)
	}

	rule, err := access.CreateUserGroupRule(groups[0].Id, groups[1].Id, operator)
	if err != nil || rule == nil || rule.Id == 0 {
		t.Fatalf("flag-off CreateUserGroupRule = %+v, err=%v; want legacy success", rule, err)
	}
	grant, err := access.CreateDeviceGroupGrant(
		deviceGroup.Id, model.GranteeTypeGroup, groups[0].Id, operator)
	if err != nil || grant == nil || grant.Id == 0 {
		t.Fatalf("flag-off CreateDeviceGroupGrant = %+v, err=%v; want legacy success", grant, err)
	}
}
