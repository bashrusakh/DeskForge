package service

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

const (
	accessGroupA      uint = 1
	accessGroupB      uint = 2
	accessDeviceGroup uint = 5
)

func boolPtr(value bool) *bool { return &value }

// newAccessTestDB provides the peer projection plus the ACL tables, wired into
// the package globals.
func newAccessTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newPeerProjectionDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.AccessPolicy{}, &model.UserGroupRule{}, &model.DeviceGroupGrant{}); err != nil {
		t.Fatalf("migrate access tables: %v", err)
	}
	previousDB, previousServices := DB, AllService
	DB = db
	AllService = &Service{AccessService: &AccessService{}}
	t.Cleanup(func() { DB, AllService = previousDB, previousServices })
	return db
}

func mustCreateAccessUser(t *testing.T, db *gorm.DB, username string, groupId uint, status model.StatusCode) *model.User {
	t.Helper()
	user := &model.User{Username: username, GroupId: groupId, Status: status}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user %q: %v", username, err)
	}
	return user
}

func mustCreateAccessAdmin(t *testing.T, db *gorm.DB) *model.User {
	t.Helper()
	admin := &model.User{Username: "admin", GroupId: accessGroupA, Status: model.COMMON_STATUS_ENABLE, Role: model.RoleAdmin}
	if err := db.Create(admin).Error; err != nil {
		t.Fatalf("create admin: %v", err)
	}
	return admin
}

// mustCreateAccessPeer creates a matched projection row with a known enabled
// HBBS status, the state a fresh registration has after its HBBS read. Tests
// that need another status or match state mutate it.
func mustCreateAccessPeer(t *testing.T, db *gorm.DB, guid string, mutate func(*model.Peer)) *model.Peer {
	t.Helper()
	peer := &model.Peer{
		Id: "device-" + guid[:8], Guid: &guid, MatchState: model.PeerMatchStateMatched,
		HbbsStatus: statusPtr(0), HbbsStatusAt: 100,
	}
	if mutate != nil {
		mutate(peer)
	}
	mustCreatePeer(t, db, peer)
	return peer
}

type accessFixture struct {
	guid       string
	operatorId uint
	anonymous  bool
}

// TestDecideForRegistration pins the service loading rules around the matrix:
// the requester is reloaded and must exist and be enabled, only a matched
// registration with a known HBBS status is eligible, quarantined and gone rows
// never expose a stale assignment, the policy row is optional but fail-closed
// and only the singleton id is read, and every route value yields the same
// decision because the current matrix is route-independent.
func TestDecideForRegistration(t *testing.T) {
	cases := []struct {
		name       string
		seed       func(t *testing.T, db *gorm.DB) accessFixture
		wantAllow  bool
		wantReason model.AccessReason
	}{
		{
			name: "verified owner on a matched registration",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xa1)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				return accessFixture{guid: guid, operatorId: owner.Id}
			},
			wantAllow: true, wantReason: model.AccessReasonOwnDevice,
		},
		{
			name: "missing registration",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				operator := mustCreateAccessUser(t, db, "operator", accessGroupA, model.COMMON_STATUS_ENABLE)
				return accessFixture{guid: projectionGuid(0xa2), operatorId: operator.Id}
			},
			wantReason: model.AccessReasonRegistrationMissing,
		},
		{
			name: "missing operator account denies",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				guid := projectionGuid(0xa3)
				mustCreateAccessPeer(t, db, guid, nil)
				return accessFixture{guid: guid, operatorId: 9999}
			},
			wantReason: model.AccessReasonOperatorMissing,
		},
		{
			name: "disabled operator account denies",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				operator := mustCreateAccessUser(t, db, "disabled-operator", accessGroupA, model.COMMON_STATUS_DISABLED)
				guid := projectionGuid(0xa4)
				mustCreateAccessPeer(t, db, guid, nil)
				return accessFixture{guid: guid, operatorId: operator.Id}
			},
			wantReason: model.AccessReasonOperatorDisabled,
		},
		{
			name: "quarantined registration never exposes a stale assignment",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xa5)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.MatchState = model.PeerMatchStateQuarantined
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				return accessFixture{guid: guid, operatorId: owner.Id}
			},
			wantReason: model.AccessReasonRegistrationQuarantined,
		},
		{
			name: "registration gone never exposes a stale assignment",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xa6)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.MatchState = model.PeerMatchStateRegistrationGone
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				return accessFixture{guid: guid, operatorId: owner.Id}
			},
			wantReason: model.AccessReasonRegistrationGone,
		},
		{
			name: "unreconciled registration is not matched",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				operator := mustCreateAccessUser(t, db, "operator", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xa7)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.MatchState = model.PeerMatchStateUnreconciled
				})
				return accessFixture{guid: guid, operatorId: operator.Id}
			},
			wantReason: model.AccessReasonTargetInvalid,
		},
		{
			name: "unknown HBBS status denies instead of allowing",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				operator := mustCreateAccessUser(t, db, "operator", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xa8)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.HbbsStatus = nil
					peer.HbbsStatusAt = 0
				})
				return accessFixture{guid: guid, operatorId: operator.Id}
			},
			wantReason: model.AccessReasonTargetStatusUnknown,
		},
		{
			name: "HBBS status without a confirmation instant is unknown",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				operator := mustCreateAccessUser(t, db, "operator", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xa9)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.HbbsStatusAt = 0
				})
				return accessFixture{guid: guid, operatorId: operator.Id}
			},
			wantReason: model.AccessReasonTargetStatusUnknown,
		},
		{
			name: "disabled device denies its owner",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xaa)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
					peer.HbbsStatus = statusPtr(1)
				})
				return accessFixture{guid: guid, operatorId: owner.Id}
			},
			wantReason: model.AccessReasonTargetDisabled,
		},
		{
			name: "blocked assigned user overrides a group grant",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "blocked-owner", accessGroupB, model.COMMON_STATUS_DISABLED)
				guid := projectionGuid(0xab)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.GroupId = accessDeviceGroup
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupA, ToGroupId: accessGroupB}).Error; err != nil {
					t.Fatalf("create rule: %v", err)
				}
				if err := db.Create(&model.DeviceGroupGrant{DeviceGroupId: accessDeviceGroup, GranteeType: model.GranteeTypeGroup, GranteeId: accessGroupA}).Error; err != nil {
					t.Fatalf("create grant: %v", err)
				}
				return accessFixture{guid: guid, operatorId: subject.Id}
			},
			wantReason: model.AccessReasonAssignedUserBlocked,
		},
		{
			name: "missing assigned account is not a permission",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				operator := mustCreateAccessUser(t, db, "operator", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xac)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = 9999
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				return accessFixture{guid: guid, operatorId: operator.Id}
			},
			wantReason: model.AccessReasonAssignedUserBlocked,
		},
		{
			name: "unverified assignment is not a permission",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				operator := mustCreateAccessUser(t, db, "operator", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xad)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateUnverified
				})
				return accessFixture{guid: guid, operatorId: operator.Id}
			},
			wantReason: model.AccessReasonAssignedUserUnverified,
		},
		{
			name: "directional user group rule",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xae)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupA, ToGroupId: accessGroupB}).Error; err != nil {
					t.Fatalf("create rule: %v", err)
				}
				return accessFixture{guid: guid, operatorId: subject.Id}
			},
			wantAllow: true, wantReason: model.AccessReasonUserGroupRule,
		},
		{
			name: "reversed user group rule does not apply",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xaf)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupB, ToGroupId: accessGroupA}).Error; err != nil {
					t.Fatalf("create rule: %v", err)
				}
				return accessFixture{guid: guid, operatorId: subject.Id}
			},
			wantReason: model.AccessReasonNoGrant,
		},
		{
			name: "device group direct user grant",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xb0)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.GroupId = accessDeviceGroup
				})
				if err := db.Create(&model.DeviceGroupGrant{DeviceGroupId: accessDeviceGroup, GranteeType: model.GranteeTypeUser, GranteeId: subject.Id}).Error; err != nil {
					t.Fatalf("create grant: %v", err)
				}
				return accessFixture{guid: guid, operatorId: subject.Id}
			},
			wantAllow: true, wantReason: model.AccessReasonDeviceGroupUserGrant,
		},
		{
			name: "device group user group grant",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xb1)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.GroupId = accessDeviceGroup
				})
				if err := db.Create(&model.DeviceGroupGrant{DeviceGroupId: accessDeviceGroup, GranteeType: model.GranteeTypeGroup, GranteeId: accessGroupA}).Error; err != nil {
					t.Fatalf("create grant: %v", err)
				}
				return accessFixture{guid: guid, operatorId: subject.Id}
			},
			wantAllow: true, wantReason: model.AccessReasonDeviceGroupGroupGrant,
		},
		{
			name: "unassigned uses the stored policy",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				guid := projectionGuid(0xb2)
				mustCreateAccessPeer(t, db, guid, nil)
				return accessFixture{guid: guid, anonymous: true}
			},
			wantAllow: true, wantReason: model.AccessReasonUnassignedAny,
		},
		{
			name: "reloaded administrator uses the admin-only policy",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAdminOnly}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				admin := mustCreateAccessAdmin(t, db)
				guid := projectionGuid(0xb8)
				mustCreateAccessPeer(t, db, guid, nil)
				return accessFixture{guid: guid, operatorId: admin.Id}
			},
			wantAllow: true, wantReason: model.AccessReasonUnassignedAdminOnly,
		},
		{
			name: "unassigned without a policy row fails closed",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				admin := mustCreateAccessAdmin(t, db)
				guid := projectionGuid(0xb3)
				mustCreateAccessPeer(t, db, guid, nil)
				return accessFixture{guid: guid, operatorId: admin.Id}
			},
			wantReason: model.AccessReasonUnassignedPolicyUninitialized,
		},
		{
			name: "unassigned with an empty policy fails closed",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				guid := projectionGuid(0xb4)
				mustCreateAccessPeer(t, db, guid, nil)
				return accessFixture{guid: guid, anonymous: true}
			},
			wantReason: model.AccessReasonUnassignedPolicyUninitialized,
		},
		{
			name: "a policy row with another id is ignored",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				if err := db.Create(&model.AccessPolicy{Id: 2, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				guid := projectionGuid(0xb5)
				mustCreateAccessPeer(t, db, guid, nil)
				return accessFixture{guid: guid, anonymous: true}
			},
			wantReason: model.AccessReasonUnassignedPolicyUninitialized,
		},
		{
			name: "anonymous on an assigned device",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xb6)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				return accessFixture{guid: guid, anonymous: true}
			},
			wantReason: model.AccessReasonAnonymousAssigned,
		},
		{
			name: "administrator has no implicit exception",
			seed: func(t *testing.T, db *gorm.DB) accessFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				admin := mustCreateAccessAdmin(t, db)
				guid := projectionGuid(0xb7)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				return accessFixture{guid: guid, operatorId: admin.Id}
			},
			wantReason: model.AccessReasonNoGrant,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newAccessTestDB(t)
			fixture := tc.seed(t, db)
			for _, route := range []model.AccessRoute{
				model.AccessRoutePunch, model.AccessRouteRelay, model.AccessRouteLocal, model.AccessRouteSwitch,
			} {
				decision, err := AllService.AccessService.DecideForRegistration(fixture.guid, fixture.operatorId, fixture.anonymous, route, "")
				if err != nil {
					t.Fatalf("route %q: %v", route, err)
				}
				if decision.Allow != tc.wantAllow || decision.Reason != tc.wantReason {
					t.Fatalf("route %q: decision = %+v, want allow=%v reason=%s", route, decision, tc.wantAllow, tc.wantReason)
				}
			}
		})
	}
}

type accessUserRuleQuery struct {
	sql  string
	vars []interface{}
}

func captureAccessUserRuleQueries(t *testing.T, db *gorm.DB) *[]accessUserRuleQuery {
	t.Helper()
	var queries []accessUserRuleQuery
	callbackName := "test:capture_access_user_rule_queries"
	if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]model.UserGroupRule); !ok {
			return
		}
		queries = append(queries, accessUserRuleQuery{
			sql:  tx.Statement.SQL.String(),
			vars: append([]interface{}(nil), tx.Statement.Vars...),
		})
	}); err != nil {
		t.Fatalf("register user rule query capture: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
	return &queries
}

// TestDecideRegistrationAccessUserGroupRuleLookup pins the directional pair
// lookup: an eligible request queries only (requester group, assigned user
// group) and allows only that exact direction, while requests that cannot
// match a user group rule skip the query and a query failure fails closed.
func TestDecideRegistrationAccessUserGroupRuleLookup(t *testing.T) {
	t.Run("exact directional pair is queried and allows", func(t *testing.T) {
		db := newAccessTestDB(t)
		subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
		owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
		guid := projectionGuid(0xc4)
		mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
			peer.UserId = owner.Id
			peer.AssignmentState = model.PeerAssignmentStateVerified
		})
		for _, rule := range []model.UserGroupRule{
			{FromGroupId: accessGroupA, ToGroupId: accessGroupB},
			{FromGroupId: accessGroupB, ToGroupId: accessGroupA},
			{FromGroupId: accessGroupA, ToGroupId: accessGroupA},
			{FromGroupId: 3, ToGroupId: accessGroupB},
		} {
			rule := rule
			if err := db.Create(&rule).Error; err != nil {
				t.Fatalf("create rule %+v: %v", rule, err)
			}
		}
		queries := captureAccessUserRuleQueries(t, db)
		decision, err := DecideRegistrationAccess(db, guid, subject.Id, false, model.AccessRoutePunch, "")
		if err != nil {
			t.Fatalf("decide: %v", err)
		}
		if !decision.Allow || decision.Reason != model.AccessReasonUserGroupRule {
			t.Fatalf("decision = %+v, want allow with %s", decision, model.AccessReasonUserGroupRule)
		}
		if len(*queries) != 1 {
			t.Fatalf("user group rule queries = %d, want 1", len(*queries))
		}
		query := (*queries)[0]
		if !strings.Contains(query.sql, "from_group_id = ?") || !strings.Contains(query.sql, "to_group_id = ?") {
			t.Fatalf("user group rule query = %q, want both directional ids filtered", query.sql)
		}
		if len(query.vars) != 2 || query.vars[0] != accessGroupA || query.vars[1] != accessGroupB {
			t.Fatalf("user group rule query vars = %v, want [%d %d]", query.vars, accessGroupA, accessGroupB)
		}
	})

	t.Run("reversed or unrelated rules do not allow", func(t *testing.T) {
		cases := []struct {
			name  string
			rules []model.UserGroupRule
		}{
			{name: "reversed", rules: []model.UserGroupRule{
				{FromGroupId: accessGroupB, ToGroupId: accessGroupA},
			}},
			{name: "unrelated and transitive", rules: []model.UserGroupRule{
				{FromGroupId: accessGroupA, ToGroupId: 3},
				{FromGroupId: 3, ToGroupId: accessGroupB},
				{FromGroupId: 3, ToGroupId: accessGroupA},
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				db := newAccessTestDB(t)
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xc5)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				for _, rule := range tc.rules {
					rule := rule
					if err := db.Create(&rule).Error; err != nil {
						t.Fatalf("create rule %+v: %v", rule, err)
					}
				}
				queries := captureAccessUserRuleQueries(t, db)
				decision, err := DecideRegistrationAccess(db, guid, subject.Id, false, model.AccessRoutePunch, "")
				if err != nil {
					t.Fatalf("decide: %v", err)
				}
				if decision.Allow || decision.Reason != model.AccessReasonNoGrant {
					t.Fatalf("decision = %+v, want deny with %s", decision, model.AccessReasonNoGrant)
				}
				if len(*queries) != 1 {
					t.Fatalf("user group rule queries = %d, want 1", len(*queries))
				}
			})
		}
	})

	t.Run("paths without a relevant group pair skip the query", func(t *testing.T) {
		cases := []struct {
			name       string
			seed       func(t *testing.T, db *gorm.DB) (string, uint, bool)
			wantReason model.AccessReason
		}{
			{
				name: "anonymous on an assigned device",
				seed: func(t *testing.T, db *gorm.DB) (string, uint, bool) {
					owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
					guid := projectionGuid(0xc6)
					mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
						peer.UserId = owner.Id
						peer.AssignmentState = model.PeerAssignmentStateVerified
					})
					if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupA, ToGroupId: accessGroupB}).Error; err != nil {
						t.Fatalf("create rule: %v", err)
					}
					return guid, 0, true
				},
				wantReason: model.AccessReasonAnonymousAssigned,
			},
			{
				name: "requester without a group",
				seed: func(t *testing.T, db *gorm.DB) (string, uint, bool) {
					subject := mustCreateAccessUser(t, db, "subject", 0, model.COMMON_STATUS_ENABLE)
					owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
					guid := projectionGuid(0xc7)
					mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
						peer.UserId = owner.Id
						peer.AssignmentState = model.PeerAssignmentStateVerified
					})
					if err := db.Create(&model.UserGroupRule{FromGroupId: 0, ToGroupId: accessGroupB}).Error; err != nil {
						t.Fatalf("create rule: %v", err)
					}
					return guid, subject.Id, false
				},
				wantReason: model.AccessReasonNoGrant,
			},
			{
				name: "assigned user without a group",
				seed: func(t *testing.T, db *gorm.DB) (string, uint, bool) {
					subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
					owner := mustCreateAccessUser(t, db, "owner", 0, model.COMMON_STATUS_ENABLE)
					guid := projectionGuid(0xc8)
					mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
						peer.UserId = owner.Id
						peer.AssignmentState = model.PeerAssignmentStateVerified
					})
					if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupA, ToGroupId: 0}).Error; err != nil {
						t.Fatalf("create rule: %v", err)
					}
					return guid, subject.Id, false
				},
				wantReason: model.AccessReasonNoGrant,
			},
			{
				name: "missing assigned account",
				seed: func(t *testing.T, db *gorm.DB) (string, uint, bool) {
					subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
					guid := projectionGuid(0xc9)
					mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
						peer.UserId = 9999
						peer.AssignmentState = model.PeerAssignmentStateVerified
					})
					if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupA, ToGroupId: accessGroupB}).Error; err != nil {
						t.Fatalf("create rule: %v", err)
					}
					return guid, subject.Id, false
				},
				wantReason: model.AccessReasonAssignedUserBlocked,
			},
			{
				name: "unverified assignment",
				seed: func(t *testing.T, db *gorm.DB) (string, uint, bool) {
					subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
					owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
					guid := projectionGuid(0xca)
					mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
						peer.UserId = owner.Id
						peer.AssignmentState = model.PeerAssignmentStateUnverified
					})
					if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupA, ToGroupId: accessGroupB}).Error; err != nil {
						t.Fatalf("create rule: %v", err)
					}
					return guid, subject.Id, false
				},
				wantReason: model.AccessReasonAssignedUserUnverified,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				db := newAccessTestDB(t)
				guid, operatorId, anonymous := tc.seed(t, db)
				queries := captureAccessUserRuleQueries(t, db)
				decision, err := DecideRegistrationAccess(db, guid, operatorId, anonymous, model.AccessRoutePunch, "")
				if err != nil {
					t.Fatalf("decide: %v", err)
				}
				if decision.Allow || decision.Reason != tc.wantReason {
					t.Fatalf("decision = %+v, want deny with %s", decision, tc.wantReason)
				}
				if len(*queries) != 0 {
					t.Fatalf("user group rule queries = %d, want 0", len(*queries))
				}
			})
		}
	})

	t.Run("query failure when executed fails closed", func(t *testing.T) {
		db := newAccessTestDB(t)
		subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
		owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
		guid := projectionGuid(0xcb)
		mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
			peer.UserId = owner.Id
			peer.AssignmentState = model.PeerAssignmentStateVerified
		})
		callbackName := "test:fail_access_user_rule_lookup"
		if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Dest.(*[]model.UserGroupRule); ok {
				_ = tx.AddError(errors.New("user group rule query failed"))
			}
		}); err != nil {
			t.Fatalf("register user rule failure: %v", err)
		}
		t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
		decision, err := DecideRegistrationAccess(db, guid, subject.Id, false, model.AccessRoutePunch, "")
		if err == nil || !strings.Contains(err.Error(), "access decision: load user group rules") {
			t.Fatalf("error = %v, want load user group rules error", err)
		}
		if decision.Allow || decision.Reason != model.AccessReasonEvaluationError {
			t.Fatalf("decision = %+v, want deny with %s", decision, model.AccessReasonEvaluationError)
		}
	})
}

// TestDecideRegistrationAccessEvaluationError pins the fail-closed error path:
// a nil or closed database returns evaluation_error with the error, never an
// allow.
func TestDecideRegistrationAccessEvaluationError(t *testing.T) {
	decision, err := DecideRegistrationAccess(nil, projectionGuid(0xc1), 0, true, model.AccessRoutePunch, "")
	if err == nil {
		t.Fatal("nil database returned no error")
	}
	if decision.Allow || decision.Reason != model.AccessReasonEvaluationError {
		t.Fatalf("nil database decision = %+v, want a deny with %s", decision, model.AccessReasonEvaluationError)
	}

	previousDB := DB
	DB = nil
	t.Cleanup(func() { DB = previousDB })
	decision, err = (&AccessService{}).DecideForRegistration(projectionGuid(0xc2), 0, true, model.AccessRouteLocal, "")
	if err == nil {
		t.Fatal("nil service database returned no error")
	}
	if decision.Allow || decision.Reason != model.AccessReasonEvaluationError {
		t.Fatalf("nil service database decision = %+v, want a deny with %s", decision, model.AccessReasonEvaluationError)
	}

	db := newPeerProjectionDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	decision, err = DecideRegistrationAccess(db, projectionGuid(0xc3), 0, true, model.AccessRouteRelay, "")
	if err == nil {
		t.Fatal("closed database returned no error")
	}
	if decision.Allow || decision.Reason != model.AccessReasonEvaluationError {
		t.Fatalf("closed database decision = %+v, want a deny with %s", decision, model.AccessReasonEvaluationError)
	}
}
