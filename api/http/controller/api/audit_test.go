package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// setupAuditController reuses the peer-claim controller fixture (one SQLite
// connection, fake HBBS lookup, discard logger) and adds the audit tables and
// service.
func setupAuditController(t *testing.T) (*gorm.DB, *controllerClaimLookup) {
	t.Helper()
	db, lookup := setupPeerClaimController(t)
	if err := db.AutoMigrate(&model.AuditConn{}, &model.AuditFile{}); err != nil {
		t.Fatalf("migrate audit tables: %v", err)
	}
	service.AllService.AuditService = &service.AuditService{}
	return db, lookup
}

func auditJSON(t *testing.T, payload map[string]any) string {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal audit payload: %v", err)
	}
	return string(data)
}

func auditConnPayload(id, uuid, nonce, ref string) map[string]any {
	return map[string]any{
		"action": "new", "conn_id": 7, "id": id, "uuid": uuid,
		"peer": []string{"from-peer", "from-name"}, "ip": "192.0.2.9",
		"session_id": 12345, "type": 2, "nonce": nonce, "conn_audit_ref": ref,
	}
}

func auditFilePayload(id, uuid, nonce, ref string) map[string]any {
	return map[string]any{
		"id": id, "uuid": uuid, "peer_id": "from-peer", "path": "/tmp/file",
		"is_file": true, "type": 1, "info": `{"ip":"192.0.2.9","name":"remote","num":3}`,
		"conn_id": 7, "nonce": nonce, "conn_audit_ref": ref,
	}
}

// assertAuditEmptyBody checks the stock client's success contract: a 2xx
// status with an empty body. A non-empty 2xx body is retried by the client.
func assertAuditEmptyBody(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}
	if body := recorder.Body.String(); body != "" {
		t.Fatalf("body = %q, want an empty 200 body", body)
	}
}

func countAuditControllerRows(t *testing.T, db *gorm.DB, value any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(value).Count(&count).Error; err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return count
}

func TestAuditConnStoresCorrelatedEvent(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x31), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	body := auditJSON(t, auditConnPayload("100", claimBase64Uuid(1), "nonce-1", "ref-1"))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}
	assertAuditEmptyBody(t, recorder)

	var row model.AuditConn
	if err := db.First(&row).Error; err != nil {
		t.Fatalf("load audit row: %v", err)
	}
	if row.RegistrationGuid == nil || *row.RegistrationGuid != registration.Guid ||
		row.Source != model.AuditSourceClient || row.Nonce != "nonce-1" ||
		row.ConnAuditRef != "ref-1" || row.ConnId != 7 || row.Uuid != claimBase64Uuid(1) ||
		row.FromPeer != "from-peer" || row.FromName != "from-name" ||
		row.SessionId != "12345" || row.Type != 2 {
		t.Fatalf("stored audit row = %+v", row)
	}
	if row.DedupKey == nil || *row.DedupKey != registration.Guid+":7:nonce-1" {
		t.Fatalf("dedup key = %v", row.DedupKey)
	}
	if count := countAuditControllerRows(t, db, &model.Peer{}); count != 1 {
		t.Fatalf("projection rows = %d, want the correlated row", count)
	}
	if len(lookup.registrations) != 1 || lookup.calls != 1 {
		t.Fatalf("lookup mutated or over-called: registrations=%d calls=%d", len(lookup.registrations), lookup.calls)
	}
}

// Audit correlation may read or create the device projection, but it never
// writes the administrator-owned display name or note.
func TestAuditConnNeverChangesAdministratorMetadata(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x32), Id: "100", Uuid: claimHexUuid(2)}
	lookup.registrations["100"] = registration
	guid := registration.Guid
	peer := model.Peer{
		Id: "100", Uuid: claimBase64Uuid(2), Guid: &guid,
		MatchState: model.PeerMatchStateMatched, Alias: "office", Note: "kept note",
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	body := auditJSON(t, auditConnPayload("100", claimBase64Uuid(2), "nonce-2", ""))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
	assertAuditEmptyBody(t, recorder)

	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Alias != "office" || saved.Note != "kept note" {
		t.Fatalf("audit wrote administrator metadata: %+v", saved)
	}
}

func TestAuditConnUnknownRegistrationIsRetryable(t *testing.T) {
	db, _ := setupAuditController(t)
	body := auditJSON(t, auditConnPayload("404", claimBase64Uuid(1), "nonce-1", ""))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 503", recorder.Code, recorder.Body.String())
	}
	if count := countAuditControllerRows(t, db, &model.AuditConn{}); count != 0 {
		t.Fatalf("audit rows = %d, want none for an unknown registration", count)
	}
	if count := countAuditControllerRows(t, db, &model.Peer{}); count != 0 {
		t.Fatalf("projection rows = %d, want none for an unknown registration", count)
	}
}

func TestAuditConnHBBSUnavailableIsRetryable(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.err = errors.New("dial 127.0.0.1:21119: connection refused")
	body := auditJSON(t, auditConnPayload("100", claimBase64Uuid(1), "nonce-1", ""))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 503", recorder.Code, recorder.Body.String())
	}
	if count := countAuditControllerRows(t, db, &model.AuditConn{}); count != 0 {
		t.Fatalf("audit rows = %d, want none when HBBS is unavailable", count)
	}
}

func TestAuditConnUuidMismatchIsRejected(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x32), Id: "100", Uuid: claimHexUuid(1),
	}
	body := auditJSON(t, auditConnPayload("100", claimBase64Uuid(2), "nonce-1", ""))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if count := countAuditControllerRows(t, db, &model.AuditConn{}); count != 0 {
		t.Fatalf("audit rows = %d, want none for a UUID mismatch", count)
	}
}

func TestAuditConnMalformedClaimIsRejected(t *testing.T) {
	db, _ := setupAuditController(t)
	for _, payload := range []map[string]any{
		auditConnPayload("bad id", claimBase64Uuid(1), "", ""),
		auditConnPayload("100", "", "", ""),
		auditConnPayload("100", "not-base64!!", "", ""),
	} {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, payload))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 for a malformed claim", recorder.Code)
		}
	}
	if count := countAuditControllerRows(t, db, &model.AuditConn{}); count != 0 {
		t.Fatalf("audit rows = %d, want none for malformed claims", count)
	}
}

func TestAuditConnMalformedRefsAreRejectedBeforeLookup(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x33), Id: "100", Uuid: claimHexUuid(1),
	}
	overlong := strings.Repeat("a", service.AuditNonceMaxBytes+1)
	for _, payload := range []map[string]any{
		auditConnPayload("100", claimBase64Uuid(1), overlong, ""),
		auditConnPayload("100", claimBase64Uuid(1), "a\x00b", ""),
		auditConnPayload("100", claimBase64Uuid(1), "a\nb", ""),
		auditConnPayload("100", claimBase64Uuid(1), "", overlong),
		auditConnPayload("100", claimBase64Uuid(1), "", "a\tb"),
	} {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, payload))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 for a malformed reference", recorder.Code)
		}
	}
	if lookup.calls != 0 {
		t.Fatalf("lookup calls = %d, want none before reference validation", lookup.calls)
	}
	if count := countAuditControllerRows(t, db, &model.AuditConn{}); count != 0 {
		t.Fatalf("audit rows = %d, want none for malformed references", count)
	}
}

func TestAuditConnNegativeConnIdIsRejected(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x39), Id: "100", Uuid: claimHexUuid(1),
	}
	payload := auditConnPayload("100", claimBase64Uuid(1), "nonce-1", "")
	payload["conn_id"] = -1
	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, payload))
	if recorder.Code != http.StatusBadRequest || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 400 for a negative conn_id", recorder.Code, recorder.Body.String())
	}
	if lookup.calls != 0 {
		t.Fatalf("lookup calls = %d, want none before conn_id validation", lookup.calls)
	}
	if count := countAuditControllerRows(t, db, &model.AuditConn{}); count != 0 {
		t.Fatalf("audit rows = %d, want none for a negative conn_id", count)
	}
}

func TestAuditConnDuplicateNonceInsertsOnce(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x34), Id: "100", Uuid: claimHexUuid(1),
	}
	body := auditJSON(t, auditConnPayload("100", claimBase64Uuid(1), "same-nonce", ""))
	for i := 0; i < 2; i++ {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("attempt %d status = %d, want 200", i, recorder.Code)
		}
		assertAuditEmptyBody(t, recorder)
	}
	if count := countAuditControllerRows(t, db, &model.AuditConn{}); count != 1 {
		t.Fatalf("audit rows = %d, want one idempotent insert", count)
	}
}

func TestAuditConnWithoutNonceKeepsNullDedupKey(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x35), Id: "100", Uuid: claimHexUuid(1),
	}
	body := auditJSON(t, auditConnPayload("100", claimBase64Uuid(1), "", ""))
	for i := 0; i < 2; i++ {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("attempt %d status = %d, want 200", i, recorder.Code)
		}
	}
	var rows []model.AuditConn
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load audit rows: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want two events without a stable key", len(rows))
	}
	for _, row := range rows {
		if row.DedupKey != nil {
			t.Fatalf("dedup key = %v, want NULL", row.DedupKey)
		}
	}
}

func TestAuditFileStoresCorrelationAndDeduplicates(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x36), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	body := auditJSON(t, auditFilePayload("100", claimBase64Uuid(1), "file-nonce", "conn-ref"))
	for i := 0; i < 2; i++ {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditFile, body)
		if recorder.Code != http.StatusOK {
			t.Fatalf("attempt %d status = %d, want 200", i, recorder.Code)
		}
		assertAuditEmptyBody(t, recorder)
	}
	var rows []model.AuditFile
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("load file rows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("file rows = %d, want one deduplicated event", len(rows))
	}
	row := rows[0]
	if row.RegistrationGuid == nil || *row.RegistrationGuid != registration.Guid ||
		row.Source != model.AuditSourceClient || row.Nonce != "file-nonce" ||
		row.ConnAuditRef != "conn-ref" || row.ConnId != 7 || row.DedupKey == nil ||
		*row.DedupKey != registration.Guid+":7:file-nonce" {
		t.Fatalf("stored file row = %+v", row)
	}
}

func TestAuditFileUuidMismatchIsRejected(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x37), Id: "100", Uuid: claimHexUuid(1),
	}
	body := auditJSON(t, auditFilePayload("100", claimBase64Uuid(2), "file-nonce", ""))
	recorder := callPeerClaimHandler(t, (&Audit{}).AuditFile, body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	if count := countAuditControllerRows(t, db, &model.AuditFile{}); count != 0 {
		t.Fatalf("file rows = %d, want none for a UUID mismatch", count)
	}
}

func TestAuditFileMalformedRefsAreRejectedBeforeLookup(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x38), Id: "100", Uuid: claimHexUuid(1),
	}
	overlong := strings.Repeat("a", service.AuditConnAuditRefMaxBytes+1)
	for _, payload := range []map[string]any{
		auditFilePayload("100", claimBase64Uuid(1), overlong, ""),
		auditFilePayload("100", claimBase64Uuid(1), "", "a\x00b"),
	} {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditFile, auditJSON(t, payload))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 for a malformed file reference", recorder.Code)
		}
	}
	if lookup.calls != 0 {
		t.Fatalf("lookup calls = %d, want none before file reference validation", lookup.calls)
	}
	if count := countAuditControllerRows(t, db, &model.AuditFile{}); count != 0 {
		t.Fatalf("file rows = %d, want none for malformed references", count)
	}
}

func TestAuditFileUnknownRegistrationIsRetryable(t *testing.T) {
	db, _ := setupAuditController(t)
	body := auditJSON(t, auditFilePayload("404", claimBase64Uuid(1), "file-nonce", "conn-ref"))
	recorder := callPeerClaimHandler(t, (&Audit{}).AuditFile, body)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 503", recorder.Code, recorder.Body.String())
	}
	if count := countAuditControllerRows(t, db, &model.AuditFile{}); count != 0 {
		t.Fatalf("file rows = %d, want none for an unknown registration", count)
	}
}

func TestAuditFileNegativeConnIdIsRejected(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x38), Id: "100", Uuid: claimHexUuid(1),
	}
	payload := auditFilePayload("100", claimBase64Uuid(1), "file-nonce", "")
	payload["conn_id"] = -1
	recorder := callPeerClaimHandler(t, (&Audit{}).AuditFile, auditJSON(t, payload))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a negative conn_id", recorder.Code)
	}
	if lookup.calls != 0 {
		t.Fatalf("lookup calls = %d, want none before conn_id validation", lookup.calls)
	}
	if count := countAuditControllerRows(t, db, &model.AuditFile{}); count != 0 {
		t.Fatalf("file rows = %d, want none for a negative conn_id", count)
	}
}

func TestAuditFileHBBSUnavailableIsRetryable(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.err = errors.New("dial 127.0.0.1:21119: connection refused")
	body := auditJSON(t, auditFilePayload("100", claimBase64Uuid(1), "file-nonce", ""))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditFile, body)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 503", recorder.Code, recorder.Body.String())
	}
	if count := countAuditControllerRows(t, db, &model.AuditFile{}); count != 0 {
		t.Fatalf("file rows = %d, want none when HBBS is unavailable", count)
	}
}

// seedAuditConnRow inserts one open client-reported row directly, as an
// earlier event would have left it.
func seedAuditConnRow(t *testing.T, db *gorm.DB, guid string, connId int64, uuid string) *model.AuditConn {
	t.Helper()
	row := &model.AuditConn{
		Action: model.AuditActionNew, ConnId: connId, Uuid: uuid,
		RegistrationGuid: &guid, Source: model.AuditSourceClient,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed audit conn: %v", err)
	}
	return row
}

func TestAuditConnCloseClosesMatchingRow(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x41), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	row := seedAuditConnRow(t, db, registration.Guid, 7, claimBase64Uuid(1))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, map[string]any{
		"action": "close", "conn_id": 7, "id": "100", "uuid": claimBase64Uuid(1),
	}))
	assertAuditEmptyBody(t, recorder)

	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.CloseTime == 0 {
		t.Fatalf("close_time = 0, want the close instant")
	}
}

func TestAuditConnUpdateWritesMatchingRow(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x42), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	row := seedAuditConnRow(t, db, registration.Guid, 7, claimBase64Uuid(1))

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, map[string]any{
		"conn_id": 7, "id": "100", "uuid": claimBase64Uuid(1),
		"peer": []string{"from-peer", "renamed"},
	}))
	assertAuditEmptyBody(t, recorder)

	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.FromName != "renamed" {
		t.Fatalf("from_name = %q, want the update", stored.FromName)
	}
}

func TestAuditConnCloseAndUpdateNoMatchIs404(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x43), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	row := seedAuditConnRow(t, db, registration.Guid, 7, claimBase64Uuid(1))

	for _, payload := range []map[string]any{
		{"action": "close", "conn_id": 99, "id": "100", "uuid": claimBase64Uuid(1)},
		{"conn_id": 99, "id": "100", "uuid": claimBase64Uuid(1), "peer": []string{"from-peer", "clobber"}},
	} {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, payload))
		if recorder.Code != http.StatusNotFound || recorder.Body.String() != "" {
			t.Fatalf("response = %d %q, want empty 404", recorder.Code, recorder.Body.String())
		}
	}
	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.CloseTime != 0 || stored.FromName != "" {
		t.Fatalf("no-match event changed the row: %+v", stored)
	}
}

// A payload session id that matches no open row is stale: it is 404 and never
// falls back to another row sharing the GUID, conn_id and UUID.
func TestAuditConnStaleSessionIdDoesNotFallBack(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x46), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	row := seedAuditConnRow(t, db, registration.Guid, 7, claimBase64Uuid(1))
	if err := db.Model(row).Update("session_id", "42").Error; err != nil {
		t.Fatalf("seed session: %v", err)
	}

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, map[string]any{
		"conn_id": 7, "id": "100", "uuid": claimBase64Uuid(1),
		"session_id": 777, "peer": []string{"from-peer", "clobber"},
	}))
	if recorder.Code != http.StatusNotFound || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 404", recorder.Code, recorder.Body.String())
	}
	var stored model.AuditConn
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("load row: %v", err)
	}
	if stored.FromName != "" || stored.SessionId != "42" {
		t.Fatalf("stale session event changed the row: %+v", stored)
	}

	// The matching session still selects the row.
	recorder = callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, map[string]any{
		"conn_id": 7, "id": "100", "uuid": claimBase64Uuid(1),
		"session_id": 42, "peer": []string{"from-peer", "renamed"},
	}))
	assertAuditEmptyBody(t, recorder)
	if err := db.First(&stored, row.Id).Error; err != nil {
		t.Fatalf("reload row: %v", err)
	}
	if stored.FromName != "renamed" {
		t.Fatalf("row = %+v, want the session-selected update", stored)
	}
}

func TestAuditConnCloseAndUpdateAmbiguousIs409(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x44), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	rows := []*model.AuditConn{
		seedAuditConnRow(t, db, registration.Guid, 7, claimBase64Uuid(1)),
		seedAuditConnRow(t, db, registration.Guid, 7, claimBase64Uuid(1)),
	}

	for _, payload := range []map[string]any{
		{"action": "close", "conn_id": 7, "id": "100", "uuid": claimBase64Uuid(1)},
		{"conn_id": 7, "id": "100", "uuid": claimBase64Uuid(1), "peer": []string{"from-peer", "clobber"}},
	} {
		recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, payload))
		if recorder.Code != http.StatusConflict || recorder.Body.String() != "" {
			t.Fatalf("response = %d %q, want empty 409", recorder.Code, recorder.Body.String())
		}
	}
	for _, row := range rows {
		var stored model.AuditConn
		if err := db.First(&stored, row.Id).Error; err != nil {
			t.Fatalf("load row: %v", err)
		}
		if stored.CloseTime != 0 || stored.FromName != "" {
			t.Fatalf("ambiguous event was guessed: %+v", stored)
		}
	}
}

// A stock RustDesk 1.5.5 client posts "new" on connection open before login is
// parsed, so that event carries session_id 0 and is stored with an empty
// session id. The post-login update and later close carry the client's
// non-zero session id and must correlate to that same open row.
func TestAuditConnStockClientSessionFlow(t *testing.T) {
	db, lookup := setupAuditController(t)
	registration := service.PeerRegistration{Guid: claimGuid(0x48), Id: "100", Uuid: claimHexUuid(1)}
	lookup.registrations["100"] = registration
	uuid := claimBase64Uuid(1)

	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, map[string]any{
		"action": "new", "conn_id": 7, "id": "100", "uuid": uuid,
		"ip": "192.0.2.9", "session_id": 0, "nonce": "open-nonce",
	}))
	assertAuditEmptyBody(t, recorder)

	var row model.AuditConn
	if err := db.First(&row).Error; err != nil {
		t.Fatalf("load new row: %v", err)
	}
	if row.CloseTime != 0 || row.SessionId != "" {
		t.Fatalf("new row = %+v, want an open row with an empty session id", row)
	}

	recorder = callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, map[string]any{
		"conn_id": 7, "id": "100", "uuid": uuid, "session_id": 12345,
		"peer": []string{"client-id", "client name"}, "type": 2,
	}))
	assertAuditEmptyBody(t, recorder)

	if err := db.First(&row, row.Id).Error; err != nil {
		t.Fatalf("reload updated row: %v", err)
	}
	if row.SessionId != "12345" || row.FromPeer != "client-id" ||
		row.FromName != "client name" || row.Type != 2 || row.CloseTime != 0 {
		t.Fatalf("updated row = %+v, want session, peer, type and still open", row)
	}

	recorder = callPeerClaimHandler(t, (&Audit{}).AuditConn, auditJSON(t, map[string]any{
		"action": "close", "conn_id": 7, "id": "100", "uuid": uuid,
		"session_id": 12345,
	}))
	assertAuditEmptyBody(t, recorder)

	if err := db.First(&row, row.Id).Error; err != nil {
		t.Fatalf("reload closed row: %v", err)
	}
	if row.CloseTime == 0 || row.SessionId != "12345" || row.FromPeer != "client-id" ||
		row.FromName != "client name" || row.Type != 2 {
		t.Fatalf("closed row = %+v, want the close time and preserved fields", row)
	}

	history, err := service.AllService.AuditService.AuditConnListChecked(service.GlobalScope(), 1, 10, nil)
	if err != nil {
		t.Fatalf("load admin audit history: %v", err)
	}
	if history.Total != 1 || len(history.AuditConns) != 1 {
		t.Fatalf("history = %+v, want the one connection row", history)
	}
	listed := history.AuditConns[0]
	if listed.SessionId != "12345" || listed.FromPeer != "client-id" ||
		listed.FromName != "client name" || listed.Type != 2 || listed.CloseTime == 0 {
		t.Fatalf("history row = %+v, want session, peer, type and close time", listed)
	}
}

func TestAuditConnStoreFailureIs500(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x45), Id: "100", Uuid: claimHexUuid(1),
	}
	if err := db.Migrator().DropTable(&model.AuditConn{}); err != nil {
		t.Fatalf("drop audit table: %v", err)
	}
	body := auditJSON(t, auditConnPayload("100", claimBase64Uuid(1), "nonce-1", ""))
	recorder := callPeerClaimHandler(t, (&Audit{}).AuditConn, body)
	if recorder.Code != http.StatusInternalServerError || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 500", recorder.Code, recorder.Body.String())
	}
}

func TestAuditFileStoreFailureIs500(t *testing.T) {
	db, lookup := setupAuditController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x47), Id: "100", Uuid: claimHexUuid(1),
	}
	if err := db.Migrator().DropTable(&model.AuditFile{}); err != nil {
		t.Fatalf("drop audit file table: %v", err)
	}
	body := auditJSON(t, auditFilePayload("100", claimBase64Uuid(1), "file-nonce", ""))
	recorder := callPeerClaimHandler(t, (&Audit{}).AuditFile, body)
	if recorder.Code != http.StatusInternalServerError || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 500", recorder.Code, recorder.Body.String())
	}
}
