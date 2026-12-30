package service

import (
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/model"
)

// newAuditTestDB opens an isolated SQLite database for audit tests and wires
// the service package globals the write paths read.
func newAuditTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "audit.db")+"?_txlock=immediate&_busy_timeout=5000"),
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
	if err := db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}, &model.Peer{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
	previousDB, previousLogger := DB, Logger
	logger := slog.New(slog.DiscardHandler)
	DB = db
	Logger = logger
	t.Cleanup(func() { DB, Logger = previousDB, previousLogger })
	return db
}

func auditGuidPtr(guid string) *string {
	return &guid
}

func countAuditRows(t *testing.T, db *gorm.DB, value any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(value).Count(&count).Error; err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	return count
}

func TestRecordAuditConnNewStoresDedupKeyOnce(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x21)
	event := func(fromPeer string) *model.AuditConn {
		return &model.AuditConn{
			Action: model.AuditActionNew, ConnId: 7, PeerId: "100", Uuid: "uuid-a",
			FromPeer: fromPeer, FromName: "name", SessionId: "42", Type: 2,
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
			Nonce: "nonce-1", ConnAuditRef: "ref-1",
		}
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(event("first")); err != nil {
		t.Fatalf("record first event: %v", err)
	}
	if err := audits.RecordAuditConn(event("second")); err != nil {
		t.Fatalf("record duplicate event: %v", err)
	}
	if count := countAuditRows(t, db, &model.AuditConn{}); count != 1 {
		t.Fatalf("conn rows = %d, want one idempotent insert", count)
	}
	var stored model.AuditConn
	if err := db.First(&stored).Error; err != nil {
		t.Fatalf("load stored event: %v", err)
	}
	if stored.RegistrationGuid == nil || *stored.RegistrationGuid != guid ||
		stored.Source != model.AuditSourceClient || stored.Nonce != "nonce-1" ||
		stored.ConnAuditRef != "ref-1" || stored.FromPeer != "first" {
		t.Fatalf("stored event = %+v", stored)
	}
	if stored.DedupKey == nil || *stored.DedupKey != guid+":7:nonce-1" {
		t.Fatalf("dedup key = %v, want %q", stored.DedupKey, guid+":7:nonce-1")
	}
}

func TestRecordAuditConnWithoutNonceHasNoDedupKey(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x22)
	audits := &AuditService{}
	for i := 0; i < 2; i++ {
		if err := audits.RecordAuditConn(&model.AuditConn{
			Action: model.AuditActionNew, ConnId: 7, Uuid: "uuid-a",
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
		}); err != nil {
			t.Fatalf("record event %d: %v", i, err)
		}
	}
	var rows []model.AuditConn
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load events: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("conn rows = %d, want two undeduplicated events", len(rows))
	}
	for _, row := range rows {
		if row.DedupKey != nil {
			t.Fatalf("dedup key = %v, want NULL without a nonce", row.DedupKey)
		}
	}
}

func TestRecordAuditConnCloseAndUpdateAreRegistrationScoped(t *testing.T) {
	db := newAuditTestDB(t)
	firstGuid := projectionGuid(0x23)
	secondGuid := projectionGuid(0x24)
	first := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 9, Uuid: "shared-uuid",
		FromPeer: "first-from", RegistrationGuid: auditGuidPtr(firstGuid),
		Source: model.AuditSourceClient,
	}
	second := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 9, Uuid: "shared-uuid",
		FromPeer: "second-from", RegistrationGuid: auditGuidPtr(secondGuid),
		Source: model.AuditSourceClient,
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(first); err != nil {
		t.Fatalf("record first: %v", err)
	}
	if err := audits.RecordAuditConn(second); err != nil {
		t.Fatalf("record second: %v", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 9, Uuid: "shared-uuid", FromName: "renamed",
		RegistrationGuid: auditGuidPtr(secondGuid),
	}); err != nil {
		t.Fatalf("update second: %v", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 9, Uuid: "shared-uuid",
		RegistrationGuid: auditGuidPtr(secondGuid),
	}); err != nil {
		t.Fatalf("close second: %v", err)
	}

	var storedFirst, storedSecond model.AuditConn
	if err := db.First(&storedFirst, first.Id).Error; err != nil {
		t.Fatalf("load first: %v", err)
	}
	if err := db.First(&storedSecond, second.Id).Error; err != nil {
		t.Fatalf("load second: %v", err)
	}
	if storedFirst.CloseTime != 0 || storedFirst.FromName != "" {
		t.Fatalf("first registration was cross-updated: %+v", storedFirst)
	}
	if storedSecond.CloseTime == 0 || storedSecond.FromName != "renamed" {
		t.Fatalf("second registration was not updated: %+v", storedSecond)
	}
}

func TestRecordAuditConnCloseOfClosedRowIsNoMatch(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x25)
	row := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 3, Uuid: "uuid-c",
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
		CloseTime: 111,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed closed row: %v", err)
	}
	err := (&AuditService{}).RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 3, Uuid: "uuid-c",
		RegistrationGuid: auditGuidPtr(guid),
	})
	if !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("close of a closed row error = %v, want ErrAuditNoMatch", err)
	}
	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.CloseTime != 111 {
		t.Fatalf("close_time = %d, want the first close instant 111", stored.CloseTime)
	}
}

func TestRecordAuditConnWrongUuidIsNoMatch(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x26)
	row := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 4, Uuid: "uuid-real", FromPeer: "kept",
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed row: %v", err)
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 4, Uuid: "uuid-other",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("close with wrong uuid error = %v, want ErrAuditNoMatch", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 4, Uuid: "uuid-other", FromPeer: "clobber",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("update with wrong uuid error = %v, want ErrAuditNoMatch", err)
	}
	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.CloseTime != 0 || stored.FromPeer != "kept" {
		t.Fatalf("row changed by a mismatched uuid: %+v", stored)
	}
}

func TestRecordAuditConnAmbiguousMatchIsNoop(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x27)
	for i := 0; i < 2; i++ {
		if err := db.Create(&model.AuditConn{
			Action: model.AuditActionNew, ConnId: 5, Uuid: "uuid-dup",
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
		}).Error; err != nil {
			t.Fatalf("seed ambiguous row %d: %v", i, err)
		}
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 5, Uuid: "uuid-dup",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditAmbiguous) {
		t.Fatalf("close ambiguous error = %v, want ErrAuditAmbiguous", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 5, Uuid: "uuid-dup", FromPeer: "clobber",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditAmbiguous) {
		t.Fatalf("update ambiguous error = %v, want ErrAuditAmbiguous", err)
	}
	var rows []model.AuditConn
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load rows: %v", err)
	}
	for _, row := range rows {
		if row.CloseTime != 0 || row.FromPeer != "" {
			t.Fatalf("ambiguous row was guessed: %+v", row)
		}
	}
}

func TestRecordAuditConnNeverTouchesNullGuidRow(t *testing.T) {
	db := newAuditTestDB(t)
	legacy := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 6, Uuid: "uuid-legacy", FromPeer: "kept",
	}
	if err := db.Create(legacy).Error; err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	guid := projectionGuid(0x28)
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 6, Uuid: "uuid-legacy",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("close error = %v, want ErrAuditNoMatch", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 6, Uuid: "uuid-legacy", FromPeer: "clobber",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("update error = %v, want ErrAuditNoMatch", err)
	}
	var stored model.AuditConn
	if err := db.First(&stored, legacy.Id).Error; err != nil {
		t.Fatalf("load legacy row: %v", err)
	}
	if stored.RegistrationGuid != nil || stored.CloseTime != 0 || stored.FromPeer != "kept" {
		t.Fatalf("legacy NULL-GUID row was touched: %+v", stored)
	}
}

func TestRecordAuditConnUpdateWritesOnlyNonEmptyFields(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x29)
	row := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 8, Uuid: "uuid-d",
		FromPeer: "kept-from", FromName: "kept-name", SessionId: "kept-session", Type: 3,
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed row: %v", err)
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 8, Uuid: "uuid-d", RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("empty update: %v", err)
	}
	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.FromPeer != "kept-from" || stored.FromName != "kept-name" ||
		stored.SessionId != "kept-session" || stored.Type != 3 {
		t.Fatalf("empty payload overwrote stored fields: %+v", stored)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 8, Uuid: "uuid-d", FromName: "new-name",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("non-empty update: %v", err)
	}
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("reload row: %v", err)
	}
	if stored.FromName != "new-name" || stored.FromPeer != "kept-from" {
		t.Fatalf("partial update = %+v", stored)
	}
}

func TestRecordAuditConnUpdateSkipsClosedRowOnConnIdReuse(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x2d)
	closed := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 11, Uuid: "reused-uuid", FromPeer: "historical",
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient, CloseTime: 111,
	}
	open := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 11, Uuid: "reused-uuid", FromPeer: "current",
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
	}
	for _, row := range []*model.AuditConn{closed, open} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed row: %v", err)
		}
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 11, Uuid: "reused-uuid", FromName: "updated",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("update with a reused conn_id: %v", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 11, Uuid: "reused-uuid",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("close with a reused conn_id: %v", err)
	}

	var storedClosed, storedOpen model.AuditConn
	if err := db.First(&storedClosed, closed.Id).Error; err != nil {
		t.Fatalf("load closed row: %v", err)
	}
	if err := db.First(&storedOpen, open.Id).Error; err != nil {
		t.Fatalf("load open row: %v", err)
	}
	if storedClosed.FromName != "" || storedClosed.FromPeer != "historical" || storedClosed.CloseTime != 111 {
		t.Fatalf("closed historical row was rewritten: %+v", storedClosed)
	}
	if storedOpen.FromName != "updated" || storedOpen.CloseTime == 0 {
		t.Fatalf("open row was not updated and closed: %+v", storedOpen)
	}
}

func TestRecordAuditConnPrefersPayloadSessionId(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x2e)
	rows := make([]*model.AuditConn, 0, 2)
	for _, session := range []string{"42", "99"} {
		row := &model.AuditConn{
			Action: model.AuditActionNew, ConnId: 12, Uuid: "session-uuid", SessionId: session,
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed session %s: %v", session, err)
		}
		rows = append(rows, row)
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 12, Uuid: "session-uuid", SessionId: "42", FromName: "chosen",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("update preferring session 42: %v", err)
	}
	var preferred, other model.AuditConn
	if err := db.First(&preferred, rows[0].Id).Error; err != nil {
		t.Fatalf("load preferred row: %v", err)
	}
	if err := db.First(&other, rows[1].Id).Error; err != nil {
		t.Fatalf("load other row: %v", err)
	}
	if preferred.FromName != "chosen" {
		t.Fatalf("session-preferred row = %+v, want the update", preferred)
	}
	if other.FromName != "" {
		t.Fatalf("other session row was updated: %+v", other)
	}
}

// A payload session id that matches no open row makes the event stale: it is
// a no-op, never a reason to guess a different row.
func TestRecordAuditConnSessionMismatchIsNoMatch(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x2f)
	for _, session := range []string{"42", "99"} {
		if err := db.Create(&model.AuditConn{
			Action: model.AuditActionNew, ConnId: 13, Uuid: "fallback-uuid", SessionId: session,
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
		}).Error; err != nil {
			t.Fatalf("seed session %s: %v", session, err)
		}
	}
	// No row carries the payload session id; the two UUID-matching rows must
	// not be treated as ambiguous or as a fallback target.
	err := (&AuditService{}).RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 13, Uuid: "fallback-uuid", SessionId: "missing", FromName: "clobber",
		RegistrationGuid: auditGuidPtr(guid),
	})
	if !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("update error = %v, want ErrAuditNoMatch", err)
	}
	var rows []model.AuditConn
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load rows: %v", err)
	}
	for _, row := range rows {
		if row.FromName != "" {
			t.Fatalf("stale session event changed a row: %+v", row)
		}
	}
}

// A payload session id selects its row even when several open rows share the
// registration GUID, conn_id and UUID.
func TestRecordAuditConnSessionSelectsItsRow(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x38)
	rows := make([]*model.AuditConn, 0, 2)
	for _, session := range []string{"42", "99"} {
		row := &model.AuditConn{
			Action: model.AuditActionNew, ConnId: 15, Uuid: "session-uuid", SessionId: session,
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
		}
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed session %s: %v", session, err)
		}
		rows = append(rows, row)
	}
	if err := (&AuditService{}).RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 15, Uuid: "session-uuid", SessionId: "99", FromName: "chosen",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("update session 99: %v", err)
	}
	for i, row := range rows {
		var stored model.AuditConn
		if err := db.First(&stored, row.Id).Error; err != nil {
			t.Fatalf("load row %d: %v", i, err)
		}
		want := ""
		if row.SessionId == "99" {
			want = "chosen"
		}
		if stored.FromName != want {
			t.Fatalf("session %s from_name = %q, want %q", row.SessionId, stored.FromName, want)
		}
	}
}

// Open rows with an empty stored session id are candidates for a payload
// session id only when there is exactly one: several indistinguishable
// pre-login rows are ambiguous, never guessed, and nothing is written.
func TestRecordAuditConnEmptySessionRowsWithPayloadSessionAreAmbiguous(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x3c)
	for i := 0; i < 2; i++ {
		if err := db.Create(&model.AuditConn{
			Action: model.AuditActionNew, ConnId: 18, Uuid: "empty-session-uuid",
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
		}).Error; err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 18, Uuid: "empty-session-uuid", SessionId: "42", FromName: "clobber",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditAmbiguous) {
		t.Fatalf("update error = %v, want ErrAuditAmbiguous", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 18, Uuid: "empty-session-uuid", SessionId: "42",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditAmbiguous) {
		t.Fatalf("close error = %v, want ErrAuditAmbiguous", err)
	}
	var rows []model.AuditConn
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load rows: %v", err)
	}
	for _, row := range rows {
		if row.SessionId != "" || row.FromName != "" || row.CloseTime != 0 {
			t.Fatalf("ambiguous event was guessed: %+v", row)
		}
	}
}

// An exact stored session id match is selected over an open empty-session row
// sharing the GUID, conn_id and UUID; the empty row is left untouched.
func TestRecordAuditConnExactSessionBeatsEmptySessionRow(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x3d)
	exact := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 19, Uuid: "exact-uuid", SessionId: "42",
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
	}
	empty := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 19, Uuid: "exact-uuid",
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
	}
	for _, row := range []*model.AuditConn{exact, empty} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed row: %v", err)
		}
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 19, Uuid: "exact-uuid", SessionId: "42", FromName: "exact-updated",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("update exact session: %v", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 19, Uuid: "exact-uuid", SessionId: "42",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("close exact session: %v", err)
	}
	var storedExact, storedEmpty model.AuditConn
	if err := db.First(&storedExact, exact.Id).Error; err != nil {
		t.Fatalf("load exact row: %v", err)
	}
	if err := db.First(&storedEmpty, empty.Id).Error; err != nil {
		t.Fatalf("load empty row: %v", err)
	}
	if storedExact.FromName != "exact-updated" || storedExact.CloseTime == 0 {
		t.Fatalf("exact session row = %+v, want update and close", storedExact)
	}
	if storedEmpty.SessionId != "" || storedEmpty.FromName != "" || storedEmpty.CloseTime != 0 {
		t.Fatalf("empty session row was touched: %+v", storedEmpty)
	}
}

// The payload UUID and the stored UUID may use different client
// representations of the same bytes (base64 vs legacy hex); matching is by
// bytes, and the guarded write still reaches the row.
func TestRecordAuditConnMatchesUuidByBytesAcrossRepresentations(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x39)
	row := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 16, Uuid: projectionHexUuid(0x39),
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed hex row: %v", err)
	}
	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 16, Uuid: projectionBase64Uuid(0x39), FromName: "renamed",
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("update with base64 representation: %v", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: model.AuditActionClose, ConnId: 16, Uuid: projectionBase64Uuid(0x39),
		RegistrationGuid: auditGuidPtr(guid),
	}); err != nil {
		t.Fatalf("close with base64 representation: %v", err)
	}
	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.FromName != "renamed" || stored.CloseTime == 0 {
		t.Fatalf("row = %+v, want the update and close applied", stored)
	}
	// A different UUID never matches, whatever its representation.
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 16, Uuid: projectionBase64Uuid(0x3a), FromName: "wrong",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("different uuid error = %v, want ErrAuditNoMatch", err)
	}
}

// A guarded UPDATE that loses to a concurrent close reports no-match instead of
// confirming an unsaved write.
func TestRecordAuditConnGuardedUpdateReportsLostRace(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x3b)
	row := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: 17, Uuid: "race-uuid",
		RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed row: %v", err)
	}
	injected := false
	callback := "test:concurrent_audit_close"
	if err := db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if injected || tx.Statement.Table != "audit_conns" {
			return
		}
		if _, inTx := tx.Statement.ConnPool.(*sql.Tx); !inTx {
			t.Error("guarded update ran outside a transaction")
		}
		injected = true
		if err := tx.Exec("UPDATE audit_conns SET close_time = 999 WHERE id = ?", row.Id).Error; err != nil {
			t.Errorf("inject concurrent close: %v", err)
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })

	audits := &AuditService{}
	if err := audits.RecordAuditConn(&model.AuditConn{
		Action: "", ConnId: 17, Uuid: "race-uuid", FromName: "late",
		RegistrationGuid: auditGuidPtr(guid),
	}); !errors.Is(err, ErrAuditNoMatch) {
		t.Fatalf("update error = %v, want ErrAuditNoMatch after a concurrent close", err)
	}
	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.FromName != "" {
		t.Fatalf("late update was applied to a closed row: %+v", stored)
	}
}

// newAuditRaceTestDB opens a shared-cache SQLite pair so a callback can commit
// a competing session claim on a second connection while the service runs its
// transaction on the first.
func newAuditRaceTestDB(t *testing.T) (db, claimDB *gorm.DB) {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "audit-race.db") +
		"?cache=shared&_txlock=deferred&_busy_timeout=5000"
	open := func() *gorm.DB {
		opened, err := gorm.Open(
			sqlite.Open(dsn),
			&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
		)
		if err != nil {
			t.Fatalf("open shared sqlite: %v", err)
		}
		sqlDB, err := opened.DB()
		if err != nil {
			t.Fatalf("get shared sqlite handle: %v", err)
		}
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
		return opened
	}
	db = open()
	claimDB = open()
	if err := db.Exec("PRAGMA read_uncommitted = 1").Error; err != nil {
		t.Fatalf("enable shared-cache read uncommitted: %v", err)
	}
	if err := db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}, &model.Peer{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
	previousDB, previousLogger := DB, Logger
	logger := slog.New(slog.DiscardHandler)
	DB = db
	Logger = logger
	t.Cleanup(func() { DB, Logger = previousDB, previousLogger })
	return db, claimDB
}

// A guarded update or close with a payload session id must not overwrite or
// close an empty-session row that a concurrent event has claimed for another
// session; the lost race reports no-match and leaves the claim intact.
func TestRecordAuditConnGuardedSessionClaimReportsLostRace(t *testing.T) {
	for _, test := range []struct {
		name   string
		action string
		connId int64
	}{
		{name: "update", action: "", connId: 20},
		{name: "close", action: model.AuditActionClose, connId: 21},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, claimDB := newAuditRaceTestDB(t)
			guid := projectionGuid(0x3e)
			uuid := projectionBase64Uuid(0x3e)
			row := &model.AuditConn{
				Action: model.AuditActionNew, ConnId: test.connId, Uuid: uuid,
				RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
			}
			if err := db.Create(row).Error; err != nil {
				t.Fatalf("seed row: %v", err)
			}
			injected := false
			callback := "test:concurrent_audit_session_claim_" + test.name
			if err := db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
				if injected || tx.Statement.Table != "audit_conns" {
					return
				}
				if _, inTx := tx.Statement.ConnPool.(*sql.Tx); !inTx {
					t.Errorf("%s ran outside a transaction", test.name)
				}
				injected = true
				if err := claimDB.Exec(
					"UPDATE audit_conns SET session_id = '42' WHERE id = ?", row.Id,
				).Error; err != nil {
					t.Errorf("inject concurrent session claim: %v", err)
				}
			}); err != nil {
				t.Fatalf("register callback: %v", err)
			}
			t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })

			payload := &model.AuditConn{
				Action: test.action, ConnId: test.connId, Uuid: uuid,
				SessionId: "99", RegistrationGuid: auditGuidPtr(guid),
			}
			if test.action == "" {
				payload.FromPeer = "late-peer"
				payload.FromName = "late"
			}
			if err := (&AuditService{}).RecordAuditConn(payload); !errors.Is(err, ErrAuditNoMatch) {
				t.Fatalf("%s error = %v, want ErrAuditNoMatch after a concurrent session claim", test.name, err)
			}
			if !injected {
				t.Fatal("the concurrent session claim was not injected; the guard was not exercised")
			}
			var stored model.AuditConn
			if err := db.First(&stored, row.Id).Error; err != nil {
				t.Fatalf("load row: %v", err)
			}
			if stored.SessionId != "42" || stored.CloseTime != 0 ||
				stored.FromPeer != "" || stored.FromName != "" {
				t.Fatalf("row = %+v, want concurrent session claim preserved and no write applied", stored)
			}
		})
	}
}

func TestRecordAuditConnNoWritePathsSkipTransaction(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		seed                         int
		storedName, action, fromName string
		want                         error
	}{
		{"close no match", 0, "", model.AuditActionClose, "", ErrAuditNoMatch},
		{"close ambiguous", 2, "", model.AuditActionClose, "", ErrAuditAmbiguous},
		{"update no match with empty fields", 0, "", "", "", ErrAuditNoMatch},
		{"update ambiguous with empty fields", 2, "", "", "", ErrAuditAmbiguous},
		{"update empty fields", 1, "", "", "", nil},
		{"update already stored", 1, "same", "", "same", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newAuditTestDB(t)
			guid := projectionGuid(0x50)
			for i := 0; i < tc.seed; i++ {
				row := &model.AuditConn{Action: model.AuditActionNew, ConnId: 7, Uuid: "uuid-a", FromName: tc.storedName, RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient}
				if err := db.Create(row).Error; err != nil {
					t.Fatalf("seed row %d: %v", i, err)
				}
			}
			queries, updates, readInTx := 0, 0, false
			if err := db.Callback().Query().After("gorm:query").Register("test:audit_no_write_query", func(tx *gorm.DB) {
				queries++
				_, inTx := tx.Statement.ConnPool.(*sql.Tx)
				readInTx = readInTx || inTx
			}); err != nil {
				t.Fatalf("register query observer: %v", err)
			}
			if err := db.Callback().Update().Before("gorm:update").Register("test:audit_no_write_update", func(*gorm.DB) { updates++ }); err != nil {
				t.Fatalf("register update counter: %v", err)
			}
			err := (&AuditService{}).RecordAuditConn(&model.AuditConn{Action: tc.action, ConnId: 7, Uuid: "uuid-a", FromName: tc.fromName, RegistrationGuid: auditGuidPtr(guid)})
			if (tc.want == nil && err != nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if queries == 0 || readInTx || updates != 0 {
				t.Fatalf("queries=%d readInTx=%v updates=%d, want candidate read outside a transaction and no write", queries, readInTx, updates)
			}
		})
	}
}

func TestRecordAuditConnFindsCandidatesBeyondFirstPage(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x52)
	const connId int64 = 70
	newRow := func(uuid, session, fromName string) *model.AuditConn {
		return &model.AuditConn{Action: model.AuditActionNew, ConnId: connId, Uuid: uuid, SessionId: session, FromName: fromName, RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient}
	}
	makeNoise := func() []*model.AuditConn {
		rows := make([]*model.AuditConn, auditConnMatchPageSize)
		for i := range rows {
			rows[i] = newRow(projectionBase64Uuid(0x60), "", "")
		}
		return rows
	}
	target := newRow(projectionBase64Uuid(0x61), "", "old")
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.CreateInBatches(makeNoise(), 50).Error; err != nil {
			return err
		}
		if err := tx.Create(target).Error; err != nil {
			return err
		}
		return tx.CreateInBatches(makeNoise(), 50).Error
	}); err != nil {
		t.Fatalf("seed candidates: %v", err)
	}
	audits := &AuditService{}
	update := func(uuid, session, fromName string) error {
		return audits.RecordAuditConn(&model.AuditConn{Action: "", ConnId: connId, Uuid: uuid, SessionId: session, FromName: fromName, RegistrationGuid: auditGuidPtr(guid)})
	}
	if err := update(projectionBase64Uuid(0x61), "", "updated"); err != nil {
		t.Fatalf("update beyond first page: %v", err)
	}
	var stored model.AuditConn
	if err := db.First(&stored, target.Id).Error; err != nil || stored.FromName != "updated" {
		t.Fatalf("target = %+v, %v; want updated", stored, err)
	}
	second := newRow(projectionBase64Uuid(0x61), "", "")
	if err := db.Create(second).Error; err != nil {
		t.Fatalf("seed second match: %v", err)
	}
	if err := audits.RecordAuditConn(&model.AuditConn{Action: model.AuditActionClose, ConnId: connId, Uuid: projectionBase64Uuid(0x61), RegistrationGuid: auditGuidPtr(guid)}); !errors.Is(err, ErrAuditAmbiguous) {
		t.Fatalf("close beyond first page error = %v, want ErrAuditAmbiguous", err)
	}
	if err := db.First(&stored, target.Id).Error; err != nil || stored.CloseTime != 0 {
		t.Fatalf("ambiguous close stored %+v, %v", stored, err)
	}
	// Two empty-session candidates beyond page 1 with a payload session id.
	if err := update(projectionBase64Uuid(0x61), "99", "blocked"); !errors.Is(err, ErrAuditAmbiguous) {
		t.Fatalf("session fallback error = %v, want ErrAuditAmbiguous", err)
	}
	var rows []model.AuditConn
	if err := db.Where("id IN ?", []uint{target.Id, second.Id}).Find(&rows).Error; err != nil || len(rows) != 2 || rows[0].FromName == "blocked" || rows[1].FromName == "blocked" || rows[0].SessionId != "" || rows[1].SessionId != "" {
		t.Fatalf("ambiguous session fallback wrote rows: %+v, %v", rows, err)
	}
	// An exact-session match beyond page 1 beats empty-session rows on earlier
	// and later pages; only the exact row is updated.
	var early model.AuditConn
	if err := db.Order("id ASC").First(&early).Error; err != nil {
		t.Fatalf("load early row: %v", err)
	}
	exactUuid := projectionBase64Uuid(0x62)
	repoint := func(row *model.AuditConn, values map[string]any) {
		if err := db.Model(row).Updates(values).Error; err != nil {
			t.Fatalf("repoint row %d: %v", row.Id, err)
		}
	}
	repoint(&early, map[string]any{"uuid": exactUuid})
	repoint(target, map[string]any{"uuid": exactUuid, "session_id": "42", "from_name": "exact-old"})
	repoint(second, map[string]any{"uuid": exactUuid})
	if err := update(exactUuid, "42", "exact-updated"); err != nil {
		t.Fatalf("exact session update beyond first page: %v", err)
	}
	if err := db.First(&stored, target.Id).Error; err != nil || stored.FromName != "exact-updated" || stored.SessionId != "42" {
		t.Fatalf("exact row = %+v, %v; want updated", stored, err)
	}
	var others []model.AuditConn
	if err := db.Where("id IN ?", []uint{early.Id, second.Id}).Find(&others).Error; err != nil || len(others) != 2 || others[0].FromName != "" || others[0].SessionId != "" || others[1].FromName != "" || others[1].SessionId != "" {
		t.Fatalf("empty-session rows changed: %+v, %v", others, err)
	}
}

func TestRecordAuditFileCorrelatesAndDeduplicates(t *testing.T) {
	db := newAuditTestDB(t)
	firstGuid := projectionGuid(0x2a)
	secondGuid := projectionGuid(0x2b)
	audits := &AuditService{}
	event := func(guid string) *model.AuditFile {
		return &model.AuditFile{
			PeerId: "100", FromPeer: "200", Uuid: "uuid-file", Path: "/tmp/file",
			ConnId: 7, RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
			Nonce: "file-nonce", ConnAuditRef: "conn-ref",
		}
	}
	if err := audits.RecordAuditFile(event(firstGuid)); err != nil {
		t.Fatalf("record file: %v", err)
	}
	if err := audits.RecordAuditFile(event(firstGuid)); err != nil {
		t.Fatalf("record duplicate file: %v", err)
	}
	if err := audits.RecordAuditFile(event(secondGuid)); err != nil {
		t.Fatalf("record same nonce for another registration: %v", err)
	}
	if count := countAuditRows(t, db, &model.AuditFile{}); count != 2 {
		t.Fatalf("file rows = %d, want one per registration", count)
	}
	var stored model.AuditFile
	if err := db.Where("registration_guid = ?", firstGuid).First(&stored).Error; err != nil {
		t.Fatalf("load file row: %v", err)
	}
	if stored.DedupKey == nil || *stored.DedupKey != firstGuid+":7:file-nonce" ||
		stored.ConnId != 7 ||
		stored.Source != model.AuditSourceClient || stored.ConnAuditRef != "conn-ref" {
		t.Fatalf("stored file row = %+v", stored)
	}
}

// Every file event key includes the connection id, even zero: otherwise
// conn_id=0, nonce="7:x" and conn_id=7, nonce="x" would share "<guid>:7:x" and
// one event would be dropped as a duplicate of the other.
func TestRecordAuditFileDedupKeyAlwaysIncludesConnId(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x31)
	audits := &AuditService{}
	for _, event := range []*model.AuditFile{
		{PeerId: "100", Uuid: "uuid-file", ConnId: 0, Nonce: "7:x",
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient},
		{PeerId: "100", Uuid: "uuid-file", ConnId: 7, Nonce: "x",
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient},
	} {
		if err := audits.RecordAuditFile(event); err != nil {
			t.Fatalf("record conn %d nonce %q: %v", event.ConnId, event.Nonce, err)
		}
	}
	var rows []model.AuditFile
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("load file rows: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("file rows = %d, want two distinct events: %+v", len(rows), rows)
	}
	want := []string{guid + ":0:7:x", guid + ":7:x"}
	for i, row := range rows {
		if row.DedupKey == nil || *row.DedupKey != want[i] {
			t.Fatalf("row %d dedup key = %v, want %q", i, row.DedupKey, want[i])
		}
	}
}

func TestRecordAuditFileDedupKeyUsesConnIdWhenPresent(t *testing.T) {
	db := newAuditTestDB(t)
	guid := projectionGuid(0x31)
	audits := &AuditService{}
	event := func(connId int64) *model.AuditFile {
		return &model.AuditFile{
			PeerId: "100", Uuid: "uuid-file", ConnId: connId,
			RegistrationGuid: auditGuidPtr(guid), Source: model.AuditSourceClient,
			Nonce: "shared-nonce",
		}
	}
	for _, connId := range []int64{7, 7, 8, 0} {
		if err := audits.RecordAuditFile(event(connId)); err != nil {
			t.Fatalf("record conn %d: %v", connId, err)
		}
	}
	var rows []model.AuditFile
	if err := db.Order("id").Find(&rows).Error; err != nil {
		t.Fatalf("load file rows: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("file rows = %d, want one per distinct key", len(rows))
	}
	want := []string{guid + ":7:shared-nonce", guid + ":8:shared-nonce", guid + ":0:shared-nonce"}
	for i, row := range rows {
		if row.DedupKey == nil || *row.DedupKey != want[i] {
			t.Fatalf("row %d dedup key = %v, want %q", i, row.DedupKey, want[i])
		}
	}
}

func TestRecordAuditFileRejectsNegativeConnId(t *testing.T) {
	db := newAuditTestDB(t)
	err := (&AuditService{}).RecordAuditFile(&model.AuditFile{
		ConnId: -1, Nonce: "nonce", RegistrationGuid: auditGuidPtr(projectionGuid(0x32)),
	})
	if !errors.Is(err, ErrAuditRefInvalid) {
		t.Fatalf("error = %v, want ErrAuditRefInvalid", err)
	}
	if count := countAuditRows(t, db, &model.AuditFile{}); count != 0 {
		t.Fatalf("file rows = %d, want none for a negative conn id", count)
	}
}

func TestValidateAuditRefs(t *testing.T) {
	valid := strings.Repeat("a", AuditNonceMaxBytes)
	for _, test := range []struct {
		name  string
		nonce string
		ref   string
		ok    bool
	}{
		{name: "empty", ok: true},
		{name: "max length", nonce: valid, ref: valid, ok: true},
		{name: "printable", nonce: "aZ0._:- ~", ref: "ref", ok: true},
		{name: "nonce too long", nonce: valid + "a"},
		{name: "ref too long", ref: valid + "a"},
		{name: "nonce nul", nonce: "a\x00b"},
		{name: "nonce control", nonce: "a\nb"},
		{name: "ref control", ref: "a\tb"},
		{name: "nonce non ascii", nonce: "aé"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateAuditRefs(test.nonce, test.ref)
			if test.ok && err != nil {
				t.Fatalf("ValidateAuditRefs() error = %v", err)
			}
			if !test.ok && err == nil {
				t.Fatal("ValidateAuditRefs() error = nil, want rejection")
			}
		})
	}
}
