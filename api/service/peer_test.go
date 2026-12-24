package service

import (
	"errors"
	"reflect"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// newPeerSessionTestDB provides a transactional SQLite database with both the
// peer projection and session tables, wired into the package globals.
func newPeerSessionTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newPeerProjectionDB(t)
	if err := db.AutoMigrate(&model.UserToken{}, &model.ServerAudit{}); err != nil {
		t.Fatalf("migrate user token: %v", err)
	}
	previousDB, previousServices := DB, AllService
	DB = db
	AllService = &Service{PeerService: &PeerService{}, UserService: &UserService{}}
	t.Cleanup(func() { DB, AllService = previousDB, previousServices })
	return db
}

func createTestToken(t *testing.T, db *gorm.DB, userId uint, token, deviceUuid string) {
	t.Helper()
	if err := db.Create(&model.UserToken{UserId: userId, Token: token, DeviceUuid: deviceUuid}).Error; err != nil {
		t.Fatalf("create token %q: %v", token, err)
	}
}

func remainingTokenNames(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var tokens []model.UserToken
	if err := db.Order("id ASC").Find(&tokens).Error; err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	names := make([]string, len(tokens))
	for i, token := range tokens {
		names[i] = token.Token
	}
	return names
}

func TestRevokeUserDeviceSessions(t *testing.T) {
	db := newPeerSessionTestDB(t)
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(40), UserId: 1, GroupId: 7,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, 1, "own-base64", projectionBase64Uuid(40))
	createTestToken(t, db, 1, "own-hex", projectionHexUuid(40))
	createTestToken(t, db, 1, "own-other-device", projectionBase64Uuid(41))
	createTestToken(t, db, 1, "own-empty-device", "")
	createTestToken(t, db, 2, "other-user-same-device", projectionBase64Uuid(40))

	revoked, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId, &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"})
	if err != nil || revoked != 2 {
		t.Fatalf("revoke = %d, %v; want 2, nil", revoked, err)
	}
	want := []string{"own-other-device", "own-empty-device", "other-user-same-device"}
	if got := remainingTokenNames(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining tokens = %v, want %v", got, want)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != 1 || saved.GroupId != 7 || saved.Uuid != peer.Uuid ||
		saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("peer row changed: %+v", saved)
	}

	again, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId, &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"})
	if err != nil || again != 0 {
		t.Fatalf("second revoke = %d, %v; want 0, nil", again, err)
	}
	unknown, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId+1000, &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"})
	if !errors.Is(err, gorm.ErrRecordNotFound) || unknown != 0 {
		t.Fatalf("unknown row revoke = %d, %v; want 0 and a not-found error matching the audit", unknown, err)
	}
}

func TestRevokeUserDeviceSessionsBatch(t *testing.T) {
	db := newPeerSessionTestDB(t)
	peerA := &model.Peer{Id: "a", Uuid: projectionBase64Uuid(50), UserId: 1}
	peerB := &model.Peer{Id: "b", Uuid: projectionBase64Uuid(51), UserId: 1}
	mustCreatePeer(t, db, peerA)
	mustCreatePeer(t, db, peerB)
	createTestToken(t, db, 1, "own-a-base64", projectionBase64Uuid(50))
	createTestToken(t, db, 1, "own-a-hex", projectionHexUuid(50))
	createTestToken(t, db, 1, "own-b-base64", projectionBase64Uuid(51))
	createTestToken(t, db, 1, "own-unrelated", projectionBase64Uuid(52))
	createTestToken(t, db, 2, "other-user-a", projectionBase64Uuid(50))

	revoked, err := AllService.PeerService.RevokeUserDeviceSessionsBatch([]uint{peerA.RowId, 9999, peerB.RowId}, &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"})
	if !errors.Is(err, gorm.ErrRecordNotFound) || revoked != 0 {
		t.Fatalf("batch revoke = %d, %v; want 0 and a not-found error", revoked, err)
	}
	// The missing row aborts the batch: no token is revoked.
	want := []string{"own-a-base64", "own-a-hex", "own-b-base64", "own-unrelated", "other-user-a"}
	if got := remainingTokenNames(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining tokens = %v, want %v", got, want)
	}
	for _, peer := range []*model.Peer{peerA, peerB} {
		if saved := loadPeer(t, db, peer.RowId); saved.UserId != 1 || saved.Uuid != peer.Uuid {
			t.Fatalf("peer %d changed: %+v", peer.RowId, saved)
		}
	}
}

// ListByUserIdsChecked is a legacy catalog surface: only matched registrations with
// verified assignments are devices. Quarantined, unreconciled and legacy
// unverified rows that retained a user_id are not end-user catalog devices.
func TestListByUserIdsReturnsOnlyVerifiedCatalogDevices(t *testing.T) {
	db := newPeerSessionTestDB(t)
	matched := &model.Peer{
		Id: "matched", UserId: 1,
		Guid: auditGuidPtr(projectionGuid(0x81)), MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	unverified := &model.Peer{
		Id: "unverified", UserId: 1,
		Guid: auditGuidPtr(projectionGuid(0x83)), MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}
	quarantined := &model.Peer{
		Id: "quarantined", UserId: 1, MatchState: model.PeerMatchStateQuarantined,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	unreconciled := &model.Peer{
		Id: "unreconciled", UserId: 1, AssignmentState: model.PeerAssignmentStateVerified,
	}
	otherOwner := &model.Peer{
		Id: "other-owner", UserId: 2,
		Guid: auditGuidPtr(projectionGuid(0x82)), MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	otherUnverified := &model.Peer{
		Id: "other-unverified", UserId: 2,
		Guid: auditGuidPtr(projectionGuid(0x84)), MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}
	for _, peer := range []*model.Peer{matched, unverified, quarantined, unreconciled, otherOwner, otherUnverified} {
		mustCreatePeer(t, db, peer)
	}
	res, err := AllService.PeerService.ListByUserIdsChecked([]uint{1}, 1, 10)
	if err != nil {
		t.Fatalf("ListByUserIdsChecked(user 1) error: %v", err)
	}
	if res.Total != 1 || len(res.Peers) != 1 || res.Peers[0].Id != matched.Id {
		t.Fatalf("ListByUserIdsChecked(user 1) = total %d peers %+v, want only %q", res.Total, res.Peers, matched.Id)
	}
	// A shared/group listing covers every requested user and still excludes
	// legacy unverified assignments.
	res, err = AllService.PeerService.ListByUserIdsChecked([]uint{1, 2}, 1, 10)
	if err != nil {
		t.Fatalf("ListByUserIdsChecked(users 1, 2) error: %v", err)
	}
	got := make(map[string]bool, len(res.Peers))
	for _, peer := range res.Peers {
		got[peer.Id] = true
	}
	if res.Total != 2 || len(res.Peers) != 2 || !got[matched.Id] || !got[otherOwner.Id] {
		t.Fatalf("ListByUserIdsChecked(users 1, 2) = total %d peers %+v, want %q and %q",
			res.Total, res.Peers, matched.Id, otherOwner.Id)
	}
}

func TestDeviceDeleteKeepsUserTokens(t *testing.T) {
	db := newPeerSessionTestDB(t)
	usePeerLifecycle(t, &fakePeerLifecycle{})
	firstGuid := projectionGuid(0x71)
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(60), UserId: 1,
		Guid: &firstGuid, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, 1, "keep-on-single-delete", peer.Uuid)

	if _, err := AllService.PeerService.DeleteDevice(peer.RowId, testOperator()); err != nil {
		t.Fatalf("delete device: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.MatchState != model.PeerMatchStateRegistrationGone || saved.UserId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("device row = %+v, want a reconciled history row", saved)
	}
	if got := remainingTokenNames(t, db); !reflect.DeepEqual(got, []string{"keep-on-single-delete"}) {
		t.Fatalf("single delete revoked sessions: %v", got)
	}

	first := &model.Peer{
		Id: "device-2", Uuid: projectionBase64Uuid(61), UserId: 1,
		Guid: auditGuidPtr(projectionGuid(0x72)), MatchState: model.PeerMatchStateMatched,
	}
	second := &model.Peer{
		Id: "device-3", Uuid: projectionBase64Uuid(62), UserId: 2,
		Guid: auditGuidPtr(projectionGuid(0x73)), MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, first)
	mustCreatePeer(t, db, second)
	createTestToken(t, db, 1, "keep-on-batch-delete-1", first.Uuid)
	createTestToken(t, db, 2, "keep-on-batch-delete-2", second.Uuid)

	outcomes := AllService.PeerService.BatchDeleteDevices([]uint{first.RowId, second.RowId}, testOperator())
	for _, outcome := range outcomes {
		if outcome.Result != PeerDeleteResultDeleted {
			t.Fatalf("batch outcome = %+v, want deleted", outcome)
		}
	}
	for _, row := range []*model.Peer{first, second} {
		if saved := loadPeer(t, db, row.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone {
			t.Fatalf("device row %d = %+v, want registration_gone", row.RowId, saved)
		}
	}
	want := []string{"keep-on-single-delete", "keep-on-batch-delete-1", "keep-on-batch-delete-2"}
	if got := remainingTokenNames(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("batch delete revoked sessions: %v", got)
	}
}
