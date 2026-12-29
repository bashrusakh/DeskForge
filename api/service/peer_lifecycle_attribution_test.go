package service

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
)

func armPeerAttributionFailure(t *testing.T, db *gorm.DB, armed *bool) {
	t.Helper()
	const callbackName = "test:peer_lifecycle_attribution_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if !*armed {
			return
		}
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "users" || table == "device_groups" {
			_ = tx.AddError(errors.New("injected peer organization attribution failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
}

func TestPeerLifecyclePreflightAttributionFailurePreventsCommands(t *testing.T) {
	t.Run("flag_on", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		owner := f.createUser("preflight-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		peer := orgScopePeer(f, "preflight-device", 0x91, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		commands := &fakePeerLifecycle{statusResult: PeerMutationApplied}
		usePeerLifecycle(t, commands)
		armed := true
		armPeerAttributionFailure(t, f.db, &armed)

		if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, f.admin); err == nil {
			t.Fatal("SetHbbsStatus succeeded although preflight attribution failed")
		}
		if len(commands.statusCalls) != 0 || len(commands.getCalls) != 0 {
			t.Fatalf("preflight attribution failure still sent commands: status=%+v get=%v",
				commands.statusCalls, commands.getCalls)
		}
		saved := loadPeer(t, f.db, peer.RowId)
		if saved.HbbsStatus == nil || *saved.HbbsStatus != 0 || saved.HbbsStatusAt != 100 ||
			saved.MatchState != model.PeerMatchStateMatched || saved.UserId != owner.Id {
			t.Fatalf("preflight failure changed projection: %+v", saved)
		}

		outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err == nil || outcome.Result != PeerDeleteResultUnknown || outcome.Reason != ServerAuditReasonMutationFailed {
			t.Fatalf("DeleteDevice preflight failure = %+v, %v; want unknown/mutation_failed error", outcome, err)
		}
		if len(commands.deleteCalls) != 0 || len(commands.getCalls) != 0 {
			t.Fatalf("preflight attribution failure still sent delete commands: %+v", commands.deleteCalls)
		}
		saved = loadPeer(t, f.db, peer.RowId)
		if saved.MatchState != model.PeerMatchStateMatched || saved.UserId != owner.Id {
			t.Fatalf("delete preflight failure changed projection: %+v", saved)
		}
		if rows := loadServerAuditRows(t, f.db); len(rows) != 0 {
			t.Fatalf("preflight attribution failure wrote audit rows: %+v", rows)
		}
	})

	t.Run("flag_off", func(t *testing.T) {
		f := newOrgScopeFixture(t, false)
		owner := f.createUser("preflight-owner-off", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		statusGuid := projectionGuid(0x92)
		statusPeer := orgScopePeer(f, "preflight-status-off", 0x92, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		deletePeer := orgScopePeer(f, "preflight-delete-off", 0x93, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		commands := &fakePeerLifecycle{
			statusResult: PeerMutationApplied,
			getResults: map[string]*PeerRegistration{
				statusGuid: {Guid: statusGuid, Id: statusPeer.Id, Uuid: projectionHexUuid(0x92), Status: 1},
			},
		}
		usePeerLifecycle(t, commands)
		armed := true
		armPeerAttributionFailure(t, f.db, &armed)

		if err := AllService.PeerService.SetHbbsStatus(statusPeer.RowId, 1, f.admin); err != nil {
			t.Fatalf("flag-off SetHbbsStatus with failing attribution query: %v", err)
		}
		if saved := loadPeer(t, f.db, statusPeer.RowId); saved.HbbsStatus == nil || *saved.HbbsStatus != 1 {
			t.Fatalf("flag-off status projection = %+v", saved)
		}
		outcome, err := AllService.PeerService.DeleteDevice(deletePeer.RowId, f.admin)
		if err != nil || outcome.Result != PeerDeleteResultDeleted {
			t.Fatalf("flag-off DeleteDevice with failing attribution query = %+v, %v", outcome, err)
		}
		if saved := loadPeer(t, f.db, deletePeer.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone {
			t.Fatalf("flag-off delete projection = %+v", saved)
		}
		if len(commands.statusCalls) != 1 || len(commands.deleteCalls) != 1 {
			t.Fatalf("flag-off commands status=%d delete=%d, want one each", len(commands.statusCalls), len(commands.deleteCalls))
		}
	})
}

func TestPeerLifecyclePostCommandAttributionFailureUsesPreflight(t *testing.T) {
	t.Run("set status", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		owner := f.createUser("fallback-status-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		guid := projectionGuid(0x94)
		peer := orgScopePeer(f, "fallback-status-device", 0x94, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		failing := false
		armPeerAttributionFailure(t, f.db, &failing)
		commands := &hookPeerLifecycle{
			fakePeerLifecycle: &fakePeerLifecycle{
				statusResult: PeerMutationApplied,
				getResults: map[string]*PeerRegistration{
					guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0x94), Status: 1},
				},
			},
			onStatus: func() { failing = true },
		}
		usePeerLifecycle(t, commands)

		if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, f.admin); err != nil {
			t.Fatalf("SetHbbsStatus with post-command attribution failure: %v", err)
		}
		saved := loadPeer(t, f.db, peer.RowId)
		if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt == 0 {
			t.Fatalf("status projection = %+v", saved)
		}
		rows := loadServerAuditRows(t, f.db)
		if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus ||
			rows[0].Result != model.ServerAuditResultSuccess || rows[0].OrganizationId != f.orgA.Id ||
			rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != guid {
			t.Fatalf("status audit rows = %+v, want one org A success entry", rows)
		}
	})

	t.Run("delete device", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		owner := f.createUser("fallback-delete-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		peer := orgScopePeer(f, "fallback-delete-device", 0x95, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		failing := false
		armPeerAttributionFailure(t, f.db, &failing)
		commands := &hookPeerLifecycle{
			fakePeerLifecycle: &fakePeerLifecycle{},
			onGet:             func() { failing = true },
		}
		usePeerLifecycle(t, commands)

		outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err != nil || outcome.Result != PeerDeleteResultDeleted {
			t.Fatalf("DeleteDevice with post-command attribution failure = %+v, %v", outcome, err)
		}
		saved := loadPeer(t, f.db, peer.RowId)
		if saved.MatchState != model.PeerMatchStateRegistrationGone ||
			saved.UserId != owner.Id || saved.GroupId != f.dgA.Id ||
			saved.AssignmentState != model.PeerAssignmentStateVerified {
			t.Fatalf("delete projection = %+v, want org A tombstone", saved)
		}
		rows := loadServerAuditRows(t, f.db)
		if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete ||
			rows[0].Result != model.ServerAuditResultSuccess || rows[0].OrganizationId != f.orgA.Id ||
			rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != *peer.Guid {
			t.Fatalf("delete audit rows = %+v, want one org A success entry", rows)
		}
	})
}

func TestDeleteDeviceFlagOnAuditFailureReconcilesTombstoneProjection(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("audit-fail-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	peer := orgScopePeer(f, "audit-fail-device", 0x96, func(p *model.Peer) {
		p.UserId = owner.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
		p.HbbsOnline = true
		p.LastHbbsSeen = 500
		p.HbbsStatus = statusPtr(1)
		p.HbbsStatusAt = 400
	})
	usePeerLifecycle(t, &fakePeerLifecycle{})
	failServerAuditSuccessInserts(t, f.db)

	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err == nil || !errors.Is(err, errServerAuditWrite) {
		t.Fatalf("DeleteDevice audit failure error = %v, want audit write error", err)
	}
	if outcome.Result != PeerDeleteResultUnknown || outcome.Reason != ServerAuditReasonAuditFailed {
		t.Fatalf("outcome = %+v, want unknown/audit_failed", outcome)
	}
	saved := loadPeer(t, f.db, peer.RowId)
	if saved.MatchState != model.PeerMatchStateRegistrationGone ||
		saved.UserId != owner.Id || saved.GroupId != f.dgA.Id ||
		saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.HbbsOnline || saved.LastHbbsSeen != 0 ||
		saved.HbbsStatus != nil || saved.HbbsStatusAt != 0 {
		t.Fatalf("flag-on projection was not reconciled with retained attribution: %+v", saved)
	}
	rows := loadServerAuditRows(t, f.db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete ||
		rows[0].Result != model.ServerAuditResultFailure ||
		rows[0].OrganizationId != f.orgA.Id ||
		!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonAuditFailed) {
		t.Fatalf("audit rows = %+v, want one org A audit_failed failure", rows)
	}
}

func TestSetHbbsStatusRetriesTransientAuditFailure(t *testing.T) {
	db := newPeerSessionTestDB(t)
	guid := projectionGuid(0x97)
	peer := &model.Peer{
		Id: "retry-device", Uuid: projectionBase64Uuid(0x97),
		Guid: &guid, MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &fakePeerLifecycle{
		statusResult: PeerMutationApplied,
		getResults: map[string]*PeerRegistration{
			guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0x97), Status: 1},
		},
	})
	failed := false
	const callbackName = "test:set_hbbs_status_transient_audit_failure"
	if err := db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if !failed && lockTestTable(tx) == "server_audits" {
			failed = true
			_ = tx.AddError(errServerAuditWrite)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Create().Remove(callbackName) })

	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err != nil {
		t.Fatalf("SetHbbsStatus transient audit failure: %v", err)
	}
	if !failed {
		t.Fatal("transient audit failure callback did not run")
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt == 0 {
		t.Fatalf("status projection = %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus ||
		rows[0].Result != model.ServerAuditResultSuccess {
		t.Fatalf("audit rows = %+v, want one success entry", rows)
	}
}

func TestMySessionRevokeAttributionFailureRecordsRequestedRows(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	operator := f.createUser("revoke-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	first := f.createPeer("revoke-device-1", func(p *model.Peer) {
		p.Uuid = projectionBase64Uuid(0xa5)
		p.UserId = operator.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	second := f.createPeer("revoke-device-2", func(p *model.Peer) {
		p.Uuid = projectionBase64Uuid(0xa6)
		p.UserId = operator.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	createTestToken(t, f.db, operator.Id, "revoke-token-1", first.Uuid)
	createTestToken(t, f.db, operator.Id, "revoke-token-2", second.Uuid)
	principal, err := ResolveScopedPrincipal(f.db, operator.Id)
	if err != nil {
		t.Fatalf("resolve principal: %v", err)
	}
	armed := true
	armPeerAttributionFailure(t, f.db, &armed)

	revoked, err := AllService.PeerService.RevokeUserDeviceSessionsBatchForPrincipal(
		principal, []uint{first.RowId, second.RowId, first.RowId}, operator,
	)
	if err == nil || revoked != 0 {
		t.Fatalf("revoke with attribution failure = %d, %v; want 0, error", revoked, err)
	}
	if got := remainingTokenNames(t, f.db); len(got) != 2 {
		t.Fatalf("remaining tokens = %v, want rollback kept both", got)
	}
	rows := loadServerAuditRows(t, f.db)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %+v, want one failure entry per unique requested row", rows)
	}
	wantObjects := map[string]bool{
		strconv.FormatUint(uint64(first.RowId), 10):  true,
		strconv.FormatUint(uint64(second.RowId), 10): true,
	}
	for _, row := range rows {
		if row.Action != model.ServerAuditActionMySessionRevoke ||
			row.Result != model.ServerAuditResultFailure ||
			row.OrganizationId != 0 || row.ObjectGuid != nil ||
			!wantObjects[row.ObjectId] ||
			row.ObjectId == first.Id || row.ObjectId == second.Id ||
			!strings.Contains(row.Context, "reason="+ServerAuditReasonMutationFailed) {
			t.Fatalf("unattributable failure entry = %+v", row)
		}
	}
}
