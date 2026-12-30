package service

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

type lifecycleSQLRecorder struct {
	events []string
}

func (r *lifecycleSQLRecorder) LogMode(gormlogger.LogLevel) gormlogger.Interface { return r }
func (r *lifecycleSQLRecorder) Info(context.Context, string, ...interface{})     {}
func (r *lifecycleSQLRecorder) Warn(context.Context, string, ...interface{})     {}
func (r *lifecycleSQLRecorder) Error(context.Context, string, ...interface{})    {}
func (r *lifecycleSQLRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	r.events = append(r.events, "sql:"+sql)
}
func (r *lifecycleSQLRecorder) Event(name string) { r.events = append(r.events, "event:"+name) }

func lifecyclePeer(f *orgScopeFixture, owner *model.User, id string, seed byte, mutate func(*model.Peer)) *model.Peer {
	return orgScopePeer(f, id, seed, func(p *model.Peer) {
		p.UserId, p.GroupId, p.AssignmentState = owner.Id, f.dgA.Id, model.PeerAssignmentStateVerified
		if mutate != nil {
			mutate(p)
		}
	})
}

func newLifecycleCase(t *testing.T, ownerName, peerID string, seed byte, mutate func(*model.Peer)) (*orgScopeFixture, *model.User, *model.Peer) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser(ownerName, model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	return f, owner, lifecyclePeer(f, owner, peerID, seed, mutate)
}

func requireDeleteOutcome(t *testing.T, outcome PeerDeleteOutcome, err, wantErr error, result, reason string) {
	t.Helper()
	errOK := wantErr == nil && err == nil || wantErr != nil && errors.Is(err, wantErr)
	testRequire(t, errOK && outcome.Result == result && outcome.Reason == reason, "DeleteDevice = %+v, %v; want result=%q reason=%q err=%v", outcome, err, result, reason, wantErr)
}

func TestSetHbbsStatusAttributionFailureRecoversWithSavepoint(t *testing.T) {
	recorder := &lifecycleSQLRecorder{}
	f := newOrgScopeFixture(t, true)
	f.db.Logger = recorder
	owner := f.createUser("savepoint-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	guid := projectionGuid(0x99)
	peer := lifecyclePeer(f, owner, "savepoint-device", 0x99, nil)
	failing := false
	testNoErr(t, f.db.Callback().Query().Before("gorm:query").Register("test:recording_attribution_failure", func(tx *gorm.DB) {
		if !failing {
			return
		}
		if table := lockTestTable(tx); table == "users" || table == "device_groups" {
			recorder.Event("attribution_query_failed")
			_ = tx.AddError(errors.New("injected peer organization attribution failure"))
		}
	}), "register recording attribution failure")
	t.Cleanup(func() { _ = f.db.Callback().Query().Remove("test:recording_attribution_failure") })
	usePeerLifecycle(t, &hookPeerLifecycle{fakePeerLifecycle: &fakePeerLifecycle{statusResult: PeerMutationApplied, getResults: map[string]*PeerRegistration{guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0x99), Status: 1}}}, onStatus: func() { failing = true }})
	recorder.events = nil
	testNoErr(t, AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()), "SetHbbsStatus with post-command attribution failure")
	saved := loadPeer(t, f.db, peer.RowId)
	testRequire(t, saved.HbbsStatus != nil && *saved.HbbsStatus == 1 && saved.HbbsStatusAt != 0 && saved.UserId == owner.Id, "projection after savepoint recovery = %+v", saved)
	rows := loadServerAuditRows(t, f.db)
	testRequire(t, len(rows) == 1 && rows[0].Action == model.ServerAuditActionPeerStatus && rows[0].Result == model.ServerAuditResultSuccess && rows[0].OrganizationId == f.orgA.Id && rows[0].ObjectGuid != nil && *rows[0].ObjectGuid == guid, "audit rows = %+v, want one preflight-attributed success entry", rows)
	failureIdx := slices.IndexFunc(recorder.events, func(ev string) bool { return ev == "event:attribution_query_failed" })
	savepointIdx := slices.IndexFunc(recorder.events, func(ev string) bool { return strings.HasPrefix(strings.ToUpper(ev), "SQL:SAVEPOINT ") })
	rollbackIdx := slices.IndexFunc(recorder.events, func(ev string) bool { return strings.Contains(strings.ToUpper(ev), "ROLLBACK TO SAVEPOINT ") })
	auditIdx := slices.IndexFunc(recorder.events, func(ev string) bool {
		return strings.Contains(strings.ToUpper(ev), "INSERT INTO `SERVER_AUDITS`") && strings.Contains(strings.ToUpper(ev), "SUCCESS")
	})
	testRequire(t, failureIdx >= 0 && savepointIdx >= 0 && rollbackIdx >= 0 && savepointIdx < failureIdx && failureIdx < rollbackIdx && auditIdx >= rollbackIdx, "savepoint sequence savepoint=%d failure=%d rollback=%d audit=%d events=%v", savepointIdx, failureIdx, rollbackIdx, auditIdx, recorder.events)
}

func TestDeleteDeviceTombstoneRecoversMissingSuccessAudit(t *testing.T) {
	for _, tc := range []struct {
		name string
		drop bool
	}{
		{"retry writes one success audit without command", true},
		{"recovery audit failure returns unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, peer := newLifecycleCase(t, "recover-owner", "recover-device", 0x9b, nil)
			commands := &fakePeerLifecycle{}
			usePeerLifecycle(t, commands)
			failServerAuditSuccessInserts(t, f.db)
			outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
			requireDeleteOutcome(t, outcome, err, errServerAuditWrite, PeerDeleteResultUnknown, ServerAuditReasonAuditFailed)
			rows := loadServerAuditRows(t, f.db)
			testRequire(t, len(rows) == 1 && rows[0].Result == model.ServerAuditResultFailure, "initial audit rows = %+v, want one failure marker", rows)
			if !tc.drop {
				deletesBefore := len(commands.deleteCalls)
				outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
				requireDeleteOutcome(t, outcome, err, errServerAuditWrite, PeerDeleteResultUnknown, ServerAuditReasonAuditFailed)
				testRequire(t, len(commands.deleteCalls) == deletesBefore && len(loadServerAuditRows(t, f.db)) == 1, "recovery failure changed rows or commands: rows=%+v deletes=%d", loadServerAuditRows(t, f.db), len(commands.deleteCalls))
				return
			}
			deletesBefore := len(commands.deleteCalls)
			testNoErr(t, f.db.Exec("DROP TRIGGER block_server_audit_success").Error, "drop blocking trigger")
			outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
			requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, ServerAuditReasonAlreadyGone)
			testRequire(t, len(commands.deleteCalls) == deletesBefore, "recovery retry sent an HBBS command: %+v", commands.deleteCalls)
			rows = loadServerAuditRows(t, f.db)
			successes := peerDeleteSuccessRows(rows)
			testRequire(t, len(rows) == 2 && len(successes) == 1 && successes[0].OrganizationId == f.orgA.Id && successes[0].ObjectGuid != nil && *successes[0].ObjectGuid == *peer.Guid, "audit rows after recovery = %+v, want failure plus one org A success", rows)
			outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
			requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, ServerAuditReasonAlreadyGone)
			testRequire(t, len(loadServerAuditRows(t, f.db)) == 2 && len(commands.deleteCalls) == deletesBefore, "third retry duplicated audit or command: rows=%d calls=%d", len(loadServerAuditRows(t, f.db)), len(commands.deleteCalls))
		})
	}
}

func TestDeleteDeviceTombstoneRecoveryUsesLatestAuditLifecycle(t *testing.T) {
	f, owner, peer := newLifecycleCase(t, "latest-audit-owner", "latest-audit-device", 0xa4, nil)
	commands := &fakePeerLifecycle{}
	usePeerLifecycle(t, commands)
	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, "")
	firstRows := loadServerAuditRows(t, f.db)
	testRequire(t, len(firstRows) == 1 && firstRows[0].Action == model.ServerAuditActionPeerDelete && firstRows[0].Result == model.ServerAuditResultSuccess && firstRows[0].ObjectGuid != nil && *firstRows[0].ObjectGuid == *peer.Guid, "first delete audits = %+v, want one success S1", firstRows)
	s1Id := firstRows[0].Id
	report := runPeerSync(t, f.db, fakeRegistrationSource{registrations: []PeerRegistration{{Guid: *peer.Guid, Id: peer.Id, Uuid: projectionHexUuid(0xa4)}}})
	testRequire(t, report.Updated == 1, "sync report = %+v, want restored row updated", report)
	testRequire(t, loadPeer(t, f.db, peer.RowId).MatchState == model.PeerMatchStateMatched, "restored peer = %+v, want matched", loadPeer(t, f.db, peer.RowId))
	failServerAuditSuccessInserts(t, f.db)
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, errServerAuditWrite, PeerDeleteResultUnknown, ServerAuditReasonAuditFailed)
	failedRows := loadServerAuditRows(t, f.db)
	testRequire(t, len(failedRows) == 2 && failedRows[0].Id == s1Id && failedRows[0].Result == model.ServerAuditResultSuccess && failedRows[1].Result == model.ServerAuditResultFailure && strings.Contains(failedRows[1].Context, "reason="+ServerAuditReasonAuditFailed), "audits after failed second delete = %+v, want S1 plus F2", failedRows)
	saved := loadPeer(t, f.db, peer.RowId)
	testRequire(t, saved.MatchState == model.PeerMatchStateRegistrationGone && saved.UserId == owner.Id && saved.AssignmentState == model.PeerAssignmentStateVerified, "reconciled tombstone after failed audit = %+v", saved)
	testNoErr(t, f.db.Exec("DROP TRIGGER block_server_audit_success").Error, "drop blocking trigger")
	deletesBefore, getsBefore := len(commands.deleteCalls), len(commands.getCalls)
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, ServerAuditReasonAlreadyGone)
	testRequire(t, len(commands.deleteCalls) == deletesBefore && len(commands.getCalls) == getsBefore, "recovery retry sent HBBS commands: delete=%d get=%d", len(commands.deleteCalls), len(commands.getCalls))
	recoveredRows := loadServerAuditRows(t, f.db)
	successes := peerDeleteSuccessRows(recoveredRows)
	testRequire(t, len(recoveredRows) == 3 && len(successes) == 2 && successes[0].Id == s1Id && successes[1].Id > failedRows[1].Id && successes[1].OrganizationId == f.orgA.Id && successes[1].ObjectGuid != nil && *successes[1].ObjectGuid == *peer.Guid, "success audits after recovery = %+v, want old S1 and new org A S2", successes)
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, ServerAuditReasonAlreadyGone)
	testRequire(t, len(loadServerAuditRows(t, f.db)) == 3 && len(commands.deleteCalls) == deletesBefore && len(commands.getCalls) == getsBefore, "third retry changed state: audits=%d deletes=%d gets=%d", len(loadServerAuditRows(t, f.db)), len(commands.deleteCalls), len(commands.getCalls))
}

func TestDeleteDeviceTombstoneRecoveryIgnoresNonLatestAndNotFoundAudit(t *testing.T) {
	type auditSpec struct{ result, context string }
	scenarios := []struct {
		name           string
		rows           []auditSpec
		recoverSuccess bool
		wantSuccess    int
	}{
		{"older failure and unknown before newer success", []auditSpec{{model.ServerAuditResultFailure, "reason=" + ServerAuditReasonAuditFailed}, {model.ServerAuditResultUnknown, "reason=" + ServerAuditReasonCommandUnconfirmed}, {model.ServerAuditResultSuccess, ""}}, false, 1},
		{"not_found failure after success", []auditSpec{{model.ServerAuditResultSuccess, ""}, {model.ServerAuditResultFailure, "reason=" + ServerAuditReasonNotFound}}, false, 1},
		{"not_found failure alone", []auditSpec{{model.ServerAuditResultFailure, "reason=" + ServerAuditReasonNotFound}}, false, 0},
		{"rollback_unconfirmed after success", []auditSpec{{model.ServerAuditResultSuccess, "{row_id}"}, {model.ServerAuditResultUnknown, "{row_id} reason=" + ServerAuditReasonRollbackUnconfirmed}}, false, 1},
		{"legacy canonical failure recovers success", []auditSpec{{model.ServerAuditResultFailure, "reason=" + ServerAuditReasonAuditFailed}}, true, 1},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			f, _, peer := newLifecycleCase(t, "nonlatest-owner", "nonlatest-device", 0xa5, func(p *model.Peer) {
				p.MatchState = model.PeerMatchStateRegistrationGone
				p.HbbsOnline, p.LastHbbsSeen, p.HbbsStatus, p.HbbsStatusAt = false, 0, nil, 0
			})
			commands := &fakePeerLifecycle{}
			usePeerLifecycle(t, commands)
			rowMarker := "row_id=" + strconv.FormatUint(uint64(peer.RowId), 10)
			for _, spec := range tc.rows {
				row := model.ServerAudit{OrganizationId: f.orgA.Id, OperatorUserId: f.admin.Id, OperatorName: f.admin.Username, Action: model.ServerAuditActionPeerDelete, ObjectGuid: peer.Guid, ObjectId: peer.Id, Result: spec.result, Context: strings.ReplaceAll(spec.context, "{row_id}", rowMarker)}
				testNoErr(t, f.db.Create(&row).Error, "create peer_delete audit row")
			}
			outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
			requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, ServerAuditReasonAlreadyGone)
			testRequire(t, len(commands.deleteCalls) == 0 && len(commands.getCalls) == 0, "tombstone retry sent commands: delete=%d get=%d", len(commands.deleteCalls), len(commands.getCalls))
			rows := loadServerAuditRows(t, f.db)
			wantRows := len(tc.rows)
			if tc.recoverSuccess {
				wantRows++
			}
			testRequire(t, len(rows) == wantRows && len(peerDeleteSuccessRows(rows)) == tc.wantSuccess, "audit rows = %+v, want %d rows with %d successes", rows, wantRows, tc.wantSuccess)
			if tc.recoverSuccess {
				last := rows[len(rows)-1]
				testRequire(t, last.Result == model.ServerAuditResultSuccess && last.ObjectGuid != nil && *last.ObjectGuid == *peer.Guid, "recovered audit = %+v, want success for canonical GUID", last)
			}
		})
	}
}

func TestDeleteDeviceConcurrentTombstoneRecoveryWritesOneSuccessAudit(t *testing.T) {
	f, _, peer := newLifecycleCase(t, "recover-concurrent-owner", "recover-concurrent-device", 0x9f, nil)
	usePeerLifecycle(t, &fakePeerLifecycle{})
	failServerAuditSuccessInserts(t, f.db)
	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, errServerAuditWrite, PeerDeleteResultUnknown, ServerAuditReasonAuditFailed)
	testNoErr(t, f.db.Exec("DROP TRIGGER block_server_audit_success").Error, "drop blocking trigger")
	previous := serverAuditTransaction
	var arrivals atomic.Int32
	release := make(chan struct{})
	serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
		if arrivals.Add(1) == 2 {
			close(release)
		}
		select {
		case <-release:
		case <-time.After(5 * time.Second):
			t.Errorf("concurrent recovery did not reach the transaction barrier")
		}
		return previous(fn)
	}
	t.Cleanup(func() { serverAuditTransaction = previous })
	type result struct {
		outcome PeerDeleteOutcome
		err     error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
			results <- result{outcome: outcome, err: err}
		}()
	}
	for i := 0; i < 2; i++ {
		got := <-results
		testRequire(t, got.err == nil && got.outcome.Result == PeerDeleteResultDeleted && got.outcome.Reason == ServerAuditReasonAlreadyGone, "concurrent recovery[%d] = %+v, %v; want deleted/already_gone", i, got.outcome, got.err)
	}
	testRequire(t, arrivals.Load() == 2, "recovery transaction attempts = %d, want 2", arrivals.Load())
	rows := loadServerAuditRows(t, f.db)
	testRequire(t, len(rows) == 2 && len(peerDeleteSuccessRows(rows)) == 1, "audit rows = %+v, want one failure marker and exactly one success", rows)
}

func TestPeerLifecycleAttributionChangedFallbackAvoidsStaleOrganization(t *testing.T) {
	cases := []struct {
		name, action, auditResult, contextReason, deleteOutcome, deleteReason string
		seed                                                                  byte
		statusResult                                                          PeerMutationResult
		failAudit, wantErr, wantAuditWriteErr, requested                      bool
	}{
		{"status success uses server-level organization", "status", model.ServerAuditResultSuccess, "", "", "", 0x9d, PeerMutationApplied, false, false, false, false},
		{"delete success uses server-level organization", "delete", model.ServerAuditResultSuccess, "", PeerDeleteResultDeleted, "", 0x9e, "", false, false, false, false},
		{"unknown best effort uses requested-row fallback", "status", model.ServerAuditResultUnknown, "reason=" + ServerAuditReasonCommandUnconfirmed, "", "", 0xa1, PeerMutationServerError, false, true, false, true},
		{"failure best effort uses requested-row fallback", "delete", model.ServerAuditResultFailure, "reason=" + ServerAuditReasonAuditFailed, PeerDeleteResultUnknown, ServerAuditReasonAuditFailed, 0xa2, "", true, true, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, true)
			ownerA := f.createUser("fallback-owner-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			ownerB := f.createUser("fallback-owner-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
			peer := lifecyclePeer(f, ownerA, "fallback-"+tc.action+"-device", tc.seed, nil)
			guid := *peer.Guid
			failing := false
			armPeerAttributionFailure(t, f.db, &failing)
			hook := func() {
				testNoErr(t, f.db.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).UpdateColumns(map[string]any{"user_id": ownerB.Id, "group_id": f.dgB.Id, "assignment_state": model.PeerAssignmentStateVerified}).Error, "reassign peer")
				failing = true
			}
			fake := &fakePeerLifecycle{statusResult: tc.statusResult}
			if tc.action == "status" {
				fake.getResults = map[string]*PeerRegistration{guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(tc.seed), Status: 1}}
				usePeerLifecycle(t, fake)
				beforePeerStatusTx(t, hook)
			} else {
				usePeerLifecycle(t, &hookPeerLifecycle{fakePeerLifecycle: fake, onDelete: hook})
			}
			if tc.failAudit {
				failServerAuditSuccessInserts(t, f.db)
			}
			var outcome PeerDeleteOutcome
			var err error
			if tc.action == "status" {
				err = AllService.PeerService.SetHbbsStatus(peer.RowId, 1, f.admin)
			} else {
				outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
			}
			if tc.wantAuditWriteErr {
				testRequire(t, errors.Is(err, errServerAuditWrite), "%s error = %v, want audit write error", tc.action, err)
			} else {
				testRequire(t, (err != nil) == tc.wantErr, "%s error = %v, wantErr=%v", tc.action, err, tc.wantErr)
			}
			testRequire(t, tc.action != "delete" || outcome.Result == tc.deleteOutcome && outcome.Reason == tc.deleteReason, "DeleteDevice = %+v, want %s/%s", outcome, tc.deleteOutcome, tc.deleteReason)
			rows := loadServerAuditRows(t, f.db)
			action := map[string]string{"status": model.ServerAuditActionPeerStatus, "delete": model.ServerAuditActionPeerDelete}[tc.action]
			testRequire(t, len(rows) == 1 && rows[0].Action == action && rows[0].Result == tc.auditResult && rows[0].OrganizationId == 0, "audit rows = %+v, want one org 0 %s entry", rows, tc.auditResult)
			if tc.requested {
				rowID := strconv.FormatUint(uint64(peer.RowId), 10)
				testRequire(t, rows[0].ObjectGuid == nil && rows[0].ObjectId == rowID && strings.Contains(rows[0].Context, tc.contextReason), "best-effort audit = %+v, want requested-row fallback with %s", rows[0], tc.contextReason)
				if tc.action == "delete" {
					testRequire(t, strings.Contains(rows[0].Context, "row_id="+rowID), "delete best-effort audit = %+v, want row_id=%s", rows[0], rowID)
				}
				return
			}
			testRequire(t, rows[0].ObjectGuid != nil && *rows[0].ObjectGuid == guid && rows[0].ObjectId == peer.Id, "success audit = %+v, want peer identity", rows[0])
			if tc.action == "delete" {
				testRequire(t, strings.Contains(rows[0].Context, "row_id="+strconv.FormatUint(uint64(peer.RowId), 10)), "delete success audit = %+v, want row_id marker", rows[0])
			}
		})
	}
}

func TestSetHbbsStatusConcurrentConfirmationIsNotOverwritten(t *testing.T) {
	for _, tc := range []struct {
		name      string
		offset    int64
		reconcile bool
	}{
		{"retry keeps newer timestamp", 60, false},
		{"retry keeps same-second timestamp", 0, false},
		{"reconcile keeps newer confirmation", 60, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newPeerSessionTestDB(t)
			guid := projectionGuid(0xa3)
			peer := &model.Peer{Id: "status-race-device", Uuid: projectionBase64Uuid(0xa3), Guid: &guid, MatchState: model.PeerMatchStateMatched, HbbsStatus: statusPtr(0), HbbsStatusAt: 100}
			mustCreatePeer(t, db, peer)
			usePeerLifecycle(t, &fakePeerLifecycle{statusResult: PeerMutationApplied, getResults: map[string]*PeerRegistration{guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0xa3), Status: 1}}})
			var capturedAt int64
			testNoErr(t, db.Callback().Update().Before("gorm:update").Register("test:capture_status_confirmation_at", func(tx *gorm.DB) {
				if updates, ok := tx.Statement.Dest.(map[string]any); ok && capturedAt == 0 && lockTestTable(tx) == "peers" {
					capturedAt, _ = updates["hbbs_status_at"].(int64)
				}
			}), "register capture status confirmation")
			t.Cleanup(func() { _ = db.Callback().Update().Remove("test:capture_status_confirmation_at") })
			if tc.reconcile {
				failServerAuditSuccessInserts(t, db)
			} else {
				failedOnce := false
				testNoErr(t, db.Callback().Create().Before("gorm:create").Register("test:fail_first_status_audit", func(tx *gorm.DB) {
					if !failedOnce && lockTestTable(tx) == "server_audits" {
						failedOnce = true
						_ = tx.AddError(errServerAuditWrite)
					}
				}), "register fail first status audit")
				t.Cleanup(func() { _ = db.Callback().Create().Remove("test:fail_first_status_audit") })
			}
			previous := serverAuditTransaction
			attempts := 0
			var concurrentAt int64
			serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
				attempts++
				if attempts == 2 {
					testRequire(t, capturedAt != 0, "first apply did not record its confirmation instant")
					concurrentAt = capturedAt + tc.offset
					testNoErr(t, DB.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).UpdateColumns(map[string]any{"hbbs_status": 0, "hbbs_status_at": concurrentAt}).Error, "inject concurrent enable")
				}
				return previous(fn)
			}
			t.Cleanup(func() { serverAuditTransaction = previous })
			err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator())
			testRequire(t, !tc.reconcile && err == nil || tc.reconcile && errors.Is(err, errServerAuditWrite), "SetHbbsStatus error = %v reconcile=%v", err, tc.reconcile)
			testRequire(t, attempts == 2 && capturedAt != 0 && concurrentAt != 0, "attempts=%d capturedAt=%d concurrentAt=%d, want a retried race", attempts, capturedAt, concurrentAt)
			saved := loadPeer(t, db, peer.RowId)
			testRequire(t, saved.HbbsStatus != nil && *saved.HbbsStatus == 0 && saved.HbbsStatusAt == concurrentAt, "projection = %+v, want concurrent enable status 0 at %d", saved, concurrentAt)
			if !tc.reconcile {
				rows := loadServerAuditRows(t, db)
				testRequire(t, len(rows) == 1 && rows[0].Action == model.ServerAuditActionPeerStatus && rows[0].Result == model.ServerAuditResultSuccess && strings.Contains(rows[0].Context, "status=1") && strings.Contains(rows[0].Context, "projection=kept_newer"), "audit rows = %+v, want applied command success with kept_newer marker", rows)
			}
		})
	}
}

type statusRaceCommands struct{ status atomic.Int32 }

func (f *statusRaceCommands) PeerStatus(_ string, disabled bool) (PeerMutationResult, error) {
	f.status.Store(int32(map[bool]int{false: 0, true: 1}[disabled]))
	return PeerMutationApplied, nil
}
func (f *statusRaceCommands) PeerDelete(string) (PeerMutationResult, error) {
	return "", errors.New("unexpected delete command")
}
func (f *statusRaceCommands) PeerGetByGuid(guid string) (*PeerRegistration, error) {
	return &PeerRegistration{Guid: guid, Id: "race-device", Status: int(f.status.Load())}, nil
}
func (f *statusRaceCommands) latest() int { return int(f.status.Load()) }

func peerDeleteSuccessRows(rows []model.ServerAudit) []model.ServerAudit {
	var successes []model.ServerAudit
	for _, row := range rows {
		if row.Action == model.ServerAuditActionPeerDelete && row.Result == model.ServerAuditResultSuccess {
			successes = append(successes, row)
		}
	}
	return successes
}

func TestSetHbbsStatusConcurrentCommandsSerializeCrossEngine(t *testing.T) {
	forEachOrgUsersEngine(t, func(t *testing.T, engine string, db *gorm.DB) {
		newOrgUsersServiceEnv(t, db)
		guid := projectionGuid(0xb1)
		peer := &model.Peer{
			Id: "race-device", Uuid: projectionBase64Uuid(0xb1), Guid: &guid,
			MatchState: model.PeerMatchStateMatched, HbbsStatus: statusPtr(0), HbbsStatusAt: 100,
		}
		testNoErr(t, db.Create(peer).Error, "create race peer")
		t.Cleanup(func() {
			testNoErr(t, db.Where("row_id = ?", peer.RowId).Delete(&model.Peer{}).Error, "cleanup race peer")
			testNoErr(t, db.Where("object_guid = ?", guid).Delete(&model.ServerAudit{}).Error, "cleanup race audits")
		})
		commands := &statusRaceCommands{}
		usePeerLifecycle(t, commands)
		previous := serverAuditTransaction
		var calls atomic.Int32
		entered := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
		release := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
		var releaseOnce [2]sync.Once
		unblock := func(i int) { releaseOnce[i].Do(func() { close(release[i]) }) }
		t.Cleanup(func() { unblock(0); unblock(1); serverAuditTransaction = previous })
		serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
			if i := int(calls.Add(1)) - 1; i < len(entered) {
				close(entered[i])
				<-release[i]
			}
			return previous(fn)
		}
		if now := time.Now(); now.Nanosecond() > 150*int(time.Millisecond) {
			time.Sleep(time.Until(time.Unix(now.Unix()+1, 0)))
		}
		run := func(status int) <-chan error {
			done := make(chan error, 1)
			go func() { done <- AllService.PeerService.SetHbbsStatus(peer.RowId, status, testOperator()) }()
			return done
		}
		doneDisable := run(1)
		stage4WaitValue(t, entered[0], engine+" disable transaction gate")
		doneEnable := run(0)
		stage4WaitValue(t, entered[1], engine+" enable transaction gate")
		unblock(0)
		testNoErr(t, stage4WaitValue(t, doneDisable, engine+" disable result"), "disable status")
		unblock(1)
		testNoErr(t, stage4WaitValue(t, doneEnable, engine+" enable result"), "enable status")
		saved := loadPeer(t, db, peer.RowId)
		projected := -1
		if saved.HbbsStatus != nil {
			projected = *saved.HbbsStatus
		}
		latest := commands.latest()
		testRequire(t, latest == 0 && projected == latest && saved.HbbsStatusAt != 0,
			"%s projection status=%d at=%d, HBBS last status=%d, want projected latest enable", engine, projected, saved.HbbsStatusAt, latest)
		rows := loadServerAuditRows(t, db)
		testRequire(t, len(rows) == 2 && rows[0].Result == model.ServerAuditResultSuccess && rows[1].Result == model.ServerAuditResultSuccess && rows[0].Context == "status=1" && rows[1].Context == "status=0", "%s audit rows = %+v, want success status=1 then status=0 without kept_newer", engine, rows)
	})
}

func TestDeleteDeviceTombstoneRecoveryRejectsNullGuidDeviceIdCollision(t *testing.T) {
	f := newOrgScopeFixture(t, false)
	target := f.createPeer("target-tombstone", func(p *model.Peer) {
		p.Guid = nil
		p.MatchState = model.PeerMatchStateRegistrationGone
		p.HbbsStatus, p.HbbsStatusAt = nil, 0
	})
	otherID := strconv.FormatUint(uint64(target.RowId), 10)
	other := f.createPeer(otherID, func(p *model.Peer) { p.Guid = nil })
	commands := &fakePeerLifecycle{}
	usePeerLifecycle(t, commands)
	outcome, err := AllService.PeerService.DeleteDevice(other.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, ErrPeerLifecycleUnconfirmed, PeerDeleteResultUnknown, ServerAuditReasonNotFound)
	otherMarker := "row_id=" + strconv.FormatUint(uint64(other.RowId), 10)
	legacy := model.ServerAudit{OperatorUserId: f.admin.Id, OperatorName: f.admin.Username, Action: model.ServerAuditActionPeerDelete, ObjectId: otherID, Result: model.ServerAuditResultUnknown, Context: "reason=" + ServerAuditReasonNotFound}
	testNoErr(t, f.db.Create(&legacy).Error, "create legacy null-guid audit row")
	deletesBefore := len(commands.deleteCalls)
	outcome, err = AllService.PeerService.DeleteDevice(target.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, ServerAuditReasonAlreadyGone)
	rows := loadServerAuditRows(t, f.db)
	testRequire(t, len(commands.deleteCalls) == deletesBefore && len(rows) == 2 && len(peerDeleteSuccessRows(rows)) == 0,
		"target retry sent command or recovered from a foreign null-guid marker: deletes=%d rows=%+v", len(commands.deleteCalls), rows)
	testRequire(t, rows[0].Action == model.ServerAuditActionPeerDelete &&
		rows[0].Result == model.ServerAuditResultUnknown && rows[0].ObjectGuid == nil &&
		rows[0].ObjectId == otherID && strings.Contains(rows[0].Context, otherMarker) &&
		strings.Contains(rows[0].Context, "reason="+ServerAuditReasonNotFound),
		"other device audit = %+v, want null-GUID row_id marker %s", rows[0], otherMarker)
}

func TestDeleteDeviceTombstoneRecoveryAfterLostCommitDoesNotDuplicateSuccess(t *testing.T) {
	f, _, peer := newLifecycleCase(t, "lost-commit-recovery-owner", "lost-commit-recovery-device", 0xaa, nil)
	commands := &fakePeerLifecycle{}
	usePeerLifecycle(t, commands)
	previous := serverAuditTransaction
	serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
		var closureErr error
		txErr := DB.Transaction(func(tx *gorm.DB) error {
			closureErr = fn(tx)
			return closureErr
		})
		if txErr == nil {
			txErr = errors.New("commit acknowledgement lost")
		}
		return serverAuditTxResult{closureErr: closureErr, txErr: txErr, closureRan: true}
	}
	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	serverAuditTransaction = previous
	requireDeleteOutcome(t, outcome, err, ErrPeerLifecycleUnconfirmed, PeerDeleteResultUnknown, ServerAuditReasonCommitUnconfirmed)
	rowMarker := "row_id=" + strconv.FormatUint(uint64(peer.RowId), 10)
	rows := loadServerAuditRows(t, f.db)
	testRequire(t, len(rows) == 2 && rows[0].Result == model.ServerAuditResultSuccess &&
		rows[1].Result == model.ServerAuditResultUnknown && strings.Contains(rows[1].Context, "reason="+ServerAuditReasonCommitUnconfirmed),
		"audit rows after lost commit = %+v, want success then unknown commit_unconfirmed", rows)
	deletesBefore := len(commands.deleteCalls)
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	requireDeleteOutcome(t, outcome, err, nil, PeerDeleteResultDeleted, ServerAuditReasonAlreadyGone)
	rows = loadServerAuditRows(t, f.db)
	testRequire(t, len(commands.deleteCalls) == deletesBefore && len(rows) == 2 && len(peerDeleteSuccessRows(rows)) == 1,
		"retry after lost commit duplicated audit or command: deletes=%d rows=%+v", len(commands.deleteCalls), rows)
	testRequire(t, strings.Contains(rows[0].Context, rowMarker) && strings.Contains(rows[1].Context, rowMarker),
		"audit rows after lost commit missing %s: %+v", rowMarker, rows)
}
