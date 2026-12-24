package admin

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/gorm"
	"log/slog"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// adminPeerLookup is the HBBS point-read seam in the controller package.
type adminPeerLookup struct {
	registrations map[string]service.PeerRegistration
	err           error
	calls         int
}

func (f *adminPeerLookup) GetRegistrationById(id string) (*service.PeerRegistration, error) {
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

func adminGuid(seed byte) string { return fmt.Sprintf("%032x", seed) }

func adminHexUuid(seed byte) string { return fmt.Sprintf("%032x", seed) }

func countRows(t *testing.T, db *gorm.DB, value any) int64 {
	t.Helper()
	var count int64
	if err := db.Model(value).Count(&count).Error; err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return count
}

func adminBase64Uuid(t *testing.T, hexUuid string) string {
	t.Helper()
	raw, err := hex.DecodeString(hexUuid)
	if err != nil {
		t.Fatalf("decode uuid: %v", err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// setupPeerAdminController provides the presence database plus the globals the
// peer handlers read (validator, i18n and the HBBS lookup seam).
func setupPeerAdminController(t *testing.T) (*gorm.DB, *adminPeerLookup) {
	t.Helper()
	db := setupPresenceAdminDB(t)
	previousValidator, previousConfig := global.Validator, global.Config
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		global.Validator, global.Config = previousValidator, previousConfig
		global.Localizer, global.Logger = previousLocalizer, previousLogger
	})
	global.ApiInitValidator()
	global.Config = config.Config{Lang: "en"}
	logger := slog.New(slog.DiscardHandler)
	global.Logger = logger
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	lookup := &adminPeerLookup{registrations: map[string]service.PeerRegistration{}}
	service.AllService.PeerService.ClaimLookup = lookup
	return db, lookup
}

func peerCaller(id uint, role model.Role) *model.User {
	return &model.User{
		IdModel: model.IdModel{Id: id}, Username: string(role), Role: role,
		Status: model.COMMON_STATUS_ENABLE,
	}
}

func callPeerHandler(t *testing.T, handler func(*gin.Context), method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	return callPeerHandlerAs(t, peerCaller(1, model.RoleOperator), handler, method, target, body)
}

func callPeerHandlerAs(t *testing.T, caller *model.User, handler func(*gin.Context), method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, target, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if caller != nil {
		c.Set("curUser", caller)
	}
	handler(c)
	return w
}

type peerEnvelope struct {
	Code int             `json:"code"`
	Data json.RawMessage `json:"data"`
}

func decodePeerEnvelope(t *testing.T, w *httptest.ResponseRecorder) peerEnvelope {
	t.Helper()
	var payload peerEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return payload
}

func TestPeerDetailIncludesComputedPresence(t *testing.T) {
	db, _ := setupPeerAdminController(t)
	guid := adminGuid(1)
	createPeer(t, db, model.Peer{
		Id: "device", Guid: &guid, MatchState: model.PeerMatchStateMatched, HbbsOnline: true,
		Alias: "office", Note: "rack 4",
	})
	var peer model.Peer
	if err := db.Where("id = ?", "device").First(&peer).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	detail := func() (string, int64) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: strconv.Itoa(int(peer.RowId))}}
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		(&Peer{}).Detail(c)
		payload := decodePeerEnvelope(t, w)
		if payload.Code != 0 {
			t.Fatalf("detail failed: %s", w.Body.String())
		}
		var data struct {
			Presence           string `json:"presence"`
			PresenceSnapshotAt int64  `json:"presence_snapshot_at"`
			Alias              string `json:"alias"`
			Note               string `json:"note"`
		}
		if err := json.Unmarshal(payload.Data, &data); err != nil {
			t.Fatalf("decode detail data: %v", err)
		}
		if data.Alias != "office" || data.Note != "rack 4" {
			t.Fatalf("detail metadata = %q/%q, want office/rack 4", data.Alias, data.Note)
		}
		return data.Presence, data.PresenceSnapshotAt
	}

	if presence, snapshot := detail(); presence != model.PeerPresenceOnline || snapshot != presenceTestNow {
		t.Fatalf("detail presence = %q at %d, want online at %d", presence, snapshot, presenceTestNow)
	}
	// A stale snapshot makes the same row unknown, and the response reports
	// the snapshot time actually used.
	if err := db.Model(&model.PresenceSnapshot{}).Where("id = ?", model.PresenceSnapshotID).
		Update("synced_at", presenceTestNow-model.PeerPresenceWindowSeconds).Error; err != nil {
		t.Fatalf("age snapshot: %v", err)
	}
	if presence, snapshot := detail(); presence != model.PeerPresenceUnknown ||
		snapshot != presenceTestNow-model.PeerPresenceWindowSeconds {
		t.Fatalf("detail presence = %q at %d, want unknown at the stale snapshot", presence, snapshot)
	}
}

func TestPeerCreateIsUpdateOnlyImportAlias(t *testing.T) {
	db, lookup := setupPeerAdminController(t)
	registration := service.PeerRegistration{
		Guid: adminGuid(2), Id: "200", Uuid: adminHexUuid(2), Status: 1,
	}
	lookup.registrations["200"] = registration

	// An unknown id keeps the legacy error envelope and creates nothing.
	w := callPeerHandler(t, (&Peer{}).Create, http.MethodPost, "/", `{"id":"404","alias":"lost"}`)
	if payload := decodePeerEnvelope(t, w); payload.Code == 0 {
		t.Fatalf("unknown id succeeded: %s", w.Body.String())
	}
	if count := countRows(t, db, &model.Peer{}); count != 0 {
		t.Fatalf("peer rows after an unknown id = %d, want 0", count)
	}

	// A known registration updates metadata; uuid is ignored and the row is
	// created from the registration, never from the payload.
	w = callPeerHandler(t, (&Peer{}).Create, http.MethodPost, "/",
		fmt.Sprintf(`{"id":"200","alias":"office","hostname":"host","uuid":%q}`, strings.Repeat("f", 32)))
	if payload := decodePeerEnvelope(t, w); payload.Code != 0 {
		t.Fatalf("create alias failed: %s", w.Body.String())
	}
	var rows []model.Peer
	if err := db.Find(&rows).Error; err != nil || len(rows) != 1 {
		t.Fatalf("peer rows = %d, %v; want 1", len(rows), err)
	}
	created := rows[0]
	if created.Guid == nil || *created.Guid != registration.Guid ||
		created.Id != registration.Id || created.Uuid != adminBase64Uuid(t, registration.Uuid) ||
		created.Alias != "office" || created.Hostname != "host" ||
		created.MatchState != model.PeerMatchStateMatched {
		t.Fatalf("created row = %+v", created)
	}

	// Repeating the call updates the same row instead of inserting another.
	w = callPeerHandler(t, (&Peer{}).Create, http.MethodPost, "/", `{"id":"200","alias":"renamed"}`)
	if payload := decodePeerEnvelope(t, w); payload.Code != 0 {
		t.Fatalf("repeat create alias failed: %s", w.Body.String())
	}
	if count := countRows(t, db, &model.Peer{}); count != 1 {
		t.Fatalf("peer rows after repeat = %d, want 1", count)
	}

	// HBBS unavailable is a 503, not a legacy envelope success.
	lookup.err = errors.New("hbbs timeout")
	w = callPeerHandler(t, (&Peer{}).Create, http.MethodPost, "/", `{"id":"200","alias":"again"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}

func TestPeerImportBoundsAndUnavailableHBBS(t *testing.T) {
	db, lookup := setupPeerAdminController(t)
	oversized := make([]string, service.PeerImportMaxRows+1)
	for i := range oversized {
		oversized[i] = fmt.Sprintf(`{"id":"%d"}`, i+1)
	}
	w := callPeerHandler(t, (&Peer{}).Import, http.MethodPost, "/", `{"rows":[`+strings.Join(oversized, ",")+`]}`)
	if payload := decodePeerEnvelope(t, w); payload.Code == 0 {
		t.Fatalf("oversized import succeeded: %s", w.Body.String())
	}
	if count := countRows(t, db, &model.Peer{}); count != 0 {
		t.Fatalf("peer rows after a rejected payload = %d, want 0", count)
	}

	lookup.err = errors.New("hbbs timeout")
	w = callPeerHandler(t, (&Peer{}).Import, http.MethodPost, "/", `{"rows":[{"id":"300","alias":"x"}]}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	if count := countRows(t, db, &model.Peer{}); count != 0 {
		t.Fatalf("peer rows after an HBBS failure = %d, want 0", count)
	}

	// A resolvable id returns the per-row result list.
	lookup.err = nil
	lookup.registrations["300"] = service.PeerRegistration{Guid: adminGuid(3), Id: "300", Uuid: adminHexUuid(3)}
	w = callPeerHandler(t, (&Peer{}).Import, http.MethodPost, "/", `{"rows":[{"id":"300","alias":"x"},{"id":"404"}]}`)
	payload := decodePeerEnvelope(t, w)
	if payload.Code != 0 {
		t.Fatalf("import failed: %s", w.Body.String())
	}
	var results []service.PeerImportResult
	if err := json.Unmarshal(payload.Data, &results); err != nil {
		t.Fatalf("decode results: %v", err)
	}
	if len(results) != 2 || results[0].Result != service.PeerImportResultUpdated ||
		results[1].Result != service.PeerImportResultNotFound {
		t.Fatalf("results = %+v", results)
	}
}

// TestPeerCreateAliasIgnoresGroupAndAssignment pins that the deprecated create
// alias only writes metadata: a payload group_id is ignored and a legacy
// unverified assignment is preserved, with no assignment audit entry.
func TestPeerCreateAliasIgnoresGroupAndAssignment(t *testing.T) {
	db, lookup := setupPeerAdminController(t)
	if err := db.AutoMigrate(&model.ServerAudit{}); err != nil {
		t.Fatalf("migrate server audit: %v", err)
	}
	registration := service.PeerRegistration{Guid: adminGuid(5), Id: "500", Uuid: adminHexUuid(5), Status: 0}
	lookup.registrations["500"] = registration
	peer := model.Peer{
		Id: "500", Uuid: adminBase64Uuid(t, registration.Uuid), Guid: &registration.Guid,
		MatchState: model.PeerMatchStateMatched, UserId: 5, GroupId: 7,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}
	if err := db.Create(&peer).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}

	w := callPeerHandler(t, (&Peer{}).Create, http.MethodPost, "/",
		`{"id":"500","group_id":9,"alias":"renamed"}`)
	if payload := decodePeerEnvelope(t, w); payload.Code != 0 {
		t.Fatalf("create alias failed: %s", w.Body.String())
	}
	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.GroupId != 7 || saved.UserId != 5 ||
		saved.AssignmentState != model.PeerAssignmentStateUnverified || saved.Alias != "renamed" {
		t.Fatalf("create alias changed group/assignment: %+v", saved)
	}
	var audits int64
	if err := db.Model(&model.ServerAudit{}).
		Where("action = ?", model.ServerAuditActionPeerAssign).Count(&audits).Error; err != nil {
		t.Fatalf("count assignment audits: %v", err)
	}
	if audits != 0 {
		t.Fatalf("create alias wrote %d assignment audit rows", audits)
	}
}
