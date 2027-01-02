package service

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func legacyAdminGroupUpdate(id, groupID uint, marker string) error {
	email := marker + "@example.com"
	nickname := marker
	remark := marker + " remark"
	return AllService.UserService.UpdateAdmin(&model.User{
		IdModel: model.IdModel{Id: id}, GroupId: groupID,
	}, &email, &nickname, &remark)
}

func requireLegacyAdminUpdateUnchanged(t *testing.T, env *orgUsersServiceEnv, id uint, before model.User) {
	t.Helper()
	after := promotionLoadUser(t, env, id)
	if after.Username != before.Username || after.Email != before.Email ||
		after.Nickname != before.Nickname || after.Remark != before.Remark ||
		after.GroupId != before.GroupId || after.Role != before.Role ||
		after.Status != before.Status || after.OrganizationId != before.OrganizationId ||
		after.OrgRole != before.OrgRole {
		t.Fatalf("rejected admin group update changed user: before=%+v after=%+v", before, after)
	}
}

func TestUpdateAdminValidatesGroupFlagOff(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	group := &model.Group{Name: "Legacy Existing Group", Type: model.GroupTypeShare}
	if err := env.db.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	target := env.createUser("legacy-group-target", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)

	before := promotionLoadUser(t, env, target.Id)
	if err := legacyAdminGroupUpdate(target.Id, 999999, "flagoff-missing"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("flag-off nonexistent group error = %v, want gorm.ErrRecordNotFound", err)
	}
	requireLegacyAdminUpdateUnchanged(t, env, target.Id, before)

	if err := legacyAdminGroupUpdate(target.Id, group.Id, "flagoff-existing"); err != nil {
		t.Fatalf("flag-off existing group update: %v", err)
	}
	stored := promotionLoadUser(t, env, target.Id)
	if stored.GroupId != group.Id || stored.Nickname != "flagoff-existing" {
		t.Fatalf("flag-off existing group update stored = %+v", stored)
	}
	omitted := "flagoff-omitted"
	if err := AllService.UserService.UpdateAdmin(&model.User{IdModel: target.IdModel}, nil, &omitted, nil); err != nil {
		t.Fatalf("flag-off omitted group update: %v", err)
	}
	stored = promotionLoadUser(t, env, target.Id)
	if stored.GroupId != group.Id || stored.Nickname != omitted {
		t.Fatalf("flag-off omitted group changed group_id: %+v", stored)
	}
}

func TestUpdateAdminValidatesGroupFlagOn(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	enableOrgInvariantFlag(env)
	orgA := env.createOrg("Group Validation Org A", 0)
	orgB := env.createOrg("Group Validation Org B", 0)
	groupsA := organizationDeleteGroups(t, env.db, orgA.Id)
	groupsB := organizationDeleteGroups(t, env.db, orgB.Id)
	if len(groupsA) != 2 || len(groupsB) != 2 {
		t.Fatalf("groups A=%+v B=%+v, want two each", groupsA, groupsB)
	}
	orgZero := &model.Group{Name: "Legacy Org Zero Group", Type: model.GroupTypeShare}
	if err := env.db.Create(orgZero).Error; err != nil {
		t.Fatal(err)
	}
	member := env.createUser("group-validation-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	if err := legacyAdminGroupUpdate(member.Id, groupsA[0].Id, "member-default-group"); err != nil {
		t.Fatalf("flag-on same-organization default group update: %v", err)
	}
	stored := promotionLoadUser(t, env, member.Id)
	if stored.GroupId != groupsA[0].Id || stored.OrganizationId != orgA.Id {
		t.Fatalf("flag-on default group update stored = %+v", stored)
	}

	before := promotionLoadUser(t, env, member.Id)
	for _, tc := range []struct {
		name    string
		marker  string
		groupID uint
		wantErr error
	}{
		{"nonexistent", "member-missing", 999999, gorm.ErrRecordNotFound},
		{"foreign organization", "member-foreign", groupsB[0].Id, ErrOrgUserGroupInvalid},
		{"organization zero", "member-org-zero", orgZero.Id, ErrOrgUserGroupInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := legacyAdminGroupUpdate(member.Id, tc.groupID, tc.marker); !errors.Is(err, tc.wantErr) {
				t.Fatalf("flag-on %s group error = %v, want %v", tc.name, err, tc.wantErr)
			}
			requireLegacyAdminUpdateUnchanged(t, env, member.Id, before)
		})
	}
}

func TestUpdateAdminValidatesGroupGlobalStaffAndPromotion(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	enableOrgInvariantFlag(env)
	orgA := env.createOrg("Staff Group Org A", 0)
	orgB := env.createOrg("Staff Group Org B", 0)
	groupsA := organizationDeleteGroups(t, env.db, orgA.Id)
	groupsB := organizationDeleteGroups(t, env.db, orgB.Id)
	if len(groupsA) != 2 || len(groupsB) != 2 {
		t.Fatalf("groups A=%+v B=%+v, want two each", groupsA, groupsB)
	}
	actor := env.createUser("staff-group-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	staff := env.createUser("global-staff-group-target", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	if err := env.db.Model(&model.User{}).Where("id = ?", staff.Id).
		Update("group_id", groupsA[1].Id).Error; err != nil {
		t.Fatal(err)
	}

	if err := legacyAdminGroupUpdate(staff.Id, groupsB[0].Id, "staff-existing-org-group"); err != nil {
		t.Fatalf("global staff existing organization group update: %v", err)
	}
	stored := promotionLoadUser(t, env, staff.Id)
	if stored.GroupId != groupsB[0].Id || stored.OrganizationId != 0 || stored.Role != model.RoleOperator {
		t.Fatalf("global staff existing org group stored = %+v", stored)
	}

	before := promotionLoadUser(t, env, staff.Id)
	if err := legacyAdminGroupUpdate(staff.Id, 999999, "staff-missing-group"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("global staff nonexistent group error = %v, want gorm.ErrRecordNotFound", err)
	}
	requireLegacyAdminUpdateUnchanged(t, env, staff.Id, before)

	member, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(orgA.Id), OrgUserCreateInput{
		Username: "promoted-group-member", GroupId: groupsA[0].Id,
	})
	if err != nil {
		t.Fatalf("create promotion member: %v", err)
	}
	memberBefore := promotionLoadUser(t, env, member.Id)
	if err := AllService.UserService.UpdateAdmin(&model.User{
		IdModel: member.IdModel, Role: model.RoleOperator, GroupId: groupsB[0].Id,
	}, nil, nil, nil); !errors.Is(err, ErrOrgUserGroupInvalid) {
		t.Fatalf("member promotion with foreign group error = %v, want ErrOrgUserGroupInvalid", err)
	}
	requireLegacyAdminUpdateUnchanged(t, env, member.Id, memberBefore)
	if err := AllService.UserService.UpdateAdmin(&model.User{
		IdModel: member.IdModel, Role: model.RoleOperator,
	}, nil, nil, nil); err != nil {
		t.Fatalf("promote member preserving group: %v", err)
	}
	promoted := promotionLoadUser(t, env, member.Id)
	if promoted.Role != model.RoleOperator || promoted.OrganizationId != 0 ||
		promoted.OrgRole != "" || promoted.GroupId != groupsA[0].Id {
		t.Fatalf("promoted member = role=%s organization_id=%d org_role=%q group_id=%d, want operator/0/''/%d",
			promoted.Role, promoted.OrganizationId, promoted.OrgRole, promoted.GroupId, groupsA[0].Id)
	}
}

func TestUpdateAdminResolvesGroupOrganizationOutsideTransaction(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	enableOrgInvariantFlag(env)
	org := env.createOrg("Group Query Order Org", 0)
	groups := organizationDeleteGroups(t, env.db, org.Id)
	member := env.createUser("group-query-order", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)

	type tracedQuery struct {
		table  string
		locked bool
		inTx   bool
	}
	var queries []tracedQuery
	const callbackName = "test:797_trace_group_query_order"
	if err := env.db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement == nil {
			return
		}
		_, locked := tx.Statement.Clauses["FOR"]
		_, inTx := tx.Statement.ConnPool.(gorm.TxCommitter)
		queries = append(queries, tracedQuery{table: tx.Statement.Table, locked: locked, inTx: inTx})
	}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = env.db.Callback().Query().Remove(callbackName) }()

	if err := legacyAdminGroupUpdate(member.Id, groups[1].Id, "query-order"); err != nil {
		t.Fatalf("group update: %v", err)
	}
	orgLockSeen := false
	for _, q := range queries {
		if !q.inTx {
			continue
		}
		if q.table == "organizations" && q.locked {
			orgLockSeen = true
			continue
		}
		if q.table == "groups" {
			if !orgLockSeen || !q.locked {
				t.Fatalf("group query ran before locked organization read: %+v (all=%+v)", q, queries)
			}
			return
		}
	}
	t.Fatal("group validation ran no locked query inside the update transaction")
}

func TestUpdateAdminValidatesGroupUnderOrganizationLock(t *testing.T) {
	env := newOrgUsersFileEnv(t)
	enableOrgInvariantFlag(env)
	org := env.createOrg("Group Lock Org", 0)
	groups := organizationDeleteGroups(t, env.db, org.Id)
	member := env.createUser("group-lock-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	staff := env.createUser("group-lock-staff", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	for _, user := range []*model.User{member, staff} {
		if err := env.db.Model(&model.User{}).Where("id = ?", user.Id).
			Update("group_id", groups[0].Id).Error; err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, marker string
		target       *model.User
	}{
		{"organization member", "queued-member", member},
		{"global staff", "queued-staff", staff},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			targetGroup := env.addOrgGroup(org.Id, "queued-delete-"+tc.marker)
			before := promotionLoadUser(t, env, tc.target.Id)
			err := queuedOrgMutation(t, env, org.Id,
				func(tx *gorm.DB) error {
					return tx.Where("id = ?", targetGroup.Id).Delete(&model.Group{}).Error
				},
				func() error {
					return legacyAdminGroupUpdate(tc.target.Id, targetGroup.Id, tc.marker)
				})
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("%s queued update error = %v, want gorm.ErrRecordNotFound", tc.name, err)
			}
			requireLegacyAdminUpdateUnchanged(t, env, tc.target.Id, before)
			if got := orgUsersCountRows(t, env.db, &model.Group{}, "id = ?", targetGroup.Id); got != 0 {
				t.Fatalf("%s target group rows = %d, want deleted", tc.name, got)
			}
		})
	}
}

func TestUpdateAdminValidatesGroupAgainstConcurrentDeleteAcrossEngines(t *testing.T) {
	for _, spec := range orgUsersCrossEngines() {
		spec := spec
		t.Run(spec.name, func(t *testing.T) {
			db, ok := openOrgUsersEngine(t, spec)
			if !ok {
				t.Skip("external test database not configured")
			}
			stage6EnsureUserGroupRuleTable(t, db)
			env := newOrgUsersServiceEnv(t, db)
			enableOrgInvariantFlag(env)
			operator := env.createUser("group-race-operator", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			org := env.createOrg("Group Race Org", 0)
			member := env.createUser("group-race-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			staff := env.createUser("group-race-staff", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)

			for _, tc := range []struct {
				name, marker string
				target       *model.User
			}{
				{"organization member", "race-member", member},
				{"global staff", "race-staff", staff},
			} {
				tc := tc
				t.Run(tc.name, func(t *testing.T) {
					targetGroup := env.addOrgGroup(org.Id, tc.marker)
					errs := runStage6Race(t, 15*time.Second,
						func() error {
							return legacyAdminGroupUpdate(tc.target.Id, targetGroup.Id, tc.marker)
						},
						func() error {
							return AllService.GroupService.DeleteInScope(env.scope(org.Id), targetGroup.Id, operator)
						},
					)
					updateErr, deleteErr := errs[0], errs[1]
					if deleteErr != nil {
						t.Fatalf("%s group delete error = %v", tc.name, deleteErr)
					}
					if updateErr != nil && !errors.Is(updateErr, gorm.ErrRecordNotFound) {
						t.Fatalf("%s update error = %v, want nil or gorm.ErrRecordNotFound", tc.name, updateErr)
					}
					if got := orgUsersCountRows(t, db, &model.Group{}, "id = ?", targetGroup.Id); got != 0 {
						t.Fatalf("%s group rows = %d, want deleted", tc.name, got)
					}
					stored := loadUser(t, db, tc.target.Id)
					if stored.GroupId != 0 {
						t.Fatalf("%s dangling group_id = %d after group delete", tc.name, stored.GroupId)
					}
				})
			}
		})
	}
}
