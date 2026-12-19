package service

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// fakePeerClaimLookup is the HBBS point-read seam for tests. It never needs a
// real HBBS process and records whether a registration was created or mutated.
type fakePeerClaimLookup struct {
	registrations map[string]PeerRegistration
	err           error
	calls         int
}

func (f *fakePeerClaimLookup) GetRegistrationById(id string) (*PeerRegistration, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	registration, ok := f.registrations[id]
	if !ok {
		return nil, ErrPeerNotFound
	}
	return &registration, nil
}

func usePeerClaimDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	previous := DB
	DB = db
	t.Cleanup(func() { DB = previous })
}

func TestResolveClaimCreatesMissingProjectionRowOnly(t *testing.T) {
	db := newPeerProjectionDB(t)
	usePeerClaimDB(t, db)
	registration := PeerRegistration{
		Guid:     projectionGuid(0x11),
		Id:       "100",
		Uuid:     projectionHexUuid(11),
		Status:   1,
		Online:   true,
		LastSeen: 1712345678,
	}
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{"100": registration}}

	claim, err := (&PeerService{ClaimLookup: lookup}).ResolveClaim("100", projectionBase64Uuid(11))
	if err != nil {
		t.Fatalf("resolve claim: %v", err)
	}
	if claim.Registration.Guid != registration.Guid ||
		claim.Registration.Id != registration.Id ||
		claim.Registration.Uuid != registration.Uuid {
		t.Fatalf("registration = %+v, want %+v", claim.Registration, registration)
	}
	if claim.Peer.Guid == nil || *claim.Peer.Guid != registration.Guid {
		t.Fatalf("projection guid = %v, want %q", claim.Peer.Guid, registration.Guid)
	}
	// The projection stores the client JSON representation, not HBBS hex.
	if claim.Peer.Uuid != projectionBase64Uuid(11) {
		t.Fatalf("projection uuid = %q, want the client base64 form", claim.Peer.Uuid)
	}
	if claim.Peer.Id != registration.Id {
		t.Fatalf("projection id = %q, want %q", claim.Peer.Id, registration.Id)
	}
	if claim.Peer.MatchState != model.PeerMatchStateMatched ||
		claim.Peer.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("projection state = %+v, want matched with assignment none", claim.Peer)
	}
	if claim.Peer.HbbsStatus == nil || *claim.Peer.HbbsStatus != registration.Status ||
		claim.Peer.HbbsStatusAt == 0 {
		t.Fatalf(
			"projection status = %v at %d, want %d with a confirmation instant",
			claim.Peer.HbbsStatus, claim.Peer.HbbsStatusAt, registration.Status,
		)
	}
	// HBBS presence facts are stored from the same registration read, exactly
	// as the projection sync stores them.
	if !claim.Peer.HbbsOnline || claim.Peer.LastHbbsSeen != registration.LastSeen {
		t.Fatalf(
			"projection presence = online %v last seen %d, want %v/%d",
			claim.Peer.HbbsOnline, claim.Peer.LastHbbsSeen, registration.Online, registration.LastSeen,
		)
	}
	if claim.Peer.UserId != 0 || claim.Peer.GroupId != 0 || claim.Peer.Alias != "" ||
		claim.Peer.Hostname != "" || claim.Peer.Cpu != "" || claim.Peer.Memory != "" ||
		claim.Peer.Os != "" || claim.Peer.Username != "" || claim.Peer.Version != "" ||
		claim.Peer.LastOnlineTime != 0 || claim.Peer.LastSysinfoAt != 0 {
		t.Fatalf("projection row carries owner or inventory: %+v", claim.Peer)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer count = %d, want one projection row", count)
	}
	// The resolver only reads HBBS: no registration was created or changed.
	if len(lookup.registrations) != 1 || lookup.calls != 1 {
		t.Fatalf("lookup mutated or over-called: registrations=%d calls=%d", len(lookup.registrations), lookup.calls)
	}
}

func TestResolvePeerClaimReturnsExistingRowUntouched(t *testing.T) {
	db := newPeerProjectionDB(t)
	guid := projectionGuid(0x12)
	peer := model.Peer{
		Id: "100", Uuid: projectionHexUuid(12), Hostname: "kept", Cpu: "kept",
		UserId: 5, GroupId: 2, Alias: "office", Guid: &guid,
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		LastOnlineTime: 77, LastOnlineIp: "192.0.2.1",
	}
	mustCreatePeer(t, db, &peer)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"100": {Guid: guid, Id: "100", Uuid: projectionHexUuid(12)},
	}}

	claim, err := ResolvePeerClaim(db, lookup, "100", projectionBase64Uuid(12))
	if err != nil {
		t.Fatalf("resolve claim: %v", err)
	}
	if claim.Peer.RowId != peer.RowId {
		t.Fatalf("resolved row %d, want existing row %d", claim.Peer.RowId, peer.RowId)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Hostname != "kept" || saved.Cpu != "kept" || saved.UserId != 5 ||
		saved.GroupId != 2 || saved.Alias != "office" || saved.Guid == nil || *saved.Guid != guid ||
		saved.MatchState != model.PeerMatchStateMatched ||
		saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.LastOnlineTime != 77 || saved.LastOnlineIp != "192.0.2.1" ||
		saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
		t.Fatalf("existing row changed: %+v", saved)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer count = %d, want the single existing row", count)
	}
}

func TestResolvePeerClaimErrorClasses(t *testing.T) {
	db := newPeerProjectionDB(t)
	validUuid := projectionBase64Uuid(13)
	registration := PeerRegistration{Guid: projectionGuid(0x13), Id: "100", Uuid: projectionHexUuid(13)}
	lookupWith := func(r PeerRegistration) *fakePeerClaimLookup {
		return &fakePeerClaimLookup{registrations: map[string]PeerRegistration{r.Id: r}}
	}
	// 65 bytes is 130 hex characters after normalization: the raw base64 is
	// within the raw bound but the normalized UUID is not.
	tooLongNormalized := base64.StdEncoding.EncodeToString(make([]byte, 65))

	tests := []struct {
		name   string
		id     string
		uuid   string
		lookup *fakePeerClaimLookup
		want   error
	}{
		{
			name: "registration not found", id: "100", uuid: validUuid,
			lookup: &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}},
			want:   ErrPeerClaimRegistrationNotFound,
		},
		{
			name: "uuid mismatch", id: "100", uuid: projectionBase64Uuid(14),
			lookup: lookupWith(registration),
			want:   ErrPeerClaimIdentityMismatch,
		},
		{
			name: "registration without uuid", id: "100", uuid: validUuid,
			lookup: lookupWith(PeerRegistration{Guid: projectionGuid(0x13), Id: "100"}),
			want:   ErrPeerClaimIdentityMismatch,
		},
		{
			name: "transport unavailable", id: "100", uuid: validUuid,
			lookup: &fakePeerClaimLookup{err: errors.New("connect to server command port: connection refused")},
			want:   ErrPeerClaimUnavailable,
		},
		{
			name: "hbbs command failed", id: "100", uuid: validUuid,
			lookup: &fakePeerClaimLookup{err: fmt.Errorf("%w: SERVER_ERROR", ErrPeerCommandFailed)},
			want:   ErrPeerClaimUnavailable,
		},
		{
			name: "hbbs malformed answer", id: "100", uuid: validUuid,
			lookup: &fakePeerClaimLookup{err: fmt.Errorf("%w: bad payload", ErrPeerResponseMalformed)},
			want:   ErrPeerClaimUnavailable,
		},
		{
			name: "empty id", id: "", uuid: validUuid, lookup: lookupWith(registration),
			want: ErrPeerClaimInvalid,
		},
		{
			name: "overlong id", id: strings.Repeat("a", maxServerPeerIDBytes+1), uuid: validUuid,
			lookup: lookupWith(registration), want: ErrPeerClaimInvalid,
		},
		{
			name: "id with space", id: "a b", uuid: validUuid, lookup: lookupWith(registration),
			want: ErrPeerClaimInvalid,
		},
		{
			name: "empty uuid", id: "100", uuid: "", lookup: lookupWith(registration),
			want: ErrPeerClaimInvalid,
		},
		{
			name: "overlong uuid", id: "100", uuid: strings.Repeat("a", maxPeerClaimUuidBytes+1),
			lookup: lookupWith(registration), want: ErrPeerClaimInvalid,
		},
		{
			name: "uuid normalizes too long", id: "100", uuid: tooLongNormalized,
			lookup: lookupWith(registration), want: ErrPeerClaimInvalid,
		},
		{
			name: "malformed uuid", id: "100", uuid: "not-a-uuid!!", lookup: lookupWith(registration),
			want: ErrPeerClaimInvalid,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			claim, err := ResolvePeerClaim(db, test.lookup, test.id, test.uuid)
			if claim != nil {
				t.Fatalf("claim = %+v, want nil on error", claim)
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			if errors.Is(test.want, ErrPeerClaimInvalid) && test.lookup.calls != 0 {
				t.Fatalf("invalid claim reached the HBBS lookup %d times", test.lookup.calls)
			}
			if count := countPeers(t, db); count != 0 {
				t.Fatalf("error path wrote %d projection rows", count)
			}
		})
	}
}

func TestFindPeerClaimNeverCreatesRow(t *testing.T) {
	db := newPeerProjectionDB(t)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"100": {Guid: projectionGuid(0x15), Id: "100", Uuid: projectionHexUuid(15)},
	}}

	claim, err := FindPeerClaim(db, lookup, "100", projectionBase64Uuid(15))
	if claim != nil || !errors.Is(err, ErrPeerClaimRowMissing) {
		t.Fatalf("find claim = %+v, %v; want nil, ErrPeerClaimRowMissing", claim, err)
	}
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no row created", count)
	}

	if err := db.Create(&model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(15),
		Guid: guidPtr(projectionGuid(0x15)), MatchState: model.PeerMatchStateMatched,
	}).Error; err != nil {
		t.Fatalf("create projection row: %v", err)
	}
	claim, err = FindPeerClaim(db, lookup, "100", projectionBase64Uuid(15))
	if err != nil || claim.Peer.Guid == nil || *claim.Peer.Guid != projectionGuid(0x15) {
		t.Fatalf("find existing claim = %+v, %v", claim, err)
	}
}

// The insert loses a unique-GUID race to a concurrently committed row. MySQL
// REPEATABLE READ would keep the failed transaction's original snapshot for any
// later read inside it, so the resolver must re-read in a fresh session. The
// callback emulates that engine behavior: in-transaction reads of the GUID are
// blanked (a stale snapshot), while the concurrent row is committed right after
// the resolver's first read.
func TestResolvePeerClaimRetriesConcurrentInsert(t *testing.T) {
	db := newPeerProjectionDB(t)
	registration := PeerRegistration{Guid: projectionGuid(0x16), Id: "100", Uuid: projectionHexUuid(16)}
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{"100": registration}}
	reads := 0
	if err := db.Callback().Query().After("gorm:query").Register("test:peer_claim_concurrent_insert", func(tx *gorm.DB) {
		if !strings.Contains(tx.Statement.SQL.String(), "WHERE guid = ") {
			return
		}
		if _, insideTransaction := tx.Statement.ConnPool.(*sql.Tx); insideTransaction {
			if rows, ok := tx.Statement.Dest.(*[]model.Peer); ok {
				*rows = nil
			}
			return
		}
		reads++
		if reads != 1 {
			return
		}
		if err := db.Exec(
			"INSERT INTO peers (id, uuid, guid, match_state, assignment_state) VALUES (?, ?, ?, ?, ?)",
			"concurrent", projectionHexUuid(16), registration.Guid,
			model.PeerMatchStateMatched, model.PeerAssignmentStateNone,
		).Error; err != nil {
			t.Errorf("simulate concurrent insert: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	claim, err := ResolvePeerClaim(db, lookup, "100", projectionBase64Uuid(16))
	if err != nil {
		t.Fatalf("resolve claim: %v", err)
	}
	if claim.Peer.Id != "concurrent" {
		t.Fatalf("resolved id = %q, want the concurrently inserted row", claim.Peer.Id)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer count = %d, want the single concurrent row", count)
	}
}

// A failed insert with no concurrent row must surface the original store error,
// not a silent success.
func TestResolvePeerClaimReportsInsertFailureWithoutConcurrentRow(t *testing.T) {
	db := newPeerProjectionDB(t)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"100": {Guid: projectionGuid(0x19), Id: "100", Uuid: projectionHexUuid(19)},
	}}
	if err := db.Callback().Create().Before("gorm:create").Register("test:peer_claim_insert_failure", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*model.Peer); ok {
			tx.AddError(errors.New("disk I/O error"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	claim, err := ResolvePeerClaim(db, lookup, "100", projectionBase64Uuid(19))
	if claim != nil || !errors.Is(err, ErrPeerClaimStore) {
		t.Fatalf("resolve claim = %+v, %v; want nil, ErrPeerClaimStore", claim, err)
	}
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no row", count)
	}
}

func TestResolvePeerClaimNeverTouchesQuarantinedRow(t *testing.T) {
	db := newPeerProjectionDB(t)
	quarantined := model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(17),
		MatchState: model.PeerMatchStateQuarantined, QuarantineReason: PeerQuarantineReasonDuplicateApiId,
	}
	mustCreatePeer(t, db, &quarantined)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"100": {Guid: projectionGuid(0x17), Id: "100", Uuid: projectionHexUuid(17)},
	}}

	claim, err := ResolvePeerClaim(db, lookup, "100", projectionBase64Uuid(17))
	if err != nil {
		t.Fatalf("resolve claim: %v", err)
	}
	if claim.Peer.Guid == nil || *claim.Peer.Guid != projectionGuid(0x17) {
		t.Fatalf("resolved guid = %v", claim.Peer.Guid)
	}
	saved := loadPeer(t, db, quarantined.RowId)
	if saved.Guid != nil || saved.MatchState != model.PeerMatchStateQuarantined ||
		saved.QuarantineReason != PeerQuarantineReasonDuplicateApiId ||
		saved.Uuid != projectionBase64Uuid(17) {
		t.Fatalf("quarantined row changed: %+v", saved)
	}
	if count := countPeers(t, db); count != 2 {
		t.Fatalf("peer count = %d, want quarantined row plus projection row", count)
	}
}

func TestResolvePeerClaimWrapsDatabaseError(t *testing.T) {
	db := newPeerProjectionDB(t)
	if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
		t.Fatalf("drop peer table: %v", err)
	}
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"100": {Guid: projectionGuid(0x18), Id: "100", Uuid: projectionHexUuid(18)},
	}}
	_, err := ResolvePeerClaim(db, lookup, "100", projectionBase64Uuid(18))
	if !errors.Is(err, ErrPeerClaimStore) {
		t.Fatalf("error = %v, want ErrPeerClaimStore", err)
	}
}

func TestUpdateSysinfoInventoryWritesOnlyInventoryColumns(t *testing.T) {
	db := newPeerProjectionDB(t)
	usePeerClaimDB(t, db)
	guid := projectionGuid(0x21)
	peer := model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(21),
		Hostname: "old", Cpu: "old", Memory: "old", Os: "old", Username: "old", Version: "old",
		UserId: 7, GroupId: 3, Alias: "office", Note: "kept note", Guid: &guid,
		MatchState: model.PeerMatchStateMatched, AssignmentState: model.PeerAssignmentStateVerified,
		LastOnlineTime: 111, LastOnlineIp: "192.0.2.1",
	}
	mustCreatePeer(t, db, &peer)

	err := (&PeerService{}).UpdateSysinfoInventory(guid, PeerSysinfoInventory{
		Hostname: "new-host", Cpu: "new-cpu", Memory: "new-mem",
		Os: "new-os", Username: "new-user", Version: "new-ver",
	}, 4242)
	if err != nil {
		t.Fatalf("update inventory: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Hostname != "new-host" || saved.Cpu != "new-cpu" || saved.Memory != "new-mem" ||
		saved.Os != "new-os" || saved.Username != "new-user" || saved.Version != "new-ver" ||
		saved.LastSysinfoAt != 4242 {
		t.Fatalf("inventory not applied: %+v", saved)
	}
	if saved.Id != peer.Id || saved.Uuid != peer.Uuid || saved.UserId != peer.UserId ||
		saved.GroupId != peer.GroupId || saved.Alias != peer.Alias || saved.Note != peer.Note ||
		saved.Guid == nil || *saved.Guid != guid ||
		saved.MatchState != peer.MatchState || saved.AssignmentState != peer.AssignmentState ||
		saved.LastOnlineTime != peer.LastOnlineTime || saved.LastOnlineIp != peer.LastOnlineIp {
		t.Fatalf("sysinfo wrote a non-inventory column: %+v", saved)
	}
}

func TestUpdateSysinfoInventoryVanishedRowIsError(t *testing.T) {
	db := newPeerProjectionDB(t)
	usePeerClaimDB(t, db)
	guid := projectionGuid(0x22)
	peer := model.Peer{Id: "100", Uuid: projectionBase64Uuid(22), Guid: &guid}
	mustCreatePeer(t, db, &peer)
	if err := db.Delete(&peer).Error; err != nil {
		t.Fatalf("delete peer: %v", err)
	}
	err := (&PeerService{}).UpdateSysinfoInventory(guid, PeerSysinfoInventory{Hostname: "new"}, 1)
	if !errors.Is(err, ErrPeerClaimRowMissing) {
		t.Fatalf("error = %v, want ErrPeerClaimRowMissing for a vanished row", err)
	}
}

func TestHeartbeatPeerThrottlesAndNeverCreates(t *testing.T) {
	db := newPeerProjectionDB(t)
	usePeerClaimDB(t, db)
	guid := projectionGuid(0x23)
	peer := model.Peer{
		Id: "100", Uuid: projectionBase64Uuid(23), Guid: &guid,
		MatchState:      model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
		Alias:           "office", Note: "kept note", GroupId: 4, UserId: 8,
		LastOnlineTime: 1000, LastOnlineIp: "192.0.2.1",
	}
	mustCreatePeer(t, db, &peer)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"100": {Guid: guid, Id: "100", Uuid: projectionHexUuid(23)},
	}}
	ps := &PeerService{ClaimLookup: lookup}

	// Inside the 30 s window: no write.
	if err := ps.HeartbeatPeer("100", projectionBase64Uuid(23), "192.0.2.9", 1029); err != nil {
		t.Fatalf("throttled heartbeat: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.LastOnlineTime != 1000 || saved.LastOnlineIp != "192.0.2.1" {
		t.Fatalf("throttled heartbeat wrote: %+v", saved)
	}
	// Exactly 30 s after the last write: the conditional update applies.
	if err := ps.HeartbeatPeer("100", projectionBase64Uuid(23), "192.0.2.9", 1030); err != nil {
		t.Fatalf("due heartbeat: %v", err)
	}
	saved = loadPeer(t, db, peer.RowId)
	if saved.LastOnlineTime != 1030 || saved.LastOnlineIp != "192.0.2.9" {
		t.Fatalf("due heartbeat not written: %+v", saved)
	}
	// Immediately after: throttled again, so two heartbeats never race into
	// two writes.
	if err := ps.HeartbeatPeer("100", projectionBase64Uuid(23), "192.0.2.10", 1031); err != nil {
		t.Fatalf("throttled heartbeat: %v", err)
	}
	if saved = loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 1030 || saved.LastOnlineIp != "192.0.2.9" {
		t.Fatalf("second heartbeat wrote inside the window: %+v", saved)
	}

	// A mismatched UUID writes nothing.
	if err := ps.HeartbeatPeer("100", projectionBase64Uuid(24), "192.0.2.11", 2000); !errors.Is(err, ErrPeerClaimIdentityMismatch) {
		t.Fatalf("mismatch error = %v", err)
	}
	if saved = loadPeer(t, db, peer.RowId); saved.LastOnlineTime != 1030 || saved.LastOnlineIp != "192.0.2.9" {
		t.Fatalf("mismatch wrote: %+v", saved)
	}
	// An unknown registration writes nothing.
	if err := ps.HeartbeatPeer("404", projectionBase64Uuid(23), "192.0.2.12", 2000); !errors.Is(err, ErrPeerClaimRegistrationNotFound) {
		t.Fatalf("unknown registration error = %v", err)
	}
	// A registration without a projection row is not created by a heartbeat.
	lookup.registrations["200"] = PeerRegistration{Guid: projectionGuid(0x24), Id: "200", Uuid: projectionHexUuid(24)}
	if err := ps.HeartbeatPeer("200", projectionBase64Uuid(24), "192.0.2.13", 2000); !errors.Is(err, ErrPeerClaimRowMissing) {
		t.Fatalf("missing row error = %v", err)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer count = %d, want no row created by heartbeat", count)
	}
	// Admin-owned columns survive the presence writes.
	saved = loadPeer(t, db, peer.RowId)
	if saved.Alias != "office" || saved.Note != "kept note" || saved.GroupId != 4 || saved.UserId != 8 ||
		saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.Guid == nil || *saved.Guid != guid {
		t.Fatalf("heartbeat wrote an admin-owned column: %+v", saved)
	}
}

// A projection row that vanished after HBBS knew the device is an error, not a
// silent success, and a heartbeat never recreates it.
func TestHeartbeatPeerVanishedProjectionRowIsError(t *testing.T) {
	db := newPeerProjectionDB(t)
	usePeerClaimDB(t, db)
	guid := projectionGuid(0x25)
	peer := model.Peer{Id: "100", Uuid: projectionBase64Uuid(25), Guid: &guid}
	mustCreatePeer(t, db, &peer)
	if err := db.Delete(&peer).Error; err != nil {
		t.Fatalf("delete peer: %v", err)
	}
	ps := &PeerService{ClaimLookup: &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"100": {Guid: guid, Id: "100", Uuid: projectionHexUuid(25)},
	}}}
	if err := ps.HeartbeatPeer("100", projectionBase64Uuid(25), "192.0.2.20", 1000); !errors.Is(err, ErrPeerClaimRowMissing) {
		t.Fatalf("heartbeat error = %v, want ErrPeerClaimRowMissing", err)
	}
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no recreated row", count)
	}
}

func TestValidatePeerSysinfoInventory(t *testing.T) {
	valid := PeerSysinfoInventory{
		Hostname: strings.Repeat("h", PeerInventoryHostnameMaxBytes),
		Cpu:      strings.Repeat("c", PeerInventoryCpuMaxBytes),
		Memory:   strings.Repeat("m", PeerInventoryMemoryMaxBytes),
		Os:       strings.Repeat("o", PeerInventoryOsMaxBytes),
		Username: strings.Repeat("u", PeerInventoryUsernameMaxBytes),
		Version:  strings.Repeat("v", PeerInventoryVersionMaxBytes),
	}
	if err := ValidatePeerSysinfoInventory(valid); err != nil {
		t.Fatalf("inventory at every cap rejected: %v", err)
	}
	tests := []struct {
		name   string
		mutate func(*PeerSysinfoInventory)
	}{
		{"hostname over cap", func(inv *PeerSysinfoInventory) { inv.Hostname += "h" }},
		{"cpu over cap", func(inv *PeerSysinfoInventory) { inv.Cpu += "c" }},
		{"memory over cap", func(inv *PeerSysinfoInventory) { inv.Memory += "m" }},
		{"os over cap", func(inv *PeerSysinfoInventory) { inv.Os += "o" }},
		{"username over cap", func(inv *PeerSysinfoInventory) { inv.Username += "u" }},
		{"version over cap", func(inv *PeerSysinfoInventory) { inv.Version += "v" }},
		{"hostname NUL", func(inv *PeerSysinfoInventory) { inv.Hostname = "host\x00name" }},
		{"os control", func(inv *PeerSysinfoInventory) { inv.Os = "os\x1b" }},
		{"version DEL", func(inv *PeerSysinfoInventory) { inv.Version = "ver\x7f" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			inventory := valid
			test.mutate(&inventory)
			if err := ValidatePeerSysinfoInventory(inventory); !errors.Is(err, ErrPeerClaimInvalid) {
				t.Fatalf("error = %v, want ErrPeerClaimInvalid", err)
			}
		})
	}
}
