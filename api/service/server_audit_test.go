package service

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"log/slog"

	"rustdesk-server/api/model"
)

// newServerAuditTestDB opens an isolated SQLite database for server-observed
// audit tests and wires the service package globals the instrumented paths use.
func newServerAuditTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "server-audit.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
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
	if err := db.AutoMigrate(
		&model.User{}, &model.UserToken{}, &model.MFAChallenge{}, &model.UserThird{},
		&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{},
		&model.Peer{}, &model.ServerAudit{}, &model.DeviceGroupGrant{},
	); err != nil {
		t.Fatalf("migrate server audit tables: %v", err)
	}
	previousDB, previousServices, previousLogger := DB, AllService, Logger
	logger := slog.New(slog.DiscardHandler)
	DB = db
	Logger = logger
	AllService = &Service{
		PeerService:        &PeerService{},
		UserService:        &UserService{},
		ServerAuditService: &ServerAuditService{},
	}
	t.Cleanup(func() { DB, AllService, Logger = previousDB, previousServices, previousLogger })
	return db
}

// failServerAuditSuccessInserts makes success audit inserts fail, so an
// instrumented mutation's transaction must roll back while its post-rollback
// failure entry can still be written.
func failServerAuditSuccessInserts(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.Exec(`CREATE TRIGGER block_server_audit_success BEFORE INSERT ON server_audits
		WHEN NEW.result = 'success'
		BEGIN SELECT RAISE(ABORT, 'server audit success insert blocked'); END`).Error; err != nil {
		t.Fatalf("create blocking trigger: %v", err)
	}
}

// traceMutationBeforeAudit records delete or update statements on table and
// audit inserts in execution order. The trace lives in Go memory, so the
// rollback cannot erase it: it proves the audited mutation ran before the audit
// write failed.
func traceMutationBeforeAudit(t *testing.T, db *gorm.DB, table string) func() {
	t.Helper()
	var events []string
	deleteName := "test:trace_delete:" + table
	updateName := "test:trace_update:" + table
	createName := "test:trace_audit_create"
	if err := db.Callback().Delete().After("gorm:delete").Register(deleteName, func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == table {
			events = append(events, "delete")
		}
	}); err != nil {
		t.Fatalf("register delete trace: %v", err)
	}
	if err := db.Callback().Update().After("gorm:update").Register(updateName, func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == table {
			events = append(events, "update")
		}
	}); err != nil {
		t.Fatalf("register update trace: %v", err)
	}
	if err := db.Callback().Create().Before("gorm:create").Register(createName, func(tx *gorm.DB) {
		if tx.Statement.Schema != nil && tx.Statement.Schema.Table == "server_audits" {
			events = append(events, "audit")
		}
	}); err != nil {
		t.Fatalf("register audit trace: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Callback().Delete().Remove(deleteName)
		_ = db.Callback().Update().Remove(updateName)
		_ = db.Callback().Create().Remove(createName)
	})
	return func() {
		t.Helper()
		mutated := false
		for _, event := range events {
			if event == "delete" || event == "update" {
				mutated = true
			}
			if event == "audit" && mutated {
				return
			}
		}
		t.Fatalf("no %s mutation ran before the audit write: events = %v", table, events)
	}
}

// injectLostCommit replaces the transaction runner with one that commits the
// real transaction but reports a commit error: the state where the commit
// acknowledgement was lost after the database applied it.
func injectLostCommit(t *testing.T) {
	t.Helper()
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
	t.Cleanup(func() { serverAuditTransaction = previous })
}

func setServerAuditCreatedAt(t *testing.T, db *gorm.DB, id uint, at time.Time) {
	t.Helper()
	if err := db.Model(&model.ServerAudit{}).Where("id = ?", id).UpdateColumn("created_at", at).Error; err != nil {
		t.Fatalf("set created_at: %v", err)
	}
}

func loadServerAuditRows(t *testing.T, db *gorm.DB) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := db.Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("load server audit rows: %v", err)
	}
	return rows
}

func serverAuditIds(rows []*model.ServerAudit) []uint {
	ids := make([]uint, len(rows))
	for i, row := range rows {
		ids[i] = row.Id
	}
	return ids
}

func TestServerAuditRecordListFilterSortPaginate(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"}
	guidA := projectionGuid(0xa1)
	guidB := projectionGuid(0xb2)
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	entries := []struct {
		operator *model.User
		action   string
		objectId string
		result   string
		guid     *string
	}{
		{operator, model.ServerAuditActionPeerDelete, "device-a", model.ServerAuditResultSuccess, auditGuidPtr(guidA)},
		{operator, model.ServerAuditActionPeerDelete, "device-b", model.ServerAuditResultFailure, auditGuidPtr(guidB)},
		{operator, model.ServerAuditActionUserDelete, "42", model.ServerAuditResultSuccess, nil},
		{nil, model.ServerAuditActionMySessionRevoke, "device-a", model.ServerAuditResultSuccess, auditGuidPtr(guidA)},
		{nil, model.ServerAuditActionPeerDelete, "device-c", model.ServerAuditResultPartial, nil},
	}
	for i, e := range entries {
		if err := (&ServerAuditService{}).Record(ServerAuditEntry{
			Operator: e.operator, Action: e.action, ObjectGuid: e.guid,
			ObjectId: e.objectId, Result: e.result,
		}); err != nil {
			t.Fatalf("record entry %d: %v", i, err)
		}
		var row model.ServerAudit
		if err := db.Order("id DESC").First(&row).Error; err != nil {
			t.Fatalf("load entry %d: %v", i, err)
		}
		setServerAuditCreatedAt(t, db, row.Id, base.Add(time.Duration(i)*time.Minute))
	}

	systemId := uint(0)
	operatorId := operator.Id
	for _, test := range []struct {
		name   string
		filter ServerAuditFilter
		want   int64
	}{
		{"no filter", ServerAuditFilter{}, 5},
		{"operator", ServerAuditFilter{OperatorUserId: &operatorId}, 3},
		{"system operator", ServerAuditFilter{OperatorUserId: &systemId}, 2},
		{"action", ServerAuditFilter{Action: model.ServerAuditActionPeerDelete}, 3},
		{"object guid", ServerAuditFilter{ObjectGuid: guidA}, 2},
		{"object id like", ServerAuditFilter{ObjectId: "device"}, 4},
		{"result", ServerAuditFilter{Result: model.ServerAuditResultFailure}, 1},
		{"created range", ServerAuditFilter{
			CreatedFrom: base.Add(time.Minute), CreatedTo: base.Add(3 * time.Minute),
		}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			res, err := (&ServerAuditService{}).ListChecked(1, 10, test.filter)
			if err != nil {
				t.Fatalf("ListChecked() error = %v", err)
			}
			if res.Total != test.want || int64(len(res.ServerAudits)) != test.want {
				t.Fatalf("rows = %d (total %d), want %d", len(res.ServerAudits), res.Total, test.want)
			}
		})
	}

	desc, err := (&ServerAuditService{}).ListChecked(1, 10, ServerAuditFilter{})
	if err != nil {
		t.Fatalf("default list: %v", err)
	}
	for i, row := range desc.ServerAudits {
		wantId := desc.ServerAudits[0].Id - uint(i)
		if row.Id != wantId {
			t.Fatalf("default order ids = %v, want newest first", serverAuditIds(desc.ServerAudits))
		}
	}
	asc, err := (&ServerAuditService{}).ListChecked(1, 10, ServerAuditFilter{SortOrder: "asc"})
	if err != nil {
		t.Fatalf("asc list: %v", err)
	}
	for i := 1; i < len(asc.ServerAudits); i++ {
		if asc.ServerAudits[i-1].Id > asc.ServerAudits[i].Id {
			t.Fatalf("asc order ids = %v", serverAuditIds(asc.ServerAudits))
		}
	}
	page, err := (&ServerAuditService{}).ListChecked(2, 2, ServerAuditFilter{})
	if err != nil {
		t.Fatalf("paginated list: %v", err)
	}
	if page.Total != 5 || len(page.ServerAudits) != 2 || page.ServerAudits[0].Id != desc.ServerAudits[2].Id {
		t.Fatalf("page 2 = %v (total %d)", serverAuditIds(page.ServerAudits), page.Total)
	}
	if _, err := (&ServerAuditService{}).ListChecked(1, 10, ServerAuditFilter{SortOrder: "sideways"}); err == nil {
		t.Fatal("unsupported sort_order accepted")
	}
}

func TestServerAuditDeleteAndBatchDelete(t *testing.T) {
	db := newServerAuditTestDB(t)
	for i := 0; i < 3; i++ {
		if err := (&ServerAuditService{}).Record(ServerAuditEntry{
			Action: model.ServerAuditActionPeerDelete, ObjectId: "device", Result: model.ServerAuditResultSuccess,
		}); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	rows := loadServerAuditRows(t, db)
	if err := (&ServerAuditService{}).Delete(rows[0].Id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := (&ServerAuditService{}).BatchDelete([]uint{rows[1].Id, rows[2].Id}); err != nil {
		t.Fatalf("batch delete: %v", err)
	}
	if count := countAuditRows(t, db, &model.ServerAudit{}); count != 0 {
		t.Fatalf("rows after deletion = %d, want 0", count)
	}
	if err := (&ServerAuditService{}).Delete(rows[0].Id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("delete of a missing row error = %v, want record not found", err)
	}
	if err := (&ServerAuditService{}).BatchDelete(nil); err != nil {
		t.Fatalf("empty batch delete: %v", err)
	}
}

func TestServerAuditRecordBoundsAndNormalizesIdentity(t *testing.T) {
	db := newServerAuditTestDB(t)
	if err := (&ServerAuditService{}).Record(ServerAuditEntry{
		Action:     model.ServerAuditActionPeerDelete,
		ObjectGuid: auditGuidPtr("NOT-A-GUID"),
		ObjectId:   strings.Repeat("x", serverAuditObjectIdMaxBytes+20) + "\n",
		Result:     model.ServerAuditResultSuccess,
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].ObjectGuid != nil {
		t.Fatalf("object guid = %q, want NULL for a non-canonical value", *rows[0].ObjectGuid)
	}
	if len(rows[0].ObjectId) != serverAuditObjectIdMaxBytes {
		t.Fatalf("object id length = %d, want the column bound %d", len(rows[0].ObjectId), serverAuditObjectIdMaxBytes)
	}
	if strings.ContainsAny(rows[0].ObjectId, "\n") {
		t.Fatal("object id kept a control character")
	}

	guid := projectionGuid(0xcc)
	if err := (&ServerAuditService{}).Record(ServerAuditEntry{
		Action: model.ServerAuditActionPeerDelete, ObjectGuid: auditGuidPtr(strings.ToUpper(guid)),
		Result: model.ServerAuditResultSuccess,
	}); err != nil {
		t.Fatalf("record uppercase guid: %v", err)
	}
	rows = loadServerAuditRows(t, db)
	if rows[1].ObjectGuid == nil || *rows[1].ObjectGuid != guid {
		t.Fatalf("object guid = %v, want canonical %q", rows[1].ObjectGuid, guid)
	}
}

func TestServerAuditRecordRejectsUnknownVocabulary(t *testing.T) {
	db := newServerAuditTestDB(t)
	for name, entry := range map[string]ServerAuditEntry{
		"unknown result": {Action: model.ServerAuditActionPeerDelete, Result: "maybe"},
		"empty result":   {Action: model.ServerAuditActionPeerDelete},
		"bad action":     {Action: "Peer Delete", Result: model.ServerAuditResultSuccess},
		"empty action":   {Result: model.ServerAuditResultSuccess},
	} {
		t.Run(name, func(t *testing.T) {
			if err := (&ServerAuditService{}).Record(entry); err == nil {
				t.Fatal("invalid entry accepted")
			}
		})
	}
	if count := countAuditRows(t, db, &model.ServerAudit{}); count != 0 {
		t.Fatalf("invalid entries wrote %d row(s)", count)
	}
}

func TestPeerDeleteDeviceRecordsServerObservedEntry(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"}
	guid := projectionGuid(0xd1)
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(80), Guid: auditGuidPtr(guid),
		MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &fakePeerLifecycle{})

	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, operator)
	if err != nil || outcome.Result != PeerDeleteResultDeleted {
		t.Fatalf("delete device = %+v, %v; want deleted, nil", outcome, err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want one entry", len(rows))
	}
	row := rows[0]
	if row.Action != model.ServerAuditActionPeerDelete || row.Result != model.ServerAuditResultSuccess ||
		row.OperatorUserId != operator.Id || row.OperatorName != operator.Username ||
		row.ObjectGuid == nil || *row.ObjectGuid != guid || row.ObjectId != "device-1" {
		t.Fatalf("entry = %+v", row)
	}

	// Deleting the already reconciled row is an idempotent success: it must
	// not append a second entry.
	outcome, err = AllService.PeerService.DeleteDevice(peer.RowId, operator)
	if err != nil || outcome.Result != PeerDeleteResultDeleted || outcome.Reason != ServerAuditReasonAlreadyGone {
		t.Fatalf("second delete device = %+v, %v; want already_gone success", outcome, err)
	}
	if rows = loadServerAuditRows(t, db); len(rows) != 1 {
		t.Fatalf("idempotent retry duplicated the entry: %+v", rows)
	}
}

func TestPeerBatchDeleteDevicesRecordsOneEntryPerRequestedRow(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"}
	firstGuid, secondGuid := projectionGuid(0xd2), projectionGuid(0xd3)
	first := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(81), Guid: auditGuidPtr(firstGuid),
		MatchState: model.PeerMatchStateMatched,
	}
	second := &model.Peer{
		Id: "device-2", Uuid: projectionBase64Uuid(82), Guid: auditGuidPtr(secondGuid),
		MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, first)
	mustCreatePeer(t, db, second)
	usePeerLifecycle(t, &fakePeerLifecycle{})

	outcomes := AllService.PeerService.BatchDeleteDevices([]uint{first.RowId, second.RowId, 9999, first.RowId}, operator)
	if len(outcomes) != 3 {
		t.Fatalf("outcomes = %+v, want one per unique requested row", outcomes)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want one per requested row", len(rows))
	}
	byObject := make(map[string]model.ServerAudit, len(rows))
	for _, row := range rows {
		byObject[row.ObjectId] = row
	}
	for _, id := range []string{"device-1", "device-2"} {
		if row, ok := byObject[id]; !ok || row.Result != model.ServerAuditResultSuccess ||
			row.Action != model.ServerAuditActionPeerDelete || row.OperatorUserId != operator.Id {
			t.Fatalf("entry for %s = %+v", id, row)
		}
	}
	if row, ok := byObject["9999"]; !ok || row.Result != model.ServerAuditResultFailure ||
		!strings.Contains(row.Context, "reason="+ServerAuditReasonNotFound) {
		t.Fatalf("entry for the missing row = %+v", byObject["9999"])
	}
}

func TestMySessionRevokeRecordsRevokedCount(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"}
	guid := projectionGuid(0xe1)
	peer := &model.Peer{Id: "device-1", Uuid: projectionBase64Uuid(83), Guid: auditGuidPtr(guid), UserId: 1}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, 1, "token-base64", projectionBase64Uuid(83))
	createTestToken(t, db, 1, "token-hex", projectionHexUuid(83))
	createTestToken(t, db, 1, "token-other-device", projectionBase64Uuid(84))

	revoked, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId, operator)
	if err != nil || revoked != 2 {
		t.Fatalf("revoke = %d, %v; want 2, nil", revoked, err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want one entry", len(rows))
	}
	row := rows[0]
	if row.Action != model.ServerAuditActionMySessionRevoke || row.Result != model.ServerAuditResultSuccess ||
		row.OperatorUserId != operator.Id || row.OperatorName != operator.Username ||
		row.ObjectGuid == nil || *row.ObjectGuid != guid || row.ObjectId != "device-1" ||
		row.Context != "revoked=2" {
		t.Fatalf("entry = %+v", row)
	}
}

func TestMySessionRevokeBatchRecordsOneEntryPerRow(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"}
	first := &model.Peer{Id: "device-1", Uuid: projectionBase64Uuid(85), UserId: 1}
	second := &model.Peer{Id: "device-2", Uuid: projectionBase64Uuid(86), UserId: 1}
	mustCreatePeer(t, db, first)
	mustCreatePeer(t, db, second)
	createTestToken(t, db, 1, "token-first", projectionBase64Uuid(85))
	createTestToken(t, db, 1, "token-second", projectionBase64Uuid(86))

	revoked, err := AllService.PeerService.RevokeUserDeviceSessionsBatch([]uint{first.RowId, second.RowId, first.RowId}, operator)
	if err != nil || revoked != 2 {
		t.Fatalf("batch revoke = %d, %v; want 2, nil", revoked, err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want one per device row", len(rows))
	}
	for _, row := range rows {
		if row.Action != model.ServerAuditActionMySessionRevoke || row.Result != model.ServerAuditResultSuccess ||
			row.Context != "revoked=1" {
			t.Fatalf("entry = %+v", row)
		}
	}
}

func TestUserDeleteRecordsClearedAssignments(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"}
	target := &model.User{Username: "target"}
	if err := db.Create(target).Error; err != nil {
		t.Fatalf("create target: %v", err)
	}
	for i := 0; i < 2; i++ {
		mustCreatePeer(t, db, &model.Peer{
			Id: "device", Uuid: projectionBase64Uuid(byte(87 + i)), UserId: target.Id,
			AssignmentState: model.PeerAssignmentStateNone,
		})
	}
	if err := AllService.UserService.Delete(target, operator); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want one entry", len(rows))
	}
	row := rows[0]
	if row.Action != model.ServerAuditActionUserDelete || row.Result != model.ServerAuditResultSuccess ||
		row.OperatorUserId != operator.Id || row.OperatorName != operator.Username ||
		row.ObjectGuid != nil || row.ObjectId != "1" || row.Context != "cleared_assignments=2" {
		t.Fatalf("entry = %+v", row)
	}
}

func TestPeerDeleteDeviceAuditFailureReconcilesProjection(t *testing.T) {
	db := newServerAuditTestDB(t)
	guid := projectionGuid(0xd4)
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(90), Guid: auditGuidPtr(guid),
		MatchState: model.PeerMatchStateMatched, UserId: 5,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &fakePeerLifecycle{})
	mutationRan := traceMutationBeforeAudit(t, db, "peers")
	failServerAuditSuccessInserts(t, db)

	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"})
	if err == nil || !errors.Is(err, errServerAuditWrite) {
		t.Fatalf("delete device error = %v, want audit write failure", err)
	}
	if outcome.Result != PeerDeleteResultUnknown || outcome.Reason != ServerAuditReasonAuditFailed {
		t.Fatalf("outcome = %+v, want unknown/audit_failed", outcome)
	}
	mutationRan()
	saved := loadPeer(t, db, peer.RowId)
	if saved.MatchState != model.PeerMatchStateRegistrationGone || saved.UserId != 0 ||
		saved.GroupId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("confirmed delete projection was not reconciled: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonAuditFailed) {
		t.Fatalf("post-reconcile entries = %+v, want one audit_failed failure", rows)
	}
}

func TestPeerBatchDeleteDevicesAuditFailureReconcilesProjection(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"}
	first := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(94), Guid: auditGuidPtr(projectionGuid(0xd5)),
		MatchState: model.PeerMatchStateMatched,
	}
	second := &model.Peer{
		Id: "device-2", Uuid: projectionBase64Uuid(95), Guid: auditGuidPtr(projectionGuid(0xd6)),
		MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, first)
	mustCreatePeer(t, db, second)
	usePeerLifecycle(t, &fakePeerLifecycle{})
	mutationRan := traceMutationBeforeAudit(t, db, "peers")
	failServerAuditSuccessInserts(t, db)

	outcomes := AllService.PeerService.BatchDeleteDevices([]uint{first.RowId, second.RowId, first.RowId}, operator)
	if len(outcomes) != 2 {
		t.Fatalf("outcomes = %+v, want one per unique row", outcomes)
	}
	for _, outcome := range outcomes {
		if outcome.Result != PeerDeleteResultUnknown || outcome.Reason != ServerAuditReasonAuditFailed {
			t.Fatalf("outcome = %+v, want unknown/audit_failed", outcome)
		}
	}
	mutationRan()
	for _, peer := range []*model.Peer{first, second} {
		if saved := loadPeer(t, db, peer.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone {
			t.Fatalf("confirmed delete row %d was not reconciled: %+v", peer.RowId, saved)
		}
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("post-reconcile entries = %d, want one per unique requested row: %+v", len(rows), rows)
	}
	for _, row := range rows {
		if row.Result != model.ServerAuditResultFailure ||
			!strings.Contains(row.Context, "reason="+ServerAuditReasonAuditFailed) {
			t.Fatalf("post-reconcile entry = %+v, want an audit_failed failure", row)
		}
	}
}

func TestMySessionRevokeRollsBackWhenAuditFails(t *testing.T) {
	db := newServerAuditTestDB(t)
	guid := projectionGuid(0xe2)
	peer := &model.Peer{Id: "device-1", Uuid: projectionBase64Uuid(91), Guid: &guid, UserId: 1}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, 1, "token-a", peer.Uuid)
	mutationRan := traceMutationBeforeAudit(t, db, "user_tokens")
	failServerAuditSuccessInserts(t, db)

	_, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId, &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"})
	if !errors.Is(err, errServerAuditWrite) {
		t.Fatalf("revoke error = %v, want the audit write error", err)
	}
	mutationRan()
	if count := countAuditRows(t, db, &model.UserToken{}); count != 1 {
		t.Fatalf("token rows = %d, want the revoke rolled back", count)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonAuditFailed) {
		t.Fatalf("post-rollback entries = %+v, want one verified audit_failed failure", rows)
	}
	// The post-rollback entry keeps the identity read before the rollback.
	if rows[0].ObjectGuid == nil || *rows[0].ObjectGuid != guid || rows[0].ObjectId != peer.Id {
		t.Fatalf("post-rollback entry lost the known identity: %+v", rows[0])
	}
}

func TestUserDeleteRollsBackWhenAuditFails(t *testing.T) {
	db := newServerAuditTestDB(t)
	target := &model.User{Username: "target"}
	if err := db.Create(target).Error; err != nil {
		t.Fatalf("create target: %v", err)
	}
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(92), UserId: target.Id,
		AssignmentState: model.PeerAssignmentStateNone,
	}
	mustCreatePeer(t, db, peer)
	mutationRan := traceMutationBeforeAudit(t, db, "users")
	failServerAuditSuccessInserts(t, db)

	err := AllService.UserService.Delete(target, nil)
	if !errors.Is(err, errServerAuditWrite) {
		t.Fatalf("account delete error = %v, want the audit write error", err)
	}
	mutationRan()
	if AllService.UserService.InfoById(target.Id).Id == 0 {
		t.Fatal("account was deleted although its audit entry failed")
	}
	if saved := loadPeer(t, db, peer.RowId); saved.UserId != target.Id {
		t.Fatalf("assignment clear was not rolled back: %+v", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 1 || rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "reason="+ServerAuditReasonAuditFailed) {
		t.Fatalf("post-rollback entries = %+v, want one verified audit_failed failure", rows)
	}
}

func TestPeerDeleteDeviceCommitUnconfirmedRecordsUnknown(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 7}, Username: "admin"}
	peer := &model.Peer{
		Id: "device-1", Uuid: projectionBase64Uuid(96), Guid: auditGuidPtr(projectionGuid(0xd7)),
		MatchState: model.PeerMatchStateMatched,
	}
	mustCreatePeer(t, db, peer)
	usePeerLifecycle(t, &fakePeerLifecycle{})
	injectLostCommit(t)

	outcome, err := AllService.PeerService.DeleteDevice(peer.RowId, operator)
	if err == nil {
		t.Fatal("a lost commit acknowledgement was reported as success")
	}
	if outcome.Result != PeerDeleteResultUnknown {
		t.Fatalf("outcome = %+v, want unknown", outcome)
	}
	// The injected runner committed the reconciliation, so the row is gone
	// from the catalog even though the outcome is unknown.
	if saved := loadPeer(t, db, peer.RowId); saved.MatchState != model.PeerMatchStateRegistrationGone {
		t.Fatalf("row = %+v; the injected transaction committed the reconcile", saved)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want the committed success entry and one unknown entry: %+v", len(rows), rows)
	}
	if rows[0].Result != model.ServerAuditResultSuccess {
		t.Fatalf("in-transaction entry = %+v, want success", rows[0])
	}
	if rows[1].Result != model.ServerAuditResultUnknown ||
		!strings.Contains(rows[1].Context, "reason="+ServerAuditReasonCommitUnconfirmed) {
		t.Fatalf("post-commit entry = %+v, want unknown/%s", rows[1], ServerAuditReasonCommitUnconfirmed)
	}
}

func TestMySessionRevokeCommitUnconfirmedRecordsUnknown(t *testing.T) {
	db := newServerAuditTestDB(t)
	operator := &model.User{IdModel: model.IdModel{Id: 1}, Username: "owner"}
	peer := &model.Peer{Id: "device-1", Uuid: projectionBase64Uuid(97), UserId: 1}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, 1, "token-a", peer.Uuid)
	injectLostCommit(t)

	if _, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId, operator); err == nil {
		t.Fatal("a lost commit acknowledgement was reported as success")
	}
	if count := countAuditRows(t, db, &model.UserToken{}); count != 0 {
		t.Fatalf("token rows = %d; the injected transaction committed the revoke", count)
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

func TestServerAuditFailedEntryClassification(t *testing.T) {
	entry := ServerAuditEntry{Action: model.ServerAuditActionPeerDelete, ObjectId: "1"}
	commitErr := errors.New("commit acknowledgement lost")
	closureErr := errors.New("mutation failed")
	for _, test := range []struct {
		name             string
		outcome          serverAuditTxResult
		rollbackVerified bool
		wantResult       string
		wantReason       string
	}{
		{
			"commit unconfirmed", serverAuditTxResult{closureRan: true, txErr: commitErr},
			false, model.ServerAuditResultUnknown, ServerAuditReasonCommitUnconfirmed,
		},
		{
			"verified rollback", serverAuditTxResult{closureRan: true, closureErr: errServerAuditWrite, txErr: errServerAuditWrite},
			true, model.ServerAuditResultFailure, ServerAuditReasonAuditFailed,
		},
		{
			"unverified rollback", serverAuditTxResult{closureRan: true, closureErr: closureErr, txErr: closureErr},
			false, model.ServerAuditResultUnknown, ServerAuditReasonRollbackUnconfirmed,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := serverAuditFailedEntry(entry, test.outcome, serverAuditFailureReason(test.outcome.closureErr), test.rollbackVerified)
			if got.Result != test.wantResult || got.Context.String() != "reason="+test.wantReason {
				t.Fatalf("entry = %+v, want result %s with reason=%s", got, test.wantResult, test.wantReason)
			}
		})
	}
}

func TestServerAuditContextNeverCarriesSecrets(t *testing.T) {
	db := newServerAuditTestDB(t)
	const sessionToken = "secret-session-token"
	const passwordHash = "secret-password-hash"
	target := &model.User{Username: "target", Password: passwordHash}
	if err := db.Create(target).Error; err != nil {
		t.Fatalf("create target: %v", err)
	}
	peer := &model.Peer{Id: "device-1", Uuid: projectionBase64Uuid(93), UserId: target.Id}
	mustCreatePeer(t, db, peer)
	createTestToken(t, db, target.Id, sessionToken, peer.Uuid)

	operator := &model.User{IdModel: model.IdModel{Id: target.Id}, Username: "target"}
	if _, err := AllService.PeerService.RevokeUserDeviceSessions(peer.RowId, operator); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := AllService.UserService.Delete(target, operator); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	rows := loadServerAuditRows(t, db)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want two entries", len(rows))
	}
	for _, row := range rows {
		if row.Context == "" {
			t.Fatalf("entry %d has no context: %+v", row.Id, row)
		}
		for _, secret := range []string{sessionToken, passwordHash} {
			if strings.Contains(row.Context, secret) {
				t.Fatalf("context leaked a secret: %+v", row)
			}
		}
	}
}
