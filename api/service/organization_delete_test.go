package service

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newOrganizationDeleteServiceEnv(t *testing.T) (*orgUsersServiceEnv, *model.User) {
	t.Helper()
	env := newOrgUsersMemoryEnv(t)
	if err := env.db.AutoMigrate(&model.UserGroupRule{}, &model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate organization delete tables: %v", err)
	}
	actor := env.createUser("delete-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	return env, actor
}

func organizationDeleteGroups(t *testing.T, db *gorm.DB, orgID uint) []model.Group {
	t.Helper()
	var groups []model.Group
	if err := db.Where("organization_id = ?", orgID).Order("id asc").Find(&groups).Error; err != nil {
		t.Fatalf("load organization groups: %v", err)
	}
	return groups
}

func disableOrganizationForDelete(t *testing.T, db *gorm.DB, id uint) {
	t.Helper()
	if err := db.Model(&model.Organization{}).Where("id = ?", id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatalf("disable organization: %v", err)
	}
}

func TestDeleteOrganizationAuditedSuccessCleanupAuditAndHistory(t *testing.T) {
	env, actor := newOrganizationDeleteServiceEnv(t)
	defaultOrg := env.createOrg("Default Org", 0)
	other := env.createOrg("Other Org", 0)
	target := env.createOrg("Target Org", 0)
	disableOrganizationForDelete(t, env.db, target.Id)
	otherGroups := organizationDeleteGroups(t, env.db, other.Id)
	targetGroups := organizationDeleteGroups(t, env.db, target.Id)
	if len(otherGroups) != 2 || len(targetGroups) != 2 ||
		targetGroups[0].Type != model.GroupTypeDefault || targetGroups[1].Type != model.GroupTypeShare {
		t.Fatalf("groups other=%+v target=%+v", otherGroups, targetGroups)
	}

	rules := []*model.UserGroupRule{
		{FromGroupId: targetGroups[0].Id, ToGroupId: otherGroups[0].Id},
		{FromGroupId: otherGroups[0].Id, ToGroupId: targetGroups[1].Id},
		{FromGroupId: otherGroups[0].Id, ToGroupId: otherGroups[1].Id},
	}
	deviceGroup := &model.DeviceGroup{OrganizationId: other.Id, Name: "Other Devices"}
	if err := env.db.Create(deviceGroup).Error; err != nil {
		t.Fatal(err)
	}
	grants := []*model.DeviceGroupGrant{
		{DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: targetGroups[0].Id},
		{DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: targetGroups[1].Id},
		{DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: otherGroups[0].Id},
		{DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeUser, GranteeId: targetGroups[0].Id},
	}
	loginLog := &model.LoginLog{
		OrganizationId: target.Id, UserId: actor.Id, Client: model.LoginLogClientWebAdmin,
		Type: model.LoginLogTypeAccount, Ip: "127.0.0.1",
	}
	auditConn := &model.AuditConn{
		OrganizationId: target.Id, Action: model.AuditActionNew, ConnId: 7,
		PeerId: "peer-history", Uuid: "uuid-history",
	}
	auditFile := &model.AuditFile{
		OrganizationId: target.Id, Path: "/history", Info: "[]",
		PeerId: "peer-history", Uuid: "uuid-history",
	}
	historicAudit := &model.ServerAudit{
		OrganizationId: target.Id, OperatorUserId: actor.Id, OperatorName: actor.Username,
		Action: model.ServerAuditActionPeerDelete, ObjectId: "history",
		Result: model.ServerAuditResultSuccess, Context: "scope=history",
	}
	rows := []any{loginLog, auditConn, auditFile, historicAudit}
	for _, rule := range rules {
		rows = append(rows, rule)
	}
	for _, grant := range grants {
		rows = append(rows, grant)
	}
	for _, row := range rows {
		if err := env.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	if err := DeleteOrganizationAudited(env.db, actor, target.Id); err != nil {
		t.Fatalf("DeleteOrganizationAudited: %v", err)
	}

	if err := env.db.First(&model.Organization{}, target.Id).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("deleted organization load error = %v", err)
	}
	if orgUsersCountRows(t, env.db, &model.Group{}, "organization_id = ?", target.Id) != 0 ||
		len(organizationDeleteGroups(t, env.db, other.Id)) != 2 ||
		len(organizationDeleteGroups(t, env.db, defaultOrg.Id)) != 2 {
		t.Fatal("organization group deletion or preservation failed")
	}
	for _, rule := range rules[:2] {
		if orgUsersCountRows(t, env.db, &model.UserGroupRule{}, "id = ?", rule.Id) != 0 {
			t.Fatalf("referencing rule %d remains", rule.Id)
		}
	}
	if orgUsersCountRows(t, env.db, &model.UserGroupRule{}, "id = ?", rules[2].Id) != 1 {
		t.Fatal("unrelated rule removed")
	}
	for _, grant := range grants[:2] {
		if orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{}, "id = ?", grant.Id) != 0 {
			t.Fatalf("group grant %d remains", grant.Id)
		}
	}
	for _, grant := range grants[2:] {
		if orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{}, "id = ?", grant.Id) != 1 {
			t.Fatalf("preserved grant %d removed", grant.Id)
		}
	}
	for _, retained := range []struct {
		name  string
		value any
		id    uint
	}{
		{"login log", &model.LoginLog{}, loginLog.Id},
		{"audit conn", &model.AuditConn{}, auditConn.Id},
		{"audit file", &model.AuditFile{}, auditFile.Id},
		{"server audit", &model.ServerAudit{}, historicAudit.Id},
	} {
		if orgUsersCountRows(t, env.db, retained.value, "id = ? AND organization_id = ?", retained.id, target.Id) != 1 {
			t.Fatalf("retained %s missing", retained.name)
		}
	}
	audits := env.auditRows(0, model.ServerAuditActionOrganizationDelete)
	if len(audits) != 1 {
		t.Fatalf("organization delete audits = %+v, want 1 row", audits)
	}
	audit := audits[0]
	if audit.OrganizationId != 0 || audit.ObjectId != uintString(target.Id) ||
		audit.OperatorUserId != actor.Id || audit.OperatorName != actor.Username ||
		audit.Result != model.ServerAuditResultSuccess ||
		audit.Context != "cleared_users=0 deleted_groups=2 removed_rules=2 removed_grants=2" {
		t.Fatalf("organization delete audit = %+v", audit)
	}
}

func TestDeleteOrganizationAuditedClearsUserGroupReferences(t *testing.T) {
	env, actor := newOrganizationDeleteServiceEnv(t)
	enableOrgInvariantFlag(env)
	defaultOrg := env.createOrg("Default Org", 0)
	other := env.createOrg("Other Org", 0)
	target := env.createOrg("Target Org", 0)
	targetGroups := organizationDeleteGroups(t, env.db, target.Id)
	otherGroups := organizationDeleteGroups(t, env.db, other.Id)
	if len(targetGroups) != 2 || len(otherGroups) != 2 {
		t.Fatalf("groups target=%+v other=%+v", targetGroups, otherGroups)
	}

	member, err := CreateOrgUserAudited(env.db, actor.Id, env.scope(target.Id), OrgUserCreateInput{
		Username: "promoted-member", GroupId: targetGroups[0].Id,
	})
	if err != nil {
		t.Fatalf("create org member: %v", err)
	}
	if err := AllService.UserService.UpdateAdmin(&model.User{
		IdModel: member.IdModel, Role: model.RoleOperator,
	}, nil, nil, nil); err != nil {
		t.Fatalf("promote org member: %v", err)
	}
	promoted := promotionLoadUser(t, env, member.Id)
	if promoted.Role != model.RoleOperator || promoted.OrganizationId != 0 || promoted.OrgRole != "" ||
		promoted.GroupId != targetGroups[0].Id {
		t.Fatalf("promoted member = role=%s organization_id=%d org_role=%q group_id=%d, want operator/0/''/%d",
			promoted.Role, promoted.OrganizationId, promoted.OrgRole, promoted.GroupId, targetGroups[0].Id)
	}

	crossOrg := env.createUser("cross-org-holder", model.RoleSelfService, other.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	globalStaff := env.createUser("global-staff-holder", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	unrelated := env.createUser("unrelated-holder", model.RoleSelfService, other.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	for _, update := range []struct {
		user    *model.User
		groupID uint
	}{
		{crossOrg, targetGroups[1].Id},
		{globalStaff, targetGroups[0].Id},
		{unrelated, otherGroups[0].Id},
	} {
		if err := env.db.Model(&model.User{}).Where("id = ?", update.user.Id).
			Update("group_id", update.groupID).Error; err != nil {
			t.Fatal(err)
		}
	}
	rule := &model.UserGroupRule{FromGroupId: targetGroups[0].Id, ToGroupId: otherGroups[0].Id}
	unrelatedRule := &model.UserGroupRule{FromGroupId: otherGroups[0].Id, ToGroupId: otherGroups[1].Id}
	deviceGroup := &model.DeviceGroup{OrganizationId: other.Id, Name: "Other Devices"}
	if err := env.db.Create(deviceGroup).Error; err != nil {
		t.Fatal(err)
	}
	grant := &model.DeviceGroupGrant{
		DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: targetGroups[0].Id,
	}
	unrelatedGrant := &model.DeviceGroupGrant{
		DeviceGroupId: deviceGroup.Id, GranteeType: model.GranteeTypeGroup, GranteeId: otherGroups[0].Id,
	}
	for _, row := range []any{rule, unrelatedRule, grant, unrelatedGrant} {
		if err := env.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	disableOrganizationForDelete(t, env.db, target.Id)

	if err := DeleteOrganizationAudited(env.db, actor, target.Id); err != nil {
		t.Fatalf("DeleteOrganizationAudited: %v", err)
	}

	groupIDs := []uint{targetGroups[0].Id, targetGroups[1].Id}
	if got := orgUsersCountRows(t, env.db, &model.User{}, "group_id IN ?", groupIDs); got != 0 {
		t.Fatalf("remaining users with deleted group ids = %d, want 0", got)
	}
	for _, id := range []uint{member.Id, crossOrg.Id, globalStaff.Id} {
		if stored := promotionLoadUser(t, env, id); stored.GroupId != 0 {
			t.Fatalf("user %d group_id = %d, want 0", id, stored.GroupId)
		}
	}
	if stored := promotionLoadUser(t, env, unrelated.Id); stored.GroupId != otherGroups[0].Id {
		t.Fatalf("unrelated user group_id = %d, want %d", stored.GroupId, otherGroups[0].Id)
	}
	if got := len(organizationDeleteGroups(t, env.db, other.Id)); got != 2 {
		t.Fatalf("other organization groups = %d, want 2", got)
	}
	if got := len(organizationDeleteGroups(t, env.db, defaultOrg.Id)); got != 2 {
		t.Fatalf("default organization groups = %d, want 2", got)
	}
	if orgUsersCountRows(t, env.db, &model.UserGroupRule{}, "id = ?", rule.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.UserGroupRule{}, "id = ?", unrelatedRule.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{}, "id = ?", grant.Id) != 0 ||
		orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{}, "id = ?", unrelatedGrant.Id) != 1 {
		t.Fatal("target rules/grants cleanup or unrelated preservation failed")
	}
	audits := env.auditRows(0, model.ServerAuditActionOrganizationDelete)
	if len(audits) != 1 ||
		audits[0].Context != "cleared_users=3 deleted_groups=2 removed_rules=1 removed_grants=1" {
		t.Fatalf("organization delete audits = %+v", audits)
	}
}

func TestStage6OrgDeleteClearsUserGroupsAcrossEngines(t *testing.T) {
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
			env.createOrg("Default Org", 0)
			other := env.createOrg("Other Org", 0)
			target := env.createOrg("Target Org", 0)
			targetGroups := organizationDeleteGroups(t, db, target.Id)
			otherGroups := organizationDeleteGroups(t, db, other.Id)
			if len(targetGroups) != 2 || len(otherGroups) != 2 {
				t.Fatalf("groups target=%+v other=%+v", targetGroups, otherGroups)
			}
			actor := env.createUser("delete-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			crossOrg := env.createUser("cross-org-holder", model.RoleSelfService, other.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			globalStaff := env.createUser("global-staff-holder", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
			unrelated := env.createUser("unrelated-holder", model.RoleSelfService, other.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
			for _, update := range []struct {
				user    *model.User
				groupID uint
			}{
				{crossOrg, targetGroups[1].Id},
				{globalStaff, targetGroups[0].Id},
				{unrelated, otherGroups[0].Id},
			} {
				if err := db.Model(&model.User{}).Where("id = ?", update.user.Id).
					Update("group_id", update.groupID).Error; err != nil {
					t.Fatal(err)
				}
			}
			rule := &model.UserGroupRule{FromGroupId: targetGroups[0].Id, ToGroupId: otherGroups[0].Id}
			if err := db.Create(rule).Error; err != nil {
				t.Fatal(err)
			}
			disableOrganizationForDelete(t, db, target.Id)

			if err := DeleteOrganizationAudited(db, actor, target.Id); err != nil {
				t.Fatalf("DeleteOrganizationAudited: %v", err)
			}
			if got := orgUsersCountRows(t, db, &model.User{}, "group_id IN ?",
				[]uint{targetGroups[0].Id, targetGroups[1].Id}); got != 0 {
				t.Fatalf("remaining users with deleted group ids = %d, want 0", got)
			}
			if stored := promotionLoadUser(t, env, unrelated.Id); stored.GroupId != otherGroups[0].Id {
				t.Fatalf("unrelated user group_id = %d, want %d", stored.GroupId, otherGroups[0].Id)
			}
			if got := orgUsersCountRows(t, db, &model.Group{}, "organization_id = ?", target.Id); got != 0 {
				t.Fatalf("deleted organization groups = %d, want 0", got)
			}
			if got := orgUsersCountRows(t, db, &model.UserGroupRule{}, "id = ?", rule.Id); got != 0 {
				t.Fatalf("deleted organization rules = %d, want 0", got)
			}
			audits := env.auditRows(0, model.ServerAuditActionOrganizationDelete)
			if len(audits) != 1 ||
				audits[0].Context != "cleared_users=2 deleted_groups=2 removed_rules=1 removed_grants=0" {
				t.Fatalf("organization delete audits = %+v", audits)
			}
		})
	}
}

func TestDisableDefaultOrganizationAuditedAllowed(t *testing.T) {
	env := newOrgUsersMemoryEnv(t)
	actor := env.createUser("disable-default-actor", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	res := p2SetupOrgResources(t, env, "default-disable")
	if res.org.Id >= res.otherOrg.Id {
		t.Fatalf("default organization id %d is not the lowest id (other %d)", res.org.Id, res.otherOrg.Id)
	}

	updated, revoked, err := DisableOrganizationAudited(env.db, actor, res.org.Id)
	if err != nil || updated == nil || updated.Status != model.OrganizationStatusDisabled || revoked != 1 {
		t.Fatalf("disable default organization = %+v revoked=%d err=%v", updated, revoked, err)
	}
	p2AssertDisabledOrgResources(t, env.db, res)
	var other model.Organization
	if err := env.db.First(&other, res.otherOrg.Id).Error; err != nil || other.Status != model.OrganizationStatusEnabled {
		t.Fatalf("second organization = %+v err=%v, want preserved enabled", other, err)
	}
	audits := env.auditRows(res.org.Id, model.ServerAuditActionOrganizationDisable)
	if len(audits) != 1 || audits[0].OperatorUserId != actor.Id ||
		!strings.Contains(audits[0].Context, "status=enabled->disabled") ||
		!strings.Contains(audits[0].Context, "revoked_sessions=1") ||
		!strings.Contains(audits[0].Context, "revoked_mfa_challenges=1") ||
		!strings.Contains(audits[0].Context, "revoked_device_tokens=1") ||
		!strings.Contains(audits[0].Context, "deleted_deployments=1") {
		t.Fatalf("default organization disable audits = %+v", audits)
	}

	// Default delete remains rejected even after the organization is disabled.
	if err := DeleteOrganizationAudited(env.db, actor, res.org.Id); !errors.Is(err, ErrOrganizationDeleteDefault) {
		t.Fatalf("default organization delete error = %v, want ErrOrganizationDeleteDefault", err)
	}
	if err := env.db.First(&model.Organization{}, res.org.Id).Error; err != nil {
		t.Fatalf("rejected default delete removed organization: %v", err)
	}

	enabled := model.OrganizationStatusEnabled
	reenabled, err := UpdateOrganizationAudited(env.db, actor, OrganizationUpdateInput{Id: res.org.Id, Status: &enabled})
	if err != nil || reenabled == nil || reenabled.Status != model.OrganizationStatusEnabled {
		t.Fatalf("re-enable default organization = %+v err=%v", reenabled, err)
	}
	p2AssertDisabledOrgResources(t, env.db, res)
	updates := env.auditRows(res.org.Id, model.ServerAuditActionOrganizationUpdate)
	if len(updates) != 1 || !strings.Contains(updates[0].Context, "status=disabled->enabled") {
		t.Fatalf("default organization re-enable audits = %+v", updates)
	}
}

func TestDeleteOrganizationAuditedRejectsPreconditions(t *testing.T) {
	cases := []struct {
		name    string
		setup   string
		wantErr error
	}{
		{"enabled organization", "enabled", ErrOrganizationDeleteEnabled},
		{"default organization", "default", ErrOrganizationDeleteDefault},
		{"enabled self-service user", "user_enabled", ErrOrganizationNotEmpty},
		{"disabled self-service user", "user_disabled", ErrOrganizationNotEmpty},
		{"operator user row", "user_operator", ErrOrganizationNotEmpty},
		{"admin user row", "user_admin", ErrOrganizationNotEmpty},
		{"auditor user row", "user_auditor", ErrOrganizationNotEmpty},
		{"matched peer", "peer_matched", ErrOrganizationNotEmpty},
		{"gone peer", "peer_gone", ErrOrganizationNotEmpty},
		{"device group", "device_group", ErrOrganizationNotEmpty},
		{"active device API token", "token_active", ErrOrganizationNotEmpty},
		{"revoked device API token", "token_revoked", ErrOrganizationNotEmpty},
		{"consumed device deployment", "deployment", ErrOrganizationNotEmpty},
		{"extra user group", "group_extra", ErrOrganizationNotEmpty},
		{"missing user group", "group_missing", ErrOrganizationNotEmpty},
		{"retyped duplicate user group", "group_retyped_duplicate", ErrOrganizationNotEmpty},
		{"retyped unknown user group", "group_retyped_unknown", ErrOrganizationNotEmpty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, actor := newOrganizationDeleteServiceEnv(t)
			var target *model.Organization
			if tc.setup == "default" {
				target = env.createOrg("Default Target", 0)
				env.createOrg("Later Org", 0)
			} else {
				env.createOrg("Default Org", 0)
				target = env.createOrg("Target Org", 0)
			}
			if tc.setup != "enabled" {
				disableOrganizationForDelete(t, env.db, target.Id)
			}
			groups := organizationDeleteGroups(t, env.db, target.Id)
			rule := &model.UserGroupRule{FromGroupId: groups[0].Id, ToGroupId: groups[1].Id}
			grant := &model.DeviceGroupGrant{
				DeviceGroupId: 9001, GranteeType: model.GranteeTypeGroup, GranteeId: groups[0].Id,
			}
			for _, row := range []any{rule, grant} {
				if err := env.db.Create(row).Error; err != nil {
					t.Fatal(err)
				}
			}
			var extra any
			switch tc.setup {
			case "user_enabled", "user_disabled":
				status := model.COMMON_STATUS_ENABLE
				if tc.setup == "user_disabled" {
					status = model.COMMON_STATUS_DISABLED
				}
				extra = &model.User{
					Username: "blocked-user", Role: model.RoleSelfService, OrganizationId: target.Id,
					OrgRole: model.OrgRoleMember, Status: status,
				}
			case "user_operator", "user_admin", "user_auditor":
				// Any user row referencing the organization blocks deletion,
				// including a global-staff row left with organization columns.
				role := map[string]model.Role{
					"user_operator": model.RoleOperator,
					"user_admin":    model.RoleAdmin,
					"user_auditor":  model.RoleAuditor,
				}[tc.setup]
				extra = &model.User{
					Username: "blocked-global-staff", Role: role, OrganizationId: target.Id,
					OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
				}
			case "peer_matched":
				extra = &model.Peer{Id: "blocked-peer", OrganizationId: target.Id, MatchState: model.PeerMatchStateMatched}
			case "peer_gone":
				extra = &model.Peer{Id: "blocked-peer", OrganizationId: target.Id, MatchState: model.PeerMatchStateRegistrationGone}
			case "device_group":
				extra = &model.DeviceGroup{OrganizationId: target.Id, Name: "blocked-group"}
			case "token_active":
				extra = &model.DeviceApiToken{
					OrganizationId: target.Id, Name: "blocked-token", TokenHash: "blocked-token-hash",
					Scopes: model.DeviceTokenScopeDevicesWrite,
				}
			case "token_revoked":
				extra = &model.DeviceApiToken{
					OrganizationId: target.Id, Name: "blocked-token", TokenHash: "blocked-token-hash",
					Scopes: model.DeviceTokenScopeDevicesWrite, RevokedAt: 12345,
				}
			case "deployment":
				extra = &model.DeviceDeployment{OrganizationId: target.Id, Id: "blocked-deployment", ConsumedAt: 12345}
			case "group_extra":
				extra = &model.Group{OrganizationId: target.Id, Name: "Extra Group", Type: model.GroupTypeDefault}
			case "group_missing":
				if err := env.db.Delete(&model.Group{}, groups[1].Id).Error; err != nil {
					t.Fatal(err)
				}
			case "group_retyped_duplicate":
				if err := env.db.Model(&model.Group{}).Where("id = ?", groups[1].Id).
					Update("type", model.GroupTypeDefault).Error; err != nil {
					t.Fatal(err)
				}
			case "group_retyped_unknown":
				if err := env.db.Model(&model.Group{}).Where("id = ?", groups[0].Id).
					Update("type", 99).Error; err != nil {
					t.Fatal(err)
				}
			}
			if extra != nil {
				if err := env.db.Create(extra).Error; err != nil {
					t.Fatal(err)
				}
			}
			beforeGroups := orgUsersCountRows(t, env.db, &model.Group{}, "organization_id = ?", target.Id)
			beforeAudits := orgUsersCountRows(t, env.db, &model.ServerAudit{}, "")

			err := DeleteOrganizationAudited(env.db, actor, target.Id)
			if err == nil || !errors.Is(err, tc.wantErr) || err.Error() != tc.wantErr.Error() {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if orgUsersCountRows(t, env.db, &model.Organization{}, "id = ?", target.Id) != 1 ||
				orgUsersCountRows(t, env.db, &model.Group{}, "organization_id = ?", target.Id) != beforeGroups ||
				orgUsersCountRows(t, env.db, &model.UserGroupRule{}, "id = ?", rule.Id) != 1 ||
				orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{}, "id = ?", grant.Id) != 1 ||
				orgUsersCountRows(t, env.db, &model.ServerAudit{}, "") != beforeAudits {
				t.Fatal("rejected delete changed state or wrote audit")
			}
		})
	}
}

func TestDeleteOrganizationAuditedInvalidAndMissingID(t *testing.T) {
	env, actor := newOrganizationDeleteServiceEnv(t)
	env.createOrg("Default Org", 0)

	if err := DeleteOrganizationAudited(env.db, actor, 0); !errors.Is(err, ErrOrganizationIDInvalid) ||
		err.Error() != "organization id is required" {
		t.Fatalf("zero id error = %v", err)
	}
	if err := DeleteOrganizationAudited(env.db, actor, 999999); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing organization error = %v", err)
	}
	if audits := env.auditRows(0, model.ServerAuditActionOrganizationDelete); len(audits) != 0 {
		t.Fatalf("invalid deletes wrote audits: %+v", audits)
	}
}

func TestDeleteOrganizationAuditedAuditFailureRollsBack(t *testing.T) {
	env, actor := newOrganizationDeleteServiceEnv(t)
	env.createOrg("Default Org", 0)
	target := env.createOrg("Target Org", 0)
	disableOrganizationForDelete(t, env.db, target.Id)
	groups := organizationDeleteGroups(t, env.db, target.Id)
	rule := &model.UserGroupRule{FromGroupId: groups[0].Id, ToGroupId: groups[1].Id}
	grant := &model.DeviceGroupGrant{
		DeviceGroupId: 9001, GranteeType: model.GranteeTypeGroup, GranteeId: groups[0].Id,
	}
	for _, row := range []any{rule, grant} {
		if err := env.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	holder := env.createUser("rollback-holder", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	if err := env.db.Model(&model.User{}).Where("id = ?", holder.Id).
		Update("group_id", groups[0].Id).Error; err != nil {
		t.Fatal(err)
	}
	const cbName = "test:org_delete_audit_failure"
	if err := env.db.Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement.Table == "server_audits" {
			tx.AddError(errors.New("audit unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.db.Callback().Create().Remove(cbName) })

	if err := DeleteOrganizationAudited(env.db, actor, target.Id); err == nil {
		t.Fatal("delete succeeded despite audit failure")
	}
	if orgUsersCountRows(t, env.db, &model.Organization{}, "id = ?", target.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.Group{}, "organization_id = ?", target.Id) != 2 ||
		orgUsersCountRows(t, env.db, &model.UserGroupRule{}, "id = ?", rule.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.DeviceGroupGrant{}, "id = ?", grant.Id) != 1 ||
		orgUsersCountRows(t, env.db, &model.ServerAudit{}, "") != 0 {
		t.Fatal("audit failure did not roll back the deletion")
	}
	if stored := promotionLoadUser(t, env, holder.Id); stored.GroupId != groups[0].Id {
		t.Fatalf("audit failure did not roll back user group clear: group_id = %d, want %d",
			stored.GroupId, groups[0].Id)
	}

	if err := env.db.Callback().Create().Remove(cbName); err != nil {
		t.Fatal(err)
	}
	if err := DeleteOrganizationAudited(env.db, actor, target.Id); err != nil {
		t.Fatalf("retry after audit failure: %v", err)
	}
	if stored := promotionLoadUser(t, env, holder.Id); stored.GroupId != 0 {
		t.Fatalf("retry user group_id = %d, want 0", stored.GroupId)
	}
	if audits := env.auditRows(0, model.ServerAuditActionOrganizationDelete); len(audits) != 1 ||
		audits[0].Context != "cleared_users=1 deleted_groups=2 removed_rules=1 removed_grants=1" {
		t.Fatalf("retry audits = %+v, want 1 row with cleared_users=1", audits)
	}
}
