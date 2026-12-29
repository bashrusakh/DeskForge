package service

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/model"
)

// lifecycleSQLRecorder captures GORM statements and explicit test events in
// execution order so a test can prove the savepoint sequence around a failed
// in-transaction attribution lookup.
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
func (r *lifecycleSQLRecorder) Reset()            { r.events = nil }

func newPeerLifecycleRecordingDB(t *testing.T, recorder *lifecycleSQLRecorder) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "lifecycle-round5.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: recorder},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.DeviceGroup{}, &model.Peer{}, &model.ServerAudit{}); err != nil {
		t.Fatalf("migrate lifecycle tables: %v", err)
	}
	previousDB, previousServices, previousLogger, previousConfig := DB, AllService, Logger, Config
	Logger = slog.New(slog.DiscardHandler)
	Config = &config.Config{App: config.App{OrganizationsEnabled: true}}
	DB = db
	AllService = &Service{PeerService: &PeerService{}, UserService: &UserService{}}
	t.Cleanup(func() { DB, AllService, Logger, Config = previousDB, previousServices, previousLogger, previousConfig })
	return db
}

// SQLite does not abort a transaction on a failed query, so this test proves
// the emitted SAVEPOINT / ROLLBACK TO SAVEPOINT sequence around the failed
// post-command attribution lookup and that the projection plus preflight
// attributed success audit still commit afterwards. PostgreSQL's
// aborted-transaction recovery is structural: the rollback restores the
// server-side transaction state before the audit insert runs.
func TestSetHbbsStatusAttributionFailureRecoversWithSavepoint(t *testing.T) {
	const orgID uint = 11
	recorder := &lifecycleSQLRecorder{}
	db := newPeerLifecycleRecordingDB(t, recorder)
	owner := &model.User{
		Username: "savepoint-owner", Role: model.RoleSelfService,
		OrganizationId: orgID, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := db.Create(owner).Error; err != nil {
		t.Fatalf("create owner: %v", err)
	}
	guid := projectionGuid(0x99)
	peer := &model.Peer{
		Id: "savepoint-device", Uuid: projectionBase64Uuid(0x99), Guid: &guid,
		MatchState: model.PeerMatchStateMatched,
		UserId:     owner.Id, AssignmentState: model.PeerAssignmentStateVerified,
	}
	mustCreatePeer(t, db, peer)

	failing := false
	const callbackName = "test:recording_attribution_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if !failing {
			return
		}
		table := lockTestTable(tx)
		if table == "users" || table == "device_groups" {
			recorder.Event("attribution_query_failed")
			_ = tx.AddError(errors.New("injected peer organization attribution failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

	usePeerLifecycle(t, &hookPeerLifecycle{
		fakePeerLifecycle: &fakePeerLifecycle{
			statusResult: PeerMutationApplied,
			getResults: map[string]*PeerRegistration{
				guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0x99), Status: 1},
			},
		},
		onStatus: func() { failing = true },
	})

	recorder.Reset()
	if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator()); err != nil {
		t.Fatalf("SetHbbsStatus with post-command attribution failure: %v", err)
	}
	saved := loadPeer(t, db, peer.RowId)
	if saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.HbbsStatusAt == 0 || saved.UserId != owner.Id {
		t.Fatalf("projection after savepoint recovery = %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus ||
		rows[0].Result != model.ServerAuditResultSuccess || rows[0].OrganizationId != orgID ||
		rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != guid {
		t.Fatalf("audit rows = %+v, want one preflight-attributed success entry", rows)
	}

	failureIdx, savepointIdx, rollbackIdx, auditIdx := -1, -1, -1, -1
	for i, event := range recorder.events {
		if event == "event:attribution_query_failed" && failureIdx < 0 {
			failureIdx = i
		}
		if !strings.HasPrefix(event, "sql:") {
			continue
		}
		sql := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(event, "sql:")))
		if strings.HasPrefix(sql, "SAVEPOINT ") && savepointIdx < 0 {
			savepointIdx = i
		}
		if strings.HasPrefix(sql, "ROLLBACK TO SAVEPOINT ") && rollbackIdx < 0 {
			rollbackIdx = i
		}
		if strings.Contains(sql, "INSERT INTO `SERVER_AUDITS`") && strings.Contains(sql, "SUCCESS") && auditIdx < 0 {
			auditIdx = i
		}
	}
	if failureIdx < 0 {
		t.Fatalf("attribution failure did not run: %v", recorder.events)
	}
	if savepointIdx < 0 || rollbackIdx < 0 || !(savepointIdx < failureIdx && failureIdx < rollbackIdx) {
		t.Fatalf("savepoint sequence savepoint=%d failure=%d rollback=%d events=%v",
			savepointIdx, failureIdx, rollbackIdx, recorder.events)
	}
	if auditIdx < 0 || auditIdx < rollbackIdx {
		t.Fatalf("audit insert audit=%d rollback=%d events=%v", auditIdx, rollbackIdx, recorder.events)
	}
}

// findPeerLifecycleAuditRow returns the indexed server audit row for a peer
// deletion, failing the test when none exists.
func findPeerLifecycleAuditRow(t *testing.T, rows []model.ServerAudit, result string) (int, model.ServerAudit) {
	t.Helper()
	for i, row := range rows {
		if row.Action == model.ServerAuditActionPeerDelete && row.Result == result {
			return i, row
		}
	}
	t.Fatalf("no %s peer_delete audit row in %+v", result, rows)
	return -1, model.ServerAudit{}
}

func insertPeerLifecycleAuditRow(t *testing.T, db *gorm.DB, operator *model.User, peer *model.Peer, orgID uint, result, context string) {
	t.Helper()
	row := model.ServerAudit{
		OrganizationId: orgID,
		OperatorUserId: operator.Id,
		OperatorName:   operator.Username,
		Action:         model.ServerAuditActionPeerDelete,
		ObjectGuid:     peer.Guid,
		ObjectId:       peer.Id,
		Result:         result,
		Context:        context,
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("create peer_delete audit row: %v", err)
	}
}

func TestDeleteDeviceTombstoneRecoversMissingSuccessAudit(t *testing.T) {
	t.Run("retry writes one success audit without command", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		owner := f.createUser("recover-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		peer := orgScopePeer(f, "recover-device", 0x9b, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		commands := &fakePeerLifecycle{}
		usePeerLifecycle(t, commands)
		failServerAuditSuccessInserts(t, f.db)

		outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err == nil || !errors.Is(err, errServerAuditWrite) {
			t.Fatalf("initial audit failure = %+v, %v; want audit write error", outcome, err)
		}
		if outcome.Result != PeerDeleteResultUnknown || outcome.Reason != ServerAuditReasonAuditFailed {
			t.Fatalf("initial outcome = %+v, want unknown/audit_failed", outcome)
		}
		if rows := loadServerAuditRows(t, f.db); len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure {
			t.Fatalf("initial audit rows = %+v, want one failure marker", rows)
		}
		deletesBefore := len(commands.deleteCalls)
		if err := f.db.Exec("DROP TRIGGER block_server_audit_success").Error; err != nil {
			t.Fatalf("drop blocking trigger: %v", err)
		}

		outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
			t.Fatalf("recovery retry = %+v, %v; want deleted/already_gone success", outcome, err)
		}
		if len(commands.deleteCalls) != deletesBefore {
			t.Fatalf("recovery retry sent an HBBS command: %+v", commands.deleteCalls)
		}
		rows := loadServerAuditRows(t, f.db)
		if len(rows) != 2 {
			t.Fatalf("audit rows after recovery = %+v, want failure plus one success", rows)
		}
		_, success := findPeerLifecycleAuditRow(t, rows, model.ServerAuditResultSuccess)
		if success.OrganizationId != f.orgA.Id || success.ObjectGuid == nil || *success.ObjectGuid != *peer.Guid {
			t.Fatalf("recovered success audit = %+v, want org A with peer guid", success)
		}

		outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
			t.Fatalf("third retry = %+v, %v; want already_gone success", outcome, err)
		}
		if len(loadServerAuditRows(t, f.db)) != 2 || len(commands.deleteCalls) != deletesBefore {
			t.Fatalf("third retry duplicated audit or command: rows=%d calls=%d", len(loadServerAuditRows(t, f.db)), len(commands.deleteCalls))
		}
	})

	t.Run("recovery audit failure returns unknown", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		owner := f.createUser("recover-fail-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		peer := orgScopePeer(f, "recover-fail-device", 0x9c, func(p *model.Peer) {
			p.UserId = owner.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		usePeerLifecycle(t, &fakePeerLifecycle{})
		failServerAuditSuccessInserts(t, f.db)

		if _, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin); err == nil {
			t.Fatal("initial audit failure reported success")
		}
		outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err == nil || !errors.Is(err, errServerAuditWrite) {
			t.Fatalf("recovery with blocked audit = %+v, %v; want audit write error", outcome, err)
		}
		if outcome.Result != PeerDeleteResultUnknown || outcome.Reason != ServerAuditReasonAuditFailed {
			t.Fatalf("recovery failure outcome = %+v, want unknown/audit_failed", outcome)
		}
		if rows := loadServerAuditRows(t, f.db); len(rows) != 1 {
			t.Fatalf("recovery failure wrote audit rows: %+v", rows)
		}
	})
}

func TestDeleteDeviceTombstoneRecoveryUsesLatestAuditLifecycle(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("latest-audit-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	peer := orgScopePeer(f, "latest-audit-device", 0xa4, func(p *model.Peer) {
		p.UserId = owner.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	commands := &fakePeerLifecycle{}
	usePeerLifecycle(t, commands)

	// 1. First admin delete succeeds and writes S1.
	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != "" {
		t.Fatalf("first delete = %+v, %v; want deleted without reason", outcome, err)
	}
	firstRows := loadServerAuditRows(t, f.db)
	if len(firstRows) != 1 || firstRows[0].Action != model.ServerAuditActionPeerDelete ||
		firstRows[0].Result != model.ServerAuditResultSuccess ||
		firstRows[0].ObjectGuid == nil || *firstRows[0].ObjectGuid != *peer.Guid {
		t.Fatalf("first delete audits = %+v, want one success S1", firstRows)
	}
	s1Id := firstRows[0].Id

	// 2. HBBS re-registers the GUID and the production projection sync restores
	// the row from registration_gone to matched.
	report := runPeerSync(t, f.db, fakeRegistrationSource{registrations: []PeerRegistration{
		{Guid: *peer.Guid, Id: peer.Id, Uuid: projectionHexUuid(0xa4)},
	}})
	if report.Updated != 1 {
		t.Fatalf("sync report = %+v, want restored row updated", report)
	}
	if restored := loadPeer(t, f.db, peer.RowId); restored.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("restored peer = %+v, want matched", restored)
	}

	// 3. Second delete is confirmed, but its success-audit transaction fails and
	// the verified rollback reconciles the tombstone with failure marker F2.
	failServerAuditSuccessInserts(t, f.db)
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err == nil || !errors.Is(err, errServerAuditWrite) {
		t.Fatalf("second delete audit failure = %+v, %v; want audit write error", outcome, err)
	}
	if outcome.Result != PeerDeleteResultUnknown || outcome.Reason != ServerAuditReasonAuditFailed {
		t.Fatalf("second delete outcome = %+v, want unknown/audit_failed", outcome)
	}
	failedRows := loadServerAuditRows(t, f.db)
	if len(failedRows) != 2 || failedRows[0].Id != s1Id ||
		failedRows[0].Result != model.ServerAuditResultSuccess ||
		failedRows[1].Result != model.ServerAuditResultFailure ||
		!strings.Contains(failedRows[1].Context, "reason="+ServerAuditReasonAuditFailed) {
		t.Fatalf("audits after failed second delete = %+v, want S1 plus F2", failedRows)
	}
	if saved := loadPeer(t, f.db, peer.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone ||
		saved.UserId != owner.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("reconciled tombstone after failed audit = %+v", saved)
	}
	if err := f.db.Exec("DROP TRIGGER block_server_audit_success").Error; err != nil {
		t.Fatalf("drop blocking trigger: %v", err)
	}
	deletesBefore := len(commands.deleteCalls)
	getsBefore := len(commands.getCalls)

	// 4. Retry sees F2 as the latest relevant audit and recovers one new S2
	// without sending an HBBS command.
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
		t.Fatalf("recovery retry = %+v, %v; want deleted/already_gone", outcome, err)
	}
	if len(commands.deleteCalls) != deletesBefore || len(commands.getCalls) != getsBefore {
		t.Fatalf("recovery retry sent HBBS commands: delete=%d get=%d", len(commands.deleteCalls), len(commands.getCalls))
	}
	recoveredRows := loadServerAuditRows(t, f.db)
	if len(recoveredRows) != 3 {
		t.Fatalf("audits after recovery = %+v, want S1, F2 and one S2", recoveredRows)
	}
	var successes []model.ServerAudit
	for _, row := range recoveredRows {
		if row.Action == model.ServerAuditActionPeerDelete && row.Result == model.ServerAuditResultSuccess {
			successes = append(successes, row)
		}
	}
	if len(successes) != 2 || successes[0].Id != s1Id || successes[1].Id <= failedRows[1].Id ||
		successes[1].OrganizationId != f.orgA.Id ||
		successes[1].ObjectGuid == nil || *successes[1].ObjectGuid != *peer.Guid {
		t.Fatalf("success audits after recovery = %+v, want old S1 and new org A S2", successes)
	}

	// 5. A subsequent retry sees S2 as latest and writes no duplicate.
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
	if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
		t.Fatalf("third retry = %+v, %v; want already_gone", outcome, err)
	}
	if rows := loadServerAuditRows(t, f.db); len(rows) != 3 || len(commands.deleteCalls) != deletesBefore || len(commands.getCalls) != getsBefore {
		t.Fatalf("third retry changed state: audits=%d deletes=%d gets=%d", len(rows), len(commands.deleteCalls), len(commands.getCalls))
	}
}

func TestDeleteDeviceTombstoneRecoveryIgnoresNonLatestAndNotFoundAudit(t *testing.T) {
	type auditSpec struct{ result, context string }
	scenarios := []struct {
		name string
		rows []auditSpec
	}{
		{"older failure and unknown before newer success", []auditSpec{
			{model.ServerAuditResultFailure, "reason=" + ServerAuditReasonAuditFailed},
			{model.ServerAuditResultUnknown, "reason=" + ServerAuditReasonCommandUnconfirmed},
			{model.ServerAuditResultSuccess, ""},
		}},
		{"not_found failure after success", []auditSpec{
			{model.ServerAuditResultSuccess, ""},
			{model.ServerAuditResultFailure, "reason=" + ServerAuditReasonNotFound},
		}},
		{"not_found failure alone", []auditSpec{
			{model.ServerAuditResultFailure, "reason=" + ServerAuditReasonNotFound},
		}},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrgScopeFixture(t, true)
			owner := f.createUser("nonlatest-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
			peer := orgScopePeer(f, "nonlatest-device", 0xa5, func(p *model.Peer) {
				p.UserId = owner.Id
				p.GroupId = f.dgA.Id
				p.AssignmentState = model.PeerAssignmentStateVerified
				p.MatchState = model.PeerMatchStateRegistrationGone
				p.HbbsOnline = false
				p.LastHbbsSeen = 0
				p.HbbsStatus = nil
				p.HbbsStatusAt = 0
			})
			commands := &fakePeerLifecycle{}
			usePeerLifecycle(t, commands)
			for _, spec := range tc.rows {
				insertPeerLifecycleAuditRow(t, f.db, f.admin, peer, f.orgA.Id, spec.result, spec.context)
			}

			outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
			if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
				t.Fatalf("delete = %+v, %v; want deleted/already_gone", outcome, err)
			}
			if len(commands.deleteCalls) != 0 || len(commands.getCalls) != 0 {
				t.Fatalf("tombstone retry sent commands: delete=%d get=%d", len(commands.deleteCalls), len(commands.getCalls))
			}
			if rows := loadServerAuditRows(t, f.db); len(rows) != len(tc.rows) {
				t.Fatalf("audit rows = %+v, want no recovery row", rows)
			}
		})
	}
}

func TestDeleteDeviceConcurrentTombstoneRecoveryWritesOneSuccessAudit(t *testing.T) {
	f := newOrgScopeFixture(t, true)
	owner := f.createUser("recover-concurrent-owner", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
	peer := orgScopePeer(f, "recover-concurrent-device", 0x9f, func(p *model.Peer) {
		p.UserId = owner.Id
		p.GroupId = f.dgA.Id
		p.AssignmentState = model.PeerAssignmentStateVerified
	})
	usePeerLifecycle(t, &fakePeerLifecycle{})
	failServerAuditSuccessInserts(t, f.db)
	if outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin); err == nil || outcome.Result != PeerDeleteResultUnknown {
		t.Fatalf("initial blocked delete = %+v, %v; want unknown audit failure", outcome, err)
	}
	if err := f.db.Exec("DROP TRIGGER block_server_audit_success").Error; err != nil {
		t.Fatalf("drop blocking trigger: %v", err)
	}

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
		if got.err != nil || got.outcome.Result != PeerDeleteResultDeleted || got.outcome.Reason != ServerAuditReasonAlreadyGone {
			t.Fatalf("concurrent recovery[%d] = %+v, %v; want deleted/already_gone", i, got.outcome, got.err)
		}
	}
	if arrivals.Load() != 2 {
		t.Fatalf("recovery transaction attempts = %d, want 2", arrivals.Load())
	}
	rows := loadServerAuditRows(t, f.db)
	successes := 0
	for _, row := range rows {
		if row.Action == model.ServerAuditActionPeerDelete && row.Result == model.ServerAuditResultSuccess {
			successes++
		}
	}
	if len(rows) != 2 || successes != 1 {
		t.Fatalf("audit rows = %+v, want one failure marker and exactly one success", rows)
	}
}

func TestPeerLifecycleAttributionChangedFallbackAvoidsStaleOrganization(t *testing.T) {
	reassign := func(f *orgScopeFixture, rowId uint, ownerB *model.User) {
		if err := f.db.Model(&model.Peer{}).Where("row_id = ?", rowId).UpdateColumns(map[string]any{
			"user_id": ownerB.Id, "group_id": f.dgB.Id,
			"assignment_state": model.PeerAssignmentStateVerified,
		}).Error; err != nil {
			t.Errorf("reassign peer: %v", err)
		}
	}

	t.Run("status success uses server-level organization", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		ownerA := f.createUser("fallback-change-status-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		ownerB := f.createUser("fallback-change-status-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
		guid := projectionGuid(0x9d)
		peer := orgScopePeer(f, "fallback-change-status", 0x9d, func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		failing := false
		armPeerAttributionFailure(t, f.db, &failing)
		usePeerLifecycle(t, &hookPeerLifecycle{
			fakePeerLifecycle: &fakePeerLifecycle{
				statusResult: PeerMutationApplied,
				getResults: map[string]*PeerRegistration{
					guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0x9d), Status: 1},
				},
			},
			onStatus: func() {
				reassign(f, peer.RowId, ownerB)
				failing = true
			},
		})

		if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, f.admin); err != nil {
			t.Fatalf("SetHbbsStatus with changed attribution: %v", err)
		}
		rows := loadServerAuditRows(t, f.db)
		if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus ||
			rows[0].Result != model.ServerAuditResultSuccess || rows[0].OrganizationId != 0 ||
			rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != guid || rows[0].ObjectId != peer.Id {
			t.Fatalf("status success audit = %+v, want org 0 peer identity", rows)
		}
	})

	t.Run("delete success uses server-level organization", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		ownerA := f.createUser("fallback-change-delete-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		ownerB := f.createUser("fallback-change-delete-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
		peer := orgScopePeer(f, "fallback-change-delete", 0x9e, func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		failing := false
		armPeerAttributionFailure(t, f.db, &failing)
		usePeerLifecycle(t, &hookPeerLifecycle{
			fakePeerLifecycle: &fakePeerLifecycle{},
			onDelete: func() {
				reassign(f, peer.RowId, ownerB)
				failing = true
			},
		})

		outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err != nil || outcome.Result != PeerDeleteResultDeleted {
			t.Fatalf("DeleteDevice with changed attribution = %+v, %v", outcome, err)
		}
		rows := loadServerAuditRows(t, f.db)
		if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete ||
			rows[0].Result != model.ServerAuditResultSuccess || rows[0].OrganizationId != 0 ||
			rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != *peer.Guid || rows[0].ObjectId != peer.Id {
			t.Fatalf("delete success audit = %+v, want org 0 peer identity", rows)
		}
	})

	t.Run("unknown best effort uses requested-row fallback", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		ownerA := f.createUser("fallback-unknown-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		ownerB := f.createUser("fallback-unknown-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
		peer := orgScopePeer(f, "fallback-unknown", 0xa1, func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		failing := false
		armPeerAttributionFailure(t, f.db, &failing)
		usePeerLifecycle(t, &hookPeerLifecycle{
			fakePeerLifecycle: &fakePeerLifecycle{statusResult: PeerMutationServerError},
			onStatus: func() {
				reassign(f, peer.RowId, ownerB)
				failing = true
			},
		})

		if err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, f.admin); err == nil {
			t.Fatal("unconfirmed status succeeded")
		}
		rows := loadServerAuditRows(t, f.db)
		rowId := strconv.FormatUint(uint64(peer.RowId), 10)
		if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus ||
			rows[0].Result != model.ServerAuditResultUnknown || rows[0].OrganizationId != 0 ||
			rows[0].ObjectGuid != nil || rows[0].ObjectId != rowId ||
			!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonCommandUnconfirmed) {
			t.Fatalf("unknown best-effort audit = %+v, want org 0 requested-row fallback", rows)
		}
	})

	t.Run("failure best effort uses requested-row fallback", func(t *testing.T) {
		f := newOrgScopeFixture(t, true)
		ownerA := f.createUser("fallback-failure-a", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, f.groupA.Id)
		ownerB := f.createUser("fallback-failure-b", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, f.groupB.Id)
		peer := orgScopePeer(f, "fallback-failure", 0xa2, func(p *model.Peer) {
			p.UserId = ownerA.Id
			p.GroupId = f.dgA.Id
			p.AssignmentState = model.PeerAssignmentStateVerified
		})
		failing := false
		armPeerAttributionFailure(t, f.db, &failing)
		usePeerLifecycle(t, &hookPeerLifecycle{
			fakePeerLifecycle: &fakePeerLifecycle{},
			onDelete: func() {
				reassign(f, peer.RowId, ownerB)
				failing = true
			},
		})
		failServerAuditSuccessInserts(t, f.db)

		outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, f.admin)
		if err == nil || !errors.Is(err, errServerAuditWrite) || outcome.Result != PeerDeleteResultUnknown {
			t.Fatalf("delete audit failure = %+v, %v; want unknown audit error", outcome, err)
		}
		rows := loadServerAuditRows(t, f.db)
		rowId := strconv.FormatUint(uint64(peer.RowId), 10)
		if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerDelete ||
			rows[0].Result != model.ServerAuditResultFailure || rows[0].OrganizationId != 0 ||
			rows[0].ObjectGuid != nil || rows[0].ObjectId != rowId ||
			!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonAuditFailed) {
			t.Fatalf("failure best-effort audit = %+v, want org 0 requested-row fallback", rows)
		}
	})
}

func TestSetHbbsStatusConcurrentConfirmationIsNotOverwritten(t *testing.T) {
	cases := []struct {
		name      string
		offset    int64
		reconcile bool
	}{
		{"retry keeps newer timestamp", 60, false},
		{"retry keeps same-second timestamp", 0, false},
		{"reconcile keeps newer confirmation", 60, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := newPeerSessionTestDB(t)
			guid := projectionGuid(0xa3)
			peer := &model.Peer{
				Id: "status-race-device", Uuid: projectionBase64Uuid(0xa3), Guid: &guid,
				MatchState: model.PeerMatchStateMatched,
				HbbsStatus: statusPtr(0), HbbsStatusAt: 100,
			}
			mustCreatePeer(t, db, peer)
			usePeerLifecycle(t, &fakePeerLifecycle{
				statusResult: PeerMutationApplied,
				getResults: map[string]*PeerRegistration{
					guid: {Guid: guid, Id: peer.Id, Uuid: projectionHexUuid(0xa3), Status: 1},
				},
			})

			var capturedAt int64
			captured := false
			const captureName = "test:capture_status_confirmation_at"
			if err := db.Callback().Update().Before("gorm:update").Register(captureName, func(tx *gorm.DB) {
				if captured || tx.Statement.Table != "peers" {
					return
				}
				updates, ok := tx.Statement.Dest.(map[string]any)
				if !ok {
					return
				}
				if at, ok := updates["hbbs_status_at"].(int64); ok && at > 0 {
					capturedAt = at
					captured = true
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Callback().Update().Remove(captureName) })

			if tc.reconcile {
				failServerAuditSuccessInserts(t, db)
			} else {
				failedOnce := false
				const failName = "test:fail_first_status_audit"
				if err := db.Callback().Create().Before("gorm:create").Register(failName, func(tx *gorm.DB) {
					if !failedOnce && lockTestTable(tx) == "server_audits" {
						failedOnce = true
						_ = tx.AddError(errServerAuditWrite)
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Callback().Create().Remove(failName) })
			}

			previous := serverAuditTransaction
			attempts := 0
			var concurrentAt int64
			serverAuditTransaction = func(fn func(tx *gorm.DB) error) serverAuditTxResult {
				attempts++
				if attempts == 2 {
					if !captured {
						t.Error("first apply did not record its confirmation instant")
					} else {
						concurrentAt = capturedAt + tc.offset
						if err := DB.Model(&model.Peer{}).Where("row_id = ?", peer.RowId).UpdateColumns(map[string]any{
							"hbbs_status": 0, "hbbs_status_at": concurrentAt,
						}).Error; err != nil {
							t.Errorf("inject concurrent enable: %v", err)
						}
					}
				}
				return previous(fn)
			}
			t.Cleanup(func() { serverAuditTransaction = previous })

			err := AllService.PeerService.SetHbbsStatus(peer.RowId, 1, testOperator())
			if tc.reconcile {
				if err == nil || !errors.Is(err, errServerAuditWrite) {
					t.Fatalf("reconcile-path error = %v, want audit write error", err)
				}
			} else if err != nil {
				t.Fatalf("SetHbbsStatus with concurrent enable: %v", err)
			}
			if attempts != 2 || !captured || concurrentAt == 0 {
				t.Fatalf("attempts=%d captured=%v concurrentAt=%d, want a retried race", attempts, captured, concurrentAt)
			}
			saved := loadPeer(t, db, peer.RowId)
			if saved.HbbsStatus == nil || *saved.HbbsStatus != 0 || saved.HbbsStatusAt != concurrentAt {
				t.Fatalf("projection = %+v, want concurrent enable status 0 at %d", saved, concurrentAt)
			}
			if !tc.reconcile {
				rows := loadServerAuditRows(t, db)
				if len(rows) != 1 || rows[0].Action != model.ServerAuditActionPeerStatus ||
					rows[0].Result != model.ServerAuditResultSuccess ||
					!strings.Contains(rows[0].Context, "status=1") ||
					!strings.Contains(rows[0].Context, "projection=kept_newer") {
					t.Fatalf("audit rows = %+v, want applied command success with kept_newer marker", rows)
				}
			}
		})
	}
}
