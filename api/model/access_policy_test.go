package model

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const (
	aclGroupA      uint = 1
	aclGroupB      uint = 2
	aclUserA       uint = 10
	aclUserB       uint = 11
	aclOtherInA    uint = 12
	aclAdminUser   uint = 90
	aclDeviceGroup uint = 5
)

var (
	aclAnonymous = AccessSubject{Anonymous: true}
	aclUserInA   = AccessSubject{UserId: aclUserA, GroupId: aclGroupA}
	aclUserInB   = AccessSubject{UserId: aclUserB, GroupId: aclGroupB}
	aclPeerInA   = AccessSubject{UserId: aclOtherInA, GroupId: aclGroupA}
	aclAdminInA  = AccessSubject{UserId: aclAdminUser, GroupId: aclGroupA, IsAdmin: true}
)

func aclOwned(userId, groupId uint) AccessTarget {
	return AccessTarget{
		Matched: true, AssignedUserId: userId, AssignedUserGroupId: groupId,
		AssignmentState: PeerAssignmentStateVerified,
	}
}

func aclUnassigned(mode string) AccessRules {
	return NewAccessRules(AccessPolicy{Unassigned: mode}, nil, nil)
}

func aclUserGroupRules(rules ...UserGroupRule) AccessRules {
	return NewAccessRules(AccessPolicy{}, rules, nil)
}

func aclGrantRules(grants ...DeviceGroupGrant) AccessRules {
	return NewAccessRules(AccessPolicy{}, nil, grants)
}

// TestEvaluateAccessMatrix covers the A06 matrix: global policy modes,
// assignment paths, union and denial precedence, and the fail-closed states.
func TestEvaluateAccessMatrix(t *testing.T) {
	unassigned := AccessTarget{Matched: true}
	ownedByA := aclOwned(aclUserA, aclGroupA)
	ownedByB := aclOwned(aclUserB, aclGroupB)
	ownedByBWithGroup := aclOwned(aclUserB, aclGroupB)
	ownedByBWithGroup.AssignedGroupId = aclDeviceGroup
	blockedOwnerWithGroup := ownedByBWithGroup
	blockedOwnerWithGroup.AssignedUserBlocked = true
	groupOnly := AccessTarget{Matched: true, AssignedGroupId: aclDeviceGroup}
	disabledWithGroup := groupOnly
	disabledWithGroup.Disabled = true
	unverifiedWithGroup := AccessTarget{
		Matched: true, AssignedUserId: aclUserB, AssignedUserGroupId: aclGroupB,
		AssignedGroupId: aclDeviceGroup, AssignmentState: PeerAssignmentStateUnverified,
	}
	userGrantA := DeviceGroupGrant{DeviceGroupId: aclDeviceGroup, GranteeType: GranteeTypeUser, GranteeId: aclUserA}
	groupGrantA := DeviceGroupGrant{DeviceGroupId: aclDeviceGroup, GranteeType: GranteeTypeGroup, GranteeId: aclGroupA}

	cases := []struct {
		name       string
		subject    AccessSubject
		target     AccessTarget
		rules      AccessRules
		wantAllow  bool
		wantReason AccessReason
	}{
		// Global policy for a device with no assignment at all.
		{"unassigned any allows anonymous", aclAnonymous, unassigned, aclUnassigned(AccessUnassignedAny), true, AccessReasonUnassignedAny},
		{"unassigned any allows user", aclUserInA, unassigned, aclUnassigned(AccessUnassignedAny), true, AccessReasonUnassignedAny},
		{"unassigned logged_in allows user", aclUserInA, unassigned, aclUnassigned(AccessUnassignedLoggedIn), true, AccessReasonUnassignedLoggedIn},
		{"unassigned logged_in denies anonymous", aclAnonymous, unassigned, aclUnassigned(AccessUnassignedLoggedIn), false, AccessReasonUnassignedLoginRequired},
		{"unassigned admin_only allows admin", aclAdminInA, unassigned, aclUnassigned(AccessUnassignedAdminOnly), true, AccessReasonUnassignedAdminOnly},
		{"unassigned admin_only denies user", aclUserInA, unassigned, aclUnassigned(AccessUnassignedAdminOnly), false, AccessReasonUnassignedAdminRequired},
		{"unassigned admin_only denies anonymous", aclAnonymous, unassigned, aclUnassigned(AccessUnassignedAdminOnly), false, AccessReasonUnassignedAdminRequired},
		{"unassigned admin_only denies an anonymous admin", AccessSubject{Anonymous: true, IsAdmin: true}, unassigned, aclUnassigned(AccessUnassignedAdminOnly), false, AccessReasonUnassignedAdminRequired},
		{"unassigned uninitialized denies anonymous", aclAnonymous, unassigned, AccessRules{}, false, AccessReasonUnassignedPolicyUninitialized},
		{"unassigned uninitialized denies admin", aclAdminInA, unassigned, AccessRules{}, false, AccessReasonUnassignedPolicyUninitialized},
		{"unassigned unknown mode denies", aclUserInA, unassigned, aclUnassigned("bogus"), false, AccessReasonUnassignedPolicyUninitialized},

		// Own assignment.
		{"own device allows", aclUserInA, ownedByA, AccessRules{}, true, AccessReasonOwnDevice},
		{"own device wins over a group rule", aclUserInA, ownedByA, aclUserGroupRules(UserGroupRule{FromGroupId: aclGroupA, ToGroupId: aclGroupA}), true, AccessReasonOwnDevice},
		{"blocked owner denies its own device", aclUserInA, func() AccessTarget {
			target := ownedByA
			target.AssignedUserBlocked = true
			return target
		}(), aclUserGroupRules(UserGroupRule{FromGroupId: aclGroupA, ToGroupId: aclGroupA}), false, AccessReasonAssignedUserBlocked},

		// User-group paths are directional and never implicit.
		{"same group without a rule is not implicit", aclPeerInA, ownedByA, AccessRules{}, false, AccessReasonNoGrant},
		{"intra-group rule allows", aclPeerInA, ownedByA, aclUserGroupRules(UserGroupRule{FromGroupId: aclGroupA, ToGroupId: aclGroupA}), true, AccessReasonUserGroupRule},
		{"directional rule A to B allows A user on B device", aclUserInA, ownedByB, aclUserGroupRules(UserGroupRule{FromGroupId: aclGroupA, ToGroupId: aclGroupB}), true, AccessReasonUserGroupRule},
		{"directional rule B to A allows B user on A device", aclUserInB, ownedByA, aclUserGroupRules(UserGroupRule{FromGroupId: aclGroupB, ToGroupId: aclGroupA}), true, AccessReasonUserGroupRule},
		{"reversed rule does not apply", aclUserInA, ownedByB, aclUserGroupRules(UserGroupRule{FromGroupId: aclGroupB, ToGroupId: aclGroupA}), false, AccessReasonNoGrant},

		// Device-group paths.
		{"device group user grant allows", aclUserInA, groupOnly, aclGrantRules(userGrantA), true, AccessReasonDeviceGroupUserGrant},
		{"device group user grant to another user denies", aclUserInB, groupOnly, aclGrantRules(userGrantA), false, AccessReasonNoGrant},
		{"device group group grant allows", aclUserInA, groupOnly, aclGrantRules(groupGrantA), true, AccessReasonDeviceGroupGroupGrant},
		{"device group group grant to another group denies", aclUserInB, groupOnly, aclGrantRules(groupGrantA), false, AccessReasonNoGrant},
		{"device group only ignores the global policy", aclAnonymous, groupOnly, aclUnassigned(AccessUnassignedAny), false, AccessReasonNoGrant},

		// Union of owner and device-group paths, with global denials first.
		{"union: group rule allows while device group grants another user", aclUserInA, ownedByBWithGroup, NewAccessRules(AccessPolicy{},
			[]UserGroupRule{{FromGroupId: aclGroupA, ToGroupId: aclGroupB}},
			[]DeviceGroupGrant{{DeviceGroupId: aclDeviceGroup, GranteeType: GranteeTypeUser, GranteeId: aclUserB}}), true, AccessReasonUserGroupRule},
		{"union: device group user grant allows without a group rule", aclUserInA, ownedByBWithGroup, aclGrantRules(userGrantA), true, AccessReasonDeviceGroupUserGrant},
		{"union: device group group grant allows without a group rule", aclUserInA, ownedByBWithGroup, aclGrantRules(groupGrantA), true, AccessReasonDeviceGroupGroupGrant},
		{"union: no path denies", aclUserInA, ownedByBWithGroup, AccessRules{}, false, AccessReasonNoGrant},
		{"blocked assigned user overrides a device group grant", aclUserInA, blockedOwnerWithGroup, NewAccessRules(AccessPolicy{},
			[]UserGroupRule{{FromGroupId: aclGroupA, ToGroupId: aclGroupB}},
			[]DeviceGroupGrant{groupGrantA}), false, AccessReasonAssignedUserBlocked},
		{"disabled device overrides a device group grant", aclUserInA, disabledWithGroup, aclGrantRules(userGrantA), false, AccessReasonTargetDisabled},
		{"unverified assignment overrides a device group grant", aclUserInA, unverifiedWithGroup, aclGrantRules(userGrantA), false, AccessReasonAssignedUserUnverified},
		{"verified state without an owner is invalid", aclUserInA, AccessTarget{Matched: true, AssignmentState: PeerAssignmentStateVerified, AssignedGroupId: aclDeviceGroup}, aclGrantRules(userGrantA), false, AccessReasonAssignmentInvalid},
		{"stored owner without a verified state is unverified", aclUserInA, AccessTarget{Matched: true, AssignedUserId: aclUserB, AssignedUserGroupId: aclGroupB, AssignmentState: PeerAssignmentStateNone}, aclUserGroupRules(UserGroupRule{FromGroupId: aclGroupA, ToGroupId: aclGroupB}), false, AccessReasonAssignedUserUnverified},

		// Anonymous subjects never get assigned-user rights.
		{"anonymous on an assigned device denies", aclAnonymous, ownedByA, AccessRules{}, false, AccessReasonAnonymousAssigned},
		{"anonymous on an assigned device denies even with a device group", aclAnonymous, ownedByBWithGroup, aclGrantRules(userGrantA), false, AccessReasonAnonymousAssigned},

		// Switch bypass converts only pure permission denials.
		{"switch bypass converts no_grant", AccessSubject{SwitchAuthorized: true}, groupOnly, AccessRules{SwitchBypass: true}, true, AccessReasonSwitchBypass},
		{"switch bypass converts anonymous_assigned", AccessSubject{Anonymous: true, SwitchAuthorized: true}, ownedByA, AccessRules{SwitchBypass: true}, true, AccessReasonSwitchBypass},
		{"switch bypass converts unassigned_login_required", AccessSubject{Anonymous: true, SwitchAuthorized: true}, unassigned, AccessRules{SwitchBypass: true, Unassigned: AccessUnassignedLoggedIn}, true, AccessReasonSwitchBypass},
		{"switch bypass converts unassigned_admin_required", AccessSubject{SwitchAuthorized: true}, unassigned, AccessRules{SwitchBypass: true, Unassigned: AccessUnassignedAdminOnly}, true, AccessReasonSwitchBypass},
		{"switch bypass keeps target_invalid", AccessSubject{SwitchAuthorized: true}, AccessTarget{}, AccessRules{SwitchBypass: true}, false, AccessReasonTargetInvalid},
		{"switch bypass keeps target_disabled", AccessSubject{SwitchAuthorized: true}, disabledWithGroup, AccessRules{SwitchBypass: true}, false, AccessReasonTargetDisabled},
		{"switch bypass keeps assigned_user_unverified", AccessSubject{SwitchAuthorized: true}, unverifiedWithGroup, AccessRules{SwitchBypass: true}, false, AccessReasonAssignedUserUnverified},
		{"switch bypass keeps assignment_invalid", AccessSubject{SwitchAuthorized: true}, AccessTarget{Matched: true, AssignmentState: PeerAssignmentStateVerified}, AccessRules{SwitchBypass: true}, false, AccessReasonAssignmentInvalid},
		{"switch bypass keeps assigned_user_blocked", AccessSubject{SwitchAuthorized: true}, blockedOwnerWithGroup, AccessRules{SwitchBypass: true}, false, AccessReasonAssignedUserBlocked},
		{"switch bypass keeps uninitialized", AccessSubject{SwitchAuthorized: true}, unassigned, AccessRules{SwitchBypass: true}, false, AccessReasonUnassignedPolicyUninitialized},
		{"switch bypass without a grant changes nothing", aclAnonymous, ownedByA, AccessRules{SwitchBypass: true}, false, AccessReasonAnonymousAssigned},

		// An administrator has no implicit exception on a managed device.
		{"administrator has no exception on an assigned device", aclAdminInA, ownedByB, AccessRules{}, false, AccessReasonNoGrant},
		{"administrator has no exception on a device-group device", aclAdminInA, groupOnly, AccessRules{}, false, AccessReasonNoGrant},

		// Registration validity and device status are global denials.
		{"unmatched target denies", aclUserInA, AccessTarget{}, aclUnassigned(AccessUnassignedAny), false, AccessReasonTargetInvalid},
		{"disabled target denies", aclUserInA, AccessTarget{Matched: true, Disabled: true}, aclUnassigned(AccessUnassignedAny), false, AccessReasonTargetDisabled},
		{"disabled target denies before the unassigned policy", aclAnonymous, AccessTarget{Matched: true, Disabled: true}, aclUnassigned(AccessUnassignedAny), false, AccessReasonTargetDisabled},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAccess(tc.subject, tc.target, tc.rules)
			if got.Allow != tc.wantAllow || got.Reason != tc.wantReason {
				t.Fatalf("EvaluateAccess() = %+v, want allow=%v reason=%s", got, tc.wantAllow, tc.wantReason)
			}
		})
	}
}

func accessSchemaDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "access.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&AccessPolicy{}, &UserGroupRule{}, &DeviceGroupGrant{}); err != nil {
		t.Fatalf("migrate access tables: %v", err)
	}
	return db
}

// TestAccessPolicySchemaUniqueness pins the intended uniqueness: one singleton
// policy row, one directional rule per (from,to) with the reverse direction a
// separate row, and one grant per (device group, grantee type, grantee id)
// with no unique index on a grantee id by itself.
func TestAccessPolicySchemaUniqueness(t *testing.T) {
	db := accessSchemaDB(t)

	if err := db.Create(&AccessPolicy{Id: AccessPolicyID, Unassigned: AccessUnassignedAny}).Error; err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := db.Create(&AccessPolicy{Id: AccessPolicyID, Unassigned: AccessUnassignedLoggedIn}).Error; err == nil {
		t.Fatal("a second policy row was accepted; the singleton id must be unique")
	}

	if err := db.Create(&UserGroupRule{FromGroupId: 1, ToGroupId: 2}).Error; err != nil {
		t.Fatalf("create rule: %v", err)
	}
	if err := db.Create(&UserGroupRule{FromGroupId: 1, ToGroupId: 2}).Error; err == nil {
		t.Fatal("duplicate (from,to) rule was accepted")
	}
	if err := db.Create(&UserGroupRule{FromGroupId: 2, ToGroupId: 1}).Error; err != nil {
		t.Fatalf("reverse direction must be a separate row: %v", err)
	}

	if err := db.Create(&DeviceGroupGrant{DeviceGroupId: 1, GranteeType: GranteeTypeUser, GranteeId: 7}).Error; err != nil {
		t.Fatalf("create grant: %v", err)
	}
	if err := db.Create(&DeviceGroupGrant{DeviceGroupId: 1, GranteeType: GranteeTypeUser, GranteeId: 7}).Error; err == nil {
		t.Fatal("duplicate (device group,type,id) grant was accepted")
	}
	if err := db.Create(&DeviceGroupGrant{DeviceGroupId: 1, GranteeType: GranteeTypeGroup, GranteeId: 7}).Error; err != nil {
		t.Fatalf("the same id as another grantee type must be allowed: %v", err)
	}
	if err := db.Create(&DeviceGroupGrant{DeviceGroupId: 2, GranteeType: GranteeTypeUser, GranteeId: 7}).Error; err != nil {
		t.Fatalf("grantee id must not be unique by itself: %v", err)
	}
}
