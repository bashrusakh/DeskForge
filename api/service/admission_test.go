package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// newAdmissionTestDB provides the ACL tables plus user sessions, wired into the
// package globals.
func newAdmissionTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newAccessTestDB(t)
	if err := db.AutoMigrate(&model.UserToken{}); err != nil {
		t.Fatalf("migrate user token table: %v", err)
	}
	return db
}

func mustCreateSession(t *testing.T, db *gorm.DB, userId uint, token string, expiredAt int64) *model.UserToken {
	t.Helper()
	session := &model.UserToken{UserId: userId, Token: token, ExpiredAt: expiredAt}
	if err := db.Create(session).Error; err != nil {
		t.Fatalf("create session: %v", err)
	}
	return session
}

func futureUnix() int64 { return time.Now().Add(time.Hour).Unix() }

func pastUnix() int64 { return time.Now().Add(-time.Hour).Unix() }

type admissionFixture struct {
	guid       string
	operatorId uint
	token      string
}

// TestDecideAdmissionMatrix runs the ACL matrix through the admission entry
// point: a consistent session (or anonymous) reaches the registration
// decision, and every route yields the same answer because the current matrix
// is route-independent.
func TestDecideAdmissionMatrix(t *testing.T) {
	cases := []struct {
		name       string
		seed       func(t *testing.T, db *gorm.DB) admissionFixture
		wantAllow  bool
		wantReason model.AccessReason
	}{
		{
			name: "owner session",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xd1)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				mustCreateSession(t, db, owner.Id, "owner-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: owner.Id, token: "owner-token"}
			},
			wantAllow: true, wantReason: model.AccessReasonOwnDevice,
		},
		{
			name: "group rule session",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xd2)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				if err := db.Create(&model.UserGroupRule{FromGroupId: accessGroupA, ToGroupId: accessGroupB}).Error; err != nil {
					t.Fatalf("create rule: %v", err)
				}
				mustCreateSession(t, db, subject.Id, "subject-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: subject.Id, token: "subject-token"}
			},
			wantAllow: true, wantReason: model.AccessReasonUserGroupRule,
		},
		{
			name: "session without grant",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xd3)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				mustCreateSession(t, db, subject.Id, "subject-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: subject.Id, token: "subject-token"}
			},
			wantReason: model.AccessReasonNoGrant,
		},
		{
			name: "anonymous under any",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				guid := projectionGuid(0xd4)
				mustCreateAccessPeer(t, db, guid, nil)
				return admissionFixture{guid: guid}
			},
			wantAllow: true, wantReason: model.AccessReasonUnassignedAny,
		},
		{
			name: "anonymous under logged_in",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedLoggedIn}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				guid := projectionGuid(0xd5)
				mustCreateAccessPeer(t, db, guid, nil)
				return admissionFixture{guid: guid}
			},
			wantReason: model.AccessReasonUnassignedLoginRequired,
		},
		{
			name: "anonymous under admin_only",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAdminOnly}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				guid := projectionGuid(0xd6)
				mustCreateAccessPeer(t, db, guid, nil)
				return admissionFixture{guid: guid}
			},
			wantReason: model.AccessReasonUnassignedAdminRequired,
		},
		{
			name: "logged_in session",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedLoggedIn}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xd7)
				mustCreateAccessPeer(t, db, guid, nil)
				mustCreateSession(t, db, subject.Id, "subject-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: subject.Id, token: "subject-token"}
			},
			wantAllow: true, wantReason: model.AccessReasonUnassignedLoggedIn,
		},
		{
			name: "admin session under admin_only",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAdminOnly}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				admin := mustCreateAccessAdmin(t, db)
				guid := projectionGuid(0xd8)
				mustCreateAccessPeer(t, db, guid, nil)
				mustCreateSession(t, db, admin.Id, "admin-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: admin.Id, token: "admin-token"}
			},
			wantAllow: true, wantReason: model.AccessReasonUnassignedAdminOnly,
		},
		{
			name: "unknown registration",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				mustCreateSession(t, db, subject.Id, "subject-token", futureUnix())
				return admissionFixture{guid: projectionGuid(0xd9), operatorId: subject.Id, token: "subject-token"}
			},
			wantReason: model.AccessReasonRegistrationMissing,
		},
		{
			name: "disabled operator with a valid session",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				operator := mustCreateAccessUser(t, db, "disabled", accessGroupA, model.COMMON_STATUS_DISABLED)
				guid := projectionGuid(0xda)
				mustCreateAccessPeer(t, db, guid, nil)
				mustCreateSession(t, db, operator.Id, "operator-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: operator.Id, token: "operator-token"}
			},
			wantReason: model.AccessReasonOperatorDisabled,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newAdmissionTestDB(t)
			fixture := tc.seed(t, db)
			for _, route := range []model.AccessRoute{
				model.AccessRoutePunch, model.AccessRouteRelay, model.AccessRouteLocal, model.AccessRouteSwitch,
			} {
				decision, err := AllService.AccessService.DecideAdmission(fixture.guid, fixture.operatorId, route, fixture.token, "")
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

// TestDecideAdmissionSessionRules pins the session gate in front of the
// matrix: a token is never downgraded to anonymous, an unproven operator is
// never trusted, and no failed session check falls through to the ACL.
func TestDecideAdmissionSessionRules(t *testing.T) {
	cases := []struct {
		name  string
		seed  func(t *testing.T, db *gorm.DB) admissionFixture
		want  model.AccessReason
		allow bool
	}{
		{
			name: "revoked session row",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe1)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				session := mustCreateSession(t, db, owner.Id, "revoked-token", futureUnix())
				if err := db.Delete(session).Error; err != nil {
					t.Fatalf("delete session: %v", err)
				}
				return admissionFixture{guid: guid, operatorId: owner.Id, token: "revoked-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "expired session",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe2)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				mustCreateSession(t, db, owner.Id, "expired-token", pastUnix())
				return admissionFixture{guid: guid, operatorId: owner.Id, token: "expired-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "session expiring exactly now is expired",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe3)
				mustCreateAccessPeer(t, db, guid, nil)
				mustCreateSession(t, db, owner.Id, "boundary-token", time.Now().Unix())
				return admissionFixture{guid: guid, operatorId: owner.Id, token: "boundary-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "token of another user",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				holder := mustCreateAccessUser(t, db, "holder", accessGroupA, model.COMMON_STATUS_ENABLE)
				other := mustCreateAccessUser(t, db, "other", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe4)
				mustCreateAccessPeer(t, db, guid, nil)
				mustCreateSession(t, db, holder.Id, "holder-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: other.Id, token: "holder-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "foreign token never uses the target owner",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				holder := mustCreateAccessUser(t, db, "holder", accessGroupA, model.COMMON_STATUS_ENABLE)
				owner := mustCreateAccessUser(t, db, "owner", accessGroupB, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe5)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				mustCreateSession(t, db, holder.Id, "holder-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: owner.Id, token: "holder-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "unknown token never anonymous",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				if err := db.Create(&model.AccessPolicy{Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny}).Error; err != nil {
					t.Fatalf("create policy: %v", err)
				}
				guid := projectionGuid(0xe6)
				mustCreateAccessPeer(t, db, guid, nil)
				return admissionFixture{guid: guid, token: "no-such-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "token without a claimed operator",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				subject := mustCreateAccessUser(t, db, "subject", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe7)
				mustCreateAccessPeer(t, db, guid, nil)
				mustCreateSession(t, db, subject.Id, "subject-token", futureUnix())
				return admissionFixture{guid: guid, token: "subject-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "operator without a token",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				owner := mustCreateAccessUser(t, db, "owner", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe8)
				mustCreateAccessPeer(t, db, guid, func(peer *model.Peer) {
					peer.UserId = owner.Id
					peer.AssignmentState = model.PeerAssignmentStateVerified
				})
				return admissionFixture{guid: guid, operatorId: owner.Id}
			},
			want: model.AccessReasonSessionInvalid,
		},
		{
			name: "session for an operator id that does not exist",
			seed: func(t *testing.T, db *gorm.DB) admissionFixture {
				holder := mustCreateAccessUser(t, db, "holder", accessGroupA, model.COMMON_STATUS_ENABLE)
				guid := projectionGuid(0xe9)
				mustCreateAccessPeer(t, db, guid, nil)
				mustCreateSession(t, db, holder.Id, "holder-token", futureUnix())
				return admissionFixture{guid: guid, operatorId: 9999, token: "holder-token"}
			},
			want: model.AccessReasonSessionInvalid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newAdmissionTestDB(t)
			fixture := tc.seed(t, db)
			for _, route := range []model.AccessRoute{
				model.AccessRoutePunch, model.AccessRouteRelay, model.AccessRouteLocal, model.AccessRouteSwitch,
			} {
				decision, err := AllService.AccessService.DecideAdmission(fixture.guid, fixture.operatorId, route, fixture.token, "")
				if err != nil {
					t.Fatalf("route %q: %v", route, err)
				}
				if decision.Allow != tc.allow || decision.Reason != tc.want {
					t.Fatalf("route %q: decision = %+v, want allow=%v reason=%s", route, decision, tc.allow, tc.want)
				}
			}
		})
	}
}

// TestDecideAdmissionDatabaseError pins fail-closed behavior: a nil or closed
// database returns evaluation_error with the error, never an allow, and the
// error never carries the session token.
func TestDecideAdmissionDatabaseError(t *testing.T) {
	const token = "database-error-token"
	accessService := &AccessService{}
	previousDB := DB
	DB = nil
	t.Cleanup(func() { DB = previousDB })
	decision, err := accessService.DecideAdmission(projectionGuid(0xf1), 1, model.AccessRoutePunch, token, "")
	if err == nil {
		t.Fatal("nil database returned no error")
	}
	if decision.Allow || decision.Reason != model.AccessReasonEvaluationError {
		t.Fatalf("nil database decision = %+v, want a deny with %s", decision, model.AccessReasonEvaluationError)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaks the session token: %v", err)
	}

	db := newAdmissionTestDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	decision, err = accessService.DecideAdmission(projectionGuid(0xf2), 1, model.AccessRouteRelay, token, "")
	if err == nil {
		t.Fatal("closed database returned no error")
	}
	if decision.Allow || decision.Reason != model.AccessReasonEvaluationError {
		t.Fatalf("closed database decision = %+v, want a deny with %s", decision, model.AccessReasonEvaluationError)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaks the session token: %v", err)
	}

	decision, err = (&PolicyHandler{}).Admission(context.Background(), projectionGuid(0xf3), 1, model.AccessRouteLocal, token, "")
	if err == nil {
		t.Fatal("closed database context call returned no error")
	}
	if decision.Allow || decision.Reason != model.AccessReasonEvaluationError {
		t.Fatalf("closed database context decision = %+v, want a deny with %s", decision, model.AccessReasonEvaluationError)
	}
}
