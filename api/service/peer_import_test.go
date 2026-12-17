package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func importString(value string) *string { return &value }

func usePeerImportLookup(t *testing.T, lookup PeerClaimLookup) {
	t.Helper()
	AllService.PeerService.ClaimLookup = lookup
}

func TestImportPeerRegistrationsUpdatesMetadataOnly(t *testing.T) {
	db := newPeerAdminTestDB(t)
	group := mustCreateDeviceGroup(t, db, "office")
	registration := PeerRegistration{
		Guid: projectionGuid(0xa1), Id: "100", Uuid: projectionHexUuid(1), Status: 1,
	}
	usePeerImportLookup(t, &fakePeerClaimLookup{
		registrations: map[string]PeerRegistration{"100": registration},
	})
	storedUuid := projectionBase64Uuid(1)
	peer := &model.Peer{
		Id: "100", Uuid: storedUuid, Guid: &registration.Guid,
		MatchState: model.PeerMatchStateMatched, UserId: 5, GroupId: group.Id,
		AssignmentState: model.PeerAssignmentStateUnverified,
		HbbsOnline:      true, LastHbbsSeen: 9, HbbsStatus: statusPtr(1), HbbsStatusAt: 8,
		Hostname: "old-host", Alias: "old-alias", Note: "kept note", Cpu: "old-cpu",
	}
	mustCreatePeer(t, db, peer)

	// group_id is accepted for legacy payloads but ignored, including 0 and an
	// unknown group: only the audited assign endpoint changes the group.
	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{{
		Id: "100", Alias: importString("new-alias"), GroupId: assignUint(0),
		Hostname: importString("new-host"), Username: importString("new-user"),
		Cpu: importString("new-cpu"), Memory: importString("new-mem"),
		Os: importString("new-os"), Version: importString("new-version"),
		Uuid: importString("forged-uuid"),
	}})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if len(results) != 1 || results[0].Result != PeerImportResultUpdated || results[0].Reason != "" {
		t.Fatalf("results = %+v, want one updated row", results)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Alias != "new-alias" || saved.Hostname != "new-host" ||
		saved.Username != "new-user" || saved.Cpu != "new-cpu" || saved.Memory != "new-mem" ||
		saved.Os != "new-os" || saved.Version != "new-version" {
		t.Fatalf("metadata not saved: %+v", saved)
	}
	if saved.Note != "kept note" {
		t.Fatalf("import changed the administrator note: %+v", saved)
	}
	if saved.GroupId != group.Id || saved.UserId != peer.UserId ||
		saved.AssignmentState != model.PeerAssignmentStateUnverified {
		t.Fatalf("import changed group/assignment: %+v", saved)
	}
	if saved.Id != peer.Id || saved.Uuid != storedUuid ||
		saved.Guid == nil || *saved.Guid != registration.Guid ||
		saved.MatchState != peer.MatchState || saved.HbbsOnline != peer.HbbsOnline ||
		saved.LastHbbsSeen != peer.LastHbbsSeen || saved.HbbsStatus == nil ||
		*saved.HbbsStatus != 1 || saved.HbbsStatusAt != peer.HbbsStatusAt {
		t.Fatalf("import wrote a protected column: %+v", saved)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer rows = %d, want 1", count)
	}
	if rows := loadServerAuditRows(t, db); len(rows) != 0 {
		t.Fatalf("import wrote audit rows: %+v", rows)
	}

	// Omitting every editable field is an idempotent success without a write.
	results, err = AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{{Id: "100"}})
	if err != nil || len(results) != 1 || results[0].Result != PeerImportResultUpdated {
		t.Fatalf("no-field import = %+v, %v", results, err)
	}

	// An unknown group id is ignored rather than rejected: import does not
	// validate or assign device groups.
	results, err = AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{{Id: "100", GroupId: assignUint(9999)}})
	if err != nil || len(results) != 1 || results[0].Result != PeerImportResultUpdated {
		t.Fatalf("group import = %+v, %v", results, err)
	}
	if saved = loadPeer(t, db, peer.RowId); saved.GroupId != group.Id {
		t.Fatalf("group changed through import: %+v", saved)
	}
}

func TestImportPeerRegistrationsCreatesMinimalProjection(t *testing.T) {
	db := newPeerAdminTestDB(t)
	registration := PeerRegistration{
		Guid: projectionGuid(0xa2), Id: "101", Uuid: projectionHexUuid(2), Status: 1,
		Online: true, LastSeen: 987654,
	}
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{"101": registration}}
	usePeerImportLookup(t, lookup)

	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{
		{Id: "101", Alias: importString("imported")},
	})
	if err != nil || len(results) != 1 || results[0].Result != PeerImportResultUpdated {
		t.Fatalf("import = %+v, %v", results, err)
	}
	if lookup.calls != 1 {
		t.Fatalf("HBBS lookups = %d, want 1", lookup.calls)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer rows = %d, want the one created projection", count)
	}
	var created model.Peer
	if err := db.First(&created).Error; err != nil {
		t.Fatalf("load created row: %v", err)
	}
	if created.Guid == nil || *created.Guid != registration.Guid ||
		created.Id != registration.Id || created.Uuid != projectionBase64Uuid(2) ||
		created.MatchState != model.PeerMatchStateMatched ||
		created.AssignmentState != model.PeerAssignmentStateNone ||
		created.HbbsStatus == nil || *created.HbbsStatus != 1 || created.HbbsStatusAt == 0 ||
		!created.HbbsOnline || created.LastHbbsSeen != registration.LastSeen ||
		created.Alias != "imported" || created.Note != "" {
		t.Fatalf("created projection = %+v", created)
	}
}

func TestImportPeerRegistrationsPerRowErrors(t *testing.T) {
	db := newPeerAdminTestDB(t)
	registration := PeerRegistration{
		Guid: projectionGuid(0xa3), Id: "102", Uuid: projectionHexUuid(3), Status: 0,
	}
	usePeerImportLookup(t, &fakePeerClaimLookup{
		registrations: map[string]PeerRegistration{"102": registration},
	})
	overlong := strings.Repeat("h", PeerInventoryHostnameMaxBytes+1)
	rows := []PeerImportRowInput{
		{Id: ""},
		{Id: "bad id"},
		{Id: "104", Hostname: importString(overlong)},
		{Id: "102", Alias: importString("first")},
		{Id: "102", Alias: importString("second")},
		// An unregistered id with an unknown group is not_found, not an
		// invalid group: import never validates or assigns device groups.
		{Id: "105", GroupId: assignUint(9999)},
		{Id: "unknown"},
	}
	results, err := AllService.PeerService.ImportPeerRegistrations(rows)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	want := []struct {
		result string
		reason string
	}{
		{PeerImportResultInvalid, PeerImportReasonMissingId},
		{PeerImportResultInvalid, PeerImportReasonInvalidId},
		{PeerImportResultInvalid, "invalid_hostname"},
		{PeerImportResultInvalid, PeerImportReasonDuplicateId},
		{PeerImportResultInvalid, PeerImportReasonDuplicateId},
		{PeerImportResultNotFound, PeerImportReasonRegistrationMissing},
		{PeerImportResultNotFound, PeerImportReasonRegistrationMissing},
	}
	if len(results) != len(want) {
		t.Fatalf("results = %+v, want %d", results, len(want))
	}
	for i, w := range want {
		if results[i].Index != i || results[i].Result != w.result || results[i].Reason != w.reason {
			t.Fatalf("result %d = %+v, want %s/%s", i, results[i], w.result, w.reason)
		}
	}
	// No row was applied: the duplicates are ambiguous and the unknown
	// registrations create no registration or device identity.
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer rows = %d, want no device", count)
	}
}

func TestImportPeerRegistrationsHBBSFailureWritesNothing(t *testing.T) {
	db := newPeerAdminTestDB(t)
	peer := managedPeer(0xa4)
	mustCreatePeer(t, db, peer)
	before := loadPeer(t, db, peer.RowId)
	usePeerImportLookup(t, &fakePeerClaimLookup{err: errors.New("hbbs timeout")})

	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{
		{Id: peer.Id, Alias: importString("changed")},
		{Id: "unknown", Hostname: importString("host")},
	})
	if !errors.Is(err, ErrPeerImportUnavailable) {
		t.Fatalf("error = %v, want ErrPeerImportUnavailable", err)
	}
	if results != nil {
		t.Fatalf("results = %+v, want none on a request-level failure", results)
	}
	after := loadPeer(t, db, peer.RowId)
	if after.Alias != before.Alias || after.Hostname != before.Hostname {
		t.Fatalf("row changed on an HBBS failure: before %+v after %+v", before, after)
	}
	if count := countPeers(t, db); count != 1 {
		t.Fatalf("peer rows = %d, want no created device", count)
	}
}

func TestImportPeerRegistrationsRejectsOversizedBatch(t *testing.T) {
	newPeerAdminTestDB(t)
	rows := make([]PeerImportRowInput, PeerImportMaxRows+1)
	usePeerImportLookup(t, &fakePeerClaimLookup{})
	if _, err := AllService.PeerService.ImportPeerRegistrations(rows); !errors.Is(err, ErrPeerImportTooManyRows) {
		t.Fatalf("error = %v, want ErrPeerImportTooManyRows", err)
	}
}

func TestImportPeerRegistrationsRegistrationGoneConflict(t *testing.T) {
	db := newPeerAdminTestDB(t)
	registration := PeerRegistration{
		Guid: projectionGuid(0xa5), Id: "103", Uuid: projectionHexUuid(5), Status: 0,
	}
	usePeerImportLookup(t, &fakePeerClaimLookup{
		registrations: map[string]PeerRegistration{"103": registration},
	})
	gone := &model.Peer{
		Id: "103", Uuid: projectionBase64Uuid(5), Guid: &registration.Guid,
		MatchState: model.PeerMatchStateRegistrationGone, Alias: "kept",
	}
	mustCreatePeer(t, db, gone)

	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{
		{Id: "103", Alias: importString("changed")},
	})
	if err != nil || len(results) != 1 || results[0].Result != PeerImportResultError ||
		results[0].Reason != PeerImportReasonProjectionConflict {
		t.Fatalf("import = %+v, %v; want one projection_conflict error", results, err)
	}
	if saved := loadPeer(t, db, gone.RowId); saved.Alias != "kept" || saved.MatchState != model.PeerMatchStateRegistrationGone {
		t.Fatalf("conflicting row changed: %+v", saved)
	}
}

// TestImportPeerRegistrationsRejectsInconsistentRegistration pins the import
// counterpart of the ResolvePeerClaim consistency check: an answer for another
// id (or with a malformed GUID) is a per-row error, never a projection.
func TestImportPeerRegistrationsRejectsInconsistentRegistration(t *testing.T) {
	db := newPeerAdminTestDB(t)
	usePeerImportLookup(t, &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"108": {Guid: projectionGuid(0xa8), Id: "999", Uuid: projectionHexUuid(8)},
		"109": {Guid: "short", Id: "109", Uuid: projectionHexUuid(9)},
	}})

	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{
		{Id: "108", Alias: importString("a")},
		{Id: "109", Alias: importString("b")},
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v, want two", results)
	}
	for i, result := range results {
		if result.Result != PeerImportResultError || result.Reason != PeerImportReasonRegistrationInvalid {
			t.Fatalf("result %d = %+v, want error/%s", i, result, PeerImportReasonRegistrationInvalid)
		}
	}
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer rows = %d, want none from an inconsistent registration", count)
	}
}

// TestImportPeerRegistrationsDeadlineStopsBeforeWrites pins the total read
// bound: once the 30 s deadline passes between loopback reads the request
// aborts as unavailable (503) and no row is written.
func TestImportPeerRegistrationsDeadlineStopsBeforeWrites(t *testing.T) {
	db := newPeerAdminTestDB(t)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{
		"110": {Guid: projectionGuid(0xb0), Id: "110", Uuid: projectionHexUuid(10)},
		"111": {Guid: projectionGuid(0xb1), Id: "111", Uuid: projectionHexUuid(11)},
	}}
	usePeerImportLookup(t, lookup)
	base := time.Unix(1000, 0)
	calls := 0
	previous := peerImportNow
	peerImportNow = func() time.Time {
		calls++
		// The first call sets the deadline and the second checks it for the
		// first read; every later check is past the deadline.
		if calls <= 2 {
			return base
		}
		return base.Add(PeerImportDeadline + time.Second)
	}
	t.Cleanup(func() { peerImportNow = previous })

	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{
		{Id: "110", Alias: importString("a")},
		{Id: "111", Alias: importString("b")},
	})
	if !errors.Is(err, ErrPeerImportUnavailable) {
		t.Fatalf("error = %v, want ErrPeerImportUnavailable", err)
	}
	if results != nil {
		t.Fatalf("results = %+v, want none on a request-level failure", results)
	}
	if lookup.calls != 1 {
		t.Fatalf("HBBS lookups = %d, want 1 before the deadline", lookup.calls)
	}
	if count := countPeers(t, db); count != 0 {
		t.Fatalf("peer rows = %d, want no write after the deadline", count)
	}
}

// TestImportPeerRegistrationsRejectsConcurrentStateChange proves the metadata
// update is conditioned on the matched projection read before it: a row
// quarantined in between is reported as an error and is not edited.
func TestImportPeerRegistrationsRejectsConcurrentStateChange(t *testing.T) {
	db := newPeerAdminTestDB(t)
	registration := PeerRegistration{Guid: projectionGuid(0xb2), Id: "112", Uuid: projectionHexUuid(12)}
	usePeerImportLookup(t, &fakePeerClaimLookup{registrations: map[string]PeerRegistration{"112": registration}})
	peer := &model.Peer{
		Id: "112", Uuid: projectionBase64Uuid(12), Guid: &registration.Guid,
		MatchState: model.PeerMatchStateMatched, Alias: "kept",
	}
	mustCreatePeer(t, db, peer)

	// Quarantine the row once, after the projection read and before the
	// metadata update statement runs.
	raced := false
	callbackName := "test:quarantine_peer"
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if raced || tx.Statement.Table != "peers" {
			return
		}
		raced = true
		if err := tx.Session(&gorm.Session{NewDB: true}).Model(&model.Peer{}).
			Where("row_id = ?", peer.RowId).
			Update("match_state", model.PeerMatchStateQuarantined).Error; err != nil {
			t.Errorf("quarantine peer: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })

	results, err := AllService.PeerService.ImportPeerRegistrations([]PeerImportRowInput{
		{Id: "112", Alias: importString("changed")},
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if len(results) != 1 || results[0].Result != PeerImportResultError ||
		results[0].Reason != PeerImportReasonMutationFailed {
		t.Fatalf("results = %+v, want one mutation_failed error", results)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Alias != "kept" || saved.MatchState != model.PeerMatchStateQuarantined {
		t.Fatalf("concurrently quarantined row was edited: %+v", saved)
	}
}
