package service

import (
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
	if err != nil || unknown != 0 {
		t.Fatalf("unknown row revoke = %d, %v; want 0, nil", unknown, err)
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
	if err != nil || revoked != 3 {
		t.Fatalf("batch revoke = %d, %v; want 3, nil", revoked, err)
	}
	want := []string{"own-unrelated", "other-user-a"}
	if got := remainingTokenNames(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining tokens = %v, want %v", got, want)
	}
	for _, peer := range []*model.Peer{peerA, peerB} {
		if saved := loadPeer(t, db, peer.RowId); saved.UserId != 1 || saved.Uuid != peer.Uuid {
			t.Fatalf("peer %d changed: %+v", peer.RowId, saved)
		}
	}
}

func TestAdminPeerDeleteKeepsUserTokens(t *testing.T) {
	db := newPeerSessionTestDB(t)
	peer := &model.Peer{Id: "device-1", Uuid: projectionBase64Uuid(60), UserId: 1}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, 1, "keep-on-single-delete", peer.Uuid)

	if err := AllService.PeerService.Delete(peer, nil); err != nil {
		t.Fatalf("delete peer: %v", err)
	}
	var peers int64
	if err := db.Model(&model.Peer{}).Count(&peers).Error; err != nil {
		t.Fatal(err)
	}
	if peers != 0 {
		t.Fatalf("peer row survived delete: %d", peers)
	}
	if got := remainingTokenNames(t, db); !reflect.DeepEqual(got, []string{"keep-on-single-delete"}) {
		t.Fatalf("single delete revoked sessions: %v", got)
	}

	first := &model.Peer{Id: "device-2", Uuid: projectionBase64Uuid(61), UserId: 1}
	second := &model.Peer{Id: "device-3", Uuid: projectionBase64Uuid(62), UserId: 2}
	mustCreatePeer(t, db, first)
	mustCreatePeer(t, db, second)
	createTestToken(t, db, 1, "keep-on-batch-delete-1", first.Uuid)
	createTestToken(t, db, 2, "keep-on-batch-delete-2", second.Uuid)

	if err := AllService.PeerService.BatchDelete([]uint{first.RowId, second.RowId}, nil); err != nil {
		t.Fatalf("batch delete peers: %v", err)
	}
	if err := db.Model(&model.Peer{}).Count(&peers).Error; err != nil {
		t.Fatal(err)
	}
	if peers != 0 {
		t.Fatalf("peer rows survived batch delete: %d", peers)
	}
	want := []string{"keep-on-single-delete", "keep-on-batch-delete-1", "keep-on-batch-delete-2"}
	if got := remainingTokenNames(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("batch delete revoked sessions: %v", got)
	}
}
