package service

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

// newDeviceCliTestDB adds the account/group tables the CLI assignment reads and
// injects the HBBS registration lookup.
func newDeviceCliTestDB(t *testing.T) (*gorm.DB, *fakePeerClaimLookup) {
	t.Helper()
	db := newPeerAdminTestDB(t)
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup
	return db, lookup
}

// seedDeviceCliPeer creates one matched projection row and its HBBS
// registration. The row carries every identity/HBBS/presence column the CLI
// must never write.
func seedDeviceCliPeer(t *testing.T, db *gorm.DB, lookup *fakePeerClaimLookup, seed byte) model.Peer {
	t.Helper()
	guid := projectionGuid(seed)
	peer := &model.Peer{
		Id: fmt.Sprintf("device-%02x", seed), Uuid: projectionBase64Uuid(seed),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
		HbbsOnline: true, LastHbbsSeen: 500, HbbsStatus: statusPtr(1), HbbsStatusAt: 400,
		Hostname: "host", Cpu: "cpu", Memory: "mem", Os: "os", Version: "v",
		LastOnlineTime: 77, LastOnlineIp: "192.0.2.1",
	}
	mustCreatePeer(t, db, peer)
	lookup.registrations[peer.Id] = PeerRegistration{
		Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(seed), Status: 1,
	}
	return *peer
}

func cliString(value string) *string { return &value }

func assertDeviceCliLines(t *testing.T, got DeviceCliResult, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got.Lines, want) {
		t.Fatalf("lines = %v, want %v", got.Lines, want)
	}
}

func deviceCliAuditRows(t *testing.T, db *gorm.DB) []model.ServerAudit {
	t.Helper()
	rows := loadServerAuditRows(t, db)
	for _, row := range rows {
		if row.Action != model.ServerAuditActionDeviceCli {
			t.Fatalf("unexpected audit action %q in %+v", row.Action, row)
		}
	}
	return rows
}

// TestDeviceCliAppliesAndClearsSupportedFields pins every supported field in
// both directions and that identity, UUID, GUID, match state and the HBBS
// projection/presence columns are never written.
func TestDeviceCliAppliesAndClearsSupportedFields(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x21)
	owner := mustCreateUser(t, db, "owner")
	group := mustCreateDeviceGroup(t, db, "office")
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:              peer.Id,
		Uuid:            peer.Uuid,
		UserName:        cliString(owner.Username),
		DeviceGroupName: cliString(group.Name),
		DeviceName:      cliString("front desk"),
		Note:            cliString("needs review"),
		DeviceUsername:  cliString("inventory-user"),
	}, 42)
	assertDeviceCliLines(t, result, []string{
		"user_name: assigned",
		"device_group_name: assigned",
		"device_name: applied",
		"note: applied",
		"device_username: applied",
	})

	saved := loadPeer(t, db, peer.RowId)
	if saved.UserId != owner.Id || saved.GroupId != group.Id ||
		saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.Alias != "front desk" || saved.Note != "needs review" || saved.Username != "inventory-user" {
		t.Fatalf("assignment not saved: %+v", saved)
	}
	if saved.Id != before.Id || saved.Uuid != before.Uuid || saved.Guid == nil ||
		*before.Guid != *saved.Guid || saved.MatchState != before.MatchState ||
		saved.HbbsOnline != before.HbbsOnline || saved.LastHbbsSeen != before.LastHbbsSeen ||
		saved.HbbsStatus == nil || *saved.HbbsStatus != *before.HbbsStatus ||
		saved.HbbsStatusAt != before.HbbsStatusAt || saved.Hostname != before.Hostname ||
		saved.Cpu != before.Cpu || saved.Memory != before.Memory || saved.Os != before.Os ||
		saved.Version != before.Version || saved.LastOnlineTime != before.LastOnlineTime ||
		saved.LastOnlineIp != before.LastOnlineIp {
		t.Fatalf("cli touched identity/projection/presence columns: %+v, before %+v", saved, before)
	}

	rows := deviceCliAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("audit rows = %d, want one", len(rows))
	}
	entry := rows[0]
	if entry.Result != model.ServerAuditResultSuccess || entry.ObjectId != peer.Id ||
		entry.ObjectGuid == nil || *entry.ObjectGuid != *peer.Guid {
		t.Fatalf("audit entry = %+v", entry)
	}
	wantContext := "token_id=42 cli_result=applied applied=user_name applied=device_group_name" +
		" applied=device_name applied=note applied=device_username"
	if entry.Context != wantContext {
		t.Fatalf("audit context = %q, want %q", entry.Context, wantContext)
	}
	for _, value := range []string{
		peer.Uuid, owner.Username, group.Name, "front desk", "needs review", "inventory-user",
	} {
		if strings.Contains(entry.Context, value) {
			t.Fatalf("audit context carries the value %q: %q", value, entry.Context)
		}
	}

	// Explicitly empty values clear every field; the owner is unassigned.
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:              peer.Id,
		Uuid:            peer.Uuid,
		UserName:        cliString(""),
		DeviceGroupName: cliString(""),
		DeviceName:      cliString(""),
		Note:            cliString(""),
		DeviceUsername:  cliString(""),
	}, 42)
	assertDeviceCliLines(t, result, []string{
		"user_name: cleared",
		"device_group_name: cleared",
		"device_name: cleared",
		"note: cleared",
		"device_username: cleared",
	})
	saved = loadPeer(t, db, peer.RowId)
	if saved.UserId != 0 || saved.GroupId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone ||
		saved.Alias != "" || saved.Note != "" || saved.Username != "" {
		t.Fatalf("clear left values: %+v", saved)
	}
	if saved.Guid == nil || *saved.Guid != *before.Guid || saved.MatchState != before.MatchState {
		t.Fatalf("clear touched the registration projection: %+v", saved)
	}
	rows = deviceCliAuditRows(t, db)
	if len(rows) != 2 || !strings.Contains(rows[1].Context, "cli_result=applied") ||
		!strings.Contains(rows[1].Context, "applied=user_name") {
		t.Fatalf("clear audit = %+v", rows)
	}
}

// TestDeviceCliUnsupportedParametersWriteNothing pins that strategy_name and
// every address_book_*/unknown key are reported as not supported, never as
// applied, and change nothing.
func TestDeviceCliUnsupportedParametersWriteNothing(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x22)
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:           peer.Id,
		Uuid:         peer.Uuid,
		StrategyName: cliString("default"),
		Unsupported: []string{
			"address_book_password", "address_book_name", "future_parameter",
		},
	}, 7)
	assertDeviceCliLines(t, result, []string{
		"address_book_name: not supported",
		"address_book_password: not supported",
		"future_parameter: not supported",
		"strategy_name: not supported",
	})
	saved := loadPeer(t, db, peer.RowId)
	if !reflect.DeepEqual(saved, before) {
		t.Fatalf("unsupported parameters changed the peer: %+v, before %+v", saved, before)
	}
	rows := deviceCliAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		rows[0].Context != "token_id=7 cli_result=not_supported"+
			" unsupported=address_book_name unsupported=address_book_password"+
			" unsupported=future_parameter unsupported=strategy_name" {
		t.Fatalf("audit = %+v", rows)
	}
}

// TestDeviceCliUnknownUserAbortsEverything pins the all-or-nothing rule: a
// later valid field is not applied when the owner lookup fails.
func TestDeviceCliUnknownUserAbortsEverything(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x23)
	group := mustCreateDeviceGroup(t, db, "office")
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:              peer.Id,
		Uuid:            peer.Uuid,
		UserName:        cliString("missing-account"),
		DeviceGroupName: cliString(group.Name),
		Note:            cliString("new note"),
	}, 9)
	assertDeviceCliLines(t, result, []string{
		"user_name: user not found",
		"device_group_name: aborted",
		"note: aborted",
	})
	saved := loadPeer(t, db, peer.RowId)
	if !reflect.DeepEqual(saved, before) {
		t.Fatalf("failed assignment changed the peer: %+v, before %+v", saved, before)
	}
	rows := deviceCliAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		rows[0].ObjectId != peer.Id || !strings.Contains(rows[0].Context, "token_id=9") ||
		strings.Contains(rows[0].Context, "new note") {
		t.Fatalf("failure audit = %+v", rows)
	}
}

// TestDeviceCliUnknownGroupAbortsEverything is the same rule for the group.
func TestDeviceCliUnknownGroupAbortsEverything(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x24)
	owner := mustCreateUser(t, db, "owner")
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:              peer.Id,
		Uuid:            peer.Uuid,
		UserName:        cliString(owner.Username),
		DeviceGroupName: cliString("missing-group"),
		DeviceName:      cliString("new alias"),
	}, 10)
	assertDeviceCliLines(t, result, []string{
		"user_name: aborted",
		"device_group_name: device group not found",
		"device_name: aborted",
	})
	if saved := loadPeer(t, db, peer.RowId); !reflect.DeepEqual(saved, before) {
		t.Fatalf("failed assignment changed the peer: %+v, before %+v", saved, before)
	}
}

// TestDeviceCliAmbiguousGroupAborts pins that a duplicate group name is not
// resolved by guessing the first row.
func TestDeviceCliAmbiguousGroupAborts(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x25)
	mustCreateDeviceGroup(t, db, "office")
	mustCreateDeviceGroup(t, db, "office")
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid, DeviceGroupName: cliString("office"),
	}, 11)
	assertDeviceCliLines(t, result, []string{
		"device_group_name: device group name is ambiguous",
	})
	if saved := loadPeer(t, db, peer.RowId); !reflect.DeepEqual(saved, before) {
		t.Fatalf("ambiguous assignment changed the peer: %+v", saved)
	}
}

// TestDeviceCliUuidMismatchWritesNothing pins the claim check: a UUID that HBBS
// did not register for the id is a plain-text error with no field write.
func TestDeviceCliUuidMismatchWritesNothing(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x26)
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:   peer.Id,
		Uuid: projectionBase64Uuid(0x27),
		Note: cliString("must not be written"),
	}, 3)
	assertDeviceCliLines(t, result, []string{
		"uuid: does not match the registration",
		"note: aborted",
	})
	if saved := loadPeer(t, db, peer.RowId); !reflect.DeepEqual(saved, before) {
		t.Fatalf("uuid mismatch changed the peer: %+v", saved)
	}
	rows := deviceCliAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		rows[0].Context != "token_id=3 cli_result=rejected cause=uuid_mismatch" {
		t.Fatalf("audit = %+v", rows)
	}
}

// TestDeviceCliMissingRegistrationWritesNothing pins the other claim failure.
func TestDeviceCliMissingRegistrationWritesNothing(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x28)
	delete(lookup.registrations, peer.Id)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid, UserName: cliString("owner"),
	}, 4)
	assertDeviceCliLines(t, result, []string{
		"id: registration not found",
		"user_name: aborted",
	})
	if rows := deviceCliAuditRows(t, db); len(rows) != 1 ||
		rows[0].Context != "token_id=4 cli_result=rejected cause=registration_not_found" {
		t.Fatalf("audit = %+v", rows)
	}
}

// TestDeviceCliEmptyRequest pins the two empty shapes: an empty body is
// rejected field by field, while id+uuid with no optional field is a no-op.
func TestDeviceCliEmptyRequest(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x29)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{}, 1)
	assertDeviceCliLines(t, result, []string{"id: required", "uuid: required"})

	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid,
	}, 1)
	assertDeviceCliLines(t, result, []string{"result: nothing to do"})

	rows := deviceCliAuditRows(t, db)
	if len(rows) != 2 || rows[0].Context != "token_id=1 cli_result=rejected cause=invalid" ||
		rows[1].Result != model.ServerAuditResultSuccess ||
		rows[1].Context != "token_id=1 cli_result=noop" {
		t.Fatalf("audit = %+v", rows)
	}
}

// TestDeviceCliRejectsInvalidValues pins the byte bounds and the control-byte
// rejection before any HBBS lookup or write.
func TestDeviceCliRejectsInvalidValues(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x2a)
	before := loadPeer(t, db, peer.RowId)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:         peer.Id,
		Uuid:       peer.Uuid,
		Note:       cliString(strings.Repeat("a", DeviceCliNoteMaxBytes+1)),
		DeviceName: cliString("bad\nname"),
	}, 2)
	assertDeviceCliLines(t, result, []string{
		"device_name: contains a control character",
		"note: exceeds 512 bytes",
	})
	if lookup.calls != 0 {
		t.Fatalf("HBBS lookup called %d times for invalid values, want none", lookup.calls)
	}
	if saved := loadPeer(t, db, peer.RowId); !reflect.DeepEqual(saved, before) {
		t.Fatalf("invalid values changed the peer: %+v", saved)
	}
}

// TestDeviceCliEchoesNoUnsafeParameterName pins that an arbitrary JSON key is
// never echoed raw into the plain-text answer: it could inject extra lines.
func TestDeviceCliEchoesNoUnsafeParameterName(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x2c)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:          peer.Id,
		Uuid:        peer.Uuid,
		Unsupported: []string{"bad\nname", "ok_name"},
	}, 6)
	assertDeviceCliLines(t, result, []string{
		"invalid_parameter: not supported",
		"ok_name: not supported",
	})
	if text := result.Text(); strings.Contains(text, "bad") {
		t.Fatalf("answer echoed an unsafe key: %q", text)
	}
}

// TestDeviceCliNeverCreatesProjectionRow pins that the endpoint uses the
// non-creating claim lookup: a field-less request, a request whose group lookup
// would fail and a quarantined-only id must never insert a peer projection row.
func TestDeviceCliNeverCreatesProjectionRow(t *testing.T) {
	t.Run("field-less request", func(t *testing.T) {
		db, lookup := newDeviceCliTestDB(t)
		registration := PeerRegistration{Guid: projectionGuid(0x31), Id: "device-31", Uuid: projectionHexUuid(0x31)}
		lookup.registrations[registration.Id] = registration

		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: registration.Id, Uuid: projectionBase64Uuid(0x31),
		}, 1)
		assertDeviceCliLines(t, result, []string{"device: registration not found"})
		if count := countPeers(t, db); count != 0 {
			t.Fatalf("peer count = %d, want no projection row created", count)
		}
	})

	t.Run("failing group lookup", func(t *testing.T) {
		db, lookup := newDeviceCliTestDB(t)
		registration := PeerRegistration{Guid: projectionGuid(0x32), Id: "device-32", Uuid: projectionHexUuid(0x32)}
		lookup.registrations[registration.Id] = registration

		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: registration.Id, Uuid: projectionBase64Uuid(0x32),
			DeviceGroupName: cliString("missing-group"),
		}, 2)
		assertDeviceCliLines(t, result, []string{
			"device: registration not found",
			"device_group_name: aborted",
		})
		if count := countPeers(t, db); count != 0 {
			t.Fatalf("peer count = %d, want no projection row created", count)
		}
	})

	t.Run("quarantined-only row", func(t *testing.T) {
		db, lookup := newDeviceCliTestDB(t)
		quarantined := model.Peer{
			Id: "device-33", Uuid: projectionBase64Uuid(0x33),
			MatchState:       model.PeerMatchStateQuarantined,
			QuarantineReason: PeerQuarantineReasonDuplicateApiId,
		}
		mustCreatePeer(t, db, &quarantined)
		before := loadPeer(t, db, quarantined.RowId)
		lookup.registrations[quarantined.Id] = PeerRegistration{
			Guid: projectionGuid(0x33), Id: quarantined.Id, Uuid: projectionHexUuid(0x33),
		}

		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: quarantined.Id, Uuid: quarantined.Uuid, Note: cliString("must not be written"),
		}, 3)
		assertDeviceCliLines(t, result, []string{
			"device: registration not found",
			"note: aborted",
		})
		if count := countPeers(t, db); count != 1 {
			t.Fatalf("peer count = %d, want only the quarantined row", count)
		}
		if saved := loadPeer(t, db, quarantined.RowId); !reflect.DeepEqual(saved, before) {
			t.Fatalf("quarantined row changed: %+v, before %+v", saved, before)
		}
	})
}

// TestDeviceCliValidationAbortsOtherRequestedFields pins that a value
// validation failure still renders one line per requested field: the invalid
// field carries its rule, every other supported field is aborted and
// unsupported parameters stay not supported.
func TestDeviceCliValidationAbortsOtherRequestedFields(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x2d)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid,
		Note:         cliString(strings.Repeat("a", DeviceCliNoteMaxBytes+1)),
		DeviceName:   cliString("valid alias"),
		StrategyName: cliString("default"),
	}, 12)
	assertDeviceCliLines(t, result, []string{
		"device_name: aborted",
		"note: exceeds 512 bytes",
		"strategy_name: not supported",
	})
	if lookup.calls != 0 {
		t.Fatalf("HBBS lookup called %d times for invalid values, want none", lookup.calls)
	}
	rows := deviceCliAuditRows(t, db)
	want := "token_id=12 cli_result=rejected cause=invalid unsupported=strategy_name"
	if len(rows) != 1 || rows[0].Context != want {
		t.Fatalf("audit = %+v, want context %q", rows, want)
	}
}

// TestDeviceCliAuditCarriesUnsupportedNames pins that an applied request that
// also carried unimplemented parameters is reconstructible from its audit
// context without storing any value.
func TestDeviceCliAuditCarriesUnsupportedNames(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x2e)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peer.Id, Uuid: peer.Uuid, DeviceName: cliString("office"),
		StrategyName: cliString("default"),
		Unsupported:  []string{"future_parameter", "address_book_name"},
	}, 13)
	assertDeviceCliLines(t, result, []string{
		"device_name: applied",
		"address_book_name: not supported",
		"future_parameter: not supported",
		"strategy_name: not supported",
	})
	rows := deviceCliAuditRows(t, db)
	want := "token_id=13 cli_result=applied applied=device_name" +
		" unsupported=address_book_name unsupported=future_parameter unsupported=strategy_name"
	if len(rows) != 1 || rows[0].Context != want {
		t.Fatalf("audit = %+v, want context %q", rows, want)
	}
	for _, value := range []string{"office", "default"} {
		if strings.Contains(rows[0].Context, value) {
			t.Fatalf("audit context carries the value %q: %q", value, rows[0].Context)
		}
	}
}

// TestDeviceCliAuditFailureRollsBackAssignment pins that the audit entry shares
// the assignment transaction: when the success entry cannot be written, no
// field is applied and only the post-rollback failure entry exists.
func TestDeviceCliAuditFailureRollsBackAssignment(t *testing.T) {
	db, lookup := newDeviceCliTestDB(t)
	peer := seedDeviceCliPeer(t, db, lookup, 0x2b)
	owner := mustCreateUser(t, db, "owner")
	before := loadPeer(t, db, peer.RowId)
	failServerAuditSuccessInserts(t, db)

	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id:         peer.Id,
		Uuid:       peer.Uuid,
		UserName:   cliString(owner.Username),
		DeviceName: cliString("new alias"),
	}, 5)
	joined := strings.Join(result.Lines, "\n")
	for _, claim := range []string{"assigned", "applied"} {
		if strings.Contains(joined, claim) {
			t.Fatalf("failed request claimed %q: %q", claim, joined)
		}
	}
	if saved := loadPeer(t, db, peer.RowId); !reflect.DeepEqual(saved, before) {
		t.Fatalf("failed audit did not roll the assignment back: %+v", saved)
	}
	rows := deviceCliAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "reason=audit_failed") ||
		!strings.Contains(rows[0].Context, "token_id=5") {
		t.Fatalf("audit = %+v", rows)
	}
}
