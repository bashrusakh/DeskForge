package service

import (
	"errors"
	"fmt"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func TestACLRuleAndGrantCreationOrgBoundaries(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	groupA2 := f.createGroup(f.orgA.Id, "A2", model.GroupTypeDefault)
	groupB2 := f.createGroup(f.orgB.Id, "B2", model.GroupTypeDefault)
	groupOrg0 := f.createGroup(0, "Org0", model.GroupTypeDefault)
	disabledOrg := f.createOrg("Disabled")
	if err := f.db.Model(&model.Organization{}).Where("id = ?", disabledOrg.Id).
		Update("status", model.OrganizationStatusDisabled).Error; err != nil {
		t.Fatal(err)
	}
	groupDisabled := f.createGroup(disabledOrg.Id, "Disabled Group", model.GroupTypeDefault)
	userA := f.createUser("user-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	userB := f.createUser("user-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	userDisabledOrg := f.createUser("user-disabled", model.RoleSelfService, disabledOrg.Id, model.OrgRoleMember, groupDisabled.Id)
	dgDisabled := f.createDeviceGroup(disabledOrg.Id, "Disabled Devices")

	ruleA, err := AllService.AccessService.CreateUserGroupRule(f.groupA.Id, groupA2.Id, f.admin)
	if err != nil {
		t.Fatalf("same-org rule create: %v", err)
	}
	if _, err := AllService.AccessService.CreateUserGroupRule(f.groupA.Id, groupA2.Id, f.admin); !errors.Is(err, ErrAccessUserGroupRuleExists) {
		t.Fatalf("duplicate rule error = %v, want ErrAccessUserGroupRuleExists", err)
	}
	for _, tc := range []struct {
		name     string
		from, to uint
	}{
		{"cross org", f.groupA.Id, groupB2.Id},
		{"org zero target", f.groupA.Id, groupOrg0.Id},
		{"disabled org", groupDisabled.Id, groupDisabled.Id},
		{"missing group", f.groupA.Id, 999999},
	} {
		t.Run("rule "+tc.name, func(t *testing.T) {
			if _, err := AllService.AccessService.CreateUserGroupRule(tc.from, tc.to, f.admin); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("CreateUserGroupRule(%d,%d) error = %v, want ErrRecordNotFound", tc.from, tc.to, err)
			}
		})
	}

	userGrant, err := AllService.AccessService.CreateDeviceGroupGrant(f.dgA.Id, model.GranteeTypeUser, userA.Id, f.admin)
	if err != nil {
		t.Fatalf("same-org user grant: %v", err)
	}
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(f.dgA.Id, model.GranteeTypeUser, userA.Id, f.admin); !errors.Is(err, ErrAccessDeviceGroupGrantExists) {
		t.Fatalf("duplicate grant error = %v, want ErrAccessDeviceGroupGrantExists", err)
	}
	groupGrant, err := AllService.AccessService.CreateDeviceGroupGrant(f.dgA.Id, model.GranteeTypeGroup, groupA2.Id, f.admin)
	if err != nil {
		t.Fatalf("same-org group grant: %v", err)
	}
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(f.dgA.Id, "everyone", userA.Id, f.admin); !errors.Is(err, ErrAccessGranteeTypeInvalid) {
		t.Fatalf("invalid grantee type error = %v", err)
	}
	for _, tc := range []struct {
		name          string
		dg, granteeID uint
		granteeType   model.GranteeType
	}{
		{"cross-org user", f.dgA.Id, userB.Id, model.GranteeTypeUser},
		{"cross-org group", f.dgA.Id, groupB2.Id, model.GranteeTypeGroup},
		{"global staff user", f.dgA.Id, f.admin.Id, model.GranteeTypeUser},
		{"org zero device group", f.createDeviceGroup(0, "Org0 Device").Id, userA.Id, model.GranteeTypeUser},
		{"disabled org", dgDisabled.Id, userDisabledOrg.Id, model.GranteeTypeUser},
		{"missing device group", 999999, userA.Id, model.GranteeTypeUser},
	} {
		t.Run("grant "+tc.name, func(t *testing.T) {
			if _, err := AllService.AccessService.CreateDeviceGroupGrant(tc.dg, tc.granteeType, tc.granteeID, f.admin); !errors.Is(err, gorm.ErrRecordNotFound) {
				t.Fatalf("CreateDeviceGroupGrant error = %v, want ErrRecordNotFound", err)
			}
		})
	}

	rows := auditRowsFor(t, f, f.orgA.Id, model.ServerAuditActionUserGroupRuleCreate)
	if len(rows) != 1 || rows[0].OrganizationId != f.orgA.Id {
		t.Fatalf("rule create audit = %+v, want one with org A", rows)
	}
	grantRows := auditRowsFor(t, f, f.orgA.Id, model.ServerAuditActionDeviceGroupGrantCreate)
	if len(grantRows) != 2 || grantRows[0].OrganizationId != f.orgA.Id {
		t.Fatalf("grant create audits = %+v, want two with org A", grantRows)
	}

	ruleB, err := AllService.AccessService.CreateUserGroupRule(f.groupB.Id, groupB2.Id, f.admin)
	if err != nil {
		t.Fatalf("org B rule create: %v", err)
	}
	grantB, err := AllService.AccessService.CreateDeviceGroupGrant(f.dgB.Id, model.GranteeTypeUser, userB.Id, f.admin)
	if err != nil {
		t.Fatalf("org B grant create: %v", err)
	}
	manualRule := &model.UserGroupRule{FromGroupId: f.groupA.Id, ToGroupId: groupB2.Id}
	if err := f.db.Create(manualRule).Error; err != nil {
		t.Fatalf("manual cross-org rule: %v", err)
	}
	manualGrant := &model.DeviceGroupGrant{DeviceGroupId: f.dgA.Id, GranteeType: model.GranteeTypeUser, GranteeId: userB.Id}
	if err := f.db.Create(manualGrant).Error; err != nil {
		t.Fatalf("manual cross-org grant: %v", err)
	}

	rulesA, err := AllService.AccessService.ListUserGroupRulesInScope(scopeA(f), 1, 10, 0, 0)
	if err != nil {
		t.Fatalf("scope A rules: %v", err)
	}
	if rulesA.Total != 1 || rulesA.UserGroupRules[0].Id != ruleA.Id {
		t.Fatalf("scope A rules = %+v, want only own rule", rulesA)
	}
	grantsA, err := AllService.AccessService.ListDeviceGroupGrantsInScope(scopeA(f), 1, 10, 0, "", 0)
	if err != nil {
		t.Fatalf("scope A grants: %v", err)
	}
	if grantsA.Total != 2 {
		t.Fatalf("scope A grants total = %d, want two valid org A grants", grantsA.Total)
	}
	for _, grant := range grantsA.DeviceGroupGrants {
		if grant.Id == manualGrant.Id || grant.Id == grantB.Id {
			t.Fatalf("scope A grants leaked %+v", grant)
		}
	}
	if err := AllService.AccessService.DeleteUserGroupRuleInScope(scopeA(f), ruleB.Id, f.admin); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign rule delete scope error = %v", err)
	}
	if err := AllService.AccessService.DeleteDeviceGroupGrantInScope(scopeA(f), manualGrant.Id, f.admin); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("manual cross-org grant scope delete error = %v", err)
	}
	if err := AllService.AccessService.DeleteDeviceGroupGrantInScope(scopeA(f), grantB.Id, f.admin); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign grant scope delete error = %v", err)
	}
	if err := AllService.AccessService.DeleteUserGroupRuleInScope(scopeA(f), ruleA.Id, f.admin); err != nil {
		t.Fatalf("own rule scoped delete: %v", err)
	}
	if err := AllService.AccessService.DeleteDeviceGroupGrantInScope(scopeA(f), groupGrant.Id, f.admin); err != nil {
		t.Fatalf("own grant scoped delete: %v", err)
	}
	deleteRuleAudits := auditRowsFor(t, f, f.orgA.Id, model.ServerAuditActionUserGroupRuleDelete)
	if len(deleteRuleAudits) != 1 || deleteRuleAudits[0].OrganizationId != f.orgA.Id {
		t.Fatalf("rule delete audit = %+v", deleteRuleAudits)
	}
	deleteGrantAudits := auditRowsFor(t, f, f.orgA.Id, model.ServerAuditActionDeviceGroupGrantDelete)
	if len(deleteGrantAudits) != 1 || deleteGrantAudits[0].OrganizationId != f.orgA.Id {
		t.Fatalf("grant delete audit = %+v", deleteGrantAudits)
	}
	_ = userGrant
	_ = ruleB
	_ = grantB
}

func auditRowsFor(t *testing.T, f *orgScopeFixture, orgID uint, action string) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := f.db.Where("organization_id = ? AND action = ?", orgID, action).
		Order("id asc").Find(&rows).Error; err != nil {
		t.Fatalf("audit rows: %v", err)
	}
	return rows
}

func TestACLEvaluatorOrganizationIsolation(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	groupA2 := f.createGroup(f.orgA.Id, "A2", model.GroupTypeDefault)
	groupB2 := f.createGroup(f.orgB.Id, "B2", model.GroupTypeDefault)
	subjectA := f.createUser("subject-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	ownerA := f.createUser("owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, groupA2.Id)
	subjectB := f.createUser("subject-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	ownerB := f.createUser("owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, groupB2.Id)
	dgA2 := f.createDeviceGroup(f.orgA.Id, "A2 Devices")
	dgA3 := f.createDeviceGroup(f.orgA.Id, "A3 Devices")

	seq := 1
	peer := func(id string, mutate func(*model.Peer)) *model.Peer {
		t.Helper()
		guid := fmt.Sprintf("%032x", 0x4000+seq)
		seq++
		return f.createPeer(id, func(p *model.Peer) {
			p.Guid = &guid
			if mutate != nil {
				mutate(p)
			}
		})
	}
	decide := func(peer *model.Peer, operatorID uint) model.AccessDecision {
		t.Helper()
		decision, err := DecideRegistrationAccess(DB, *peer.Guid, operatorID, false, model.AccessRoutePunch, "")
		if err != nil {
			t.Fatalf("DecideRegistrationAccess(%s): %v", peer.Id, err)
		}
		return decision
	}

	ownPeer := peer("own-a", func(p *model.Peer) {
		p.UserId = subjectA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	if d := decide(ownPeer, subjectA.Id); !d.Allow || d.Reason != model.AccessReasonOwnDevice {
		t.Fatalf("same-org own device = %+v", d)
	}

	rulePeer := peer("owner-a-peer", func(p *model.Peer) {
		p.UserId = ownerA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	if _, err := AllService.AccessService.CreateUserGroupRule(f.groupA.Id, groupA2.Id, f.admin); err != nil {
		t.Fatalf("valid org A rule: %v", err)
	}
	if d := decide(rulePeer, subjectA.Id); !d.Allow || d.Reason != model.AccessReasonUserGroupRule {
		t.Fatalf("same-org rule = %+v", d)
	}

	crossPeer := peer("owner-b-peer", func(p *model.Peer) {
		p.UserId = ownerB.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	// Direct DB insertion bypasses creation validation to prove the evaluator
	// never grants from a cross-org row.
	if err := f.db.Create(&model.UserGroupRule{FromGroupId: f.groupA.Id, ToGroupId: groupB2.Id}).Error; err != nil {
		t.Fatalf("manual cross-org rule: %v", err)
	}
	if d := decide(crossPeer, subjectA.Id); d.Allow || d.Reason != model.AccessReasonOrganizationDenied {
		t.Fatalf("cross-org user rule decision = %+v, want organization_denied", d)
	}

	dgPeer := peer("dg-a-peer", func(p *model.Peer) { p.GroupId = f.dgA.Id })
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(f.dgA.Id, model.GranteeTypeUser, subjectA.Id, f.admin); err != nil {
		t.Fatalf("valid device grant: %v", err)
	}
	if d := decide(dgPeer, subjectA.Id); !d.Allow || d.Reason != model.AccessReasonDeviceGroupUserGrant {
		t.Fatalf("same-org device grant = %+v", d)
	}

	// A manual cross-org grant on an org A device group must not grant.
	manualPeer := peer("dg-a2-peer", func(p *model.Peer) { p.GroupId = dgA2.Id })
	if err := f.db.Create(&model.DeviceGroupGrant{
		DeviceGroupId: dgA2.Id, GranteeType: model.GranteeTypeUser, GranteeId: subjectB.Id,
	}).Error; err != nil {
		t.Fatalf("manual cross-org grant: %v", err)
	}
	if d := decide(manualPeer, subjectA.Id); d.Allow || d.Reason != model.AccessReasonNoGrant {
		t.Fatalf("manual cross-org grant for other user = %+v, want no_grant", d)
	}
	if d := decide(manualPeer, subjectB.Id); d.Allow || d.Reason != model.AccessReasonOrganizationDenied {
		t.Fatalf("cross-org grant owner access = %+v, want organization_denied", d)
	}
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(dgA2.Id, model.GranteeTypeUser, subjectA.Id, f.admin); err != nil {
		t.Fatalf("grant to same-org subject: %v", err)
	}
	if d := decide(manualPeer, subjectA.Id); !d.Allow || d.Reason != model.AccessReasonDeviceGroupUserGrant {
		t.Fatalf("same-org grant after manual foreign row = %+v", d)
	}

	groupPeer := peer("dg-a3-peer", func(p *model.Peer) { p.GroupId = dgA3.Id })
	if _, err := AllService.AccessService.CreateDeviceGroupGrant(dgA3.Id, model.GranteeTypeGroup, f.groupA.Id, f.admin); err != nil {
		t.Fatalf("oroup grant org A: %v", err)
	}
	if d := decide(groupPeer, subjectA.Id); !d.Allow || d.Reason != model.AccessReasonDeviceGroupGroupGrant {
		t.Fatalf("same-org group grant = %+v", d)
	}

	// Global staff have subject org 0 and no implicit managed-device access.
	if d := decide(ownPeer, f.admin.Id); d.Allow || d.Reason != model.AccessReasonOrganizationDenied {
		t.Fatalf("global staff managed access = %+v, want organization_denied", d)
	}

	// Global unassigned policy remains global under isolation.
	unassigned := peer("unassigned", nil)
	for _, tc := range []struct {
		mode       string
		anonymous  bool
		operatorID uint
		wantAllow  bool
		wantReason model.AccessReason
	}{
		{model.AccessUnassignedAny, true, 0, true, model.AccessReasonUnassignedAny},
		{model.AccessUnassignedLoggedIn, false, subjectA.Id, true, model.AccessReasonUnassignedLoggedIn},
		{model.AccessUnassignedLoggedIn, true, 0, false, model.AccessReasonUnassignedLoginRequired},
		{model.AccessUnassignedAdminOnly, false, f.admin.Id, true, model.AccessReasonUnassignedAdminOnly},
		{model.AccessUnassignedAdminOnly, false, subjectA.Id, false, model.AccessReasonUnassignedAdminRequired},
	} {
		var policy model.AccessPolicy
		if err := f.db.Where("id = ?", model.AccessPolicyID).First(&policy).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			policy = model.AccessPolicy{Id: model.AccessPolicyID}
		}
		policy.Unassigned = tc.mode
		if err := f.db.Save(&policy).Error; err != nil {
			t.Fatalf("save policy: %v", err)
		}
		decision, err := DecideRegistrationAccess(DB, *unassigned.Guid, tc.operatorID, tc.anonymous, model.AccessRouteRelay, "")
		if err != nil {
			t.Fatalf("unassigned %s: %v", tc.mode, err)
		}
		if decision.Allow != tc.wantAllow || decision.Reason != tc.wantReason {
			t.Fatalf("unassigned %s anon=%v = %+v, want allow=%v reason=%s",
				tc.mode, tc.anonymous, decision, tc.wantAllow, tc.wantReason)
		}
	}
	_ = subjectB
}
