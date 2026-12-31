package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// newPeerAdminTestDB adds the account and device-group tables the admin
// assignment/import services reference to the shared peer test database.
func newPeerAdminTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newPeerSessionTestDB(t)
	if err := db.AutoMigrate(&model.User{}, &model.DeviceGroup{}, &model.Organization{}, &model.MutationGuard{}); err != nil {
		t.Fatalf("migrate admin peer tables: %v", err)
	}
	return db
}

func mustCreateUser(t *testing.T, db *gorm.DB, username string) *model.User {
	t.Helper()
	user := &model.User{Username: username}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user %q: %v", username, err)
	}
	return user
}

func mustCreateDeviceGroup(t *testing.T, db *gorm.DB, name string) *model.DeviceGroup {
	t.Helper()
	group := &model.DeviceGroup{Name: name}
	if err := db.Create(group).Error; err != nil {
		t.Fatalf("create device group %q: %v", name, err)
	}
	return group
}

// managedPeer is a matched registration carrying every column assignment must
// never touch.
func managedPeer(seed byte) *model.Peer {
	guid := projectionGuid(seed)
	return &model.Peer{
		Id: "device-" + fmt.Sprintf("%02x", seed), Uuid: projectionBase64Uuid(seed),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
		HbbsOnline: true, LastHbbsSeen: 500, HbbsStatus: statusPtr(1), HbbsStatusAt: 400,
		Hostname: "host", Cpu: "cpu", Memory: "mem", Os: "os", Version: "v",
		Username: "inventory-user", Alias: "alias",
	}
}

func assignUint(value uint) *uint { return &value }

func TestAssignDeviceSetsReplacesAndClears(t *testing.T) {
	db := newPeerAdminTestDB(t)
	userA := mustCreateUser(t, db, "owner-a")
	userB := mustCreateUser(t, db, "owner-b")
	group := mustCreateDeviceGroup(t, db, "office")
	peer := managedPeer(0x81)
	mustCreatePeer(t, db, peer)
	operator := testOperator()

	res, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(userA.Id), assignUint(group.Id), operator)
	if err != nil {
		t.Fatalf("assign: %v", err)
	}
	if res.UserId != userA.Id || res.GroupId != group.Id || res.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("result = %+v", res)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != userA.Id || saved.GroupId != group.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("assignment not saved: %+v", saved)
	}
	if saved.Id != peer.Id || saved.Uuid != peer.Uuid || saved.Guid == nil || *saved.Guid != *peer.Guid ||
		saved.MatchState != peer.MatchState || saved.HbbsOnline != peer.HbbsOnline ||
		saved.LastHbbsSeen != peer.LastHbbsSeen || saved.HbbsStatus == nil ||
		*saved.HbbsStatus != 1 || saved.HbbsStatusAt != peer.HbbsStatusAt ||
		saved.Hostname != peer.Hostname || saved.Username != peer.Username {
		t.Fatalf("assign touched unrelated columns: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerAssign ||
		rows[0].Result != model.ServerAuditResultSuccess ||
		rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != *peer.Guid ||
		rows[0].ObjectId != peer.Id {
		t.Fatalf("audit rows = %+v", rows)
	}
	wantContext := fmt.Sprintf("user_id=0->%d group_id=0->%d assignment_state=%d->%d",
		userA.Id, group.Id, model.PeerAssignmentStateNone, model.PeerAssignmentStateVerified)
	if rows[0].Context != wantContext {
		t.Fatalf("audit context = %q, want %q", rows[0].Context, wantContext)
	}
	for _, secret := range []string{peer.Uuid, peer.Id, operator.Username} {
		if strings.Contains(rows[0].Context, secret) {
			t.Fatalf("audit context carries %q: %+v", secret, rows[0])
		}
	}

	// Replace only the owner: the group is omitted and stays.
	res, err = AllService.PeerService.AssignDevice(peer.RowId, assignUint(userB.Id), nil, operator)
	if err != nil {
		t.Fatalf("replace owner: %v", err)
	}
	if res.UserId != userB.Id || res.GroupId != group.Id {
		t.Fatalf("replace result = %+v", res)
	}
	rows = loadServerAuditRows(t, db)
	if len(rows) != 2 || rows[1].Context != fmt.Sprintf("user_id=%d->%d", userA.Id, userB.Id) {
		t.Fatalf("replace audit = %+v", rows)
	}

	// Explicit 0 unassigns the owner and keeps the group.
	res, err = AllService.PeerService.AssignDevice(peer.RowId, assignUint(0), nil, operator)
	if err != nil {
		t.Fatalf("unassign: %v", err)
	}
	if res.UserId != 0 || res.GroupId != group.Id || res.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("unassign result = %+v", res)
	}
	rows = loadServerAuditRows(t, db)
	wantUnassign := fmt.Sprintf("user_id=%d->0 assignment_state=%d->%d",
		userB.Id, model.PeerAssignmentStateVerified, model.PeerAssignmentStateNone)
	if len(rows) != 3 || rows[2].Context != wantUnassign {
		t.Fatalf("unassign audit = %+v, want context %q", rows, wantUnassign)
	}

	// Repeating the same request is a no-op success without a new entry.
	before := len(loadServerAuditRows(t, db))
	res, err = AllService.PeerService.AssignDevice(peer.RowId, assignUint(0), nil, operator)
	if err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if res.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("repeat result = %+v", res)
	}
	if rows = loadServerAuditRows(t, db); len(rows) != before {
		t.Fatalf("no-op wrote an audit entry: %+v", rows)
	}

	// Explicit 0 clears the group as well.
	res, err = AllService.PeerService.AssignDevice(peer.RowId, nil, assignUint(0), operator)
	if err != nil {
		t.Fatalf("clear group: %v", err)
	}
	if res.GroupId != 0 {
		t.Fatalf("clear group result = %+v", res)
	}
	if rows = loadServerAuditRows(t, db); len(rows) != before+1 ||
		rows[len(rows)-1].Context != fmt.Sprintf("group_id=%d->0", group.Id) {
		t.Fatalf("clear group audit = %+v", rows)
	}
}

// TestAssignDevicePreservesLegacyAssignmentState pins the assignment-state
// rules: an omitted user_id preserves a legacy unverified state exactly, an
// explicit owner (the current one included) verifies it and an explicit 0
// unassigns it. Only a user_id can change the state, never group_id.
func TestAssignDevicePreservesLegacyAssignmentState(t *testing.T) {
	db := newPeerAdminTestDB(t)
	owner := mustCreateUser(t, db, "legacy-owner")
	group := mustCreateDeviceGroup(t, db, "office")
	other := mustCreateDeviceGroup(t, db, "remote")
	peer := managedPeer(0x85)
	peer.UserId = owner.Id
	peer.GroupId = group.Id
	peer.AssignmentState = model.PeerAssignmentStateUnverified
	mustCreatePeer(t, db, peer)
	operator := testOperator()

	// Both fields omitted: the legacy unverified state is preserved exactly
	// and the no-op writes neither a row nor an audit entry.
	res, err := AllService.PeerService.AssignDevice(peer.RowId, nil, nil, operator)
	if err != nil {
		t.Fatalf("empty assign: %v", err)
	}
	if res.UserId != owner.Id || res.GroupId != group.Id || res.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("empty assign result = %+v", res)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != owner.Id || saved.GroupId != group.Id ||
		saved.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("empty assign changed the row: %+v", saved)
	}
	if rows := loadServerAuditRows(t, db); len(rows) != 0 {
		t.Fatalf("empty assign wrote audit rows: %+v", rows)
	}

	// Group-only: the group changes, the assignment state stays unverified.
	res, err = AllService.PeerService.AssignDevice(peer.RowId, nil, assignUint(other.Id), operator)
	if err != nil {
		t.Fatalf("group assign: %v", err)
	}
	if res.UserId != owner.Id || res.GroupId != other.Id || res.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("group assign result = %+v", res)
	}
	saved = loadPeer(t, db, peer.RowId)
	if saved.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("group assign promoted the legacy owner: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Context != fmt.Sprintf("group_id=%d->%d", group.Id, other.Id) {
		t.Fatalf("group assign audit = %+v", rows)
	}

	// Naming the current owner verifies the assignment even though user_id
	// does not change: the admin explicitly named it.
	res, err = AllService.PeerService.AssignDevice(peer.RowId, assignUint(owner.Id), nil, operator)
	if err != nil {
		t.Fatalf("verify owner: %v", err)
	}
	if res.UserId != owner.Id || res.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("verify owner result = %+v", res)
	}
	if saved = loadPeer(t, db, peer.RowId); saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("owner not verified: %+v", saved)
	}
	// The owner id did not change, so the entry is self-describing only
	// through the assignment-state transition.
	wantVerify := fmt.Sprintf("assignment_state=%d->%d",
		model.PeerAssignmentStateUnverified, model.PeerAssignmentStateVerified)
	if rows = loadServerAuditRows(t, db); len(rows) != 2 ||
		rows[1].Result != model.ServerAuditResultSuccess || rows[1].Context != wantVerify {
		t.Fatalf("verify owner audit = %+v, want context %q", rows, wantVerify)
	}

	// Explicit 0 unassigns: owner cleared, state none, group kept.
	res, err = AllService.PeerService.AssignDevice(peer.RowId, assignUint(0), nil, operator)
	if err != nil {
		t.Fatalf("unassign: %v", err)
	}
	if res.UserId != 0 || res.GroupId != other.Id || res.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("unassign result = %+v", res)
	}
	rows = loadServerAuditRows(t, db)
	wantUnassign := fmt.Sprintf("user_id=%d->0 assignment_state=%d->%d",
		owner.Id, model.PeerAssignmentStateVerified, model.PeerAssignmentStateNone)
	if len(rows) != 3 || rows[2].Context != wantUnassign {
		t.Fatalf("unassign audit = %+v, want context %q", rows, wantUnassign)
	}
}

func TestAssignDeviceRejectsInvalidTargets(t *testing.T) {
	db := newPeerAdminTestDB(t)
	peer := managedPeer(0x82)
	mustCreatePeer(t, db, peer)
	quarantined := &model.Peer{Id: "quarantined", MatchState: model.PeerMatchStateQuarantined}
	mustCreatePeer(t, db, quarantined)

	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(9999), nil, testOperator()); !errors.Is(err, ErrPeerAssignUserNotFound) {
		t.Fatalf("unknown user error = %v", err)
	}
	if _, err := AllService.PeerService.AssignDevice(peer.RowId, nil, assignUint(9999), testOperator()); !errors.Is(err, ErrPeerAssignGroupNotFound) {
		t.Fatalf("unknown group error = %v", err)
	}
	if _, err := AllService.PeerService.AssignDevice(quarantined.RowId, assignUint(1), nil, testOperator()); !errors.Is(err, ErrPeerNotMatched) {
		t.Fatalf("unmatched row error = %v", err)
	}
	if _, err := AllService.PeerService.AssignDevice(9999, assignUint(1), nil, testOperator()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing row error = %v", err)
	}
	if saved := loadPeer(t, db, peer.RowId); saved.UserId != 0 || saved.GroupId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("rejected request changed the row: %+v", saved)
	}
	if rows := loadServerAuditRows(t, db); len(rows) != 0 {
		t.Fatalf("rejected requests wrote audit rows: %+v", rows)
	}
}

func TestAssignDeviceAuditFailureRollsBack(t *testing.T) {
	db := newPeerAdminTestDB(t)
	user := mustCreateUser(t, db, "owner")
	peer := managedPeer(0x83)
	mustCreatePeer(t, db, peer)
	mutationRan := traceMutationBeforeAudit(t, db, "peers")
	failServerAuditSuccessInserts(t, db)

	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(user.Id), nil, testOperator()); err == nil {
		t.Fatal("assignment succeeded although its audit entry failed")
	}
	mutationRan()
	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("assignment was not rolled back: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonAuditFailed) {
		t.Fatalf("post-rollback entries = %+v, want one verified audit_failed failure", rows)
	}
}

func TestAssignDeviceLostCommitRecordsUnknown(t *testing.T) {
	db := newPeerAdminTestDB(t)
	user := mustCreateUser(t, db, "owner")
	peer := managedPeer(0x84)
	mustCreatePeer(t, db, peer)
	injectLostCommit(t)

	if _, err := AllService.PeerService.AssignDevice(peer.RowId, assignUint(user.Id), nil, testOperator()); err == nil {
		t.Fatal("a lost commit acknowledgement was reported as success")
	}
	// The injected runner committed the assignment even though it reported an
	// error, so the row carries it and the entries are success then unknown.
	if saved := loadPeer(t, db, peer.RowId); saved.UserId != user.Id {
		t.Fatalf("row = %+v; the injected transaction committed the assignment", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want the committed success entry and one unknown entry: %+v", len(rows), rows)
	}
	if rows[0].Result != model.ServerAuditResultSuccess ||
		rows[1].Result != model.ServerAuditResultUnknown ||
		!strings.Contains(rows[1].Context, "reason="+ServerAuditReasonCommitUnconfirmed) {
		t.Fatalf("entries = %+v, want success then unknown/%s", rows, ServerAuditReasonCommitUnconfirmed)
	}
}
