package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"rustdesk-server/api/model"
)

// deleteAccessRaceTarget deletes one fixture row through its GORM model so the
// active dialect quotes reserved identifiers such as groups on MySQL.
func deleteAccessRaceTarget(tx *gorm.DB, table string, id uint) error {
	var value any
	switch table {
	case "groups":
		value = &model.Group{}
	case "device_groups":
		value = &model.DeviceGroup{}
	case "users":
		value = &model.User{}
	case "user_group_rules":
		value = &model.UserGroupRule{}
	case "device_group_grants":
		value = &model.DeviceGroupGrant{}
	default:
		return fmt.Errorf("unsupported access race target table %q", table)
	}
	return tx.Session(&gorm.Session{NewDB: true}).Where("id = ?", id).Delete(value).Error
}

// deleteTargetAfterProbe injects a same-transaction target row deletion right
// after the creator's pre-lock probe, proving post-probe revalidation and write
// suppression before insert. The cross-engine queued test covers a committed
// delete during the organization lock wait.
func deleteTargetAfterProbe(t *testing.T, env *orgUsersServiceEnv, table string, id uint, run func() error) error {
	t.Helper()
	injected := false
	const name = "test:delete_target_after_probe"
	if err := env.db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		if injected || tx.Statement.Table != table {
			return
		}
		injected = true
		if err := deleteAccessRaceTarget(tx, table, id); err != nil {
			t.Errorf("inject delete %s %d: %v", table, id, err)
		}
	}); err != nil {
		t.Fatalf("register target delete callback: %v", err)
	}
	defer func() { _ = env.db.Callback().Query().Remove(name) }()
	err := run()
	if !injected {
		t.Fatalf("target delete on %s was not injected", table)
	}
	return err
}

type accessDeleteScenario struct {
	env             *orgUsersServiceEnv
	name            string
	orgID           uint
	createAction    string
	deleteAction    string
	reject          error
	creator         func() error
	deleter         func() error
	orphan          func() int64
	targetCount     func() int64
	deleteContext   func(bool) string
	after           func(*testing.T, bool)
	directTable     string
	directID        uint
	queued          bool
	probeRevalidate bool
}

func accessDeleteScenarios(t *testing.T, env *orgUsersServiceEnv, op *model.User) []accessDeleteScenario {
	t.Helper()
	access := &AccessService{}
	enabled := model.COMMON_STATUS_ENABLE
	orgGroups := func(name string) (*model.Organization, []model.Group) {
		org := env.createOrg(name, 0)
		groups := organizationDeleteGroups(t, env.db, org.Id)
		if len(groups) != 2 {
			t.Fatalf("%s groups = %d, want 2", name, len(groups))
		}
		return org, groups
	}
	newDeviceGroup := func(org *model.Organization, name string) *model.DeviceGroup {
		dg := &model.DeviceGroup{OrganizationId: org.Id, Name: name}
		if err := env.db.Create(dg).Error; err != nil {
			t.Fatal(err)
		}
		return dg
	}
	count := func(value any, query string, args ...any) func() int64 {
		return func() int64 { return orgUsersCountRows(t, env.db, value, query, args...) }
	}
	counts := func(cleared, rules, grants int) func(bool) string {
		return func(created bool) string {
			n := 0
			if created {
				n = 1
			}
			return fmt.Sprintf("cleared_users=%d removed_rules=%d removed_grants=%d",
				cleared*n, rules*n, grants*n)
		}
	}
	deviceGroupCounts := func(created bool) string {
		n := 0
		if created {
			n = 1
		}
		return fmt.Sprintf("cleared_peers=0 removed_grants=%d", n)
	}
	grantOrphan := func(deviceGroupID, granteeID uint, granteeType model.GranteeType) func() int64 {
		return count(&model.DeviceGroupGrant{},
			"device_group_id = ? AND grantee_type = ? AND grantee_id = ?", deviceGroupID, granteeType, granteeID)
	}
	var out []accessDeleteScenario
	add := func(s accessDeleteScenario) {
		s.env = env
		out = append(out, s)
	}
	addRule := func(name string, del func(*model.Organization, model.Group) error, queued bool) {
		org, groups := orgGroups(name)
		target := groups[0]
		add(accessDeleteScenario{
			name: name, orgID: org.Id,
			createAction: model.ServerAuditActionUserGroupRuleCreate,
			deleteAction: model.ServerAuditActionAccessGroupDelete,
			reject:       gorm.ErrRecordNotFound,
			creator: func() error {
				_, err := access.CreateUserGroupRule(target.Id, groups[1].Id, op)
				return err
			},
			deleter:         func() error { return del(org, target) },
			orphan:          count(&model.UserGroupRule{}, "from_group_id = ? OR to_group_id = ?", target.Id, target.Id),
			targetCount:     count(&model.Group{}, "id = ?", target.Id),
			deleteContext:   counts(0, 1, 0),
			directTable:     "groups",
			directID:        target.Id,
			queued:          queued,
			probeRevalidate: queued,
		})
	}
	addRule("rule vs group DeleteInScope", func(org *model.Organization, target model.Group) error {
		return AllService.GroupService.DeleteInScope(env.scope(org.Id), target.Id, op)
	}, true)
	addRule("rule vs group Delete", func(_ *model.Organization, target model.Group) error {
		return AllService.GroupService.Delete(&target, op)
	}, false)

	org, groups := orgGroups("grant vs group DeleteInScope")
	dg := newDeviceGroup(org, "s6-grant-group")
	target := groups[0]
	add(accessDeleteScenario{
		name: "grant vs group DeleteInScope", orgID: org.Id,
		createAction: model.ServerAuditActionDeviceGroupGrantCreate,
		deleteAction: model.ServerAuditActionAccessGroupDelete,
		reject:       gorm.ErrRecordNotFound,
		creator: func() error {
			_, err := access.CreateDeviceGroupGrant(dg.Id, model.GranteeTypeGroup, target.Id, op)
			return err
		},
		deleter:         func() error { return AllService.GroupService.DeleteInScope(env.scope(org.Id), target.Id, op) },
		orphan:          grantOrphan(dg.Id, target.Id, model.GranteeTypeGroup),
		targetCount:     count(&model.Group{}, "id = ?", target.Id),
		deleteContext:   counts(0, 0, 1),
		directTable:     "groups",
		directID:        target.Id,
		queued:          true,
		probeRevalidate: true,
	})

	addDeviceGroupDelete := func(name string, del func(*model.DeviceGroup) error, queued bool) {
		org, groups := orgGroups(name)
		dg := newDeviceGroup(org, name)
		grantee := groups[0]
		add(accessDeleteScenario{
			name: name, orgID: org.Id,
			createAction: model.ServerAuditActionDeviceGroupGrantCreate,
			deleteAction: model.ServerAuditActionDeviceGroupDelete,
			reject:       gorm.ErrRecordNotFound,
			creator: func() error {
				_, err := access.CreateDeviceGroupGrant(dg.Id, model.GranteeTypeGroup, grantee.Id, op)
				return err
			},
			deleter:         func() error { return del(dg) },
			orphan:          grantOrphan(dg.Id, grantee.Id, model.GranteeTypeGroup),
			targetCount:     count(&model.DeviceGroup{}, "id = ?", dg.Id),
			deleteContext:   deviceGroupCounts,
			directTable:     "device_groups",
			directID:        dg.Id,
			queued:          queued,
			probeRevalidate: queued,
		})
	}
	addDeviceGroupDelete("grant vs device group DeleteInScope", func(dg *model.DeviceGroup) error {
		return AllService.GroupService.DeviceGroupDeleteInScope(env.scope(dg.OrganizationId), dg.Id, op)
	}, true)
	addDeviceGroupDelete("grant vs device group Delete", func(dg *model.DeviceGroup) error {
		return AllService.GroupService.DeviceGroupDelete(dg, op)
	}, false)

	addUserDelete := func(name, username, deleteAction, deleteContext string, del func(*model.User) error, queued bool) {
		org := env.createOrg(name, 0)
		dg := newDeviceGroup(org, name)
		target := env.createUser(username, model.RoleSelfService, org.Id, model.OrgRoleMember, enabled)
		add(accessDeleteScenario{
			name: name, orgID: org.Id,
			createAction: model.ServerAuditActionDeviceGroupGrantCreate,
			deleteAction: deleteAction,
			reject:       gorm.ErrRecordNotFound,
			creator: func() error {
				_, err := access.CreateDeviceGroupGrant(dg.Id, model.GranteeTypeUser, target.Id, op)
				return err
			},
			deleter:         func() error { return del(target) },
			orphan:          grantOrphan(dg.Id, target.Id, model.GranteeTypeUser),
			targetCount:     count(&model.User{}, "id = ?", target.Id),
			deleteContext:   func(bool) string { return deleteContext },
			directTable:     "users",
			directID:        target.Id,
			queued:          queued,
			probeRevalidate: queued,
		})
	}
	addUserDelete("grant vs user DeleteOrgUserAudited", "s6-udel-org-target",
		model.ServerAuditActionOrganizationUserDelete, "mode=delete",
		func(target *model.User) error {
			return DeleteOrgUserAudited(env.db, op.Id, env.scope(target.OrganizationId),
				OrgUserDeleteInput{Id: target.Id, Permanent: true})
		}, true)
	addUserDelete("grant vs user UserService.Delete", "s6-udel-svc-target",
		model.ServerAuditActionUserDelete, "cleared_assignments=0",
		func(target *model.User) error { return AllService.UserService.Delete(target, op) }, false)

	createOrg, createGroups := orgGroups("CreateOrgUserAudited vs group DeleteInScope")
	createGroup := createGroups[1]
	add(accessDeleteScenario{
		name: "CreateOrgUserAudited vs group DeleteInScope", orgID: createOrg.Id,
		createAction: model.ServerAuditActionOrganizationUserCreate,
		deleteAction: model.ServerAuditActionAccessGroupDelete,
		reject:       ErrOrgUserGroupInvalid,
		creator: func() error {
			_, err := CreateOrgUserAudited(env.db, op.Id, env.scope(createOrg.Id), OrgUserCreateInput{
				Username: "s6-assign-created", GroupId: createGroup.Id,
			})
			return err
		},
		deleter: func() error {
			return AllService.GroupService.DeleteInScope(env.scope(createOrg.Id), createGroup.Id, op)
		},
		orphan:        count(&model.User{}, "organization_id = ? AND group_id = ?", createOrg.Id, createGroup.Id),
		targetCount:   count(&model.Group{}, "id = ?", createGroup.Id),
		deleteContext: counts(1, 0, 0),
		directTable:   "groups",
		directID:      createGroup.Id,
		queued:        true,
		after: func(t *testing.T, created bool) {
			want := int64(0)
			if created {
				want = 1
			}
			if got := env.userCount("s6-assign-created"); got != want {
				t.Fatalf("created assignment users = %d, want %d", got, want)
			}
			if created {
				var stored model.User
				if err := env.db.Where("username = ?", "s6-assign-created").First(&stored).Error; err != nil || stored.GroupId != 0 {
					t.Fatalf("created assignment user = %+v err=%v", stored, err)
				}
			}
		},
	})

	updateOrg, updateGroups := orgGroups("UpdateOrgUserAudited vs group DeleteInScope")
	updateGroup := updateGroups[1]
	updateTarget := env.createUser("s6-assign-update", model.RoleSelfService, updateOrg.Id, model.OrgRoleMember, enabled)
	add(accessDeleteScenario{
		name: "UpdateOrgUserAudited vs group DeleteInScope", orgID: updateOrg.Id,
		createAction: model.ServerAuditActionOrganizationUserUpdate,
		deleteAction: model.ServerAuditActionAccessGroupDelete,
		reject:       ErrOrgUserGroupInvalid,
		creator: func() error {
			_, err := UpdateOrgUserAudited(env.db, op.Id, env.scope(updateOrg.Id), OrgUserUpdateInput{
				Id: updateTarget.Id, GroupId: uintPtr(updateGroup.Id),
			})
			return err
		},
		deleter: func() error {
			return AllService.GroupService.DeleteInScope(env.scope(updateOrg.Id), updateGroup.Id, op)
		},
		orphan:        count(&model.User{}, "organization_id = ? AND group_id = ?", updateOrg.Id, updateGroup.Id),
		targetCount:   count(&model.Group{}, "id = ?", updateGroup.Id),
		deleteContext: counts(1, 0, 0),
		directTable:   "groups",
		directID:      updateGroup.Id,
		queued:        true,
		after: func(t *testing.T, _ bool) {
			var stored model.User
			if err := env.db.First(&stored, updateTarget.Id).Error; err != nil || stored.GroupId != 0 {
				t.Fatalf("updated assignment user = %+v err=%v", stored, err)
			}
		},
	})
	return out
}

func (s accessDeleteScenario) verify(t *testing.T, creatorErr, deleterErr error) {
	t.Helper()
	created := accessRaceCreatorOK(t, creatorErr, deleterErr, s.reject)
	if got := s.orphan(); got != 0 {
		t.Fatalf("%s orphan rows = %d", s.name, got)
	}
	if got := s.targetCount(); got != 0 {
		t.Fatalf("%s target rows = %d", s.name, got)
	}
	want := 0
	if created {
		want = 1
	}
	accessRaceAudits(t, s.env, s.orgID, s.createAction, want)
	accessRaceAuditContext(t, s.env, s.orgID, s.deleteAction, s.deleteContext(created))
	if s.after != nil {
		s.after(t, created)
	}
}

func (s accessDeleteScenario) assertRejected(t *testing.T, creatorErr error, targetDeleted bool) {
	t.Helper()
	if !errors.Is(creatorErr, s.reject) {
		t.Fatalf("%s creator error = %v, want %v", s.name, creatorErr, s.reject)
	}
	if got := s.orphan(); got != 0 {
		t.Fatalf("%s orphan rows = %d", s.name, got)
	}
	wantTargets := int64(1)
	if targetDeleted {
		wantTargets = 0
	}
	if got := s.targetCount(); got != wantTargets {
		t.Fatalf("%s target rows = %d, want %d", s.name, got, wantTargets)
	}
	accessRaceAudits(t, s.env, s.orgID, s.createAction, 0)
	if s.after != nil {
		s.after(t, false)
	}
}

func TestAccessCreatorsRevalidateReferencedTargets(t *testing.T) {
	env := newAccessLockEnv(t, openOrgUsersSQLite(t, ":memory:", 1))
	enableOrgInvariantFlag(env)
	op := env.createUser("revalidate-operator", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	for _, sc := range accessDeleteScenarios(t, env, op) {
		if !sc.probeRevalidate {
			continue
		}
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			err := deleteTargetAfterProbe(t, env, sc.directTable, sc.directID, sc.creator)
			sc.assertRejected(t, err, false)
		})
	}
}

func TestGroupDeleteLocksOrganizationAgainstOutOfBandDelete(t *testing.T) {
	env := newAccessLockEnv(t, openOrgUsersSQLite(t, ":memory:", 1))
	enableOrgInvariantFlag(env)
	operator := env.createUser("access-lock-group-delete",
		model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	org := env.createOrg("Lock Group Delete Org", 0)
	groups := organizationDeleteGroups(t, env.db, org.Id)
	if err := env.db.Delete(&model.Organization{}, org.Id).Error; err != nil {
		t.Fatalf("direct organization delete: %v", err)
	}
	for _, run := range []struct {
		name   string
		delete func() error
	}{
		{"DeleteInScope", func() error { return AllService.GroupService.DeleteInScope(env.scope(org.Id), groups[0].Id, operator) }},
		{"Delete", func() error { return AllService.GroupService.Delete(&groups[1], operator) }},
	} {
		if err := run.delete(); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("%s error = %v, want gorm.ErrRecordNotFound", run.name, err)
		}
	}
	if got := orgUsersCountRows(t, env.db, &model.Group{}, "organization_id = ?", org.Id); got != 2 {
		t.Fatalf("groups after rejected deletes = %d, want 2", got)
	}
	if got := orgUsersCountRows(t, env.db, &model.ServerAudit{},
		"action = ?", model.ServerAuditActionAccessGroupDelete); got != 0 {
		t.Fatalf("rejected deletes audits = %d, want 0", got)
	}
}

func queuedOrgMutation(t *testing.T, env *orgUsersServiceEnv, orgID uint, mutate func(*gorm.DB) error, run func() error) error {
	t.Helper()
	lockHeld := make(chan struct{})
	release := make(chan struct{})
	released := make(chan struct{})
	go func() {
		defer close(released)
		if err := env.db.Transaction(func(tx *gorm.DB) error {
			var locked model.Organization
			if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
				First(&locked, orgID).Error; err != nil {
				return err
			}
			if err := mutate(tx); err != nil {
				return err
			}
			close(lockHeld)
			<-release
			return nil
		}); err != nil {
			t.Errorf("queued organization holder: %v", err)
		}
	}()
	select {
	case <-lockHeld:
	case <-time.After(5 * time.Second):
		t.Fatal("queued holder did not acquire the organization lock")
	}
	result := make(chan error, 1)
	go func() { result <- run() }()
	select {
	case err := <-result:
		close(release)
		<-released
		t.Fatalf("queued operation completed before the organization lock was released: %v", err)
		return nil
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	<-released
	select {
	case err := <-result:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("queued operation did not finish")
		return nil
	}
}

func TestQueuedAccessDeleteSerialization(t *testing.T) {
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
			op := env.createUser("queued-access-operator",
				model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			for _, sc := range accessDeleteScenarios(t, env, op) {
				if !sc.queued {
					continue
				}
				sc := sc
				t.Run(sc.name, func(t *testing.T) {
					err := queuedOrgMutation(t, env, sc.orgID,
						func(tx *gorm.DB) error {
							return deleteAccessRaceTarget(tx, sc.directTable, sc.directID)
						},
						sc.creator)
					sc.assertRejected(t, err, true)
				})
			}

			t.Run("group delete waits for organization lock", func(t *testing.T) {
				org := env.createOrg("Queued Group Delete Wait", 0)
				groups := organizationDeleteGroups(t, env.db, org.Id)
				err := queuedOrgMutation(t, env, org.Id,
					func(tx *gorm.DB) error {
						return tx.Model(&model.Organization{}).Where("id = ?", org.Id).
							Update("name", "queued-org-update").Error
					},
					func() error {
						return AllService.GroupService.DeleteInScope(env.scope(org.Id), groups[0].Id, op)
					})
				if err != nil {
					t.Fatalf("queued group delete error = %v", err)
				}
				if got := orgUsersCountRows(t, env.db, &model.Group{}, "id = ?", groups[0].Id); got != 0 {
					t.Fatalf("deleted group rows = %d", got)
				}
				audits := env.auditRows(org.Id, model.ServerAuditActionAccessGroupDelete)
				if len(audits) != 1 || audits[0].ObjectId != uintString(groups[0].Id) ||
					!strings.Contains(audits[0].Context, "cleared_users=0 removed_rules=0 removed_grants=0") {
					t.Fatalf("group delete audits = %+v", audits)
				}
			})
		})
	}
}

func accessRaceCreatorOK(t *testing.T, creatorErr, deleterErr error, wantReject error) bool {
	t.Helper()
	if deleterErr != nil {
		t.Fatalf("deleter error = %v", deleterErr)
	}
	if creatorErr == nil {
		return true
	}
	if !errors.Is(creatorErr, wantReject) {
		t.Fatalf("creator error = %v, want nil or %v", creatorErr, wantReject)
	}
	return false
}

func accessRaceAudits(t *testing.T, env *orgUsersServiceEnv, orgID uint, action string, want int) []model.ServerAudit {
	t.Helper()
	rows := env.auditRows(orgID, action)
	if len(rows) != want {
		t.Fatalf("%s audits = %d, want %d", action, len(rows), want)
	}
	return rows
}

func accessRaceAuditContext(t *testing.T, env *orgUsersServiceEnv, orgID uint, action, want string) {
	t.Helper()
	rows := accessRaceAudits(t, env, orgID, action, 1)
	if rows[0].Result != model.ServerAuditResultSuccess || !strings.Contains(rows[0].Context, want) {
		t.Fatalf("%s audit = %+v, want success with %q", action, rows[0], want)
	}
}

func TestStage6AccessDeleteRaceAcrossEngines(t *testing.T) {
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
			op := env.createUser("s6-access-operator",
				model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			for _, sc := range accessDeleteScenarios(t, env, op) {
				sc := sc
				t.Run(sc.name, func(t *testing.T) {
					errs := runStage6Race(t, 15*time.Second, sc.creator, sc.deleter)
					sc.verify(t, errs[0], errs[1])
				})
			}
		})
	}
}

func TestAccessCreatorThenDeleteCleansUp(t *testing.T) {
	env := newAccessLockEnv(t, openOrgUsersSQLite(t, ":memory:", 1))
	enableOrgInvariantFlag(env)
	op := env.createUser("cleanup-access-operator",
		model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	for _, sc := range accessDeleteScenarios(t, env, op) {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			if err := sc.creator(); err != nil {
				t.Fatalf("creator first: %v", err)
			}
			if err := sc.deleter(); err != nil {
				t.Fatalf("deleter second: %v", err)
			}
			sc.verify(t, nil, nil)
		})
	}
}
