package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func p5OK(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func p5ErrIs(t *testing.T, err, want error, what string) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: error = %v, want %v", what, err, want)
	}
}

func newP5ServiceEnv(t *testing.T, organizationsEnabled bool) *orgUsersServiceEnv {
	t.Helper()
	env := newOrgUsersMemoryEnv(t)
	env.cfg.App.OrganizationsEnabled = organizationsEnabled
	p5OK(t, env.db.AutoMigrate(
		&model.DeviceGroup{}, &model.AccessPolicy{}, &model.UserGroupRule{},
		&model.AuditConn{}, &model.AuditFile{},
	), "migrate p5 tables")
	AllService.AccessService, AllService.AuditService = &AccessService{}, &AuditService{}
	AllService.LoginLogService, AllService.ShareRecordService = &LoginLogService{}, &ShareRecordService{}
	return env
}

func p5MustCreate(t *testing.T, db *gorm.DB, row any) {
	t.Helper()
	p5OK(t, db.Create(row).Error, fmt.Sprintf("create %T", row))
}

func p5CreateGroup(t *testing.T, db *gorm.DB, name string, orgID uint) *model.Group {
	t.Helper()
	g := &model.Group{Name: name, OrganizationId: orgID, Type: model.GroupTypeShare}
	p5MustCreate(t, db, g)
	return g
}

func p5CreateDeviceGroup(t *testing.T, db *gorm.DB, name string, orgID uint) *model.DeviceGroup {
	t.Helper()
	g := &model.DeviceGroup{Name: name, OrganizationId: orgID}
	p5MustCreate(t, db, g)
	return g
}

func p5CreateUser(t *testing.T, env *orgUsersServiceEnv, name string, role model.Role, orgID uint, orgRole string, groupID uint, status model.StatusCode) *model.User {
	t.Helper()
	u := env.createUser(name, role, orgID, orgRole, status)
	if groupID != 0 {
		p5OK(t, env.db.Model(&model.User{}).Where("id = ?", u.Id).Update("group_id", groupID).Error, "set user group")
		u.GroupId = groupID
	}
	return u
}

func p5CreatePeer(t *testing.T, db *gorm.DB, seed byte, mutate func(*model.Peer)) (*model.Peer, string) {
	t.Helper()
	guid := projectionGuid(seed)
	peer := &model.Peer{
		Id: fmt.Sprintf("p5-peer-%d", seed), Uuid: fmt.Sprintf("p5-uuid-%d", seed),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
		HbbsStatus: statusPtr(0), HbbsStatusAt: 100,
	}
	if mutate != nil {
		mutate(peer)
	}
	mustCreatePeer(t, db, peer)
	return peer, guid
}

func p5WantIDs(ids ...uint) map[uint]bool {
	out := map[uint]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func TestP5ACLOrganizationBarrier(t *testing.T) {
	env := newP5ServiceEnv(t, true)
	orgA, orgB, disabledOrg := env.createOrg("P5 A", 0), env.createOrg("P5 B", 0), env.createOrg("P5 Disabled", 0)
	p5OK(t, env.db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
		Update("status", model.OrganizationStatusDisabled).Error, "disable org")
	gA1, gA2 := p5CreateGroup(t, env.db, "p5-a1", orgA.Id), p5CreateGroup(t, env.db, "p5-a2", orgA.Id)
	gB, g0 := p5CreateGroup(t, env.db, "p5-b", orgB.Id), p5CreateGroup(t, env.db, "p5-0", 0)
	dgA, dgA2 := p5CreateDeviceGroup(t, env.db, "p5-dg-a", orgA.Id), p5CreateDeviceGroup(t, env.db, "p5-dg-a2", orgA.Id)
	dgB, dg0 := p5CreateDeviceGroup(t, env.db, "p5-dg-b", orgB.Id), p5CreateDeviceGroup(t, env.db, "p5-dg-0", 0)
	user := func(name string, role model.Role, orgID uint, orgRole string, group uint, status model.StatusCode) *model.User {
		return p5CreateUser(t, env, name, role, orgID, orgRole, group, status)
	}
	subjectA := user("p5-subject-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, gA1.Id, model.COMMON_STATUS_ENABLE)
	ownerA := user("p5-owner-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, gA2.Id, model.COMMON_STATUS_ENABLE)
	ownerFG := user("p5-owner-fg", model.RoleSelfService, orgA.Id, model.OrgRoleMember, gB.Id, model.COMMON_STATUS_ENABLE)
	ownerZG := user("p5-owner-zg", model.RoleSelfService, orgA.Id, model.OrgRoleMember, g0.Id, model.COMMON_STATUS_ENABLE)
	ownerB := user("p5-owner-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, gB.Id, model.COMMON_STATUS_ENABLE)
	disabledUser := user("p5-disabled-user", model.RoleSelfService, orgA.Id, model.OrgRoleMember, gA2.Id, model.COMMON_STATUS_DISABLED)
	globalAdmin := user("p5-global-admin", model.RoleAdmin, 0, "", 0, model.COMMON_STATUS_ENABLE)
	disabledOrgUser := user("p5-disabled-org-user", model.RoleSelfService, disabledOrg.Id, model.OrgRoleMember, 0, model.COMMON_STATUS_ENABLE)
	invalidRole := user("p5-invalid-role", model.RoleSelfService, orgA.Id, "owner", gA1.Id, model.COMMON_STATUS_ENABLE)
	unscoped := user("p5-unscoped", model.RoleSelfService, 0, "", 0, model.COMMON_STATUS_ENABLE)
	rules := []model.UserGroupRule{
		{FromGroupId: gA1.Id, ToGroupId: gA2.Id}, {FromGroupId: gA1.Id, ToGroupId: gB.Id},
		{FromGroupId: gA1.Id, ToGroupId: g0.Id},
	}
	for i := range rules {
		p5MustCreate(t, env.db, &rules[i])
	}
	grants := []model.DeviceGroupGrant{
		{DeviceGroupId: dgA.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectA.Id},
		{DeviceGroupId: dgA2.Id, GranteeType: model.GranteeTypeGroup, GranteeId: gA1.Id},
		{DeviceGroupId: dgB.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectA.Id},
		{DeviceGroupId: dg0.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectA.Id},
	}
	for i := range grants {
		p5MustCreate(t, env.db, &grants[i])
	}
	p5MustCreate(t, env.db, &model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, SwitchBypass: true})
	guidOf := func(seed byte, org, owner, group uint) string {
		_, guid := p5CreatePeer(t, env.db, seed, func(peer *model.Peer) {
			peer.OrganizationId, peer.GroupId = org, group
			if owner > 0 {
				peer.UserId, peer.AssignmentState = owner, model.PeerAssignmentStateVerified
			}
		})
		return guid
	}
	ownDevice := guidOf(0x31, orgA.Id, subjectA.Id, 0)
	ownRule := guidOf(0x32, orgA.Id, ownerA.Id, 0)
	crossRule := guidOf(0x33, orgA.Id, ownerFG.Id, 0)
	zeroRule := guidOf(0x34, orgA.Id, ownerZG.Id, 0)
	ownGrant := guidOf(0x35, orgA.Id, 0, dgA.Id)
	groupGrant := guidOf(0x36, orgA.Id, 0, dgA2.Id)
	crossGrant := guidOf(0x37, orgA.Id, 0, dgB.Id)
	zeroGrant := guidOf(0x38, orgA.Id, 0, dg0.Id)
	foreignOwner := guidOf(0x39, orgA.Id, ownerB.Id, 0)
	staffOwner := guidOf(0x3a, orgA.Id, globalAdmin.Id, 0)
	disabledOwner := guidOf(0x3b, orgA.Id, disabledUser.Id, 0)
	foreignPeer := guidOf(0x3c, orgB.Id, 0, 0)
	orgZeroManaged := guidOf(0x3d, 0, 0, dg0.Id)
	orgZeroUnassigned := guidOf(0x3e, 0, 0, 0)
	ownUnassigned := guidOf(0x3f, orgA.Id, 0, 0)
	disabledOrgPeer := guidOf(0x40, disabledOrg.Id, 0, 0)
	now := time.Unix(1_700_000_000, 0)
	store := useSwitchGrantState(t, now, &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}})
	const switchCode = "c3dpdGNoLWNvZGU="
	store.register(switchCodeVerifier(switchCode), orgZeroManaged, now)
	cases := []struct {
		name, guid string
		operator   uint
		anon       bool
		code       string
		allow      bool
		reason     model.AccessReason
	}{
		{"own device", ownDevice, subjectA.Id, false, "", true, model.AccessReasonOwnDevice},
		{"own org rule allows", ownRule, subjectA.Id, false, "", true, model.AccessReasonUserGroupRule},
		{"cross org rule inert", crossRule, subjectA.Id, false, "", false, model.AccessReasonNoGrant},
		{"org zero rule inert", zeroRule, subjectA.Id, false, "", false, model.AccessReasonNoGrant},
		{"own org user grant allows", ownGrant, subjectA.Id, false, "", true, model.AccessReasonDeviceGroupUserGrant},
		{"own org group grant allows", groupGrant, subjectA.Id, false, "", true, model.AccessReasonDeviceGroupGroupGrant},
		{"cross org grant inert", crossGrant, subjectA.Id, false, "", false, model.AccessReasonNoGrant},
		{"org zero grant inert", zeroGrant, subjectA.Id, false, "", false, model.AccessReasonNoGrant},
		{"foreign verified owner", foreignOwner, subjectA.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"global staff owner", staffOwner, subjectA.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"disabled owner", disabledOwner, subjectA.Id, false, "", false, model.AccessReasonAssignedUserBlocked},
		{"foreign peer", foreignPeer, subjectA.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"org zero managed peer", orgZeroManaged, subjectA.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"disabled org subject", disabledOrgPeer, disabledOrgUser.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"disabled subject", ownRule, disabledUser.Id, false, "", false, model.AccessReasonOperatorDisabled},
		{"invalid org role", ownDevice, invalidRole.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"unscoped tenant", ownDevice, unscoped.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"own org unassigned policy", ownUnassigned, subjectA.Id, false, "", true, model.AccessReasonUnassignedAny},
		{"org zero unassigned tenant", orgZeroUnassigned, subjectA.Id, false, "", false, model.AccessReasonOrganizationMismatch},
		{"global staff unassigned org zero", orgZeroUnassigned, globalAdmin.Id, false, "", true, model.AccessReasonUnassignedAny},
		{"anonymous unassigned unchanged", orgZeroUnassigned, 0, true, "", true, model.AccessReasonUnassignedAny},
		{"global staff own device legacy", staffOwner, globalAdmin.Id, false, "", true, model.AccessReasonOwnDevice},
		{"global staff switch bypass legacy", orgZeroManaged, globalAdmin.Id, false, switchCode, true, model.AccessReasonSwitchBypass},
		{"switch bypass keeps org mismatch", orgZeroManaged, subjectA.Id, false, switchCode, false, model.AccessReasonOrganizationMismatch},
		{"switch bypass keeps disabled org", disabledOrgPeer, disabledOrgUser.Id, false, switchCode, false, model.AccessReasonOrganizationMismatch},
		{"switch bypass keeps disabled owner", disabledOwner, subjectA.Id, false, switchCode, false, model.AccessReasonAssignedUserBlocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision, err := DecideRegistrationAccess(env.db, tc.guid, tc.operator, tc.anon, model.AccessRoutePunch, tc.code)
			p5OK(t, err, "decide")
			if decision.Allow != tc.allow || decision.Reason != tc.reason {
				t.Fatalf("decision = %+v, want allow=%v reason=%s", decision, tc.allow, tc.reason)
			}
		})
	}
}

func TestP5AccessAdminOrganizationValidationAndAudit(t *testing.T) {
	env := newP5ServiceEnv(t, true)
	orgA, orgB := env.createOrg("P5 Admin A", 0), env.createOrg("P5 Admin B", 0)
	gA1, gA2 := p5CreateGroup(t, env.db, "p5-admin-a1", orgA.Id), p5CreateGroup(t, env.db, "p5-admin-a2", orgA.Id)
	gB, g0 := p5CreateGroup(t, env.db, "p5-admin-b", orgB.Id), p5CreateGroup(t, env.db, "p5-admin-0", 0)
	dgA, dgA2 := p5CreateDeviceGroup(t, env.db, "p5-admin-dg-a", orgA.Id), p5CreateDeviceGroup(t, env.db, "p5-admin-dg-a2", orgA.Id)
	dgB, dg0 := p5CreateDeviceGroup(t, env.db, "p5-admin-dg-b", orgB.Id), p5CreateDeviceGroup(t, env.db, "p5-admin-dg-0", 0)
	userA := p5CreateUser(t, env, "p5-admin-user-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, gA1.Id, model.COMMON_STATUS_ENABLE)
	userB := p5CreateUser(t, env, "p5-admin-user-b", model.RoleSelfService, orgB.Id, model.OrgRoleMember, gB.Id, model.COMMON_STATUS_ENABLE)
	staffInA := p5CreateUser(t, env, "p5-admin-staff-a", model.RoleAdmin, orgA.Id, "", 0, model.COMMON_STATUS_ENABLE)
	operator := &model.User{IdModel: model.IdModel{Id: 77}, Username: "p5-operator"}
	last := func() model.ServerAudit {
		rows := loadAccessAuditRows(t, env.db)
		if len(rows) == 0 {
			t.Fatal("no audit rows")
		}
		return rows[len(rows)-1]
	}
	expect := func(action string, org, id uint, context string) {
		t.Helper()
		row := last()
		if row.Action != action || row.OrganizationId != org || row.Result != model.ServerAuditResultSuccess ||
			(id != 0 && row.ObjectId != fmt.Sprint(id)) || (context != "" && row.Context != context) {
			t.Fatalf("audit = %+v, want action=%s org=%d id=%d context=%q", row, action, org, id, context)
		}
	}
	for _, pair := range [][2]uint{{gA1.Id, gB.Id}, {gA1.Id, g0.Id}, {g0.Id, g0.Id}} {
		_, err := AllService.AccessService.CreateUserGroupRule(pair[0], pair[1], operator)
		p5ErrIs(t, err, ErrAccessRuleOrganizationInvalid, "flag-on rule rejection")
	}
	for _, tc := range []struct {
		deviceGroup uint
		granteeType model.GranteeType
		grantee     uint
	}{
		{dgA.Id, model.GranteeTypeUser, userB.Id}, {dgB.Id, model.GranteeTypeUser, userA.Id},
		{dgA.Id, model.GranteeTypeGroup, gB.Id}, {dg0.Id, model.GranteeTypeUser, userA.Id},
		{dgA.Id, model.GranteeTypeUser, staffInA.Id},
	} {
		_, err := AllService.AccessService.CreateDeviceGroupGrant(tc.deviceGroup, tc.granteeType, tc.grantee, operator)
		p5ErrIs(t, err, ErrAccessGrantOrganizationInvalid, "flag-on grant rejection")
	}
	var n int64
	if env.db.Model(&model.UserGroupRule{}).Count(&n).Error != nil || n != 0 ||
		env.db.Model(&model.DeviceGroupGrant{}).Count(&n).Error != nil || n != 0 || len(loadAccessAuditRows(t, env.db)) != 0 {
		t.Fatal("rejected flag-on access mutations changed rows or wrote audits")
	}
	ruleOwn, err := AllService.AccessService.CreateUserGroupRule(gA1.Id, gA2.Id, operator)
	p5OK(t, err, "create own rule")
	ruleContext := fmt.Sprintf("from_group_id=%d to_group_id=%d", gA1.Id, gA2.Id)
	expect(model.ServerAuditActionUserGroupRuleCreate, orgA.Id, ruleOwn.Id, ruleContext)
	if strings.Contains(last().Context, "p5-admin-") {
		t.Fatalf("rule context leaked a name: %+v", last())
	}
	p5OK(t, AllService.AccessService.DeleteUserGroupRule(ruleOwn.Id, operator), "delete own rule")
	expect(model.ServerAuditActionUserGroupRuleDelete, orgA.Id, ruleOwn.Id, ruleContext)
	grantOwn, err := AllService.AccessService.CreateDeviceGroupGrant(dgA.Id, model.GranteeTypeUser, userA.Id, operator)
	p5OK(t, err, "create own user grant")
	grantContext := fmt.Sprintf("device_group_id=%d grantee_type=user grantee_id=%d", dgA.Id, userA.Id)
	expect(model.ServerAuditActionDeviceGroupGrantCreate, orgA.Id, grantOwn.Id, grantContext)
	p5OK(t, AllService.AccessService.DeleteDeviceGroupGrant(grantOwn.Id, operator), "delete own grant")
	expect(model.ServerAuditActionDeviceGroupGrantDelete, orgA.Id, grantOwn.Id, grantContext)
	grantKeep, err := AllService.AccessService.CreateDeviceGroupGrant(dgA2.Id, model.GranteeTypeGroup, gA1.Id, operator)
	p5OK(t, err, "create own group grant")
	expect(model.ServerAuditActionDeviceGroupGrantCreate, orgA.Id, grantKeep.Id, "")
	for _, rule := range []model.UserGroupRule{{FromGroupId: gA1.Id, ToGroupId: gB.Id}, {FromGroupId: gA1.Id, ToGroupId: g0.Id}} {
		p5MustCreate(t, env.db, &rule)
		p5OK(t, AllService.AccessService.DeleteUserGroupRule(rule.Id, operator), "delete legacy rule")
		expect(model.ServerAuditActionUserGroupRuleDelete, 0, rule.Id, "")
	}
	for _, grant := range []model.DeviceGroupGrant{
		{DeviceGroupId: dgA.Id, GranteeType: model.GranteeTypeUser, GranteeId: userB.Id},
		{DeviceGroupId: dg0.Id, GranteeType: model.GranteeTypeUser, GranteeId: userA.Id},
	} {
		p5MustCreate(t, env.db, &grant)
		p5OK(t, AllService.AccessService.DeleteDeviceGroupGrant(grant.Id, operator), "delete legacy grant")
		expect(model.ServerAuditActionDeviceGroupGrantDelete, 0, grant.Id, "")
	}
	failServerAuditSuccessInserts(t, env.db)
	_, err = AllService.AccessService.CreateUserGroupRule(gA1.Id, gA2.Id, operator)
	if err == nil {
		t.Fatal("rule create succeeded although audit failed")
	}
	if row := last(); row.Action != model.ServerAuditActionUserGroupRuleCreate || row.OrganizationId != orgA.Id ||
		row.Result != model.ServerAuditResultUnknown || !strings.Contains(row.Context, "reason="+ServerAuditReasonRollbackUnconfirmed) {
		t.Fatalf("failed rule create audit = %+v", row)
	}
	if err := AllService.AccessService.DeleteDeviceGroupGrant(grantKeep.Id, operator); err == nil {
		t.Fatal("grant delete succeeded although audit failed")
	}
	if row := last(); row.Action != model.ServerAuditActionDeviceGroupGrantDelete || row.OrganizationId != orgA.Id ||
		row.Result != model.ServerAuditResultUnknown {
		t.Fatalf("failed grant delete audit = %+v", row)
	}

	t.Run("flag off keeps legacy creation", func(t *testing.T) {
		off := newP5ServiceEnv(t, false)
		orgOffA, orgOffB := off.createOrg("P5 Off A", 0), off.createOrg("P5 Off B", 0)
		gOffA := p5CreateGroup(t, off.db, "p5-off-a", orgOffA.Id)
		gOffA2 := p5CreateGroup(t, off.db, "p5-off-a2", orgOffA.Id)
		gOffB := p5CreateGroup(t, off.db, "p5-off-b", orgOffB.Id)
		dgOffA := p5CreateDeviceGroup(t, off.db, "p5-off-dg", orgOffA.Id)
		userOffB := p5CreateUser(t, off, "p5-off-user-b", model.RoleSelfService, orgOffB.Id, model.OrgRoleMember, gOffB.Id, model.COMMON_STATUS_ENABLE)
		op := &model.User{IdModel: model.IdModel{Id: 78}, Username: "p5-op-off"}
		_, err := AllService.AccessService.CreateUserGroupRule(gOffA.Id, gOffB.Id, op)
		p5OK(t, err, "flag-off cross rule")
		rows := loadAccessAuditRows(t, off.db)
		if len(rows) != 1 || rows[0].OrganizationId != 0 || rows[0].Action != model.ServerAuditActionUserGroupRuleCreate {
			t.Fatalf("flag-off cross rule audit = %+v", rows)
		}
		_, err = AllService.AccessService.CreateUserGroupRule(gOffA.Id, gOffA2.Id, op)
		p5OK(t, err, "flag-off same-org rule")
		rows = loadAccessAuditRows(t, off.db)
		if rows[len(rows)-1].OrganizationId != orgOffA.Id {
			t.Fatalf("flag-off same-org audit = %+v", rows[len(rows)-1])
		}
		_, err = AllService.AccessService.CreateDeviceGroupGrant(dgOffA.Id, model.GranteeTypeUser, userOffB.Id, op)
		p5OK(t, err, "flag-off cross grant")
		rows = loadAccessAuditRows(t, off.db)
		if rows[len(rows)-1].OrganizationId != 0 || rows[len(rows)-1].Action != model.ServerAuditActionDeviceGroupGrantCreate {
			t.Fatalf("flag-off cross grant audit = %+v", rows[len(rows)-1])
		}
	})
}

func TestP5ClientAuditOrganizationAttribution(t *testing.T) {
	db := newAuditTestDB(t)
	audits := &AuditService{}
	guidA, guidZero, guidHist := projectionGuid(0x71), projectionGuid(0x72), projectionGuid(0x73)
	for _, row := range []*model.Peer{
		{Id: "p5-audit-a", Uuid: "u-a", Guid: &guidA, OrganizationId: 11},
		{Id: "p5-audit-z", Uuid: "u-z", Guid: &guidZero, OrganizationId: 0},
		{Id: "p5-audit-h", Uuid: "u-h", Guid: &guidHist, OrganizationId: 13},
	} {
		p5MustCreate(t, db, row)
	}
	for i, tc := range []struct {
		guid    *string
		wantOrg uint
	}{{&guidA, 11}, {auditGuidPtr(projectionGuid(0x74)), 0}, {nil, 0}, {&guidZero, 0}} {
		nonce := fmt.Sprintf("p5-conn-%d", i)
		p5OK(t, audits.RecordAuditConn(&model.AuditConn{
			Action: model.AuditActionNew, ConnId: int64(i + 1), Uuid: "p5-conn-uuid",
			RegistrationGuid: tc.guid, Source: model.AuditSourceClient, Nonce: nonce,
		}), "record conn")
		var row model.AuditConn
		err := db.Where("nonce = ?", nonce).First(&row).Error
		if err != nil || row.OrganizationId != tc.wantOrg {
			t.Fatalf("conn org = %d err=%v, want %d", row.OrganizationId, err, tc.wantOrg)
		}
	}
	dedupUuid := projectionBase64Uuid(0x90)
	event := func() *model.AuditConn {
		return &model.AuditConn{
			Action: model.AuditActionNew, ConnId: 50, Uuid: dedupUuid, RegistrationGuid: &guidA,
			Source: model.AuditSourceClient, Nonce: "p5-dedup", FromPeer: "first",
		}
	}
	p5OK(t, audits.RecordAuditConn(event()), "record dedup event")
	p5OK(t, db.Model(&model.Peer{}).Where("id = ?", "p5-audit-a").Update("organization_id", 12).Error, "move peer org")
	p5OK(t, audits.RecordAuditConn(event()), "duplicate dedup event")
	updates := []*model.AuditConn{
		{Action: "", ConnId: 50, Uuid: dedupUuid, RegistrationGuid: &guidA, FromPeer: "updated"},
		{Action: model.AuditActionClose, ConnId: 50, Uuid: dedupUuid, RegistrationGuid: &guidA},
	}
	for _, update := range updates {
		p5OK(t, audits.RecordAuditConn(update), "update/close dedup event")
	}
	var dedup model.AuditConn
	p5OK(t, db.Where("nonce = ?", "p5-dedup").First(&dedup).Error, "load dedup row")
	if dedup.OrganizationId != 11 || dedup.FromPeer != "updated" || dedup.CloseTime == 0 {
		t.Fatalf("dedup/update/close row = %+v", dedup)
	}
	histUuid := projectionBase64Uuid(0x91)
	hist := &model.AuditConn{Action: model.AuditActionNew, ConnId: 60, Uuid: histUuid, RegistrationGuid: &guidHist, Source: model.AuditSourceClient}
	p5MustCreate(t, db, hist)
	p5OK(t, audits.RecordAuditConn(&model.AuditConn{Action: "", ConnId: 60, Uuid: histUuid, RegistrationGuid: &guidHist, FromPeer: "hist-updated"}), "update historical conn")
	err := db.First(hist, hist.Id).Error
	if err != nil || hist.OrganizationId != 0 || hist.FromPeer != "hist-updated" {
		t.Fatalf("historical conn = %+v err=%v", hist, err)
	}
	for i, tc := range []struct {
		guid    *string
		wantOrg uint
	}{{&guidA, 12}, {auditGuidPtr(projectionGuid(0x75)), 0}, {nil, 0}, {&guidZero, 0}} {
		nonce := fmt.Sprintf("p5-file-%d", i)
		p5OK(t, audits.RecordAuditFile(&model.AuditFile{
			PeerId: "100", FromPeer: "200", Uuid: "p5-file", Path: "/tmp/p5",
			ConnId: int64(i + 1), RegistrationGuid: tc.guid, Source: model.AuditSourceClient, Nonce: nonce,
		}), "record file")
		var row model.AuditFile
		err := db.Where("nonce = ?", nonce).First(&row).Error
		if err != nil || row.OrganizationId != tc.wantOrg {
			t.Fatalf("file org = %d err=%v, want %d", row.OrganizationId, err, tc.wantOrg)
		}
	}
	fileEvent := func() *model.AuditFile {
		return &model.AuditFile{
			PeerId: "100", FromPeer: "200", Uuid: "p5-file-dedup", Path: "/tmp/p5",
			ConnId: 70, RegistrationGuid: &guidA, Source: model.AuditSourceClient, Nonce: "p5-file-dedup",
		}
	}
	p5OK(t, audits.RecordAuditFile(fileEvent()), "record file dedup")
	p5OK(t, audits.RecordAuditFile(fileEvent()), "duplicate file dedup")
	var fileRow model.AuditFile
	p5OK(t, db.Where("nonce = ?", "p5-file-dedup").First(&fileRow).Error, "load file dedup")
	if fileRow.OrganizationId != 12 || countAuditRows(t, db, &model.AuditFile{}) != 5 {
		t.Fatalf("file dedup org/count = %d/%d", fileRow.OrganizationId, countAuditRows(t, db, &model.AuditFile{}))
	}
}

func TestP5ServerAuditOrganizationAttribution(t *testing.T) {
	env := newP5ServiceEnv(t, true)
	orgA := env.createOrg("P5 Audit A", 0)
	admin := p5CreateUser(t, env, "p5-audit-admin", model.RoleAdmin, 0, "", 0, model.COMMON_STATUS_ENABLE)
	operator := &model.User{IdModel: model.IdModel{Id: admin.Id}, Username: admin.Username}
	last := func() model.ServerAudit {
		rows := loadServerAuditRows(t, env.db)
		if len(rows) == 0 {
			t.Fatal("no server audit rows")
		}
		return rows[len(rows)-1]
	}
	expect := func(action string, org uint) {
		t.Helper()
		if row := last(); row.Action != action || row.OrganizationId != org {
			t.Fatalf("audit = %+v, want action=%s org=%d", row, action, org)
		}
	}
	for _, tc := range []struct{ orgID, want uint }{{orgA.Id, orgA.Id}, {0, 0}} {
		group := p5CreateGroup(t, env.db, fmt.Sprintf("p5-audit-g-%d", tc.orgID), tc.orgID)
		p5OK(t, AllService.GroupService.Delete(group, admin), "delete access group")
		expect(model.ServerAuditActionAccessGroupDelete, tc.want)
		dg := p5CreateDeviceGroup(t, env.db, fmt.Sprintf("p5-audit-dg-%d", tc.orgID), tc.orgID)
		p5OK(t, AllService.GroupService.DeviceGroupDelete(dg, admin), "delete device group")
		expect(model.ServerAuditActionDeviceGroupDelete, tc.want)
	}
	for i, orgID := range []uint{orgA.Id, 0} {
		uuid := projectionBase64Uuid(byte(0x81 + i))
		peer := &model.Peer{Id: fmt.Sprintf("p5-revoke-%d", i), Uuid: uuid, UserId: admin.Id, OrganizationId: orgID, MatchState: model.PeerMatchStateMatched}
		mustCreatePeer(t, env.db, peer)
		createTestToken(t, env.db, admin.Id, fmt.Sprintf("p5-token-%d", i), uuid)
		revoked, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId, operator)
		if err != nil || revoked != 1 {
			t.Fatalf("revoke = %d err=%v", revoked, err)
		}
		expect(model.ServerAuditActionMySessionRevoke, orgID)
	}
	_, err := AllService.PeerService.RevokeUserDeviceSessions(999999, operator)
	if err == nil {
		t.Fatal("missing revoke succeeded")
	}
	expect(model.ServerAuditActionMySessionRevoke, 0)
	for i, tc := range []struct {
		role model.Role
		org  uint
	}{{model.RoleSelfService, orgA.Id}, {model.RoleOperator, 0}} {
		target := p5CreateUser(t, env, fmt.Sprintf("p5-del-target-%d", i), tc.role, tc.org, "", 0, model.COMMON_STATUS_ENABLE)
		p5OK(t, AllService.UserService.Delete(target, admin), "delete user")
		expect(model.ServerAuditActionUserDelete, tc.org)
	}
	p5OK(t, AllService.AccessService.UpdateUnassigned(model.AccessUnassignedAny, operator), "update policy")
	expect(model.ServerAuditActionAccessPolicyUpdate, 0)
	failServerAuditSuccessInserts(t, env.db)
	dgFail := p5CreateDeviceGroup(t, env.db, "p5-audit-dg-fail", orgA.Id)
	if err := AllService.GroupService.DeviceGroupDelete(dgFail, admin); err == nil {
		t.Fatal("device group delete succeeded although audit failed")
	}
	if row := last(); row.Action != model.ServerAuditActionDeviceGroupDelete || row.OrganizationId != orgA.Id || row.Result == model.ServerAuditResultSuccess {
		t.Fatalf("failed device_group_delete audit = %+v", row)
	}
	failTarget := p5CreateUser(t, env, "p5-del-fail", model.RoleSelfService, orgA.Id, model.OrgRoleMember, 0, model.COMMON_STATUS_ENABLE)
	if err := AllService.UserService.Delete(failTarget, admin); err == nil {
		t.Fatal("user delete succeeded although audit failed")
	}
	if row := last(); row.Action != model.ServerAuditActionUserDelete || row.OrganizationId != orgA.Id || row.Result == model.ServerAuditResultSuccess {
		t.Fatalf("failed user_delete audit = %+v", row)
	}
	failPeer, _ := p5CreatePeer(t, env.db, 0x82, func(peer *model.Peer) { peer.OrganizationId, peer.UserId = orgA.Id, admin.Id })
	if _, err := AllService.PeerService.RevokeUserDeviceSessions(failPeer.RowId, operator); err == nil {
		t.Fatal("revoke succeeded although audit failed")
	}
	if row := last(); row.Action != model.ServerAuditActionMySessionRevoke || row.OrganizationId != orgA.Id || row.Result == model.ServerAuditResultSuccess {
		t.Fatalf("failed my_session_revoke audit = %+v", row)
	}
}

func TestP5LogScopeAndDelete(t *testing.T) {
	kinds := []string{"login_log", "audit_conn", "audit_file", "server_audit"}
	seed := func(t *testing.T, db *gorm.DB, kind string, orgID uint) uint {
		var id uint
		switch kind {
		case "login_log":
			row := &model.LoginLog{OrganizationId: orgID, Client: model.LoginLogClientWebAdmin}
			p5MustCreate(t, db, row)
			id = row.Id
		case "audit_conn":
			row := &model.AuditConn{OrganizationId: orgID, Action: model.AuditActionNew, ConnId: 1, Uuid: "u"}
			p5MustCreate(t, db, row)
			id = row.Id
		case "audit_file":
			row := &model.AuditFile{OrganizationId: orgID, Path: "/p", Info: "[]"}
			p5MustCreate(t, db, row)
			id = row.Id
		case "server_audit":
			row := &model.ServerAudit{OrganizationId: orgID, Action: model.ServerAuditActionPeerDelete, ObjectId: "x", Result: model.ServerAuditResultSuccess}
			p5MustCreate(t, db, row)
			id = row.Id
		}
		return id
	}
	count := func(t *testing.T, kind string) int64 {
		var value any
		switch kind {
		case "login_log":
			value = &model.LoginLog{}
		case "audit_conn":
			value = &model.AuditConn{}
		case "audit_file":
			value = &model.AuditFile{}
		default:
			value = &model.ServerAudit{}
		}
		var n int64
		p5OK(t, DB.Model(value).Count(&n).Error, "count "+kind)
		return n
	}
	del := func(kind string, scope Scope, id uint) error {
		switch kind {
		case "login_log":
			return (&LoginLogService{}).Delete(scope, id)
		case "audit_conn":
			return (&AuditService{}).DeleteAuditConn(scope, id)
		case "audit_file":
			return (&AuditService{}).DeleteAuditFile(scope, id)
		default:
			return (&ServerAuditService{}).Delete(scope, id)
		}
	}
	batch := func(kind string, scope Scope, batchIDs []uint) error {
		switch kind {
		case "login_log":
			return (&LoginLogService{}).BatchDelete(scope, batchIDs)
		case "audit_conn":
			return (&AuditService{}).BatchDeleteAuditConn(scope, batchIDs)
		case "audit_file":
			return (&AuditService{}).BatchDeleteAuditFile(scope, batchIDs)
		default:
			return (&ServerAuditService{}).BatchDelete(scope, batchIDs)
		}
	}
	run := func(t *testing.T, enabled bool) {
		env := newP5ServiceEnv(t, enabled)
		orgA, orgB := env.createOrg("P5 Log A", 0), env.createOrg("P5 Log B", 0)
		scopeA, err := OrgScope(orgA.Id)
		p5OK(t, err, "org scope")
		for _, kind := range kinds {
			own1, own2 := seed(t, env.db, kind, orgA.Id), seed(t, env.db, kind, orgA.Id)
			foreign, zero := seed(t, env.db, kind, orgB.Id), seed(t, env.db, kind, 0)
			if !enabled {
				p5OK(t, batch(kind, GlobalScope(), []uint{own1, 999999}), "flag-off partial batch")
				if got := count(t, kind); got != 3 {
					t.Fatalf("%s flag-off rows = %d, want 3", kind, got)
				}
				continue
			}
			p5ErrIs(t, del(kind, scopeA, foreign), gorm.ErrRecordNotFound, "foreign delete "+kind)
			p5ErrIs(t, del(kind, scopeA, 999999), gorm.ErrRecordNotFound, "missing delete "+kind)
			p5ErrIs(t, del(kind, scopeA, zero), gorm.ErrRecordNotFound, "org-zero delete "+kind)
			for _, batchIDs := range [][]uint{{own1, foreign}, {own1, 999999}} {
				p5ErrIs(t, batch(kind, scopeA, batchIDs), gorm.ErrRecordNotFound, "mixed batch "+kind)
			}
			p5ErrIs(t, batch(kind, GlobalScope(), []uint{own1, 999999}), gorm.ErrRecordNotFound, "global unknown batch "+kind)
			if got := count(t, kind); got != 4 {
				t.Fatalf("%s rows after rejects = %d", kind, got)
			}
			p5OK(t, del(kind, scopeA, own1), "own delete "+kind)
			p5OK(t, batch(kind, scopeA, []uint{own2}), "own batch "+kind)
			if got := count(t, kind); got != 2 {
				t.Fatalf("%s rows after own deletes = %d", kind, got)
			}
		}
	}
	t.Run("flag on scoped and all-or-nothing", func(t *testing.T) { run(t, true) })
	t.Run("flag off legacy partial batch", func(t *testing.T) { run(t, false) })
}
