package my

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func newMyPeerTest(t *testing.T) (*gorm.DB, *model.User) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.Peer{}, &model.UserToken{}, &model.ServerAudit{}, &model.PresenceSnapshot{},
		&model.Organization{}, &model.Group{}, &model.User{}, &model.DeviceGroup{},
	); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices := service.DB, service.AllService
	previousGlobalDB := global.DB
	previousLocalizer := global.Localizer
	service.DB = db
	global.DB = db
	service.AllService = &service.Service{UserService: &service.UserService{}, PeerService: &service.PeerService{}}
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
	); err != nil {
		t.Fatalf("add messages: %v", err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.DB = previousGlobalDB
		global.Localizer = previousLocalizer
	})
	return db, &model.User{IdModel: model.IdModel{Id: 1}, Username: "caller"}
}

func deviceUuidBytes(seed byte) []byte {
	b := make([]byte, 16)
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func deviceUuidBase64(seed byte) string {
	return base64.StdEncoding.EncodeToString(deviceUuidBytes(seed))
}

func deviceUuidHex(seed byte) string {
	return hex.EncodeToString(deviceUuidBytes(seed))
}

func createMyPeerToken(t *testing.T, db *gorm.DB, userId uint, token, deviceUuid string) {
	t.Helper()
	if err := db.Create(&model.UserToken{UserId: userId, Token: token, DeviceUuid: deviceUuid}).Error; err != nil {
		t.Fatalf("create token %q: %v", token, err)
	}
}

func remainingMyPeerTokens(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var tokens []model.UserToken
	if err := db.Order("id ASC").Find(&tokens).Error; err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(tokens))
	for i, token := range tokens {
		names[i] = token.Token
	}
	return names
}

// callMyPeerAction invokes a handler and decodes the explicit revocation payload.
func callMyPeerAction(t *testing.T, caller *model.User, handler gin.HandlerFunc, body string) (int, int64) {
	t.Helper()
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Set("curUser", caller)
	handler(context)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Revoked int64 `json:"revoked"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return payload.Code, payload.Data.Revoked
}

func TestMyPeerDeleteRevokesOnlyOwnDeviceSessions(t *testing.T) {
	db, caller := newMyPeerTest(t)
	peer := &model.Peer{
		Id: "device-1", Uuid: deviceUuidBase64(1), UserId: caller.Id, GroupId: 9,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	if err := db.Create(peer).Error; err != nil {
		t.Fatal(err)
	}
	createMyPeerToken(t, db, caller.Id, "own-base64", deviceUuidBase64(1))
	createMyPeerToken(t, db, caller.Id, "own-hex", deviceUuidHex(1))
	createMyPeerToken(t, db, caller.Id, "own-other-device", deviceUuidBase64(2))
	createMyPeerToken(t, db, 2, "other-user-same-device", deviceUuidBase64(1))

	code, revoked := callMyPeerAction(t, caller, (&Peer{}).Delete, fmt.Sprintf(`{"row_id":%d}`, peer.RowId))
	if code != 0 || revoked != 2 {
		t.Fatalf("delete = code %d revoked %d; want 0, 2", code, revoked)
	}
	want := []string{"own-other-device", "other-user-same-device"}
	if got := remainingMyPeerTokens(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining tokens = %v, want %v", got, want)
	}
	var saved model.Peer
	if err := db.First(&saved, peer.RowId).Error; err != nil {
		t.Fatalf("device row removed: %v", err)
	}
	if saved.UserId != caller.Id || saved.GroupId != 9 || saved.Uuid != peer.Uuid ||
		saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("device row changed: %+v", saved)
	}
}

// TestMyPeerDeleteMissingRowIsErrorEnvelope pins the API/audit agreement: a
// requested row that no longer exists is audited as failure/not_found inside
// the transaction, so the endpoint must answer an error envelope, not success.
func TestMyPeerDeleteMissingRowIsErrorEnvelope(t *testing.T) {
	db, caller := newMyPeerTest(t)
	code, revoked := callMyPeerAction(t, caller, (&Peer{}).Delete, `{"row_id":9999}`)
	if code == 0 || revoked != 0 {
		t.Fatalf("missing row delete = code %d revoked %d; want an error envelope", code, revoked)
	}
	var rows []model.ServerAudit
	if err := db.Order("id asc").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Action != model.ServerAuditActionMySessionRevoke ||
		rows[0].Result != model.ServerAuditResultFailure ||
		!strings.Contains(rows[0].Context, "reason=not_found") {
		t.Fatalf("audit rows = %+v, want one failure/not_found entry", rows)
	}
}

// TestMyPeerListShowsOnlyVerifiedOwnedCatalogRows pins the end-user catalog
// scope on the legacy personal list: quarantined, unreconciled and legacy
// unverified rows that retained a user_id are not devices, and another user's
// catalog device is not part of this caller's list. Presence classification is
// not part of this test.
func TestMyPeerListShowsOnlyVerifiedOwnedCatalogRows(t *testing.T) {
	db, caller := newMyPeerTest(t)
	matched := &model.Peer{
		Id: "matched", UserId: caller.Id, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	unverified := &model.Peer{
		Id: "unverified", UserId: caller.Id, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateUnverified,
	}
	quarantined := &model.Peer{
		Id: "quarantined", UserId: caller.Id, MatchState: model.PeerMatchStateQuarantined,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	unreconciled := &model.Peer{
		Id: "unreconciled", UserId: caller.Id, AssignmentState: model.PeerAssignmentStateVerified,
	}
	otherOwner := &model.Peer{
		Id: "other-owner", UserId: 2, MatchState: model.PeerMatchStateMatched,
		AssignmentState: model.PeerAssignmentStateVerified,
	}
	for _, peer := range []*model.Peer{matched, unverified, quarantined, unreconciled, otherOwner} {
		if err := db.Create(peer).Error; err != nil {
			t.Fatalf("create peer: %v", err)
		}
	}

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/?page=1&page_size=100", nil)
	context.Set("curUser", caller)
	(&Peer{}).List(context)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Total int64 `json:"total"`
			List  []struct {
				Id string `json:"id"`
			} `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	if payload.Code != 0 || payload.Data.Total != 1 || len(payload.Data.List) != 1 ||
		payload.Data.List[0].Id != matched.Id {
		t.Fatalf("personal list = code %d total %d list %+v, want only %q",
			payload.Code, payload.Data.Total, payload.Data.List, matched.Id)
	}
}

// TestMyPeerBatchDeleteMissingRowFailsWholeBatch pins the API/audit agreement
// for the batch route too: a requested row that no longer exists is a
// not_found failure, so the endpoint answers an error envelope and the whole
// batch is rolled back instead of silently revoking the other rows.
func TestMyPeerBatchDeleteMissingRowFailsWholeBatch(t *testing.T) {
	db, caller := newMyPeerTest(t)
	first := &model.Peer{Id: "device-1", Uuid: deviceUuidBase64(3), UserId: caller.Id}
	second := &model.Peer{Id: "device-2", Uuid: deviceUuidBase64(4), UserId: caller.Id}
	for _, peer := range []*model.Peer{first, second} {
		if err := db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
	}
	createMyPeerToken(t, db, caller.Id, "own-first", deviceUuidBase64(3))
	createMyPeerToken(t, db, caller.Id, "own-second", deviceUuidHex(4))
	createMyPeerToken(t, db, caller.Id, "own-unrelated", deviceUuidBase64(5))
	createMyPeerToken(t, db, 2, "other-user-first", deviceUuidBase64(3))

	code, revoked := callMyPeerAction(t, caller, (&Peer{}).BatchDelete,
		fmt.Sprintf(`{"row_ids":[%d,9999,%d]}`, first.RowId, second.RowId))
	if code == 0 || revoked != 0 {
		t.Fatalf("batch delete = code %d revoked %d; want an error envelope", code, revoked)
	}
	want := []string{"own-first", "own-second", "own-unrelated", "other-user-first"}
	if got := remainingMyPeerTokens(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining tokens = %v, want the rolled-back %v", got, want)
	}
	for _, peer := range []*model.Peer{first, second} {
		var saved model.Peer
		if err := db.First(&saved, peer.RowId).Error; err != nil {
			t.Fatalf("device row %d removed: %v", peer.RowId, err)
		}
		if saved.UserId != caller.Id || saved.Uuid != peer.Uuid {
			t.Fatalf("device row %d changed: %+v", peer.RowId, saved)
		}
	}
}

type myPeerActionEnvelope struct {
	Status  int
	Code    int
	Revoked int64
	Message string
	Raw     string
}

func enableMyPeerOrgFlag(t *testing.T) {
	t.Helper()
	previousServiceConfig, previousGlobalConfig := service.Config, global.Config
	cfg := &config.Config{App: config.App{OrganizationsEnabled: true}}
	service.Config = cfg
	global.Config = *cfg
	t.Cleanup(func() {
		service.Config = previousServiceConfig
		global.Config = previousGlobalConfig
	})
}

func callMyPeerActionDetailed(t *testing.T, caller *model.User, principal *service.ScopedPrincipal, handler gin.HandlerFunc, body string) myPeerActionEnvelope {
	t.Helper()
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Set("curUser", caller)
	if principal != nil {
		service.StoreRequestPrincipal(context, principal)
	}
	handler(context)
	context.Writer.WriteHeaderNow()
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Revoked int64 `json:"revoked"`
		} `json:"data"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &payload)
	return myPeerActionEnvelope{
		Status: recorder.Code, Code: payload.Code, Message: payload.Message,
		Revoked: payload.Data.Revoked, Raw: recorder.Body.String(),
	}
}

func myPeerAuditRows(t *testing.T, db *gorm.DB, result string) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := db.Where("action = ? AND result = ?", model.ServerAuditActionMySessionRevoke, result).
		Order("id asc").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestMyPeerForeignPeerMatchesMissingErrorEnvelopeFlagOff(t *testing.T) {
	db, caller := newMyPeerTest(t)
	foreignGuid := fmt.Sprintf("%032x", 0xa101)
	foreign := &model.Peer{
		Id: "foreign-peer", Uuid: deviceUuidBase64(0x41), Guid: &foreignGuid,
		UserId: 2, GroupId: 9, AssignmentState: model.PeerAssignmentStateVerified,
	}
	own := &model.Peer{
		Id: "own-peer", Uuid: deviceUuidBase64(0x42), UserId: caller.Id,
		GroupId: 9, AssignmentState: model.PeerAssignmentStateVerified,
	}
	for _, peer := range []*model.Peer{foreign, own} {
		if err := db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
	}
	createMyPeerToken(t, db, caller.Id, "foreign-device-token", deviceUuidBase64(0x41))
	createMyPeerToken(t, db, caller.Id, "own-device-token", deviceUuidBase64(0x42))
	createMyPeerToken(t, db, 2, "foreign-user-token", deviceUuidBase64(0x41))

	foreignRes := callMyPeerActionDetailed(t, caller, nil, (&Peer{}).Delete,
		fmt.Sprintf(`{"row_id":%d}`, foreign.RowId))
	missingRes := callMyPeerActionDetailed(t, caller, nil, (&Peer{}).Delete, `{"row_id":99999}`)
	if foreignRes.Status != http.StatusOK || foreignRes.Code == 0 || foreignRes.Revoked != 0 ||
		foreignRes.Message != missingRes.Message || foreignRes.Message != "Operation failed" {
		t.Fatalf("foreign=%+v missing=%+v, want identical bounded error envelopes", foreignRes, missingRes)
	}
	if strings.Contains(foreignRes.Raw, "record not found") || strings.Contains(foreignRes.Raw, foreign.Id) {
		t.Fatalf("foreign error envelope leaked internals: %s", foreignRes.Raw)
	}
	wantTokens := []string{"foreign-device-token", "own-device-token", "foreign-user-token"}
	if got := remainingMyPeerTokens(t, db); !reflect.DeepEqual(got, wantTokens) {
		t.Fatalf("tokens after foreign/missing revoke = %v, want %v", got, wantTokens)
	}
	if rows := myPeerAuditRows(t, db, model.ServerAuditResultSuccess); len(rows) != 0 {
		t.Fatalf("foreign/missing success audits = %+v, want none", rows)
	}
	for _, row := range myPeerAuditRows(t, db, model.ServerAuditResultFailure) {
		if row.ObjectGuid != nil || row.ObjectId == foreign.Id || row.ObjectId == foreignGuid {
			t.Fatalf("failure audit leaked foreign identity: %+v", row)
		}
	}

	batchRes := callMyPeerActionDetailed(t, caller, nil, (&Peer{}).BatchDelete,
		fmt.Sprintf(`{"row_ids":[%d,%d]}`, own.RowId, foreign.RowId))
	if batchRes.Status != http.StatusOK || batchRes.Code == 0 || batchRes.Revoked != 0 ||
		batchRes.Message != foreignRes.Message {
		t.Fatalf("mixed batch = %+v, want bounded rolled-back error envelope", batchRes)
	}
	if got := remainingMyPeerTokens(t, db); !reflect.DeepEqual(got, wantTokens) {
		t.Fatalf("tokens after mixed batch = %v, want rolled-back %v", got, wantTokens)
	}
	if rows := myPeerAuditRows(t, db, model.ServerAuditResultSuccess); len(rows) != 0 {
		t.Fatalf("mixed batch success audits = %+v, want none", rows)
	}
}

func TestMyPeerForeignPeerMatchesMissingErrorEnvelopeFlagOn(t *testing.T) {
	db, initialCaller := newMyPeerTest(t)
	_ = initialCaller
	enableMyPeerOrgFlag(t)
	orgA := &model.Organization{Name: "My Peer Org A", Status: model.OrganizationStatusEnabled}
	orgB := &model.Organization{Name: "My Peer Org B", Status: model.OrganizationStatusEnabled}
	for _, org := range []*model.Organization{orgA, orgB} {
		if err := db.Create(org).Error; err != nil {
			t.Fatal(err)
		}
	}
	createUser := func(name string, orgID uint) *model.User {
		t.Helper()
		user := &model.User{
			Username: name, Role: model.RoleSelfService, OrganizationId: orgID,
			OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
		}
		if err := db.Create(user).Error; err != nil {
			t.Fatal(err)
		}
		return user
	}
	userA := createUser("my-peer-user-a", orgA.Id)
	userA2 := createUser("my-peer-user-a2", orgA.Id)
	userB := createUser("my-peer-user-b", orgB.Id)
	peers := map[string]*model.Peer{}
	createPeer := func(name string, userID uint, seed byte, guidNum uint64) *model.Peer {
		t.Helper()
		guid := fmt.Sprintf("%032x", guidNum)
		peer := &model.Peer{
			Id: name, Uuid: deviceUuidBase64(seed), Guid: &guid,
			UserId: userID, AssignmentState: model.PeerAssignmentStateVerified,
		}
		if err := db.Create(peer).Error; err != nil {
			t.Fatal(err)
		}
		peers[name] = peer
		return peer
	}
	own := createPeer("my-own-peer", userA.Id, 0x51, 0xa201)
	sameOrg := createPeer("my-same-org-peer", userA2.Id, 0x52, 0xa202)
	crossOrg := createPeer("my-cross-org-peer", userB.Id, 0x53, 0xa203)
	createMyPeerToken(t, db, userA.Id, "my-own-token", own.Uuid)
	createMyPeerToken(t, db, userA.Id, "my-same-org-token", sameOrg.Uuid)
	createMyPeerToken(t, db, userA.Id, "my-cross-org-token", crossOrg.Uuid)
	createMyPeerToken(t, db, userA2.Id, "my-other-owner-token", sameOrg.Uuid)

	missingRes := callMyPeerActionDetailed(t, userA, nil, (&Peer{}).Delete, `{"row_id":99999}`)
	for _, foreign := range []*model.Peer{sameOrg, crossOrg} {
		res := callMyPeerActionDetailed(t, userA, nil, (&Peer{}).Delete,
			fmt.Sprintf(`{"row_id":%d}`, foreign.RowId))
		if res.Status != http.StatusOK || res.Code == 0 || res.Revoked != 0 ||
			res.Message != missingRes.Message || res.Message != "Operation failed" {
			t.Fatalf("foreign %s = %+v missing=%+v, want identical bounded error", foreign.Id, res, missingRes)
		}
		if strings.Contains(res.Raw, "record not found") || strings.Contains(res.Raw, foreign.Id) {
			t.Fatalf("foreign %s envelope leaked internals: %s", foreign.Id, res.Raw)
		}
	}
	wantTokens := []string{"my-own-token", "my-same-org-token", "my-cross-org-token", "my-other-owner-token"}
	if got := remainingMyPeerTokens(t, db); !reflect.DeepEqual(got, wantTokens) {
		t.Fatalf("tokens after foreign single revokes = %v, want %v", got, wantTokens)
	}
	if rows := myPeerAuditRows(t, db, model.ServerAuditResultSuccess); len(rows) != 0 {
		t.Fatalf("foreign success audits = %+v, want none", rows)
	}
	for _, foreign := range []*model.Peer{sameOrg, crossOrg} {
		res := callMyPeerActionDetailed(t, userA, nil, (&Peer{}).BatchDelete,
			fmt.Sprintf(`{"row_ids":[%d,%d]}`, own.RowId, foreign.RowId))
		if res.Status != http.StatusOK || res.Code == 0 || res.Revoked != 0 ||
			res.Message != missingRes.Message {
			t.Fatalf("mixed batch with %s = %+v, want bounded rolled-back error", foreign.Id, res)
		}
	}
	if got := remainingMyPeerTokens(t, db); !reflect.DeepEqual(got, wantTokens) {
		t.Fatalf("tokens after mixed foreign batches = %v, want %v", got, wantTokens)
	}
	if rows := myPeerAuditRows(t, db, model.ServerAuditResultSuccess); len(rows) != 0 {
		t.Fatalf("mixed batch success audits = %+v, want none", rows)
	}
	for _, row := range myPeerAuditRows(t, db, model.ServerAuditResultFailure) {
		if row.ObjectGuid != nil && (*row.ObjectGuid == *sameOrg.Guid || *row.ObjectGuid == *crossOrg.Guid) {
			t.Fatalf("failure audit leaked foreign guid: %+v", row)
		}
		if row.ObjectId == sameOrg.Id || row.ObjectId == crossOrg.Id {
			t.Fatalf("failure audit leaked foreign id: %+v", row)
		}
	}

	ownRes := callMyPeerActionDetailed(t, userA, nil, (&Peer{}).Delete,
		fmt.Sprintf(`{"row_id":%d}`, own.RowId))
	if ownRes.Status != http.StatusOK || ownRes.Code != 0 || ownRes.Revoked != 1 {
		t.Fatalf("own revoke = %+v, want success revoking 1", ownRes)
	}
	successRows := myPeerAuditRows(t, db, model.ServerAuditResultSuccess)
	if len(successRows) != 1 || successRows[0].ObjectId != own.Id ||
		successRows[0].ObjectGuid == nil || *successRows[0].ObjectGuid != *own.Guid ||
		successRows[0].OrganizationId != orgA.Id {
		t.Fatalf("own success audit = %+v", successRows)
	}
}

func TestMyPeerDatabaseFailureMapsToAvailability(t *testing.T) {
	db, initialCaller := newMyPeerTest(t)
	_ = initialCaller
	enableMyPeerOrgFlag(t)
	org := &model.Organization{Name: "My Peer Failure Org", Status: model.OrganizationStatusEnabled}
	if err := db.Create(org).Error; err != nil {
		t.Fatal(err)
	}
	user := &model.User{
		Username: "my-peer-failure-user", Role: model.RoleSelfService,
		OrganizationId: org.Id, OrgRole: model.OrgRoleMember, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	principal, err := service.ResolveScopedPrincipal(db, user.Id)
	if err != nil {
		t.Fatal(err)
	}
	failing := false
	const callbackName = "test:my_peer_database_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if failing {
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
	failing = true

	cases := []struct {
		name      string
		handler   gin.HandlerFunc
		body      string
		principal *service.ScopedPrincipal
	}{
		{"delete stored principal", (&Peer{}).Delete, `{"row_id":1}`, principal},
		{"delete fallback resolution", (&Peer{}).Delete, `{"row_id":1}`, nil},
		{"batch delete stored principal", (&Peer{}).BatchDelete, `{"row_ids":[1]}`, principal},
		{"batch delete fallback resolution", (&Peer{}).BatchDelete, `{"row_ids":[1]}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := callMyPeerActionDetailed(t, user, tc.principal, tc.handler, tc.body)
			if res.Status != http.StatusServiceUnavailable || res.Code != http.StatusServiceUnavailable ||
				res.Message != "AuthDatabaseUnavailable" || strings.Contains(res.Raw, "injected") {
				t.Fatalf("database failure = %+v raw=%s, want 503 AuthDatabaseUnavailable", res, res.Raw)
			}
			if strings.Contains(res.Raw, "Operation failed") || strings.Contains(res.Raw, "NoAccess") {
				t.Fatalf("database failure used bounded denial/operation error: %s", res.Raw)
			}
		})
	}
}
