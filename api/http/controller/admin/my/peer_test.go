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
	service.DB = db
	global.DB = db
	service.AllService = &service.Service{UserService: &service.UserService{}, PeerService: &service.PeerService{}}
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.DB = previousGlobalDB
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

// TestMyPeerListShowsOnlyMatchedCatalogRows pins the catalog scope on the
// legacy personal list: a quarantined or unreconciled row that retained a
// user_id is not a device. Presence classification is not part of this test.
func TestMyPeerListShowsOnlyMatchedCatalogRows(t *testing.T) {
	db, caller := newMyPeerTest(t)
	matched := &model.Peer{Id: "matched", UserId: caller.Id, MatchState: model.PeerMatchStateMatched}
	quarantined := &model.Peer{Id: "quarantined", UserId: caller.Id, MatchState: model.PeerMatchStateQuarantined}
	unreconciled := &model.Peer{Id: "unreconciled", UserId: caller.Id}
	for _, peer := range []*model.Peer{matched, quarantined, unreconciled} {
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

func TestMyPeerBatchDeleteAggregatesAndToleratesUnknownRows(t *testing.T) {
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
	if code != 0 || revoked != 2 {
		t.Fatalf("batch delete = code %d revoked %d; want 0, 2", code, revoked)
	}
	want := []string{"own-unrelated", "other-user-first"}
	if got := remainingMyPeerTokens(t, db); !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining tokens = %v, want %v", got, want)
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
