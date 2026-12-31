package api

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"log/slog"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// controllerClaimLookup is the HBBS point-read seam for endpoint tests.
type controllerClaimLookup struct {
	registrations map[string]service.PeerRegistration
	err           error
	calls         int
}

func (f *controllerClaimLookup) GetRegistrationById(id string) (*service.PeerRegistration, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	registration, ok := f.registrations[id]
	if !ok {
		return nil, service.ErrPeerNotFound
	}
	return &registration, nil
}

func setupPeerClaimController(t *testing.T) (*gorm.DB, *controllerClaimLookup) {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "claim.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{},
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
	if err := db.AutoMigrate(&model.Peer{}, &model.DeviceDeployment{}, &model.Organization{}); err != nil {
		t.Fatalf("migrate peer table: %v", err)
	}
	previousDB, previousServices := service.DB, service.AllService
	previousLogger := global.Logger
	logger := slog.New(slog.DiscardHandler)
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.Logger = previousLogger
	})
	lookup := &controllerClaimLookup{registrations: map[string]service.PeerRegistration{}}
	service.DB = db
	service.AllService = &service.Service{PeerService: &service.PeerService{ClaimLookup: lookup}}
	global.Logger = logger
	return db, lookup
}

func claimUuidBytes(seed byte) []byte {
	b := make([]byte, 16)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func claimHexUuid(seed byte) string {
	return hex.EncodeToString(claimUuidBytes(seed))
}

func claimBase64Uuid(seed byte) string {
	return base64.StdEncoding.EncodeToString(claimUuidBytes(seed))
}

func claimGuid(seed byte) string {
	return fmt.Sprintf("%032x", seed)
}

func callPeerClaimHandler(t *testing.T, handler func(*gin.Context), body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.RemoteAddr = "192.0.2.55:1234"
	handler(c)
	// A real server flushes the status when the handler returns; the
	// recorder only sees it once the writer is flushed.
	c.Writer.WriteHeaderNow()
	return recorder
}

func countControllerPeers(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	if err := db.Model(&model.Peer{}).Count(&count).Error; err != nil {
		t.Fatalf("count peers: %v", err)
	}
	return count
}

// statementLogger records every SQL statement GORM executes, including raw
// Exec and Create paths that Query/Update callback counters do not see.
type statementLogger struct {
	statements []string
}

func (l *statementLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface { return l }
func (l *statementLogger) Info(context.Context, string, ...interface{})     {}
func (l *statementLogger) Warn(context.Context, string, ...interface{})     {}
func (l *statementLogger) Error(context.Context, string, ...interface{})    {}
func (l *statementLogger) Trace(_ context.Context, _ time.Time, statement func() (string, int64), _ error) {
	sql, _ := statement()
	l.statements = append(l.statements, sql)
}

func TestSysInfoEndpointCreatesProjectionAndWritesInventory(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x31), Id: "100", Uuid: claimHexUuid(1),
	}
	body := fmt.Sprintf(
		`{"id":"100","uuid":%q,"hostname":"host","cpu":"cpu","memory":"mem","os":"os","username":"user","version":"ver"}`,
		claimBase64Uuid(1),
	)
	recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, body)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "SYSINFO_UPDATED" {
		t.Fatalf("response = %d %q, want 200 SYSINFO_UPDATED", recorder.Code, recorder.Body.String())
	}
	var peer model.Peer
	if err := db.First(&peer).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if peer.Guid == nil || *peer.Guid != claimGuid(0x31) || peer.Id != "100" ||
		peer.Uuid != claimBase64Uuid(1) ||
		peer.Hostname != "host" || peer.Cpu != "cpu" || peer.Memory != "mem" ||
		peer.Os != "os" || peer.Username != "user" || peer.Version != "ver" ||
		peer.LastSysinfoAt == 0 {
		t.Fatalf("peer after sysinfo = %+v", peer)
	}
	if peer.UserId != 0 || peer.GroupId != 0 || peer.Alias != "" ||
		peer.MatchState != model.PeerMatchStateMatched ||
		peer.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("sysinfo wrote owner or projection state: %+v", peer)
	}
}

func TestSysInfoEndpointRegistrationNotFound(t *testing.T) {
	db, _ := setupPeerClaimController(t)
	body := fmt.Sprintf(`{"id":"100","uuid":%q,"hostname":"host"}`, claimBase64Uuid(2))
	recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, body)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "ID_NOT_FOUND" {
		t.Fatalf("response = %d %q, want exactly 200 ID_NOT_FOUND", recorder.Code, recorder.Body.String())
	}
	if count := countControllerPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no write", count)
	}
}

func TestSysInfoEndpointIdentityMismatch(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x32), Id: "100", Uuid: claimHexUuid(3),
	}
	guid := claimGuid(0x32)
	peer := model.Peer{
		Id: "100", Uuid: claimBase64Uuid(4), Hostname: "old", Guid: &guid,
		MatchState: model.PeerMatchStateMatched, Alias: "office", GroupId: 2, UserId: 3,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	body := fmt.Sprintf(`{"id":"100","uuid":%q,"hostname":"new"}`, claimBase64Uuid(4))
	recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, body)
	if recorder.Code != http.StatusForbidden || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 403", recorder.Code, recorder.Body.String())
	}
	var saved model.Peer
	if err := db.First(&saved, peer.RowId).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "old" || saved.LastSysinfoAt != 0 || saved.Alias != "office" ||
		saved.GroupId != 2 || saved.UserId != 3 || saved.Uuid != claimBase64Uuid(4) {
		t.Fatalf("mismatch wrote: %+v", saved)
	}
}

func TestSysInfoEndpointHBBSUnavailable(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	lookup.err = errors.New("connect to server command port: connection refused")
	body := fmt.Sprintf(`{"id":"100","uuid":%q,"hostname":"host"}`, claimBase64Uuid(5))
	recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, body)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Body.String() != "" {
		t.Fatalf("response = %d %q, want empty 503", recorder.Code, recorder.Body.String())
	}
	if count := countControllerPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no write", count)
	}
}

func TestSysInfoEndpointRejectsMalformedClaim(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	body := fmt.Sprintf(`{"id":"a b","uuid":%q}`, claimBase64Uuid(6))
	recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, body)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("response = %d, want 400", recorder.Code)
	}
	if lookup.calls != 0 {
		t.Fatalf("malformed claim reached HBBS %d times", lookup.calls)
	}
	if count := countControllerPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no write", count)
	}
}

// The heartbeat path validates and records in memory: no HBBS lookup and no
// database I/O, and always the stock empty 200. Lazy persistence is driven by
// the admin detail view, covered by the service and admin tests.
func TestHeartbeatEndpointRecordsWithoutOriginOrStore(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x33), Id: "100", Uuid: claimHexUuid(7),
	}
	guid := claimGuid(0x33)
	peer := model.Peer{
		Id: "100", Uuid: claimBase64Uuid(7), Guid: &guid,
		MatchState: model.PeerMatchStateMatched, Alias: "office", GroupId: 2, UserId: 3,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	plane := service.NewHeartbeatPlane(service.HeartbeatPlaneConfig{})
	previousPlane := service.AllService.PeerService.Heartbeats
	t.Cleanup(func() { service.AllService.PeerService.Heartbeats = previousPlane })
	service.AllService.PeerService.Heartbeats = plane

	queries, updates := 0, 0
	if err := db.Callback().Query().Before("gorm:query").Register("test:heartbeat_query_counter", func(*gorm.DB) { queries++ }); err != nil {
		t.Fatalf("register query counter: %v", err)
	}
	if err := db.Callback().Update().Before("gorm:update").Register("test:heartbeat_update_counter", func(*gorm.DB) { updates++ }); err != nil {
		t.Fatalf("register update counter: %v", err)
	}
	// The callback counters miss raw statements: a failing statement logger
	// proves no Exec, Create or Row path is taken either.
	previousLogger := db.Logger
	statements := &statementLogger{}
	db.Logger = statements
	defer func() { db.Logger = previousLogger }()

	body := fmt.Sprintf(`{"id":"100","uuid":%q}`, claimBase64Uuid(7))
	recorder := callPeerClaimHandler(t, (&Index{}).Heartbeat, body)
	if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("response = %d %q, want 200 {}", recorder.Code, recorder.Body.String())
	}
	if lookup.calls != 0 {
		t.Fatalf("heartbeat called HBBS %d times, want 0", lookup.calls)
	}
	if queries != 0 || updates != 0 {
		t.Fatalf("heartbeat database calls: queries=%d updates=%d, want 0", queries, updates)
	}
	if len(statements.statements) != 0 {
		t.Fatalf("heartbeat executed SQL: %v", statements.statements)
	}
	observation, recorded := plane.Lookup("100")
	if !recorded || observation.Uuid != claimHexUuid(7) ||
		observation.Ip != "192.0.2.55" || observation.Observed == 0 {
		t.Fatalf("recorded observation = %+v, %v", observation, recorded)
	}

	// Invalid claims, mismatched identities and unknown ids never fail the
	// request: they are observations the writer later refuses.
	for _, bad := range []string{
		fmt.Sprintf(`{"id":"100","uuid":%q}`, claimBase64Uuid(8)),
		fmt.Sprintf(`{"id":"404","uuid":%q}`, claimBase64Uuid(9)),
		`{"id":"a b","uuid":"not-a-uuid"}`,
		`{`,
	} {
		recorder = callPeerClaimHandler(t, (&Index{}).Heartbeat, bad)
		if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
			t.Fatalf("bad claim %q response = %d %q, want 200 {}", bad, recorder.Code, recorder.Body.String())
		}
	}
	if lookup.calls != 0 || queries != 0 || updates != 0 {
		t.Fatalf("bad claims touched origin or store: hbbs=%d queries=%d updates=%d", lookup.calls, queries, updates)
	}
	if len(statements.statements) != 0 {
		t.Fatalf("bad claims executed SQL: %v", statements.statements)
	}
	db.Logger = previousLogger
	var saved model.Peer
	if err := db.First(&saved, peer.RowId).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.LastOnlineTime != 0 || saved.LastOnlineIp != "" ||
		saved.Alias != "office" || saved.GroupId != 2 || saved.UserId != 3 ||
		saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("heartbeat wrote synchronously: %+v", saved)
	}
	if count := countControllerPeers(t, db); count != 1 {
		t.Fatalf("peer count = %d, want no row created", count)
	}
}

// The unauthenticated report bodies are bounded before binding: an oversized
// body is answered with an empty 413 and never reaches HBBS or the database.
func TestPeerReportEndpointsRejectOversizedBody(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x34), Id: "100", Uuid: claimHexUuid(10),
	}
	oversized := fmt.Sprintf(
		`{"id":"100","uuid":%q,"hostname":%q}`,
		claimBase64Uuid(10), strings.Repeat("a", int(maxPeerReportBodyBytes)+1),
	)

	recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, oversized)
	if recorder.Code != http.StatusRequestEntityTooLarge || recorder.Body.Len() != 0 {
		t.Fatalf("sysinfo response = %d %q, want empty 413", recorder.Code, recorder.Body.String())
	}
	recorder = callPeerClaimHandler(t, (&Index{}).Heartbeat, oversized)
	if recorder.Code != http.StatusRequestEntityTooLarge || recorder.Body.Len() != 0 {
		t.Fatalf("heartbeat response = %d %q, want empty 413", recorder.Code, recorder.Body.String())
	}
	if lookup.calls != 0 {
		t.Fatalf("oversized body reached HBBS %d times", lookup.calls)
	}
	if count := countControllerPeers(t, db); count != 0 {
		t.Fatalf("peer count = %d, want no write", count)
	}
}

// Over-cap and control-laden inventory is rejected before the claim lookup, so
// it can neither create a projection row nor store a value.
func TestSysInfoEndpointRejectsInvalidInventory(t *testing.T) {
	tests := []struct {
		name  string
		field string
		value string
	}{
		{"hostname over cap", "hostname", strings.Repeat("h", service.PeerInventoryHostnameMaxBytes+1)},
		{"username over cap", "username", strings.Repeat("u", service.PeerInventoryUsernameMaxBytes+1)},
		{"os over cap", "os", strings.Repeat("o", service.PeerInventoryOsMaxBytes+1)},
		{"cpu over cap", "cpu", strings.Repeat("c", service.PeerInventoryCpuMaxBytes+1)},
		{"memory over cap", "memory", strings.Repeat("m", service.PeerInventoryMemoryMaxBytes+1)},
		{"version over cap", "version", strings.Repeat("v", service.PeerInventoryVersionMaxBytes+1)},
		{"hostname NUL", "hostname", "host\x00name"},
		{"os control", "os", "os\x1b"},
		{"version DEL", "version", "ver\x7f"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			db, lookup := setupPeerClaimController(t)
			lookup.registrations["100"] = service.PeerRegistration{
				Guid: claimGuid(0x35), Id: "100", Uuid: claimHexUuid(11),
			}
			raw, err := json.Marshal(map[string]string{
				"id": "100", "uuid": claimBase64Uuid(11), test.field: test.value,
			})
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, string(raw))
			if recorder.Code != http.StatusBadRequest || recorder.Body.Len() != 0 {
				t.Fatalf("response = %d %q, want empty 400", recorder.Code, recorder.Body.String())
			}
			if lookup.calls != 0 {
				t.Fatalf("invalid inventory reached HBBS %d times", lookup.calls)
			}
			if count := countControllerPeers(t, db); count != 0 {
				t.Fatalf("peer count = %d, want no write", count)
			}
		})
	}
}

// Values exactly at the documented caps are accepted and stored untruncated.
func TestSysInfoEndpointAcceptsInventoryAtCaps(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x36), Id: "100", Uuid: claimHexUuid(12),
	}
	atCaps := map[string]string{
		"id":       "100",
		"uuid":     claimBase64Uuid(12),
		"hostname": strings.Repeat("h", service.PeerInventoryHostnameMaxBytes),
		"username": strings.Repeat("u", service.PeerInventoryUsernameMaxBytes),
		"os":       strings.Repeat("o", service.PeerInventoryOsMaxBytes),
		"cpu":      strings.Repeat("c", service.PeerInventoryCpuMaxBytes),
		"memory":   strings.Repeat("m", service.PeerInventoryMemoryMaxBytes),
		"version":  strings.Repeat("v", service.PeerInventoryVersionMaxBytes),
	}
	raw, err := json.Marshal(atCaps)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	recorder := callPeerClaimHandler(t, (&Peer{}).SysInfo, string(raw))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "SYSINFO_UPDATED" {
		t.Fatalf("response = %d %q, want 200 SYSINFO_UPDATED", recorder.Code, recorder.Body.String())
	}
	var peer model.Peer
	if err := db.First(&peer).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if peer.Hostname != atCaps["hostname"] || peer.Username != atCaps["username"] ||
		peer.Os != atCaps["os"] || peer.Cpu != atCaps["cpu"] ||
		peer.Memory != atCaps["memory"] || peer.Version != atCaps["version"] {
		t.Fatalf("stored inventory differs from the accepted values: %+v", peer)
	}
}

// A failed inventory update answers an empty 500, while heartbeat keeps the
// stock empty 200 and writes nothing even when every update fails: it has no
// database work on the request path.
func TestPeerReportEndpointsStoreFailure(t *testing.T) {
	db, lookup := setupPeerClaimController(t)
	lookup.registrations["100"] = service.PeerRegistration{
		Guid: claimGuid(0x37), Id: "100", Uuid: claimHexUuid(13),
	}
	guid := claimGuid(0x37)
	peer := model.Peer{
		Id: "100", Uuid: claimBase64Uuid(13), Guid: &guid, Hostname: "kept",
		MatchState: model.PeerMatchStateMatched,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	if err := db.Callback().Update().Before("gorm:update").Register("test:peer_report_store_failure", func(tx *gorm.DB) {
		tx.AddError(errors.New("database is locked"))
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}

	recorder := callPeerClaimHandler(
		t, (&Peer{}).SysInfo,
		fmt.Sprintf(`{"id":"100","uuid":%q,"hostname":"new"}`, claimBase64Uuid(13)),
	)
	if recorder.Code != http.StatusInternalServerError || recorder.Body.Len() != 0 {
		t.Fatalf("sysinfo response = %d %q, want empty 500", recorder.Code, recorder.Body.String())
	}
	recorder = callPeerClaimHandler(
		t, (&Index{}).Heartbeat,
		fmt.Sprintf(`{"id":"100","uuid":%q}`, claimBase64Uuid(13)),
	)
	if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("heartbeat response = %d %q, want 200 {}", recorder.Code, recorder.Body.String())
	}
	var saved model.Peer
	if err := db.First(&saved, peer.RowId).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.Hostname != "kept" || saved.LastOnlineTime != 0 {
		t.Fatalf("store failure wrote: %+v", saved)
	}
}
