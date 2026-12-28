package service

import (
	"testing"

	"rustdesk-server/api/model"
)

func TestGlobalOwnerOwnDeviceOrganizationBoundaries(t *testing.T) {
	cases := []struct {
		name                 string
		ownerRole            model.Role
		requester            string
		deviceGroup          string
		groupGrant           bool
		unverifiedAssignment bool
		blockedOwner         bool
		registrationGone     bool
		disabledDevice       bool
		unknownStatus        bool
		wantAllow            bool
		wantReason           model.AccessReason
	}{
		{
			name:      "own device ignores the global owner's default-org user group",
			ownerRole: model.RoleAdmin,
			wantAllow: true, wantReason: model.AccessReasonOwnDevice,
		},
		{
			name:      "own device in confirmed org-zero device group remains allowed",
			ownerRole: model.RoleOperator, deviceGroup: "org-zero",
			wantAllow: true, wantReason: model.AccessReasonOwnDevice,
		},
		{
			name:      "own device in default organization device group remains allowed",
			ownerRole: model.RoleAuditor, deviceGroup: "default-org",
			wantAllow: true, wantReason: model.AccessReasonOwnDevice,
		},
		{
			name:      "own device in another organization device group remains denied",
			ownerRole: model.RoleAdmin, deviceGroup: "other-org",
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "missing device group is not inferred as global",
			ownerRole: model.RoleAdmin, deviceGroup: "missing",
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "another global user cannot use the org-zero device-group grant",
			ownerRole: model.RoleOperator, requester: "other-global",
			deviceGroup: "org-zero", groupGrant: true,
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "another global user cannot use the default-org device-group grant",
			ownerRole: model.RoleOperator, requester: "other-global",
			deviceGroup: "default-org", groupGrant: true,
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "default-organization member cannot use the device-group grant",
			ownerRole: model.RoleAdmin, requester: "default-org-member",
			deviceGroup: "default-org", groupGrant: true,
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "another organization member cannot access the global owner's device",
			ownerRole: model.RoleAuditor, requester: "other-org-member",
			deviceGroup: "default-org", groupGrant: true,
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:       "org-zero non-global owner does not qualify",
			ownerRole:  model.RoleSelfService,
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "unverified owner remains denied",
			ownerRole: model.RoleAdmin, deviceGroup: "default-org", unverifiedAssignment: true,
			wantReason: model.AccessReasonAssignedUserUnverified,
		},
		{
			name:      "blocked owner remains denied",
			ownerRole: model.RoleOperator, requester: "other-global", blockedOwner: true,
			deviceGroup: "default-org",
			wantReason:  model.AccessReasonAssignedUserBlocked,
		},
		{
			name:      "gone registration remains denied",
			ownerRole: model.RoleAdmin, deviceGroup: "default-org", registrationGone: true,
			wantReason: model.AccessReasonRegistrationGone,
		},
		{
			name:      "disabled device remains denied",
			ownerRole: model.RoleAdmin, deviceGroup: "default-org", disabledDevice: true,
			wantReason: model.AccessReasonTargetDisabled,
		},
		{
			name:      "unknown device status remains denied",
			ownerRole: model.RoleAdmin, deviceGroup: "default-org", unknownStatus: true,
			wantReason: model.AccessReasonTargetStatusUnknown,
		},
		{
			name:      "anonymous caller remains denied",
			ownerRole: model.RoleAdmin, requester: "anonymous", deviceGroup: "default-org",
			wantReason: model.AccessReasonOrganizationDenied,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, true)
			defaultOrgID, err := defaultOrganizationID(f.db)
			if err != nil || defaultOrgID != f.orgA.Id {
				t.Fatalf("default organization = %d err=%v, want lowest-id org %d", defaultOrgID, err, f.orgA.Id)
			}
			owner := f.createUser("global-owner", tc.ownerRole, 0, "", f.groupA.Id)
			if tc.blockedOwner {
				if err := f.db.Model(&model.User{}).Where("id = ?", owner.Id).
					Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
					t.Fatalf("block owner: %v", err)
				}
			}

			requester := owner
			switch tc.requester {
			case "other-global":
				requester = f.admin
			case "default-org-member":
				requester = f.createUser("default-org-member", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			case "other-org-member":
				requester = f.createUser("other-org-member", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
			case "anonymous":
				requester = nil
			}

			deviceGroupID := uint(0)
			switch tc.deviceGroup {
			case "org-zero":
				deviceGroupID = f.createDeviceGroup(0, "Server-level devices").Id
			case "default-org":
				deviceGroupID = f.dgA.Id
			case "other-org":
				deviceGroupID = f.dgB.Id
			case "missing":
				deviceGroupID = 999999
			}
			guid := projectionGuid(0xe2)
			peer := f.createPeer("global-owner-device", func(p *model.Peer) {
				p.Guid = &guid
				p.UserId = owner.Id
				p.GroupId = deviceGroupID
				p.AssignmentState = model.PeerAssignmentStateVerified
				if tc.unverifiedAssignment {
					p.AssignmentState = model.PeerAssignmentStateUnverified
				}
				if tc.registrationGone {
					p.MatchState = model.PeerMatchStateRegistrationGone
				}
				if tc.disabledDevice {
					p.HbbsStatus = statusPtr(1)
				}
				if tc.unknownStatus {
					p.HbbsStatus = nil
					p.HbbsStatusAt = 0
				}
			})
			if tc.groupGrant {
				if err := f.db.Create(&model.DeviceGroupGrant{
					DeviceGroupId: deviceGroupID, GranteeType: model.GranteeTypeUser, GranteeId: requester.Id,
				}).Error; err != nil {
					t.Fatalf("seed group grant: %v", err)
				}
			}

			operatorID := uint(0)
			token := ""
			if requester != nil {
				operatorID = requester.Id
				token = "active-session"
				mustCreateSession(t, f.db, requester.Id, token, futureUnix())
			}
			decision, err := AllService.AccessService.DecideAdmission(*peer.Guid, operatorID, model.AccessRoutePunch, token, "")
			if err != nil {
				t.Fatalf("DecideAdmission: %v", err)
			}
			if decision.Allow != tc.wantAllow || decision.Reason != tc.wantReason {
				t.Fatalf("decision = %+v, want allow=%v reason=%s", decision, tc.wantAllow, tc.wantReason)
			}
		})
	}
}

func TestGlobalOwnerOwnDeviceFlagOffUnchanged(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	owner := f.createUser("flag-off-global-owner", model.RoleAdmin, 0, "", f.groupA.Id)
	other := f.createUser("flag-off-member", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
	deviceGroup := f.createDeviceGroup(f.orgB.Id, "Other organization devices")
	guid := projectionGuid(0xe3)
	peer := f.createPeer("flag-off-global-owner-device", func(p *model.Peer) {
		p.Guid = &guid
		p.UserId = owner.Id
		p.GroupId = deviceGroup.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	mustCreateSession(t, f.db, owner.Id, "owner-session", futureUnix())
	mustCreateSession(t, f.db, other.Id, "other-session", futureUnix())

	decision, err := AllService.AccessService.DecideAdmission(*peer.Guid, owner.Id, model.AccessRoutePunch, "owner-session", "")
	if err != nil || !decision.Allow || decision.Reason != model.AccessReasonOwnDevice {
		t.Fatalf("flag-off owner decision = %+v err=%v, want own_device", decision, err)
	}
	decision, err = AllService.AccessService.DecideAdmission(*peer.Guid, other.Id, model.AccessRoutePunch, "other-session", "")
	if err != nil || decision.Allow || decision.Reason != model.AccessReasonNoGrant {
		t.Fatalf("flag-off other user decision = %+v err=%v, want no_grant", decision, err)
	}
}
