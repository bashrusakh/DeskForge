package my

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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
	if err := db.AutoMigrate(&model.Peer{}, &model.UserToken{}, &model.ServerAudit{}, &model.PresenceSnapshot{}); err != nil {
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
