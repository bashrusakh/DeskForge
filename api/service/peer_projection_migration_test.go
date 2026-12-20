package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newPeerProjectionMigrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newPeerProjectionDB(t)
	if err := db.AutoMigrate(&model.DataMigration{}); err != nil {
		t.Fatalf("migrate data migration table: %v", err)
	}
	return db
}

func readPeerProjectionMarkers(t *testing.T, db *gorm.DB) (pending, completed bool) {
	t.Helper()
	pending, completed, err := peerProjectionMarkers(db)
	if err != nil {
		t.Fatalf("read peer projection state: %v", err)
	}
	return pending, completed
}

func TestPreparePeerProjectionMigrationRecordsPendingState(t *testing.T) {
	db := newPeerProjectionMigrationDB(t)

	if err := PreparePeerProjectionMigration(db, false); err != nil {
		t.Fatalf("PreparePeerProjectionMigration() error = %v", err)
	}
	if pending, completed := readPeerProjectionMarkers(t, db); !pending || completed {
		t.Fatalf("state after crossing 295 = pending %v completed %v, want pending only", pending, completed)
	}

	// A later schema bump must never turn a projection that never completed
	// into a completed one, even though the recorded version is now past 295.
	if err := PreparePeerProjectionMigration(db, true); err != nil {
		t.Fatalf("PreparePeerProjectionMigration() error = %v", err)
	}
	if pending, completed := readPeerProjectionMarkers(t, db); !pending || completed {
		t.Fatalf("state after a later bump = pending %v completed %v, want pending preserved", pending, completed)
	}
}

func TestCompletePeerProjectionMigrationFailsClosedWithoutHBBS(t *testing.T) {
	db := newPeerProjectionMigrationDB(t)
	mustCreatePeer(t, db, &model.Peer{Id: "100", Uuid: projectionBase64Uuid(1)})
	if err := PreparePeerProjectionMigration(db, false); err != nil {
		t.Fatalf("PreparePeerProjectionMigration() error = %v", err)
	}

	source := fakeRegistrationSource{err: errors.New("hbbs unreachable")}
	_, err := CompletePeerProjectionMigration(db, source, 0, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not complete") {
		t.Fatalf("CompletePeerProjectionMigration() error = %v, want a bounded failure", err)
	}
	if pending, completed := readPeerProjectionMarkers(t, db); !pending || completed {
		t.Fatalf("state after a failed run = pending %v completed %v, want pending preserved", pending, completed)
	}
}

// A completion-marker failure rolls the projection writes back: the marker is
// never durable without the data it describes.
func TestMigratePeerProjectionCompletionRollsBackWithData(t *testing.T) {
	db := newPeerProjectionMigrationDB(t)
	guid := projectionGuid(1)
	peer := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(1), Guid: &guid, MatchState: model.PeerMatchStateMatched}
	mustCreatePeer(t, db, peer)

	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(2), Id: "100", Uuid: projectionHexUuid(1)},
	}}
	_, err := migratePeerProjection(db, source, func(*gorm.DB) error {
		return errors.New("marker write failed")
	})
	if err == nil {
		t.Fatal("migratePeerProjection() succeeded with a failing completion marker")
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Guid == nil || *saved.Guid != guid || saved.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("projection was not rolled back with the failed marker: %+v", saved)
	}
}
