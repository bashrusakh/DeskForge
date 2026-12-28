package service

import (
	"testing"

	"rustdesk-server/api/model"
)

func TestGlobalOwnerOwnDeviceOrganizationBoundaries(t *testing.T) {
	cases := []struct {
		name                 string
		ownerRole            model.Role
		requesterOther       bool
		anonymous            bool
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
			ownerRole: model.RoleAdmin, requesterOther: false,
			wantAllow: true, wantReason: model.AccessReasonOwnDevice,
		},
		{
			name:      "own device in confirmed org-zero device group remains allowed",
			ownerRole: model.RoleOperator, deviceGroup: "org-zero",
			wantAllow: true, wantReason: model.AccessReasonOwnDevice,
		},
		{
			name:      "own device in nonzero-org device group remains denied",
			ownerRole: model.RoleAdmin, deviceGroup: "org-a",
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "missing device group is not inferred as global",
			ownerRole: model.RoleAdmin, deviceGroup: "missing",
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "another global user cannot use the device-group grant",
			ownerRole: model.RoleOperator, requesterOther: true,
			deviceGroup: "org-zero", groupGrant: true,
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:       "org-zero non-global owner does not qualify",
			ownerRole:  model.RoleSelfService,
			wantReason: model.AccessReasonOrganizationDenied,
		},
		{
			name:      "unverified owner remains denied",
			ownerRole: model.RoleAdmin, unverifiedAssignment: true,
			wantReason: model.AccessReasonAssignedUserUnverified,
		},
		{
			name:      "blocked owner remains denied",
			ownerRole: model.RoleOperator, requesterOther: true, blockedOwner: true,
			wantReason: model.AccessReasonAssignedUserBlocked,
		},
		{
			name:      "gone registration remains denied",
			ownerRole: model.RoleAdmin, registrationGone: true,
			wantReason: model.AccessReasonRegistrationGone,
		},
		{
			name:      "disabled device remains denied",
			ownerRole: model.RoleAdmin, disabledDevice: true,
			wantReason: model.AccessReasonTargetDisabled,
		},
		{
			name:      "unknown device status remains denied",
			ownerRole: model.RoleAdmin, unknownStatus: true,
			wantReason: model.AccessReasonTargetStatusUnknown,
		},
		{
			name:      "anonymous caller remains denied",
			ownerRole: model.RoleAdmin, anonymous: true,
			wantReason: model.AccessReasonOrganizationDenied,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, true)
			ownerOrgID := uint(0)
			ownerOrgRole := ""
			owner := f.createUser("global-owner", tc.ownerRole, ownerOrgID, ownerOrgRole, f.groupA.Id)
			if tc.blockedOwner {
				if err := f.db.Model(&model.User{}).Where("id = ?", owner.Id).
					Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
					t.Fatalf("block owner: %v", err)
				}
			}

			requester := owner
			if tc.requesterOther {
				requester = f.admin
			}
			if tc.anonymous {
				requester = nil
			}

			deviceGroupID := uint(0)
			switch tc.deviceGroup {
			case "org-zero":
				deviceGroupID = f.createDeviceGroup(0, "Server-level devices").Id
			case "org-a":
				deviceGroupID = f.dgA.Id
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
