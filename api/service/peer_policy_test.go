package service

import (
	"context"
	"testing"

	"rustdesk-server/api/model"
)

func TestManagedPeerRegistrationStates(t *testing.T) {
	cases := []struct {
		name            string
		matchState      int
		assignmentState int
		groupId         uint
		want            bool
	}{
		{"matched unassigned ungrouped", model.PeerMatchStateMatched, model.PeerAssignmentStateNone, 0, false},
		{"matched unverified", model.PeerMatchStateMatched, model.PeerAssignmentStateUnverified, 0, true},
		{"matched verified", model.PeerMatchStateMatched, model.PeerAssignmentStateVerified, 0, true},
		{"matched grouped", model.PeerMatchStateMatched, model.PeerAssignmentStateNone, 5, true},
		{"matched verified grouped", model.PeerMatchStateMatched, model.PeerAssignmentStateVerified, 5, true},
		{"quarantined verified grouped", model.PeerMatchStateQuarantined, model.PeerAssignmentStateVerified, 5, false},
		{"registration gone unverified", model.PeerMatchStateRegistrationGone, model.PeerAssignmentStateUnverified, 0, false},
		{"unreconciled unverified", model.PeerMatchStateUnreconciled, model.PeerAssignmentStateUnverified, 0, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newPeerProjectionDB(t)
			guid := projectionGuid(byte(i + 1))
			mustCreatePeer(t, db, &model.Peer{
				Id:              "id",
				Guid:            &guid,
				MatchState:      tc.matchState,
				AssignmentState: tc.assignmentState,
				GroupId:         tc.groupId,
			})
			managed, err := ManagedPeerRegistration(context.Background(), db, guid)
			if err != nil {
				t.Fatalf("ManagedPeerRegistration: %v", err)
			}
			if managed != tc.want {
				t.Fatalf("managed = %v, want %v", managed, tc.want)
			}
		})
	}
}

func TestManagedPeerRegistrationNotFound(t *testing.T) {
	db := newPeerProjectionDB(t)
	managed, err := ManagedPeerRegistration(context.Background(), db, projectionGuid(0xff))
	if err != nil {
		t.Fatalf("ManagedPeerRegistration: %v", err)
	}
	if managed {
		t.Fatal("managed = true for a GUID without a row, want false")
	}
}

func TestManagedPeerRegistrationDatabaseError(t *testing.T) {
	db := newPeerProjectionDB(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}
	if _, err := ManagedPeerRegistration(context.Background(), db, projectionGuid(1)); err == nil {
		t.Fatal("want a database error, got nil")
	}
}

func TestManagedPeerRegistrationCanceledContext(t *testing.T) {
	db := newPeerProjectionDB(t)
	guid := projectionGuid(1)
	mustCreatePeer(t, db, &model.Peer{Id: "id", Guid: &guid})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ManagedPeerRegistration(ctx, db, guid); err == nil {
		t.Fatal("want a context error, got nil")
	}
}

func TestManagedPeerRegistrationNilDatabase(t *testing.T) {
	if _, err := ManagedPeerRegistration(context.Background(), nil, projectionGuid(1)); err == nil {
		t.Fatal("want an error for a nil database, got nil")
	}
}
