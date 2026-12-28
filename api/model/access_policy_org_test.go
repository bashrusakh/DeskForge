package model

import "testing"

func TestEvaluateAccessOrganizationIsolation(t *testing.T) {
	baseTarget := AccessTarget{
		Matched: true, AssignedUserId: 2, AssignedUserGroupId: 3,
		AssignmentState: PeerAssignmentStateVerified,
		OrganizationId:  10, OwnerOrganizationId: 10, OwnerGroupOrganizationId: 10,
	}
	baseSubject := AccessSubject{
		UserId: 1, GroupId: 4, GroupOrganizationId: 10, OrganizationId: 10,
	}
	tests := []struct {
		name    string
		subject AccessSubject
		target  AccessTarget
		rules   AccessRules
		allow   bool
		reason  AccessReason
	}{
		{
			name:    "same organization own device",
			subject: AccessSubject{UserId: 2, GroupId: 3, GroupOrganizationId: 10, OrganizationId: 10},
			target:  baseTarget,
			rules:   AccessRules{OrganizationIsolation: true},
			allow:   true, reason: AccessReasonOwnDevice,
		},
		{
			name:    "cross organization switch bypass does not bypass",
			subject: AccessSubject{UserId: 1, GroupId: 4, GroupOrganizationId: 10, OrganizationId: 10, SwitchAuthorized: true},
			target: func() AccessTarget {
				t := baseTarget
				t.OrganizationId, t.OwnerOrganizationId, t.OwnerGroupOrganizationId = 20, 20, 20
				return t
			}(),
			rules: AccessRules{
				OrganizationIsolation: true,
				SwitchBypass:          true,
				UserGroupAllow:        map[uint]map[uint]bool{4: {3: true}},
			},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "anonymous cross organization switch bypass denied",
			subject: AccessSubject{SwitchAuthorized: true},
			target:  baseTarget,
			rules: AccessRules{
				OrganizationIsolation: true,
				SwitchBypass:          true,
			},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "cross organization target",
			subject: baseSubject,
			target: func() AccessTarget {
				t := baseTarget
				t.OrganizationId, t.OwnerOrganizationId, t.OwnerGroupOrganizationId = 20, 20, 20
				return t
			}(),
			rules: AccessRules{OrganizationIsolation: true},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "org zero denied",
			subject: AccessSubject{UserId: 1, GroupId: 0, OrganizationId: 0},
			target:  baseTarget,
			rules:   AccessRules{OrganizationIsolation: true},
			allow:   false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "inconsistent owner group denied",
			subject: baseSubject,
			target: func() AccessTarget {
				t := baseTarget
				t.OwnerGroupOrganizationId = 99
				return t
			}(),
			rules: AccessRules{OrganizationIsolation: true, UserGroupAllow: map[uint]map[uint]bool{4: {3: true}}},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "inconsistent device group denied",
			subject: baseSubject,
			target: func() AccessTarget {
				t := baseTarget
				t.AssignedGroupId = 8
				t.DeviceGroupOrganizationId = 99
				return t
			}(),
			rules: AccessRules{OrganizationIsolation: true, DeviceGroupUserGrants: map[uint]map[uint]bool{8: {1: true}}},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "unassigned global policy stays global",
			subject: AccessSubject{UserId: 1, GroupId: 0, OrganizationId: 0},
			target:  AccessTarget{Matched: true, AssignmentState: PeerAssignmentStateNone},
			rules:   AccessRules{OrganizationIsolation: true, Unassigned: AccessUnassignedAny},
			allow:   true, reason: AccessReasonUnassignedAny,
		},
		{
			name:    "legacy matrix remains without isolation",
			subject: AccessSubject{UserId: 2},
			target:  baseTarget,
			rules:   AccessRules{},
			allow:   true, reason: AccessReasonOwnDevice,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			decision := EvaluateAccess(tc.subject, tc.target, tc.rules)
			if decision.Allow != tc.allow || decision.Reason != tc.reason {
				t.Fatalf("decision = %+v, want allow=%v reason=%s", decision, tc.allow, tc.reason)
			}
		})
	}
}

func TestEvaluateAccessGlobalStaffOwnDeviceDefaultOrganization(t *testing.T) {
	baseTarget := AccessTarget{
		Matched: true, AssignedUserId: 2, AssignedUserGroupId: 3,
		AssignmentState: PeerAssignmentStateVerified, AssignedUserGlobalStaff: true,
		AssignedGroupId: 8, DeviceGroupOrganizationKnown: true, DeviceGroupOrganizationId: 10,
		OwnerGroupOrganizationId: 10,
	}
	baseSubject := AccessSubject{UserId: 2, IsGlobalStaff: true}
	tests := []struct {
		name    string
		subject AccessSubject
		mutate  func(*AccessTarget, *AccessRules)
		allow   bool
		reason  AccessReason
	}{
		{
			name:    "global staff own device in default organization group",
			subject: baseSubject,
			mutate: func(_ *AccessTarget, r *AccessRules) {
				r.DefaultOrganizationId = 10
			},
			allow: true, reason: AccessReasonOwnDevice,
		},
		{
			name:    "global staff own device in another organization group denied",
			subject: baseSubject,
			mutate: func(_ *AccessTarget, r *AccessRules) {
				r.DefaultOrganizationId = 20
			},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "unknown default organization does not admit group",
			subject: baseSubject,
			allow:   false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "global staff own device in org-zero group remains allowed",
			subject: baseSubject,
			mutate: func(t *AccessTarget, r *AccessRules) {
				t.DeviceGroupOrganizationId = 0
				r.DefaultOrganizationId = 10
			},
			allow: true, reason: AccessReasonOwnDevice,
		},
		{
			name:    "unresolved device group is not default",
			subject: baseSubject,
			mutate: func(t *AccessTarget, r *AccessRules) {
				t.DeviceGroupOrganizationKnown = false
				r.DefaultOrganizationId = 10
			},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "another global staff user cannot use a group grant",
			subject: AccessSubject{UserId: 9, IsGlobalStaff: true},
			mutate: func(_ *AccessTarget, r *AccessRules) {
				r.DefaultOrganizationId = 10
				r.DeviceGroupUserGrants = map[uint]map[uint]bool{8: {9: true}}
				r.DeviceGroupGroupGrants = map[uint]map[uint]bool{8: {4: true}}
			},
			allow: false, reason: AccessReasonOrganizationDenied,
		},
		{
			name:    "unverified owner denied before exception",
			subject: baseSubject,
			mutate: func(t *AccessTarget, r *AccessRules) {
				t.AssignmentState = PeerAssignmentStateUnverified
				r.DefaultOrganizationId = 10
			},
			allow: false, reason: AccessReasonAssignedUserUnverified,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := baseTarget
			rules := AccessRules{OrganizationIsolation: true}
			if tc.mutate != nil {
				tc.mutate(&target, &rules)
			}
			decision := EvaluateAccess(tc.subject, target, rules)
			if decision.Allow != tc.allow || decision.Reason != tc.reason {
				t.Fatalf("decision = %+v, want allow=%v reason=%s", decision, tc.allow, tc.reason)
			}
		})
	}
}
