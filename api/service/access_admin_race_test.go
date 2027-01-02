package service

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// TestAccessAdminRaceOutcomes pins the pre-fix failures deterministically:
// a target row removed between read and DELETE must report not-found with no
// success audit, and a duplicate row arriving after a passing count check must
// map the unique violation to the existing duplicate sentinel without audit.
func TestAccessAdminRaceOutcomes(t *testing.T) {
	env := newAccessLockEnv(t, openOrgUsersSQLite(t, ":memory:", 1))
	enableOrgInvariantFlag(env)
	access := &AccessService{}
	op := env.createUser("race-access-operator",
		model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	org := env.createOrg("Race Access Org", 0)
	groups := organizationDeleteGroups(t, env.db, org.Id)
	deviceGroup := &model.DeviceGroup{OrganizationId: org.Id, Name: "race-access-devices"}
	if err := env.db.Create(deviceGroup).Error; err != nil {
		t.Fatalf("create device group: %v", err)
	}
	rule := &model.UserGroupRule{FromGroupId: groups[0].Id, ToGroupId: groups[1].Id}
	grant := &model.DeviceGroupGrant{
		DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: groups[0].Id,
	}
	for _, row := range []any{rule, grant} {
		if err := env.db.Create(row).Error; err != nil {
			t.Fatalf("create access target: %v", err)
		}
	}

	t.Run("delete vanished target", func(t *testing.T) {
		cases := []struct {
			name, table, action string
			id                  uint
			run                 func() error
		}{
			{"user group rule", "user_group_rules", model.ServerAuditActionUserGroupRuleDelete,
				rule.Id, func() error { return access.DeleteUserGroupRule(rule.Id, op) }},
			{"device group grant", "device_group_grants", model.ServerAuditActionDeviceGroupGrantDelete,
				grant.Id, func() error { return access.DeleteDeviceGroupGrant(grant.Id, op) }},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				injected := false
				const name = "test:delete_vanished_access_target"
				if err := env.db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
					if injected || tx.Statement.Table != tc.table {
						return
					}
					injected = true
					if err := deleteAccessRaceTarget(tx, tc.table, tc.id); err != nil {
						t.Errorf("inject delete %s %d: %v", tc.table, tc.id, err)
					}
				}); err != nil {
					t.Fatalf("register target delete callback: %v", err)
				}
				t.Cleanup(func() { _ = env.db.Callback().Query().Remove(name) })
				err := tc.run()
				if !injected {
					t.Fatal("target delete was not injected")
				}
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					t.Fatalf("delete error = %v, want gorm.ErrRecordNotFound", err)
				}
				if rows := env.auditRows(org.Id, tc.action); len(rows) != 0 {
					t.Fatalf("delete audits = %+v, want none", rows)
				}
			})
		}
	})

	t.Run("duplicate insert after count", func(t *testing.T) {
		cases := []struct {
			name, table, action string
			reject              error
			duplicate           any
			run                 func() error
		}{
			{"user group rule", "user_group_rules", model.ServerAuditActionUserGroupRuleCreate,
				ErrAccessUserGroupRuleExists,
				&model.UserGroupRule{FromGroupId: groups[1].Id, ToGroupId: groups[0].Id},
				func() error {
					_, err := access.CreateUserGroupRule(groups[1].Id, groups[0].Id, op)
					return err
				}},
			{"device group grant", "device_group_grants", model.ServerAuditActionDeviceGroupGrantCreate,
				ErrAccessDeviceGroupGrantExists,
				&model.DeviceGroupGrant{
					DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: groups[1].Id,
				},
				func() error {
					_, err := access.CreateDeviceGroupGrant(
						deviceGroup.Id, model.GranteeTypeGroup, groups[1].Id, op)
					return err
				}},
		}
		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				injected := false
				const name = "test:inject_duplicate_access_row"
				if err := env.db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
					if injected || tx.Statement.Schema == nil || tx.Statement.Schema.Table != tc.table {
						return
					}
					injected = true
					if err := tx.Session(&gorm.Session{NewDB: true}).Create(tc.duplicate).Error; err != nil {
						t.Errorf("inject duplicate %s: %v", tc.table, err)
					}
				}); err != nil {
					t.Fatalf("register duplicate insert callback: %v", err)
				}
				t.Cleanup(func() { _ = env.db.Callback().Create().Remove(name) })
				err := tc.run()
				if !injected {
					t.Fatal("duplicate insert was not injected")
				}
				if !errors.Is(err, tc.reject) {
					t.Fatalf("create error = %v, want %v", err, tc.reject)
				}
				if rows := env.auditRows(org.Id, tc.action); len(rows) != 0 {
					t.Fatalf("create audits = %+v, want none", rows)
				}
			})
		}
	})
}

func accessRaceCreateResult(t *testing.T, env *orgUsersServiceEnv, orgID uint, action string, reject error, errs []error) {
	t.Helper()
	if len(errs) != 2 || (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("%s creator errors = %v, want one nil and one %v", action, errs, reject)
	}
	for _, err := range errs {
		if err != nil && !errors.Is(err, reject) {
			t.Fatalf("%s creator error = %v, want nil or %v", action, err, reject)
		}
	}
	rows := accessRaceAudits(t, env, orgID, action, 1)
	if rows[0].Result != model.ServerAuditResultSuccess {
		t.Fatalf("%s creator audit = %+v, want success", action, rows[0])
	}
}

func TestStage6AccessAdminDeleteAndDuplicateAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			stage6EnsureUserGroupRuleTable(t, db)
			env := newOrgUsersServiceEnv(t, db)
			env.cfg.App.OrganizationsEnabled = true
			op := env.createUser("s6-access-admin-operator",
				model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			access := &AccessService{}
			newFixtures := func(name string) (*model.Organization, []model.Group, *model.DeviceGroup) {
				org := env.createOrg(name, 0)
				groups := organizationDeleteGroups(t, env.db, org.Id)
				dg := &model.DeviceGroup{OrganizationId: org.Id, Name: name + " devices"}
				if err := env.db.Create(dg).Error; err != nil {
					t.Fatal(err)
				}
				return org, groups, dg
			}

			t.Run("queued duplicate delete", func(t *testing.T) {
				org, groups, dg := newFixtures("S6 Queued Access Delete")
				rule, err := access.CreateUserGroupRule(groups[0].Id, groups[1].Id, op)
				if err != nil {
					t.Fatalf("create rule: %v", err)
				}
				grant, err := access.CreateDeviceGroupGrant(
					dg.Id, model.GranteeTypeGroup, groups[0].Id, op)
				if err != nil {
					t.Fatalf("create grant: %v", err)
				}
				cases := []struct {
					name, table, action string
					id                  uint
					run                 func() error
				}{
					{"user group rule", "user_group_rules", model.ServerAuditActionUserGroupRuleDelete,
						rule.Id, func() error { return access.DeleteUserGroupRule(rule.Id, op) }},
					{"device group grant", "device_group_grants", model.ServerAuditActionDeviceGroupGrantDelete,
						grant.Id, func() error { return access.DeleteDeviceGroupGrant(grant.Id, op) }},
				}
				for _, tc := range cases {
					tc := tc
					t.Run(tc.name, func(t *testing.T) {
						err := queuedOrgMutation(t, env, org.Id, func(tx *gorm.DB) error {
							return deleteAccessRaceTarget(tx, tc.table, tc.id)
						}, tc.run)
						if !errors.Is(err, gorm.ErrRecordNotFound) {
							t.Fatalf("queued delete error = %v, want gorm.ErrRecordNotFound", err)
						}
						if rows := env.auditRows(org.Id, tc.action); len(rows) != 0 {
							t.Fatalf("queued delete audits = %+v, want none", rows)
						}
					})
				}
			})

			t.Run("duplicate creator", func(t *testing.T) {
				org, groups, dg := newFixtures("S6 Duplicate Access Create")
				createRule := func(from, to uint) func() error {
					return func() error {
						_, err := access.CreateUserGroupRule(from, to, op)
						return err
					}
				}
				createGrant := func(grantee uint) func() error {
					return func() error {
						_, err := access.CreateDeviceGroupGrant(
							dg.Id, model.GranteeTypeGroup, grantee, op)
						return err
					}
				}
				cases := []struct {
					name, action string
					reject       error
					race, queued func() error
					duplicate    any
				}{
					{"user group rule", model.ServerAuditActionUserGroupRuleCreate,
						ErrAccessUserGroupRuleExists,
						createRule(groups[0].Id, groups[1].Id), createRule(groups[1].Id, groups[0].Id),
						&model.UserGroupRule{FromGroupId: groups[1].Id, ToGroupId: groups[0].Id}},
					{"device group grant", model.ServerAuditActionDeviceGroupGrantCreate,
						ErrAccessDeviceGroupGrantExists,
						createGrant(groups[0].Id), createGrant(groups[1].Id),
						&model.DeviceGroupGrant{
							DeviceGroupId: dg.Id, GranteeType: model.GranteeTypeGroup, GranteeId: groups[1].Id,
						}},
				}
				for _, tc := range cases {
					tc := tc
					t.Run(tc.name, func(t *testing.T) {
						errs := runStage6Race(t, 15*time.Second, tc.race, tc.race)
						accessRaceCreateResult(t, env, org.Id, tc.action, tc.reject, errs)
						// The holder inserts the duplicate under the organization lock,
						// so a waiting creator reads a stale count on MySQL REPEATABLE
						// READ and must map the unique index violation to the sentinel.
						err := queuedOrgMutation(t, env, org.Id, func(tx *gorm.DB) error {
							return tx.Create(tc.duplicate).Error
						}, tc.queued)
						if !errors.Is(err, tc.reject) {
							t.Fatalf("queued duplicate creator error = %v, want %v", err, tc.reject)
						}
						rows := accessRaceAudits(t, env, org.Id, tc.action, 1)
						if rows[0].Result != model.ServerAuditResultSuccess {
							t.Fatalf("creator audit = %+v, want only the earlier success", rows[0])
						}
					})
				}
			})
		})
	}
}
