package service

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func newPeerProjectionDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "projection.db")+"?_txlock=immediate&_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Peer{}, &model.PresenceSnapshot{}); err != nil {
		t.Fatalf("migrate peer table: %v", err)
	}
	return db
}

type fakeRegistrationSource struct {
	registrations []PeerRegistration
	err           error
}

func (f fakeRegistrationSource) ListRegistrations() ([]PeerRegistration, error) {
	return f.registrations, f.err
}

// GetRegistration answers the point read from the same registration list: a
// listed GUID is present, anything else is absent.
func (f fakeRegistrationSource) GetRegistration(guid string) (*PeerRegistration, error) {
	for _, registration := range f.registrations {
		if registration.Guid == guid {
			found := registration
			return &found, nil
		}
	}
	return nil, ErrPeerNotFound
}

// projectionUuidBytes returns a distinct 16-byte value per seed.
func projectionUuidBytes(seed byte) []byte {
	b := make([]byte, 16)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func projectionHexUuid(seed byte) string {
	return hex.EncodeToString(projectionUuidBytes(seed))
}

func projectionBase64Uuid(seed byte) string {
	return base64.StdEncoding.EncodeToString(projectionUuidBytes(seed))
}

func projectionGuid(seed byte) string {
	return fmt.Sprintf("%032x", seed)
}

func mustCreatePeer(t *testing.T, db *gorm.DB, peer *model.Peer) {
	t.Helper()
	if err := db.Create(peer).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}
}

func loadPeer(t *testing.T, db *gorm.DB, rowId uint) model.Peer {
	t.Helper()
	var peer model.Peer
	if err := db.Where("row_id = ?", rowId).First(&peer).Error; err != nil {
		t.Fatalf("load peer %d: %v", rowId, err)
	}
	return peer
}

func assertPeerProjection(t *testing.T, peer model.Peer, wantGuid string, wantMatch int, wantReason string, wantAssignment int) {
	t.Helper()
	if wantGuid == "" {
		if peer.Guid != nil {
			t.Fatalf("peer %d guid = %q, want NULL", peer.RowId, *peer.Guid)
		}
	} else if peer.Guid == nil || *peer.Guid != wantGuid {
		t.Fatalf("peer %d guid = %v, want %q", peer.RowId, peer.Guid, wantGuid)
	}
	if peer.MatchState != wantMatch || peer.QuarantineReason != wantReason || peer.AssignmentState != wantAssignment {
		t.Fatalf(
			"peer %d state = match %d reason %q assignment %d, want match %d reason %q assignment %d",
			peer.RowId, peer.MatchState, peer.QuarantineReason, peer.AssignmentState, wantMatch, wantReason, wantAssignment,
		)
	}
}

func TestMigratePeerProjectionDispositions(t *testing.T) {
	t.Run("matched base64 uuid", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(1)}
		mustCreatePeer(t, db, peer)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0xa1), Id: "100", Uuid: projectionHexUuid(1)},
		}}
		if _, err := MigratePeerProjection(db, source); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), projectionGuid(0xa1), model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
	})

	t.Run("matched legacy hex uuid", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Id: "100", Uuid: strings.ToUpper(projectionHexUuid(2))}
		mustCreatePeer(t, db, peer)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0xa2), Id: "100", Uuid: projectionHexUuid(2)},
		}}
		if _, err := MigratePeerProjection(db, source); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), projectionGuid(0xa2), model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
	})

	t.Run("empty uuid", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Id: "100"}
		mustCreatePeer(t, db, peer)
		if _, err := MigratePeerProjection(db, fakeRegistrationSource{}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonEmptyUuid, model.PeerAssignmentStateNone)
	})

	t.Run("empty id", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Uuid: projectionBase64Uuid(3)}
		mustCreatePeer(t, db, peer)
		if _, err := MigratePeerProjection(db, fakeRegistrationSource{}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonEmptyId, model.PeerAssignmentStateNone)
	})

	t.Run("undecodable uuid", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Id: "100", Uuid: "not-a-uuid!!"}
		mustCreatePeer(t, db, peer)
		if _, err := MigratePeerProjection(db, fakeRegistrationSource{}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonInvalidUuid, model.PeerAssignmentStateNone)
	})

	t.Run("duplicate api id", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		first := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(4)}
		second := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(5)}
		mustCreatePeer(t, db, first)
		mustCreatePeer(t, db, second)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0xa4), Id: "100", Uuid: projectionHexUuid(4)},
		}}
		if _, err := MigratePeerProjection(db, source); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		for _, peer := range []*model.Peer{first, second} {
			assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonDuplicateApiId, model.PeerAssignmentStateNone)
		}
	})

	t.Run("duplicate api uuid across encodings", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		// The same bytes stored once as base64 and once as hex must still
		// count as one duplicated UUID.
		first := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(6)}
		second := &model.Peer{Id: "200", Uuid: projectionHexUuid(6)}
		mustCreatePeer(t, db, first)
		mustCreatePeer(t, db, second)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0xa6), Id: "100", Uuid: projectionHexUuid(6)},
			{Guid: projectionGuid(0xa7), Id: "200", Uuid: projectionHexUuid(6)},
		}}
		if _, err := MigratePeerProjection(db, source); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		for _, peer := range []*model.Peer{first, second} {
			assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonDuplicateApiUuid, model.PeerAssignmentStateNone)
		}
	})

	t.Run("uuid mismatch", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(7)}
		mustCreatePeer(t, db, peer)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0xa8), Id: "100", Uuid: projectionHexUuid(8)},
		}}
		if _, err := MigratePeerProjection(db, source); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonUuidMismatch, model.PeerAssignmentStateNone)
	})

	t.Run("unregistered api row", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(9)}
		mustCreatePeer(t, db, peer)
		if _, err := MigratePeerProjection(db, fakeRegistrationSource{}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonUnregistered, model.PeerAssignmentStateNone)
	})

	t.Run("hbbs duplicate id", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(10)}
		mustCreatePeer(t, db, peer)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0xaa), Id: "100", Uuid: projectionHexUuid(10)},
			{Guid: projectionGuid(0xab), Id: "100", Uuid: projectionHexUuid(10)},
		}}
		if _, err := MigratePeerProjection(db, source); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonHbbsDuplicateId, model.PeerAssignmentStateNone)
	})

	t.Run("row fields preserved", func(t *testing.T) {
		db := newPeerProjectionDB(t)
		peer := &model.Peer{
			Id: "100", Uuid: projectionBase64Uuid(11), Cpu: "cpu", Hostname: "host",
			Os: "os", Username: "user", Version: "1.2.3", UserId: 7, GroupId: 3, Alias: "alias",
			LastOnlineTime: 1234, LastOnlineIp: "192.0.2.1",
		}
		mustCreatePeer(t, db, peer)
		source := fakeRegistrationSource{registrations: []PeerRegistration{
			{Guid: projectionGuid(0xac), Id: "100", Uuid: projectionHexUuid(11)},
		}}
		if _, err := MigratePeerProjection(db, source); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		got := loadPeer(t, db, peer.RowId)
		// A legacy login-derived owner stays unverified and is never cleared.
		assertPeerProjection(t, got, projectionGuid(0xac), model.PeerMatchStateMatched, "", model.PeerAssignmentStateUnverified)
		if got.UserId != 7 || got.GroupId != 3 || got.Id != "100" || got.Uuid != peer.Uuid ||
			got.Cpu != "cpu" || got.Hostname != "host" || got.Os != "os" || got.Username != "user" ||
			got.Version != "1.2.3" || got.Alias != "alias" || got.LastOnlineTime != 1234 || got.LastOnlineIp != "192.0.2.1" {
			t.Fatalf("source fields changed: %+v", got)
		}
	})
}

func TestMigratePeerProjectionPreservesVerifiedAssignment(t *testing.T) {
	db := newPeerProjectionDB(t)
	verifiedWithoutOwner := &model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(70),
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	verifiedWithOwner := &model.Peer{
		Id: "200", Uuid: projectionBase64Uuid(71), UserId: 5,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	legacyOwner := &model.Peer{
		Id: "300", Uuid: projectionBase64Uuid(72), UserId: 6,
	}
	for _, peer := range []*model.Peer{verifiedWithoutOwner, verifiedWithOwner, legacyOwner} {
		mustCreatePeer(t, db, peer)
	}
	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0x71), Id: "100", Uuid: projectionHexUuid(70)},
		{Guid: projectionGuid(0x72), Id: "200", Uuid: projectionHexUuid(71)},
		{Guid: projectionGuid(0x73), Id: "300", Uuid: projectionHexUuid(72)},
	}}
	if _, err := MigratePeerProjection(db, source); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// A verified assignment is authoritative and survives the one-shot run,
	// with or without a retained owner. A legacy owner without one is still
	// only unverified.
	assertPeerProjection(t, loadPeer(t, db, verifiedWithoutOwner.RowId), projectionGuid(0x71), model.PeerMatchStateMatched, "", model.PeerAssignmentStateVerified)
	assertPeerProjection(t, loadPeer(t, db, verifiedWithOwner.RowId), projectionGuid(0x72), model.PeerMatchStateMatched, "", model.PeerAssignmentStateVerified)
	assertPeerProjection(t, loadPeer(t, db, legacyOwner.RowId), projectionGuid(0x73), model.PeerMatchStateMatched, "", model.PeerAssignmentStateUnverified)
}

func TestMigratePeerProjectionIdempotent(t *testing.T) {
	db := newPeerProjectionDB(t)
	matched := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(12)}
	legacy := &model.Peer{Id: "200", Uuid: projectionBase64Uuid(13), UserId: 5}
	orphan := &model.Peer{Id: "300", Uuid: projectionBase64Uuid(14)}
	for _, peer := range []*model.Peer{matched, legacy, orphan} {
		mustCreatePeer(t, db, peer)
	}
	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0xb1), Id: "100", Uuid: projectionHexUuid(12)},
		{Guid: projectionGuid(0xb2), Id: "200", Uuid: projectionHexUuid(13)},
	}}
	first, err := MigratePeerProjection(db, source)
	if err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	var countAfterFirst int64
	if err := db.Model(&model.Peer{}).Count(&countAfterFirst).Error; err != nil {
		t.Fatalf("count peers: %v", err)
	}
	second, err := MigratePeerProjection(db, source)
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("second run report = %+v, want %+v", second, first)
	}
	var countAfterSecond int64
	if err := db.Model(&model.Peer{}).Count(&countAfterSecond).Error; err != nil {
		t.Fatalf("count peers: %v", err)
	}
	if countAfterFirst != 3 || countAfterSecond != countAfterFirst {
		t.Fatalf("peer count = %d then %d, want 3 unchanged", countAfterFirst, countAfterSecond)
	}
	assertPeerProjection(t, loadPeer(t, db, matched.RowId), projectionGuid(0xb1), model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
	assertPeerProjection(t, loadPeer(t, db, legacy.RowId), projectionGuid(0xb2), model.PeerMatchStateMatched, "", model.PeerAssignmentStateUnverified)
	assertPeerProjection(t, loadPeer(t, db, orphan.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonUnregistered, model.PeerAssignmentStateNone)
}

func TestMigratePeerProjectionQuarantineCanResolve(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(15)}
	mustCreatePeer(t, db, peer)
	if _, err := MigratePeerProjection(db, fakeRegistrationSource{}); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonUnregistered, model.PeerAssignmentStateNone)

	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0xc1), Id: "100", Uuid: projectionHexUuid(15)},
	}}
	if _, err := MigratePeerProjection(db, source); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	assertPeerProjection(t, loadPeer(t, db, peer.RowId), projectionGuid(0xc1), model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)

	// A later ambiguous source must clear the previously derived GUID again
	// rather than leave a stale match next to a quarantine state.
	source = fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0xc2), Id: "100", Uuid: projectionHexUuid(15)},
		{Guid: projectionGuid(0xc3), Id: "100", Uuid: projectionHexUuid(15)},
	}}
	if _, err := MigratePeerProjection(db, source); err != nil {
		t.Fatalf("third migrate: %v", err)
	}
	assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateQuarantined, PeerQuarantineReasonHbbsDuplicateId, model.PeerAssignmentStateNone)
}

func TestMigratePeerProjectionGuidSwap(t *testing.T) {
	db := newPeerProjectionDB(t)
	first := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(40)}
	second := &model.Peer{Id: "200", Uuid: projectionBase64Uuid(41)}
	mustCreatePeer(t, db, first)
	mustCreatePeer(t, db, second)

	run := func(registrations []PeerRegistration) {
		t.Helper()
		if _, err := MigratePeerProjection(db, fakeRegistrationSource{registrations: registrations}); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	run([]PeerRegistration{
		{Guid: projectionGuid(0xe1), Id: "100", Uuid: projectionHexUuid(40)},
		{Guid: projectionGuid(0xe2), Id: "200", Uuid: projectionHexUuid(41)},
	})
	// The registrations now map the same Ids to each other's GUID. Without
	// clearing the derived column first, the in-order update collides with the
	// unique index even though the final state is valid.
	run([]PeerRegistration{
		{Guid: projectionGuid(0xe2), Id: "100", Uuid: projectionHexUuid(40)},
		{Guid: projectionGuid(0xe1), Id: "200", Uuid: projectionHexUuid(41)},
	})
	assertPeerProjection(t, loadPeer(t, db, first.RowId), projectionGuid(0xe2), model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
	assertPeerProjection(t, loadPeer(t, db, second.RowId), projectionGuid(0xe1), model.PeerMatchStateMatched, "", model.PeerAssignmentStateNone)
}

func TestMigratePeerProjectionReport(t *testing.T) {
	db := newPeerProjectionDB(t)
	rows := []*model.Peer{
		{Id: "1", Uuid: projectionBase64Uuid(20)},
		{Id: "2"},
		{Id: "3", Uuid: projectionBase64Uuid(21)},
		{Id: "4", Uuid: projectionBase64Uuid(22)},
		{Id: "4", Uuid: projectionBase64Uuid(23)},
		{Id: "5", Uuid: projectionBase64Uuid(24), UserId: 9},
	}
	for _, row := range rows {
		mustCreatePeer(t, db, row)
	}
	source := fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: projectionGuid(0xd1), Id: "1", Uuid: projectionHexUuid(20)},
		{Guid: projectionGuid(0xd2), Id: "5", Uuid: projectionHexUuid(24)},
	}}
	report, err := MigratePeerProjection(db, source)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if report.Total != 6 || report.Matched != 2 || report.Quarantined != 4 ||
		report.AssignmentNone != 5 || report.AssignmentUnverified != 1 {
		t.Fatalf("report = %+v", report)
	}
	wantReasons := map[string]int{
		PeerQuarantineReasonEmptyUuid:      1,
		PeerQuarantineReasonUnregistered:   1,
		PeerQuarantineReasonDuplicateApiId: 2,
	}
	if !reflect.DeepEqual(report.QuarantineReasons, wantReasons) {
		t.Fatalf("quarantine reasons = %v, want %v", report.QuarantineReasons, wantReasons)
	}
	for _, fragment := range []string{
		"total=6", "matched=2", "quarantined=4",
		"assignment_none=5", "assignment_unverified=1", "duplicate_api_id=2",
	} {
		if !strings.Contains(report.Log, fragment) {
			t.Fatalf("log %q missing %q", report.Log, fragment)
		}
	}
	for _, value := range []string{projectionHexUuid(20), projectionBase64Uuid(20)} {
		if strings.Contains(report.Log, value) {
			t.Fatalf("log leaks a UUID value: %q", report.Log)
		}
	}
}

func TestMigratePeerProjectionSourceFailure(t *testing.T) {
	db := newPeerProjectionDB(t)
	peer := &model.Peer{Id: "100", Uuid: projectionBase64Uuid(30)}
	mustCreatePeer(t, db, peer)
	wantErr := errors.New("hbbs unreachable")
	report, err := MigratePeerProjection(db, fakeRegistrationSource{err: wantErr})
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	if report.Matched != 0 || report.Quarantined != 0 || report.Log != "" {
		t.Fatalf("failed run reported results: %+v", report)
	}
	assertPeerProjection(t, loadPeer(t, db, peer.RowId), "", model.PeerMatchStateUnreconciled, "", model.PeerAssignmentStateNone)
}

func TestMigratePeerProjectionRejectsMalformedRegistrations(t *testing.T) {
	db := newPeerProjectionDB(t)
	cases := []struct {
		name string
		regs []PeerRegistration
	}{
		{"non canonical guid", []PeerRegistration{{Guid: "short", Id: "1", Uuid: "00"}}},
		{"duplicate guid", []PeerRegistration{
			{Guid: projectionGuid(1), Id: "1", Uuid: "00"},
			{Guid: projectionGuid(1), Id: "2", Uuid: "00"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := MigratePeerProjection(db, fakeRegistrationSource{registrations: tc.regs}); err == nil {
				t.Fatal("malformed HBBS registration accepted")
			}
		})
	}
}

func TestNormalizePeerUuid(t *testing.T) {
	raw := []byte{0xfb, 0xff, 0xbf, 0x01}
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "empty", input: "", want: ""},
		{name: "lower hex", input: "01ab", want: "01ab"},
		{name: "upper hex", input: "01AB", want: "01ab"},
		{name: "standard base64", input: base64.StdEncoding.EncodeToString(raw), want: hex.EncodeToString(raw)},
		{name: "url base64", input: base64.URLEncoding.EncodeToString(raw), want: hex.EncodeToString(raw)},
		{name: "raw standard base64", input: base64.RawStdEncoding.EncodeToString(raw), want: hex.EncodeToString(raw)},
		{name: "raw url base64", input: base64.RawURLEncoding.EncodeToString(raw), want: hex.EncodeToString(raw)},
		{name: "undecodable", input: "not-a-uuid!!", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizePeerUuid(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("normalize(%q) = %q, want error", tt.input, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("normalize(%q) = %q, %v; want %q", tt.input, got, err, tt.want)
			}
		})
	}
}

func TestCollectPeerRegistrationsLean(t *testing.T) {
	all := make([]PeerRegistration, 250)
	for i := range all {
		all[i] = PeerRegistration{Guid: fmt.Sprintf("%032x", i), Id: fmt.Sprintf("id-%d", i)}
	}
	pageSource := func(items []PeerRegistration) func(offset, limit int) (*PeerRegistrationLeanPage, error) {
		return func(offset, limit int) (*PeerRegistrationLeanPage, error) {
			end := offset + limit
			if end > len(items) {
				end = len(items)
			}
			window := []PeerRegistration{}
			if offset < len(items) {
				window = items[offset:end]
			}
			return &PeerRegistrationLeanPage{Offset: offset, Limit: limit, Items: window}, nil
		}
	}

	t.Run("pages to completion on a short page", func(t *testing.T) {
		var offsets []int
		page := pageSource(all)
		got, err := collectPeerRegistrationsLean(func(offset, limit int) (*PeerRegistrationLeanPage, error) {
			offsets = append(offsets, offset)
			return page(offset, limit)
		})
		if err != nil {
			t.Fatalf("collect: %v", err)
		}
		if !reflect.DeepEqual(got, all) {
			t.Fatalf("collected %d registrations, want %d", len(got), len(all))
		}
		if !reflect.DeepEqual(offsets, []int{0, 100, 200}) {
			t.Fatalf("offsets = %v", offsets)
		}
	})

	t.Run("exact page multiple reads one empty page", func(t *testing.T) {
		var offsets []int
		page := pageSource(all[:200])
		got, err := collectPeerRegistrationsLean(func(offset, limit int) (*PeerRegistrationLeanPage, error) {
			offsets = append(offsets, offset)
			return page(offset, limit)
		})
		if err != nil || len(got) != 200 {
			t.Fatalf("collect = %d registrations, %v; want 200", len(got), err)
		}
		if !reflect.DeepEqual(offsets, []int{0, 100, 200}) {
			t.Fatalf("offsets = %v", offsets)
		}
	})

	t.Run("empty registry", func(t *testing.T) {
		got, err := collectPeerRegistrationsLean(pageSource(nil))
		if err != nil || len(got) != 0 {
			t.Fatalf("collect = %v, %v; want empty", got, err)
		}
	})

	t.Run("wrong paging window", func(t *testing.T) {
		_, err := collectPeerRegistrationsLean(func(offset, limit int) (*PeerRegistrationLeanPage, error) {
			return &PeerRegistrationLeanPage{Offset: offset + 1, Limit: limit}, nil
		})
		if !errors.Is(err, ErrPeerResponseMalformed) {
			t.Fatalf("error = %v, want ErrPeerResponseMalformed", err)
		}
	})

	t.Run("nil page", func(t *testing.T) {
		_, err := collectPeerRegistrationsLean(func(offset, limit int) (*PeerRegistrationLeanPage, error) {
			return nil, nil
		})
		if !errors.Is(err, ErrPeerResponseMalformed) {
			t.Fatalf("error = %v, want ErrPeerResponseMalformed", err)
		}
	})

	t.Run("source error", func(t *testing.T) {
		wantErr := errors.New("transport")
		_, err := collectPeerRegistrationsLean(func(offset, limit int) (*PeerRegistrationLeanPage, error) {
			return nil, wantErr
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want %v", err, wantErr)
		}
	})
}

func TestCollectPeerRegistrations(t *testing.T) {
	all := make([]PeerRegistration, 250)
	for i := range all {
		all[i] = PeerRegistration{Guid: fmt.Sprintf("%032x", i), Id: fmt.Sprintf("id-%d", i)}
	}
	t.Run("pages to completion", func(t *testing.T) {
		var offsets []int
		page := func(offset, limit int) (*PeerRegistrationPage, error) {
			offsets = append(offsets, offset)
			end := offset + limit
			if end > len(all) {
				end = len(all)
			}
			items := all[offset:end]
			return &PeerRegistrationPage{Total: len(all), Offset: offset, Limit: limit, Items: items}, nil
		}
		got, err := collectPeerRegistrations(page)
		if err != nil {
			t.Fatalf("collect: %v", err)
		}
		if !reflect.DeepEqual(got, all) {
			t.Fatalf("collected %d registrations, want %d", len(got), len(all))
		}
		if !reflect.DeepEqual(offsets, []int{0, 100, 200}) {
			t.Fatalf("offsets = %v", offsets)
		}
	})

	t.Run("total changes between pages", func(t *testing.T) {
		_, err := collectPeerRegistrations(func(offset, limit int) (*PeerRegistrationPage, error) {
			// HBBS is not snapshotted: a registration appearing after the
			// first page must abort the collection instead of yielding a
			// mixed-total list.
			total := len(all)
			if offset > 0 {
				total++
			}
			end := offset + limit
			if end > len(all) {
				end = len(all)
			}
			return &PeerRegistrationPage{Total: total, Offset: offset, Limit: limit, Items: all[offset:end]}, nil
		})
		if !errors.Is(err, ErrPeerResponseMalformed) || !strings.Contains(err.Error(), "total changed") {
			t.Fatalf("error = %v, want a retryable total-change diagnostic", err)
		}
	})

	t.Run("empty registry", func(t *testing.T) {
		got, err := collectPeerRegistrations(func(offset, limit int) (*PeerRegistrationPage, error) {
			return &PeerRegistrationPage{Total: 0, Offset: offset, Limit: limit, Items: []PeerRegistration{}}, nil
		})
		if err != nil || len(got) != 0 {
			t.Fatalf("collect = %v, %v; want empty", got, err)
		}
	})

	t.Run("non advancing page", func(t *testing.T) {
		_, err := collectPeerRegistrations(func(offset, limit int) (*PeerRegistrationPage, error) {
			return &PeerRegistrationPage{Total: 10, Offset: offset, Limit: limit, Items: []PeerRegistration{}}, nil
		})
		if !errors.Is(err, ErrPeerResponseMalformed) {
			t.Fatalf("error = %v, want ErrPeerResponseMalformed", err)
		}
	})

	t.Run("wrong paging window", func(t *testing.T) {
		_, err := collectPeerRegistrations(func(offset, limit int) (*PeerRegistrationPage, error) {
			return &PeerRegistrationPage{Total: 1, Offset: offset + 1, Limit: limit, Items: []PeerRegistration{{}}}, nil
		})
		if !errors.Is(err, ErrPeerResponseMalformed) {
			t.Fatalf("error = %v, want ErrPeerResponseMalformed", err)
		}
	})

	t.Run("items beyond total", func(t *testing.T) {
		_, err := collectPeerRegistrations(func(offset, limit int) (*PeerRegistrationPage, error) {
			return &PeerRegistrationPage{Total: 0, Offset: offset, Limit: limit, Items: []PeerRegistration{{}}}, nil
		})
		if !errors.Is(err, ErrPeerResponseMalformed) {
			t.Fatalf("error = %v, want ErrPeerResponseMalformed", err)
		}
	})

	t.Run("nil page", func(t *testing.T) {
		_, err := collectPeerRegistrations(func(offset, limit int) (*PeerRegistrationPage, error) {
			return nil, nil
		})
		if !errors.Is(err, ErrPeerResponseMalformed) {
			t.Fatalf("error = %v, want ErrPeerResponseMalformed", err)
		}
	})

	t.Run("source error", func(t *testing.T) {
		wantErr := errors.New("transport")
		_, err := collectPeerRegistrations(func(offset, limit int) (*PeerRegistrationPage, error) {
			return nil, wantErr
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want %v", err, wantErr)
		}
	})
}
