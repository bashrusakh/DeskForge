package service

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// fakePeerLifecycle is the HBBS lifecycle seam used by these tests. Answers are
// keyed by GUID so one batch can mix confirmed, unconfirmed and failing rows.
type fakePeerLifecycle struct {
	statusResult PeerMutationResult
	statusErr    error
	statusCalls  []fakePeerStatusCall

	deleteResults map[string]PeerMutationResult
	deleteErr     error
	deleteCalls   []string

	getResults map[string]*PeerRegistration
	getErrors  map[string]error
	getCalls   []string
}

type fakePeerStatusCall struct {
	guid     string
	disabled bool
}

func (f *fakePeerLifecycle) PeerStatus(guid string, disabled bool) (PeerMutationResult, error) {
	f.statusCalls = append(f.statusCalls, fakePeerStatusCall{guid: guid, disabled: disabled})
	return f.statusResult, f.statusErr
}

func (f *fakePeerLifecycle) PeerDelete(guid string) (PeerMutationResult, error) {
	f.deleteCalls = append(f.deleteCalls, guid)
	if f.deleteErr != nil {
		return "", f.deleteErr
	}
	if result, ok := f.deleteResults[guid]; ok {
		return result, nil
	}
	return PeerMutationApplied, nil
}

func (f *fakePeerLifecycle) PeerGetByGuid(guid string) (*PeerRegistration, error) {
	f.getCalls = append(f.getCalls, guid)
	if err, ok := f.getErrors[guid]; ok {
		return nil, err
	}
	if registration, ok := f.getResults[guid]; ok {
		return registration, nil
	}
	return nil, ErrPeerNotFound
}

func testOperator() *model.User {
	return &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"}
}

func usePeerLifecycle(t *testing.T, commands PeerLifecycleCommands) {
	t.Helper()
	AllService.PeerService.Lifecycle = commands
}

func TestSetHbbsStatusConfirmedUpdatesProjectionAndAudit(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x31)
	peer := &model.Peer{
		Id: "123456789", Uuid: projectionBase64Uuid(31),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	commands := &fakePeerLifecycle{
		statusResult: PeerMutationApplied,
		getResults: map[string]*PeerRegistration{
			guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(31), Status: 1},
		},
	}
	usePeerLifecycle(t, commands)

	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err != nil {
		t.Fatalf("set status: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt == 0 {
		t.Fatalf("status projection = %v at %d, want 1 with a confirmation instant", saved.HbbsStatus, saved.HbbsStatusAt)
	}
	if len(commands.statusCalls) != 1 || commands.statusCalls[0] != (fakePeerStatusCall{guid: guid, disabled: true}) {
		t.Fatalf("status calls = %+v", commands.statusCalls)
	}
	if len(commands.getCalls) != 1 || commands.getCalls[0] != guid {
		t.Fatalf("read-back calls = %+v", commands.getCalls)
	}

	firstStatusAt := saved.HbbsStatusAt
	// Repeating the reached state is an idempotent success without a new
	// success audit entry or a new confirmation instant.
	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err != nil {
		t.Fatalf("repeat set status: %v", err)
	}
	if saved = loadPeer(t, db, peer.RowId); saved.HbbsStatusAt != firstStatusAt {
		t.Fatalf("repeat changed status instant %d -> %d", firstStatusAt, saved.HbbsStatusAt)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want one for the transition only", len(rows))
	}

	// MySQL reports changed rows: emulate a zero-affected actual transition.
	callbackName := "test:set_hbbs_status_zero_affected"
	if err := db.Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "peers" {
			tx.RowsAffected = 0
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })
	commands.getResults[guid] = &PeerRegistration{Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(31), Status: 0}
	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 0, testOperator()); err != nil {
		t.Fatalf("status transition with zero affected: %v", err)
	}
	saved = loadPeer(t, db, peer.RowId)
	if saved.HbbsStatus == nil || *saved.HbbsStatus != 0 || saved.HbbsStatusAt == 0 {
		t.Fatalf("status projection = %v at %d, want 0 with confirmation", saved.HbbsStatus, saved.HbbsStatusAt)
	}
	rows = loadServerAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want a success entry for the transition", len(rows))
	}
	for _, row := range rows {
		if row.Action != model.ServerAuditActionPeerStatus || row.Result != model.ServerAuditResultSuccess ||
			row.ObjectGuid == nil || *row.ObjectGuid != guid || row.ObjectId != peer.Id {
			t.Fatalf("audit row = %+v", row)
		}
	}
	if rows[0].Context != "status=1" || rows[1].Context != "status=0" {
		t.Fatalf("audit contexts = %q/%q, want status=1 then status=0", rows[0].Context, rows[1].Context)
	}
}

type deleteOnReadBackLifecycle struct {
	*fakePeerLifecycle
	onRead func()
}

func (f *deleteOnReadBackLifecycle) PeerGetByGuid(guid string) (*PeerRegistration, error) {
	if f.onRead != nil {
		f.onRead()
		f.onRead = nil
	}
	return f.fakePeerLifecycle.PeerGetByGuid(guid)
}

// Zero affected rows with the row gone must remain a not-found failure.
func TestSetHbbsStatusVanishedRowIsNotFound(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x38)
	peer := &model.Peer{Id: "123456789", Uuid: projectionBase64Uuid(38), Guid: &guid, MatchState: model.PeerMatchStateMatched}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &deleteOnReadBackLifecycle{
		fakePeerLifecycle: &fakePeerLifecycle{
			statusResult: PeerMutationApplied,
			getResults: map[string]*PeerRegistration{
				guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(38), Status: 1},
			},
		},
		onRead: func() {
			if err := db.Where("row_id = ?", peer.RowId).Delete(&model.Peer{}).Error; err != nil {
				t.Errorf("delete peer: %v", err)
			}
		},
	})
	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("error = %v, want gorm.ErrRecordNotFound", err)
	}
	for _, row := range loadServerAuditRows(t, db) {
		if row.Result == model.ServerAuditResultSuccess {
			t.Fatalf("vanished row got a success audit entry: %+v", row)
		}
	}
}

func TestSetHbbsStatusUnconfirmedKeepsProjection(t *testing.T) {
	guid := projectionGuid(0x32)
	tests := []struct {
		name      string
		configure func(*fakePeerLifecycle)
	}{
		{"transport error", func(f *fakePeerLifecycle) { f.statusErr = errors.New("timeout") }},
		{"server error answer", func(f *fakePeerLifecycle) { f.statusResult = PeerMutationServerError }},
		{"not found answer", func(f *fakePeerLifecycle) { f.statusResult = PeerMutationNotFound }},
		{"read-back mismatch", func(f *fakePeerLifecycle) {
			f.getResults = map[string]*PeerRegistration{
				guid: {Guid: guid, Id: "123456789", Uuid: projectionHexUuid(32), Status: 0},
			}
		}},
		{"read-back error", func(f *fakePeerLifecycle) { f.getErrors = map[string]error{guid: ErrPeerNotFound} }},
		{"read-back other guid", func(f *fakePeerLifecycle) {
			f.getResults = map[string]*PeerRegistration{
				guid: {Guid: projectionGuid(0x99), Id: "123456789", Uuid: projectionHexUuid(32), Status: 1},
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newPeerSessionTestDB(t)
			peer := &model.Peer{
				Id: "123456789", Uuid: projectionBase64Uuid(32),
				Guid: &guid, MatchState: model.PeerMatchStateMatched, OrganizationId: 32,
			}
			mustCreatePeer(t, db, peer)
			commands := &fakePeerLifecycle{statusResult: PeerMutationApplied}
			tt.configure(commands)
			usePeerLifecycle(t, commands)

			if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err == nil {
				t.Fatal("unconfirmed status returned success")
			}
			saved := loadPeer(t, db, peer.RowId)
			if saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
				t.Fatalf("projection changed on an unconfirmed result: %+v", saved)
			}
			rows := loadServerAuditRows(t, db)
			if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus ||
				rows[0].Result != model.ServerAuditResultUnknown || rows[0].OrganizationId != 32 {
				t.Fatalf("audit rows = %+v, want one unknown peer_status entry attributed to org 32", rows)
			}
			if rows[0].Result == model.ServerAuditResultSuccess {
				t.Fatal("unconfirmed status audited as success")
			}
		})
	}
}

func TestSetHbbsStatusRequiresMatchedRow(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x33)
	quarantined := &model.Peer{
		Id: "123456789", Uuid: projectionBase64Uuid(33),
		Guid: &guid, MatchState: model.PeerMatchStateQuarantined,
	}
	withoutGuid := &model.Peer{
		Id: "987654321", Uuid: projectionBase64Uuid(34),
		MatchState: model.PeerMatchStateUnreconciled,
	}
	mustCreatePeer(t, db, quarantined)
	mustCreatePeer(t, db, withoutGuid)
	commands := &fakePeerLifecycle{}
	usePeerLifecycle(t, commands)

	for _, row := range []*model.Peer{quarantined, withoutGuid} {
		if err := AllService.PeerService.SetHbbsStatus(row.RowId, 1, testOperator()); !errors.Is(err, ErrPeerNotMatched) {
			t.Fatalf("row %d: error = %v, want ErrPeerNotMatched", row.RowId, err)
		}
	}
	if len(commands.statusCalls) != 0 {
		t.Fatalf("commands sent for unmatched rows: %+v", commands.statusCalls)
	}
	if rows := loadServerAuditRows(t, db); len(rows) != 0 {
		t.Fatalf("audit rows written for unmatched rows: %+v", rows)
	}
}

func TestDeleteDeviceConfirmedReconcilesRowKeepsHistoryAndTokens(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x41)
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(41),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
		UserId: 5, GroupId: 9, AssignmentState: model.PeerAssignmentStateVerified,
		HbbsOnline: true, LastHbbsSeen: 500, HbbsStatus: statusPtr(1), HbbsStatusAt: 400,
		Hostname: "host", Cpu: "cpu", Memory: "mem", Os: "os", Version: "v",
		Username: "user", Alias: "alias",
	}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, 5, "keep-token", peer.Uuid)
	commands := &fakePeerLifecycle{deleteResults: map[string]PeerMutationResult{guid: PeerMutationApplied}}
	usePeerLifecycle(t, commands)

	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, testOperator())
	if err != nil {
		t.Fatalf("delete device: %v", err)
	}
	if outcome.Result != PeerDeleteResultDeleted || outcome.Id != peer.Id {
		t.Fatalf("outcome = %+v", outcome)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != 0 || saved.GroupId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone ||
		saved.MatchState != model.PeerMatchStateRegistrationGone ||
		saved.HbbsOnline || saved.LastHbbsSeen != 0 ||
		saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
		t.Fatalf("lifecycle fields not reconciled: %+v", saved)
	}
	if saved.Id != peer.Id || saved.Uuid != peer.Uuid || saved.Guid == nil || *saved.Guid != guid ||
		saved.Hostname != "host" || saved.Cpu != "cpu" || saved.Memory != "mem" ||
		saved.Os != "os" || saved.Version != "v" || saved.Username != "user" || saved.Alias != "alias" {
		t.Fatalf("history or identity lost: %+v", saved)
	}
	if got := remainingTokenNames(t, db); len(got) != 1 || got[0] != "keep-token" {
		t.Fatalf("delete revoked tokens: %v", got)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete ||
		rows[0].Result != model.ServerAuditResultSuccess ||
		rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != guid {
		t.Fatalf("audit rows = %+v", rows)
	}
}

func TestDeleteDeviceUnconfirmedKeepsRow(t *testing.T) {
	guid := projectionGuid(0x42)
	tests := []struct {
		name      string
		configure func(*fakePeerLifecycle)
	}{
		{"transport error", func(f *fakePeerLifecycle) { f.deleteErr = errors.New("timeout") }},
		{"server error answer", func(f *fakePeerLifecycle) {
			f.deleteResults = map[string]PeerMutationResult{guid: PeerMutationServerError}
		}},
		{"read-back still present", func(f *fakePeerLifecycle) {
			f.getResults = map[string]*PeerRegistration{
				guid: {Guid: guid, Id: "device-1", Uuid: projectionHexUuid(42), Status: 0},
			}
		}},
		{"read-back error", func(f *fakePeerLifecycle) { f.getErrors = map[string]error{guid: errors.New("timeout")} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newPeerSessionTestDB(t)
			peer := &model.Peer{
				Id: "device-1", Uuid: projectionBase64Uuid(42),
				Guid: &guid, MatchState: model.PeerMatchStateMatched, OrganizationId: 44,
				UserId: 5, GroupId: 9, AssignmentState: model.PeerAssignmentStateVerified,
				HbbsOnline: true, LastHbbsSeen: 500,
			}
			mustCreatePeer(t, db, peer)
			commands := &fakePeerLifecycle{}
			tt.configure(commands)
			usePeerLifecycle(t, commands)

			outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, testOperator())
			if err == nil {
				t.Fatal("unconfirmed delete returned success")
			}
			if outcome.Result != PeerDeleteResultUnknown {
				t.Fatalf("outcome = %+v, want unknown", outcome)
			}
			saved := loadPeer(t, db, peer.RowId)
			if saved.UserId != peer.UserId || saved.GroupId != peer.GroupId ||
				saved.AssignmentState != peer.AssignmentState ||
				saved.MatchState != peer.MatchState ||
				saved.HbbsOnline != peer.HbbsOnline || saved.LastHbbsSeen != peer.LastHbbsSeen {
				t.Fatalf("row changed on an unconfirmed delete: %+v", saved)
			}
			rows := loadServerAuditRows(t, db)
			if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete ||
				rows[0].Result != model.ServerAuditResultUnknown || rows[0].OrganizationId != 44 {
				t.Fatalf("audit rows = %+v, want one unknown peer_delete entry attributed to org 44", rows)
			}
		})
	}
}

func TestBatchDeleteDevicesReportsPerRowOutcomes(t *testing.T) {
	db := newPeerSessionTestDB(t)
	firstGuid := projectionGuid(0x51)
	secondGuid := projectionGuid(0x52)
	first := &model.Peer{Id: "first", Uuid: projectionBase64Uuid(51), Guid: &firstGuid, MatchState: model.PeerMatchStateMatched}
	second := &model.Peer{Id: "second", Uuid: projectionBase64Uuid(52), Guid: &secondGuid, MatchState: model.PeerMatchStateMatched, UserId: 3}
	mustCreatePeer(t, db, first)
	mustCreatePeer(t, db, second)
	commands := &fakePeerLifecycle{
		deleteResults: map[string]PeerMutationResult{secondGuid: PeerMutationServerError},
	}
	usePeerLifecycle(t, commands)

	outcomes := AllService.PeerService.BatchDeleteDevices([]uint{first.RowId, second.RowId, 9999, first.RowId}, testOperator())
	want := []struct {
		rowId  uint
		result string
	}{
		{first.RowId, PeerDeleteResultDeleted},
		{second.RowId, PeerDeleteResultUnknown},
		{9999, PeerDeleteResultNotFound},
	}
	if len(outcomes) != len(want) {
		t.Fatalf("outcomes = %+v, want %d (duplicates collapse)", outcomes, len(want))
	}
	for i, w := range want {
		if outcomes[i].RowId != w.rowId || outcomes[i].Result != w.result {
			t.Fatalf("outcome %d = %+v, want row %d %q", i, outcomes[i], w.rowId, w.result)
		}
	}
	if saved := loadPeer(t, db, first.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone {
		t.Fatalf("confirmed row = %+v, want registration_gone", saved)
	}
	if saved := loadPeer(t, db, second.RowId); saved.MatchState != model.PeerMatchStateMatched || saved.UserId != 3 {
		t.Fatalf("unconfirmed row changed: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	results := make([]string, len(rows))
	for i, row := range rows {
		results[i] = row.Result
	}
	if len(rows) != 3 || results[0] != model.ServerAuditResultSuccess ||
		results[1] != model.ServerAuditResultUnknown || results[2] != model.ServerAuditResultFailure {
		t.Fatalf("audit results = %v, want success, unknown, failure", results)
	}
}

func TestUpdateAdminKeepsRegistrationIdentity(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x61)
	peer := &model.Peer{
		Id: "123456789", Uuid: projectionBase64Uuid(61),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified, GroupId: 7,
		HbbsStatus: statusPtr(1), HbbsStatusAt: 5,
	}
	mustCreatePeer(t, db, peer)

	hostname, username, alias, note := "new-host", "new-user", "new-alias", "rack 4"
	form := &model.Peer{
		RowId: peer.RowId, Id: "987654321", Uuid: "forged-uuid",
		Cpu: "cpu2", Memory: "mem2", Os: "os2", Version: "v2", GroupId: 3,
	}
	if err := AllService.PeerService.UpdateAdmin(form, &hostname, &username, &alias, &note, testOperator()); err != nil {
		t.Fatalf("update admin: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Id != peer.Id || saved.Uuid != peer.Uuid {
		t.Fatalf("admin update changed the registration identity: %+v", saved)
	}
	if saved.Guid == nil || *saved.Guid != guid ||
		saved.MatchState != model.PeerMatchStateMatched ||
		saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt != 5 {
		t.Fatalf("admin update changed projection fields: %+v", saved)
	}
	if saved.Hostname != hostname || saved.Username != username || saved.Alias != alias ||
		saved.Note != note ||
		saved.Cpu != "cpu2" || saved.Memory != "mem2" || saved.Os != "os2" ||
		saved.Version != "v2" {
		t.Fatalf("admin-editable metadata not saved: %+v", saved)
	}
	if saved.GroupId != peer.GroupId {
		t.Fatalf("admin update changed the device group: %+v", saved)
	}
}

// UpdateAdmin is the only writer of administrator-owned metadata: a note
// pointer sets it, an explicit empty string clears it, and an omitted (nil)
// pointer keeps the stored value.
func TestUpdateAdminNoteSetClearAndOmit(t *testing.T) {
	db := newPeerSessionTestDB(t)
	peer := &model.Peer{
		Id: "200", Uuid: projectionBase64Uuid(62),
		Alias: "office", Note: "initial",
	}
	mustCreatePeer(t, db, peer)

	set := "rack 4, spare PSU"
	if err := AllService.PeerService.UpdateAdmin(&model.Peer{RowId: peer.RowId}, nil, nil, nil, &set, testOperator()); err != nil {
		t.Fatalf("set note: %v", err)
	}
	if saved := loadPeer(t, db, peer.RowId); saved.Note != set || saved.Alias != "office" {
		t.Fatalf("set note = %+v", saved)
	}

	if err := AllService.PeerService.UpdateAdmin(&model.Peer{RowId: peer.RowId}, nil, nil, nil, nil, testOperator()); err != nil {
		t.Fatalf("omit note: %v", err)
	}
	if saved := loadPeer(t, db, peer.RowId); saved.Note != set {
		t.Fatalf("omitted note changed it: %+v", saved)
	}

	clear := ""
	if err := AllService.PeerService.UpdateAdmin(&model.Peer{RowId: peer.RowId}, nil, nil, nil, &clear, testOperator()); err != nil {
		t.Fatalf("clear note: %v", err)
	}
	if saved := loadPeer(t, db, peer.RowId); saved.Note != "" || saved.Alias != "office" {
		t.Fatalf("cleared note = %+v", saved)
	}
}

// UpdateAdmin records one peer_metadata_update entry with the real operator,
// the stored device identity and the changed field names only, never values.
func TestUpdateAdminAuditsChangedFields(t *testing.T) {
	db := newPeerSessionTestDB(t)
	operator := testOperator()
	guid := projectionGuid(0x65)
	peer := &model.Peer{
		Id: "301", Uuid: projectionBase64Uuid(65),
		Guid: &guid, MatchState: model.PeerMatchStateMatched, OrganizationId: 33,
		Hostname: "old-host", Alias: "old-alias", Note: "old-note",
	}
	mustCreatePeer(t, db, peer)

	hostname, alias := "new-host", ""
	// The row id identifies the row; the forged identity in the payload is
	// never part of the entry.
	if err := AllService.PeerService.UpdateAdmin(
		&model.Peer{RowId: peer.RowId, Id: "forged", Uuid: "forged"},
		&hostname, nil, &alias, nil, operator,
	); err != nil {
		t.Fatalf("update admin: %v", err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Action != model.ServerAuditActionPeerMetadataUpdate ||
		row.ObjectId != peer.Id || row.ObjectGuid == nil || *row.ObjectGuid != guid ||
		row.OperatorUserId != operator.Id || row.OperatorName != operator.Username ||
		row.Result != model.ServerAuditResultSuccess || row.OrganizationId != 33 {
		t.Fatalf("metadata audit row = %+v", row)
	}
	if row.Context != "changed=hostname changed=alias" {
		t.Fatalf("metadata audit context = %q, want changed field names only", row.Context)
	}
}

// An unchanged metadata request writes neither the row nor an audit entry.
func TestUpdateAdminNoOpSkipsUpdateAndAudit(t *testing.T) {
	db := newPeerSessionTestDB(t)
	peer := &model.Peer{Id: "310", Uuid: projectionBase64Uuid(66), Hostname: "host", Cpu: "cpu", Username: "user", Alias: "alias", Note: "note"}
	mustCreatePeer(t, db, peer)
	updates := 0
	callbackName := "test:update_admin_no_peer_update"
	if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "peers" {
			updates++
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })
	host, user, alias, note := "host", "user", "alias", "note"
	if err := AllService.PeerService.UpdateAdmin(&model.Peer{RowId: peer.RowId, Cpu: "cpu"}, &host, &user, &alias, &note, testOperator()); err != nil {
		t.Fatalf("no-op update: %v", err)
	}
	if rows := loadServerAuditRows(t, db); updates != 0 || len(rows) != 0 {
		t.Fatalf("no-op wrote updates=%d audits=%d", updates, len(rows))
	}
}

func TestUpdateAdminZeroAffectedDistinguishesMissingAndNoOp(t *testing.T) {
	t.Run("vanished row fails and rolls back", func(t *testing.T) {
		db := newPeerSessionTestDB(t)
		peer := &model.Peer{Id: "311", Uuid: projectionBase64Uuid(67), Hostname: "old"}
		mustCreatePeer(t, db, peer)
		callbackName := "test:update_admin_vanish"
		if err := db.Callback().Update().Before("gorm:update").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table != "peers" {
				return
			}
			if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
				"DELETE FROM peers WHERE row_id = ?", peer.RowId); err != nil {
				_ = tx.AddError(err)
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}
		t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })
		host := "new"
		if err := AllService.PeerService.UpdateAdmin(&model.Peer{RowId: peer.RowId}, &host, nil, nil, nil, testOperator()); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("error = %v, want gorm.ErrRecordNotFound", err)
		}
		if saved := loadPeer(t, db, peer.RowId); saved.Hostname != "old" {
			t.Fatalf("row changed on vanished update: %+v", saved)
		}
		for _, row := range loadServerAuditRows(t, db) {
			if row.Result == model.ServerAuditResultSuccess {
				t.Fatalf("vanished row got a success audit entry: %+v", row)
			}
		}
	})
	t.Run("existing row no-op succeeds", func(t *testing.T) {
		db := newPeerSessionTestDB(t)
		peer := &model.Peer{Id: "312", Uuid: projectionBase64Uuid(68), Hostname: "old"}
		mustCreatePeer(t, db, peer)
		callbackName := "test:update_admin_zero"
		if err := db.Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
			if tx.Statement.Table == "peers" {
				tx.RowsAffected = 0
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}
		t.Cleanup(func() { _ = db.Callback().Update().Remove(callbackName) })
		host := "new"
		if err := AllService.PeerService.UpdateAdmin(&model.Peer{RowId: peer.RowId}, &host, nil, nil, nil, testOperator()); err != nil {
			t.Fatalf("existing-row update: %v", err)
		}
		if saved := loadPeer(t, db, peer.RowId); saved.Hostname != "new" {
			t.Fatalf("hostname = %q, want new", saved.Hostname)
		}
		rows := loadServerAuditRows(t, db)
		if len(rows) != 1 || rows[0].Result != model.ServerAuditResultSuccess || rows[0].Context != "changed=hostname" {
			t.Fatalf("audit rows = %+v, want one success changed=hostname entry", rows)
		}
	})
	t.Run("absent row fails", func(t *testing.T) {
		newPeerSessionTestDB(t)
		host := "new"
		alias := "new"
		if err := AllService.PeerService.UpdateAdmin(&model.Peer{RowId: 9999}, &host, nil, &alias, nil, testOperator()); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("error = %v, want gorm.ErrRecordNotFound", err)
		}
	})
}

// The generic full-row Update never carries administrator-owned metadata, even
// when its caller passes a bound model with alias and note set.
func TestGenericPeerUpdateNeverWritesAdministratorMetadata(t *testing.T) {
	db := newPeerSessionTestDB(t)
	peer := &model.Peer{
		Id: "201", Uuid: projectionBase64Uuid(63),
		Hostname: "old", Alias: "office", Note: "kept",
	}
	mustCreatePeer(t, db, peer)

	if err := AllService.PeerService.Update(&model.Peer{
		RowId: peer.RowId, Hostname: "new", Alias: "forged", Note: "forged",
	}); err != nil {
		t.Fatalf("generic update: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.Hostname != "new" {
		t.Fatalf("generic update did not apply the editable field: %+v", saved)
	}
	if saved.Alias != "office" || saved.Note != "kept" {
		t.Fatalf("generic update wrote administrator metadata: %+v", saved)
	}
}

// injectCommittedClosureError runs the audited closure in a real transaction
// but commits it even when the closure fails, while still reporting the closure
// error as the transaction result. It is the state where a rollback silently
// did not happen: only a post-check of every written column can tell it apart
// from a verified rollback.
func injectCommittedClosureError(t *testing.T) {
	t.Helper()
	previous := serverAuditTransaction
	serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
		var closureErr error
		txErr := DB.Transaction(func(tx *gorm.DB) error {
			closureErr = fn(tx)
			return nil
		})
		if txErr == nil && closureErr != nil {
			txErr = closureErr
		}
		return serverAuditTxResult{closureErr: closureErr, txErr: txErr, closureRan: true}
	}
	t.Cleanup(func() { serverAuditTransaction = previous })
}

func TestSetHbbsStatusAuditFailureRollsBackProjection(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x34)
	peer := &model.Peer{
		Id: "123456789", Uuid: projectionBase64Uuid(34),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &fakePeerLifecycle{
		statusResult: PeerMutationApplied,
		getResults: map[string]*PeerRegistration{
			guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(34), Status: 1},
		},
	})
	failServerAuditSuccessInserts(t, db)

	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err == nil {
		t.Fatal("status change succeeded although its audit entry failed")
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
		t.Fatalf("status projection was not rolled back: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonAuditFailed) {
		t.Fatalf("post-rollback entries = %+v, want one verified audit_failed failure", rows)
	}
}

func TestSetHbbsStatusLostCommitRecordsUnknown(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x35)
	peer := &model.Peer{
		Id: "123456789", Uuid: projectionBase64Uuid(35),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &fakePeerLifecycle{
		statusResult: PeerMutationApplied,
		getResults: map[string]*PeerRegistration{
			guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(35), Status: 1},
		},
	})
	injectLostCommit(t)

	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err == nil {
		t.Fatal("a lost commit acknowledgement was reported as success")
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt == 0 {
		t.Fatalf("projection = %+v; the injected transaction committed the confirmation", saved)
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

// A committed status transition whose audit failed is not a verified failure:
// the after-state differs from the pre-state, so the post-entry is unknown.
func TestSetHbbsStatusCommittedClosureErrorIsNotAVerifiedFailure(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x36)
	peer := &model.Peer{
		Id: "123456789", Uuid: projectionBase64Uuid(36),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &fakePeerLifecycle{
		statusResult: PeerMutationApplied,
		getResults: map[string]*PeerRegistration{
			guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(36), Status: 1},
		},
	})
	failServerAuditSuccessInserts(t, db)
	injectCommittedClosureError(t)

	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err == nil {
		t.Fatal("a failed audit write was reported as success")
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt == 0 {
		t.Fatalf("projection = %+v; the status update committed", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultUnknown ||
		!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonRollbackUnconfirmed) {
		t.Fatalf("entry = %+v, want unknown/%s", rows, ServerAuditReasonRollbackUnconfirmed)
	}
}

func TestDeleteDeviceNotFoundReadBackAbsentReconcilesAsAlreadyAbsent(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x43)
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(43), Guid: &guid,
		MatchState: model.PeerMatchStateMatched,
		UserId:     5, GroupId: 9, AssignmentState: model.PeerAssignmentStateVerified,
		HbbsOnline: true, LastHbbsSeen: 500, HbbsStatus: statusPtr(1), HbbsStatusAt: 400,
	}
	mustCreatePeer(t, db, peer)
	commands := &fakePeerLifecycle{deleteResults: map[string]PeerMutationResult{guid: PeerMutationNotFound}}
	usePeerLifecycle(t, commands)

	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, testOperator())
	if err != nil {
		t.Fatalf("delete device: %v", err)
	}
	if outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyAbsent {
		t.Fatalf("outcome = %+v, want deleted/already_absent", outcome)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != 0 || saved.GroupId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone ||
		saved.MatchState != model.PeerMatchStateRegistrationGone ||
		saved.HbbsOnline || saved.LastHbbsSeen != 0 ||
		saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
		t.Fatalf("NOT_FOUND read-back did not reconcile the row: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete ||
		rows[0].Result != model.ServerAuditResultSuccess ||
		rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != guid ||
		!strings.Contains(rows[0].Context, ServerAuditReasonAlreadyAbsent) {
		t.Fatalf("audit rows = %+v, want one success with already_absent context", rows)
	}

	// The retry is now a no-op success: no command and no second entry.
	deletes := len(commands.deleteCalls)
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, testOperator())
	if err != nil || outcome.Result != PeerDeleteResultDeleted ||
		outcome.Reason != ServerAuditReasonAlreadyGone {
		t.Fatalf("retry = %+v, %v; want already_gone success", outcome, err)
	}
	if len(commands.deleteCalls) != deletes {
		t.Fatalf("retry sent a redundant command: %+v", commands.deleteCalls)
	}
	if rows = loadServerAuditRows(t, db); len(rows) != 1 {
		t.Fatalf("retry duplicated the audit entry: %+v", rows)
	}
}

func TestDeleteDeviceNotFoundReadBackCases(t *testing.T) {
	guid := projectionGuid(0x44)
	tests := []struct {
		name      string
		configure func(*fakePeerLifecycle)
		want      string
		wantErr   bool
	}{
		{
			name: "read-back finds it present",
			configure: func(f *fakePeerLifecycle) {
				f.getResults = map[string]*PeerRegistration{
					guid: {Guid: guid, Id: "device-1", Uuid: projectionHexUuid(44), Status: 0},
				}
			},
			want: ServerAuditReasonReadBackMismatch, wantErr: true,
		},
		{
			name: "read-back fails",
			configure: func(f *fakePeerLifecycle) {
				f.getErrors = map[string]error{guid: errors.New("timeout")}
			},
			want: ServerAuditReasonCommandUnconfirmed, wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newPeerSessionTestDB(t)
			peer := &model.Peer{
				Id: "device-1", Uuid: projectionBase64Uuid(44), Guid: &guid,
				MatchState: model.PeerMatchStateMatched, UserId: 5,
				AssignmentState: model.PeerAssignmentStateVerified,
			}
			mustCreatePeer(t, db, peer)
			commands := &fakePeerLifecycle{deleteResults: map[string]PeerMutationResult{guid: PeerMutationNotFound}}
			tt.configure(commands)
			usePeerLifecycle(t, commands)

			outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, testOperator())
			if tt.wantErr != (err != nil) {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if outcome.Result != PeerDeleteResultUnknown || outcome.Reason != tt.want {
				t.Fatalf("outcome = %+v, want unknown/%s", outcome, tt.want)
			}
			saved := loadPeer(t, db, peer.RowId)
			if saved.MatchState != peer.MatchState || saved.UserId != 5 ||
				saved.AssignmentState != model.PeerAssignmentStateVerified {
				t.Fatalf("row changed on an unconfirmed NOT_FOUND: %+v", saved)
			}
			rows := loadServerAuditRows(t, db)
			if len(rows) != 1 || rows[0].Result != model.ServerAuditResultUnknown {
				t.Fatalf("audit rows = %+v, want one unknown entry", rows)
			}
		})
	}
}

// A registration_gone row that still carries an assignment is not a completed
// delete: it is reconciled (with the already_absent audit context) instead of
// short-circuiting.
func TestDeleteDeviceRegistrationGoneWithAssignmentIsReconciled(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x45)
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(45), Guid: &guid,
		MatchState: model.PeerMatchStateRegistrationGone,
		UserId:     5, GroupId: 9, AssignmentState: model.PeerAssignmentStateVerified,
	}
	mustCreatePeer(t, db, peer)
	commands := &fakePeerLifecycle{deleteResults: map[string]PeerMutationResult{guid: PeerMutationNotFound}}
	usePeerLifecycle(t, commands)

	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, testOperator())
	if err != nil {
		t.Fatalf("delete device: %v", err)
	}
	if outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyAbsent {
		t.Fatalf("outcome = %+v, want deleted/already_absent", outcome)
	}
	if len(commands.deleteCalls) != 1 {
		t.Fatalf("delete calls = %+v, want the leftover assignment reconciled", commands.deleteCalls)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != 0 || saved.GroupId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("assignment not cleared: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultSuccess ||
		!strings.Contains(rows[0].Context, ServerAuditReasonAlreadyAbsent) {
		t.Fatalf("audit rows = %+v, want one success with already_absent context", rows)
	}
}
