package service

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"rustdesk-server/api/model"
)

func TestDeployExistingRegistrationOrgReceiptProof(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Receipt Deploy A", 0)
	orgB := env.createOrg("Receipt Deploy B", 0)
	userA := deviceOrgMemberUser(env, "receipt-deploy-user-a", orgA.Id)
	userB := deviceOrgMemberUser(env, "receipt-deploy-user-b", orgB.Id)
	tokenA, _ := orgAccessToken(t, env, orgA.Id, "receipt-deploy-a")
	tokenB, _ := orgAccessToken(t, env, orgB.Id, "receipt-deploy-b")
	seedDeployPolicy(t, env.db, true)
	baseRegs := map[string]PeerRegistration{}

	addReg := func(id string, seed byte, regGuid string) string {
		if regGuid == "" {
			regGuid = projectionGuid(seed)
		}
		baseRegs[id] = PeerRegistration{
			Guid: regGuid, Id: id, Uuid: deployUuidHex(seed), Pk: deployPkHex(0x21),
		}
		return regGuid
	}
	addPeer := func(id string, seed byte, guid string, matchState int, owner *model.User) {
		var guidPtr *string
		if guid != "" {
			guidCopy := guid
			guidPtr = &guidCopy
		}
		peer := &model.Peer{Id: id, Uuid: projectionBase64Uuid(seed), Guid: guidPtr, MatchState: matchState}
		if owner != nil {
			peer.UserId = owner.Id
			peer.AssignmentState = model.PeerAssignmentStateVerified
		}
		mustCreatePeer(t, env.db, peer)
	}
	deploy := func(id string, seed byte, token *model.DeviceApiToken, lookup PeerClaimLookup) DeviceDeployResult {
		t.Helper()
		return AllService.DeviceDeploymentService.Deploy(
			id, deployUuidBase64(seed), deployPkBase64(0x21), token, lookup,
		)
	}
	lookupFor := func(receipts map[string]string, receiptErr error) *fakeDeployLookup {
		return &fakeDeployLookup{registrations: baseRegs, receipts: receipts, receiptErr: receiptErr}
	}

	const positiveID = "reg-positive"
	positiveGuid := addReg(positiveID, 0x61, "")
	addPeer(positiveID, 0x61, positiveGuid, model.PeerMatchStateMatched, nil)
	positiveLookup := lookupFor(map[string]string{
		positiveGuid: testDeployReceipt(t, positiveGuid, orgA.Id),
	}, nil)
	if got := deploy(positiveID, 0x61, tokenA, positiveLookup); got != DeviceDeployResultOK {
		t.Fatalf("positive unowned registration = %q, want OK", got)
	}
	var deployments int64
	if err := env.db.Model(&model.DeviceDeployment{}).Where("id = ?", positiveID).
		Count(&deployments).Error; err != nil || deployments != 0 {
		t.Fatalf("existing registration deploy wrote %d deployments err=%v", deployments, err)
	}

	const ownedID = "reg-owned-same"
	ownedGuid := addReg(ownedID, 0x62, "")
	addPeer(ownedID, 0x62, ownedGuid, model.PeerMatchStateMatched, userA)
	ownedLookup := lookupFor(nil, nil)
	if got := deploy(ownedID, 0x62, tokenA, ownedLookup); got != DeviceDeployResultOK {
		t.Fatalf("owned same-org registration = %q, want OK", got)
	}
	if ownedLookup.receiptCalls != 0 {
		t.Fatalf("owned registration looked up receipts %d times, want 0", ownedLookup.receiptCalls)
	}

	const foreignID = "reg-owned-foreign"
	foreignGuid := addReg(foreignID, 0x63, "")
	addPeer(foreignID, 0x63, foreignGuid, model.PeerMatchStateMatched, userB)
	if got := deploy(foreignID, 0x63, tokenA, lookupFor(nil, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("foreign-org owned registration = %q, want ID_TAKEN", got)
	}
	foreignLookup := lookupFor(nil, nil)
	if got := deploy(foreignID, 0x63, tokenB, foreignLookup); got != DeviceDeployResultOK || foreignLookup.receiptCalls != 0 {
		t.Fatalf("own-org owned registration = %q calls=%d, want OK without receipt", got, foreignLookup.receiptCalls)
	}

	const missingID = "reg-missing-projection"
	missingGuid := addReg(missingID, 0x64, "")
	if got := deploy(missingID, 0x64, tokenA, lookupFor(map[string]string{
		missingGuid: testDeployReceipt(t, missingGuid, orgA.Id),
	}, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("missing projection with receipt = %q, want ID_TAKEN", got)
	}

	const wrongGuidID = "reg-wrong-projection-guid"
	wrongGuid := addReg(wrongGuidID, 0x65, "")
	addPeer(wrongGuidID, 0x65, projectionGuid(0x66), model.PeerMatchStateMatched, nil)
	if got := deploy(wrongGuidID, 0x65, tokenA, lookupFor(map[string]string{
		wrongGuid: testDeployReceipt(t, wrongGuid, orgA.Id),
	}, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("mismatched projection guid = %q, want ID_TAKEN", got)
	}

	const unmatchedID = "reg-not-matched"
	unmatchedGuid := addReg(unmatchedID, 0x67, "")
	addPeer(unmatchedID, 0x67, "", model.PeerMatchStateQuarantined, nil)
	if got := deploy(unmatchedID, 0x67, tokenA, lookupFor(map[string]string{
		unmatchedGuid: testDeployReceipt(t, unmatchedGuid, orgA.Id),
	}, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("quarantined projection with receipt = %q, want ID_TAKEN", got)
	}

	const oldConsumedID = "reg-old-consumed"
	oldConsumedGuid := addReg(oldConsumedID, 0x68, "")
	addPeer(oldConsumedID, 0x68, oldConsumedGuid, model.PeerMatchStateMatched, nil)
	if err := env.db.Create(&model.DeviceDeployment{
		Id: oldConsumedID, OrganizationId: orgA.Id, TokenId: tokenA.Id,
		ConsumedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if got := deploy(oldConsumedID, 0x68, tokenA, lookupFor(nil, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("old consumed row without receipt = %q, want ID_TAKEN", got)
	}
	if got := deploy(oldConsumedID, 0x68, tokenA, lookupFor(map[string]string{
		oldConsumedGuid: testDeployReceipt(t, oldConsumedGuid, orgA.Id),
	}, nil)); got != DeviceDeployResultOK {
		t.Fatalf("old consumed row with receipt = %q, want OK", got)
	}

	const wrongReceiptGuidID = "reg-wrong-receipt-guid"
	wrongReceiptGuid := addReg(wrongReceiptGuidID, 0x69, "")
	addPeer(wrongReceiptGuidID, 0x69, wrongReceiptGuid, model.PeerMatchStateMatched, nil)
	if got := deploy(wrongReceiptGuidID, 0x69, tokenA, lookupFor(map[string]string{
		wrongReceiptGuid: testDeployReceipt(t, projectionGuid(0x6a), orgA.Id),
	}, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("receipt with wrong guid = %q, want ID_TAKEN", got)
	}

	const wrongReceiptOrgID = "reg-wrong-receipt-org"
	wrongReceiptOrgGuid := addReg(wrongReceiptOrgID, 0x6b, "")
	addPeer(wrongReceiptOrgID, 0x6b, wrongReceiptOrgGuid, model.PeerMatchStateMatched, nil)
	if got := deploy(wrongReceiptOrgID, 0x6b, tokenA, lookupFor(map[string]string{
		wrongReceiptOrgGuid: testDeployReceipt(t, wrongReceiptOrgGuid, orgB.Id),
	}, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("receipt with wrong org = %q, want ID_TAKEN", got)
	}

	const malformedID = "reg-malformed-receipt"
	malformedGuid := addReg(malformedID, 0x6c, "")
	addPeer(malformedID, 0x6c, malformedGuid, model.PeerMatchStateMatched, nil)
	if got := deploy(malformedID, 0x6c, tokenA, lookupFor(map[string]string{
		malformedGuid: "not-a-receipt",
	}, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("malformed receipt = %q, want ID_TAKEN", got)
	}

	const emptyID = "reg-empty-receipt"
	emptyGuid := addReg(emptyID, 0x6d, "")
	addPeer(emptyID, 0x6d, emptyGuid, model.PeerMatchStateMatched, nil)
	if got := deploy(emptyID, 0x6d, tokenA, lookupFor(map[string]string{
		emptyGuid: "",
	}, nil)); got != DeviceDeployResultIDTaken {
		t.Fatalf("empty receipt = %q, want ID_TAKEN", got)
	}

	const readErrorID = "reg-read-error"
	readErrorGuid := addReg(readErrorID, 0x6e, "")
	addPeer(readErrorID, 0x6e, readErrorGuid, model.PeerMatchStateMatched, nil)
	if got := deploy(readErrorID, 0x6e, tokenA, lookupFor(nil,
		fmt.Errorf("%w: empty response", ErrPeerResponseMalformed))); got != DeviceDeployResultIDTaken {
		t.Fatalf("receipt read error = %q, want ID_TAKEN", got)
	}

	const unavailableID = "reg-lookup-unavailable"
	unavailableGuid := addReg(unavailableID, 0x6f, "")
	addPeer(unavailableID, 0x6f, unavailableGuid, model.PeerMatchStateMatched, nil)
	unavailableLookup := peerClaimOnlyLookup{lookup: lookupFor(map[string]string{
		unavailableGuid: testDeployReceipt(t, unavailableGuid, orgA.Id),
	}, nil)}
	if got := deploy(unavailableID, 0x6f, tokenA, unavailableLookup); got != DeviceDeployResultIDTaken {
		t.Fatalf("receipt lookup unavailable = %q, want ID_TAKEN", got)
	}

	const flagOffID = "reg-flag-off"
	addReg(flagOffID, 0x70, "")
	env.cfg.App.OrganizationsEnabled = false
	flagOffLookup := lookupFor(nil, nil)
	if got := deploy(flagOffID, 0x70, tokenA, flagOffLookup); got != DeviceDeployResultOK || flagOffLookup.receiptCalls != 0 {
		t.Fatalf("flag-off unowned registration = %q calls=%d, want OK without receipt", got, flagOffLookup.receiptCalls)
	}
	env.cfg.App.OrganizationsEnabled = true
}

func TestDeviceCliOrgZeroAttributionAccess(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Zero Access Cli A", 0)
	orgB := env.createOrg("Zero Access Cli B", 0)
	userA := deviceOrgMemberUser(env, "zero-access-user-a", orgA.Id)
	zeroOwner := env.createUser("zero-access-owner", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	staffOwner := env.createUser("zero-access-staff", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	groupZero := mustCreateDeviceGroupInOrg(t, env.db, "zero-access-group-zero", 0)
	groupA := mustCreateDeviceGroupInOrg(t, env.db, "zero-access-group-a", orgA.Id)
	tokenZero, _ := orgAccessToken(t, env, 0, "zero-access-token-zero")
	tokenA, _ := orgAccessToken(t, env, orgA.Id, "zero-access-token-a")
	tokenB, _ := orgAccessToken(t, env, orgB.Id, "zero-access-token-b")
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup

	assertDenied := func(t *testing.T, peer model.Peer, tokenID, wantOrgID uint) {
		t.Helper()
		before := loadPeer(t, env.db, peer.RowId)
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, Note: cliString("denied"),
		}, tokenID)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "note: aborted"})
		if after := loadPeer(t, env.db, peer.RowId); !reflect.DeepEqual(after, before) {
			t.Fatalf("denied CLI changed peer: %+v, before %+v", after, before)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		wantContext := fmt.Sprintf("token_id=%d cli_result=rejected cause=registration_not_found", tokenID)
		if audit.OrganizationId != wantOrgID || audit.Result != model.ServerAuditResultFailure ||
			audit.ObjectGuid != nil || audit.ObjectId != peer.Id || audit.Context != wantContext {
			t.Fatalf("denied CLI audit = %+v, want org %d context %q", audit, wantOrgID, wantContext)
		}
	}
	assertZeroNoteApplied := func(t *testing.T, peer model.Peer, note string) {
		t.Helper()
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, Note: cliString(note),
		}, tokenZero.Id)
		assertDeviceCliLines(t, result, []string{"note: applied"})
		if saved := loadPeer(t, env.db, peer.RowId); saved.Note != note {
			t.Fatalf("org-zero CLI note = %+v, want %q", saved, note)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		wantContext := fmt.Sprintf("token_id=%d cli_result=applied applied=note", tokenZero.Id)
		if audit.OrganizationId != 0 || audit.Result != model.ServerAuditResultSuccess ||
			audit.ObjectGuid == nil || *audit.ObjectGuid != *peer.Guid ||
			audit.ObjectId != peer.Id || audit.Context != wantContext {
			t.Fatalf("org-zero CLI audit = %+v, want org 0 context %q", audit, wantContext)
		}
	}
	assertNoReceiptLookup := func(t *testing.T, label string) {
		t.Helper()
		if lookup.receiptCalls != 0 {
			t.Fatalf("%s looked up receipts %d times, want 0", label, lookup.receiptCalls)
		}
	}

	zeroOwned := createCliOrgPeer(t, env, lookup, 0x81, func(p *model.Peer) {
		p.UserId = zeroOwner.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	lookup.receiptCalls = 0
	assertZeroNoteApplied(t, zeroOwned, "zero-owner-note")
	assertNoReceiptLookup(t, "org-zero owner CLI")
	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: zeroOwned.Id, Uuid: zeroOwned.Uuid, Note: cliString("zero-owner-note"),
	}, tokenZero.Id)
	assertDeviceCliLines(t, result, []string{"note: unchanged"})
	audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
	wantNoop := fmt.Sprintf("token_id=%d cli_result=noop", tokenZero.Id)
	if audit.OrganizationId != 0 || audit.Result != model.ServerAuditResultSuccess ||
		audit.ObjectGuid == nil || *audit.ObjectGuid != *zeroOwned.Guid ||
		audit.ObjectId != zeroOwned.Id || audit.Context != wantNoop {
		t.Fatalf("org-zero no-op audit = %+v, want org 0 context %q", audit, wantNoop)
	}
	if saved := loadPeer(t, env.db, zeroOwned.RowId); saved.Note != "zero-owner-note" ||
		saved.UserId != zeroOwner.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("org-zero no-op peer = %+v", saved)
	}

	staffOwned := createCliOrgPeer(t, env, lookup, 0x82, func(p *model.Peer) {
		p.UserId = staffOwner.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	lookup.receiptCalls = 0
	assertZeroNoteApplied(t, staffOwned, "staff-owner-note")
	assertNoReceiptLookup(t, "global-staff owner CLI")
	if saved := loadPeer(t, env.db, staffOwned.RowId); saved.Note != "staff-owner-note" ||
		saved.UserId != staffOwner.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("global-staff owner peer = %+v", saved)
	}

	zeroGroupPeer := createCliOrgPeer(t, env, lookup, 0x83, func(p *model.Peer) {
		p.GroupId = groupZero.Id
	})
	lookup.receiptCalls = 0
	assertZeroNoteApplied(t, zeroGroupPeer, "zero-group-note")
	assertNoReceiptLookup(t, "org-zero group CLI")
	if saved := loadPeer(t, env.db, zeroGroupPeer.RowId); saved.Note != "zero-group-note" ||
		saved.UserId != 0 || saved.GroupId != groupZero.Id {
		t.Fatalf("org-zero group peer = %+v", saved)
	}

	unowned := createCliOrgPeer(t, env, lookup, 0x84, nil)
	assertDenied(t, unowned, tokenZero.Id, 0)
	if err := env.db.Create(&model.DeviceDeployment{
		Id: unowned.Id, OrganizationId: 0, TokenId: tokenZero.Id,
		ConsumedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	assertDenied(t, unowned, tokenZero.Id, 0)
	assertNoReceiptLookup(t, "org-zero unowned CLI")

	missingOwner := createCliOrgPeer(t, env, lookup, 0x85, func(p *model.Peer) {
		p.UserId = 999999
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	assertDenied(t, missingOwner, tokenZero.Id, 0)
	missingGroup := createCliOrgPeer(t, env, lookup, 0x86, func(p *model.Peer) {
		p.GroupId = 999999
	})
	assertDenied(t, missingGroup, tokenZero.Id, 0)

	orgOwned := createCliOrgPeer(t, env, lookup, 0x87, func(p *model.Peer) {
		p.UserId = userA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	assertDenied(t, orgOwned, tokenZero.Id, 0)
	assertDenied(t, orgOwned, tokenB.Id, orgB.Id)
	mixed := createCliOrgPeer(t, env, lookup, 0x88, func(p *model.Peer) {
		p.UserId = zeroOwner.Id
		p.GroupId = groupA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	assertDenied(t, mixed, tokenZero.Id, 0)
	lookup.receiptCalls = 0
	assertDenied(t, zeroOwned, tokenA.Id, orgA.Id)
	if lookup.receiptCalls == 0 {
		t.Fatal("org token on org-zero peer did not require receipt proof")
	}
}

func TestDeviceCliOrgUnownedReceiptProof(t *testing.T) {
	env := newDeviceOrgTestEnv(t)
	orgA := env.createOrg("Receipt Cli A", 0)
	orgB := env.createOrg("Receipt Cli B", 0)
	userA := deviceOrgMemberUser(env, "receipt-cli-user-a", orgA.Id)
	tokenA, _ := orgAccessToken(t, env, orgA.Id, "receipt-cli-a")
	token0, _ := orgAccessToken(t, env, 0, "receipt-cli-zero")
	lookup := &fakePeerClaimLookup{registrations: map[string]PeerRegistration{}}
	AllService.PeerService.ClaimLookup = lookup

	peerPositive := createCliOrgPeer(t, env, lookup, 0x71, nil)
	lookup.grantDeployReceipt(t, *peerPositive.Guid, orgA.Id)
	result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerPositive.Id, Uuid: peerPositive.Uuid, Note: cliString("receipt-ok"),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"note: applied"})
	if saved := loadPeer(t, env.db, peerPositive.RowId); saved.Note != "receipt-ok" || lookup.receiptCalls == 0 {
		t.Fatalf("positive receipt assignment = %+v calls=%d", saved, lookup.receiptCalls)
	}

	assertDenied := func(t *testing.T, peer model.Peer, tokenID, wantOrgID uint) {
		t.Helper()
		before := loadPeer(t, env.db, peer.RowId)
		result := AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
			Id: peer.Id, Uuid: peer.Uuid, Note: cliString("denied"),
		}, tokenID)
		assertDeviceCliLines(t, result, []string{"device: registration not found", "note: aborted"})
		if after := loadPeer(t, env.db, peer.RowId); !reflect.DeepEqual(after, before) {
			t.Fatalf("denied CLI changed peer: %+v, before %+v", after, before)
		}
		audit := latestAudit(t, env.db, model.ServerAuditActionDeviceCli)
		wantContext := fmt.Sprintf("token_id=%d cli_result=rejected cause=registration_not_found", tokenID)
		if audit.OrganizationId != wantOrgID || audit.Result != model.ServerAuditResultFailure ||
			audit.ObjectGuid != nil || audit.ObjectId != peer.Id || audit.Context != wantContext {
			t.Fatalf("denied CLI audit = %+v, want org %d context %q", audit, wantOrgID, wantContext)
		}
	}

	peerOld := createCliOrgPeer(t, env, lookup, 0x72, nil)
	if err := env.db.Create(&model.DeviceDeployment{
		Id: peerOld.Id, OrganizationId: orgA.Id, TokenId: tokenA.Id,
		ConsumedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	assertDenied(t, peerOld, tokenA.Id, orgA.Id)

	peerWrongOrg := createCliOrgPeer(t, env, lookup, 0x73, nil)
	lookup.grantDeployReceipt(t, *peerWrongOrg.Guid, orgB.Id)
	assertDenied(t, peerWrongOrg, tokenA.Id, orgA.Id)

	peerWrongGuid := createCliOrgPeer(t, env, lookup, 0x74, nil)
	if lookup.receipts == nil {
		lookup.receipts = map[string]string{}
	}
	lookup.receipts[*peerWrongGuid.Guid] = testDeployReceipt(t, projectionGuid(0x7f), orgA.Id)
	assertDenied(t, peerWrongGuid, tokenA.Id, orgA.Id)

	peerMalformed := createCliOrgPeer(t, env, lookup, 0x75, nil)
	lookup.receipts[*peerMalformed.Guid] = "not-a-receipt"
	assertDenied(t, peerMalformed, tokenA.Id, orgA.Id)

	peerReadError := createCliOrgPeer(t, env, lookup, 0x76, nil)
	lookup.receiptErr = fmt.Errorf("%w: empty response", ErrPeerResponseMalformed)
	assertDenied(t, peerReadError, tokenA.Id, orgA.Id)
	lookup.receiptErr = nil

	peerUnavailable := createCliOrgPeer(t, env, lookup, 0x77, nil)
	lookup.grantDeployReceipt(t, *peerUnavailable.Guid, orgA.Id)
	AllService.PeerService.ClaimLookup = peerClaimOnlyLookup{lookup: lookup}
	assertDenied(t, peerUnavailable, tokenA.Id, orgA.Id)
	AllService.PeerService.ClaimLookup = lookup

	peerZero := createCliOrgPeer(t, env, lookup, 0x78, nil)
	lookup.grantDeployReceipt(t, *peerZero.Guid, orgA.Id)
	assertDenied(t, peerZero, token0.Id, 0)

	peerOwned := createCliOrgPeer(t, env, lookup, 0x79, func(p *model.Peer) {
		p.UserId = userA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	lookup.receiptCalls = 0
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerOwned.Id, Uuid: peerOwned.Uuid, Note: cliString("owned-ok"),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"note: applied"})
	if saved := loadPeer(t, env.db, peerOwned.RowId); saved.Note != "owned-ok" || lookup.receiptCalls != 0 {
		t.Fatalf("owned peer assignment = %+v calls=%d, want no receipt lookup", saved, lookup.receiptCalls)
	}

	env.cfg.App.OrganizationsEnabled = false
	peerFlagOff := createCliOrgPeer(t, env, lookup, 0x7a, nil)
	lookup.receiptCalls = 0
	result = AllService.PeerService.AssignDeviceCli(DeviceCliAssignment{
		Id: peerFlagOff.Id, Uuid: peerFlagOff.Uuid, Note: cliString("flag-off-ok"),
	}, tokenA.Id)
	assertDeviceCliLines(t, result, []string{"note: applied"})
	if saved := loadPeer(t, env.db, peerFlagOff.RowId); saved.Note != "flag-off-ok" || lookup.receiptCalls != 0 {
		t.Fatalf("flag-off peer assignment = %+v calls=%d, want legacy allow", saved, lookup.receiptCalls)
	}
	env.cfg.App.OrganizationsEnabled = true
}
