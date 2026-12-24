package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	apiResp "rustdesk-server/api/http/response/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type webClientEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func setupWebClientDeletedDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupAbPeersDB(t)
	if err := db.AutoMigrate(&model.ShareRecord{}); err != nil {
		t.Fatalf("migrate share records: %v", err)
	}
	return db
}

func callWebClientServerConfig(t *testing.T, userID uint) (*httptest.ResponseRecorder, webClientEnvelope) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/server-config", nil)
	c.Set("curUser", &model.User{IdModel: model.IdModel{Id: userID}})
	(&WebClient{}).ServerConfig(c)
	var env webClientEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode server-config response: %v (body %s)", err, rec.Body.String())
	}
	return rec, env
}

func callWebClientSharedPeer(t *testing.T, token string) (*httptest.ResponseRecorder, webClientEnvelope) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/shared-peer",
		strings.NewReader(`{"share_token":"`+token+`"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	(&WebClient{}).SharedPeer(c)
	var env webClientEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode shared-peer response: %v (body %s)", err, rec.Body.String())
	}
	return rec, env
}

func decodeServerConfigPeers(t *testing.T, env webClientEnvelope) map[string]apiResp.WebClientPeerPayload {
	t.Helper()
	if env.Code != 0 {
		t.Fatalf("server-config rejected: code=%d message=%q", env.Code, env.Message)
	}
	var data struct {
		Peers map[string]apiResp.WebClientPeerPayload `json:"peers"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode server-config data: %v (data %s)", err, env.Data)
	}
	return data.Peers
}

func TestServerConfigExcludesDeletedPeerDevices(t *testing.T) {
	db := setupWebClientDeletedDB(t)
	const userID = uint(7)
	entries := []model.AddressBook{
		{Id: "gone", UserId: userID},
		{Id: "matched", UserId: userID, Username: "live-user", Hostname: "live-host", Platform: "Linux"},
		{Id: "gone-then-matched", UserId: userID},
		{Id: "no-peer", UserId: userID, Username: "no-peer-user"},
		{Id: "other-user", UserId: userID + 1},
		{Id: "other-collection", UserId: userID, CollectionId: 3},
	}
	if err := db.Create(&entries).Error; err != nil {
		t.Fatalf("seed address book: %v", err)
	}
	peers := []model.Peer{
		{Id: "gone", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "matched", MatchState: model.PeerMatchStateMatched},
		{Id: "gone-then-matched", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "gone-then-matched", MatchState: model.PeerMatchStateMatched},
		{Id: "other-user", MatchState: model.PeerMatchStateRegistrationGone},
	}
	if err := db.Create(&peers).Error; err != nil {
		t.Fatalf("seed peers: %v", err)
	}

	rec, env := callWebClientServerConfig(t, userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("server-config status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got := decodeServerConfigPeers(t, env)
	if len(got) != 3 {
		t.Fatalf("server-config returned %d peers (%v), want 3", len(got), got)
	}
	for _, id := range []string{"matched", "gone-then-matched", "no-peer"} {
		if _, ok := got[id]; !ok {
			t.Errorf("server-config omitted live peer %s", id)
		}
	}

	if err := db.Model(&model.Peer{}).Where("id = ?", "gone").
		Update("match_state", model.PeerMatchStateMatched).Error; err != nil {
		t.Fatalf("re-register peer: %v", err)
	}
	rec, env = callWebClientServerConfig(t, userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("server-config after re-registration status = %d, body = %s", rec.Code, rec.Body.String())
	}
	got = decodeServerConfigPeers(t, env)
	if len(got) != 4 {
		t.Fatalf("server-config after re-registration returned %d peers, want 4", len(got))
	}
	if _, ok := got["gone"]; !ok {
		t.Fatal("server-config did not restore the matched peer")
	}
}

func TestServerConfigLookupErrorsReturn5xx(t *testing.T) {
	for _, tc := range []struct {
		name string
		drop any
	}{
		{"address book load", &model.AddressBook{}},
		{"deleted peer lookup", &model.Peer{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupWebClientDeletedDB(t)
			if err := db.Create(&model.AddressBook{Id: "peer", UserId: 7}).Error; err != nil {
				t.Fatalf("seed address book: %v", err)
			}
			if err := db.Migrator().DropTable(tc.drop); err != nil {
				t.Fatalf("drop table: %v", err)
			}
			rec, env := callWebClientServerConfig(t, 7)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500; body = %s", rec.Code, rec.Body.String())
			}
			if env.Code != http.StatusInternalServerError || env.Message == "" || string(env.Data) != "null" {
				t.Fatalf("error envelope = code %d message %q data %s, want 500/message/null",
					env.Code, env.Message, env.Data)
			}
		})
	}
}

func TestSharedPeerLiveExchangesUnaffected(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	for _, tc := range []struct {
		name  string
		peers []model.Peer
	}{
		{"matched", []model.Peer{{Id: "share-peer", MatchState: model.PeerMatchStateMatched}}},
		{"no peer row", nil},
		{"matched clears gone row", []model.Peer{
			{Id: "share-peer", MatchState: model.PeerMatchStateRegistrationGone},
			{Id: "share-peer", MatchState: model.PeerMatchStateMatched},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupWebClientDeletedDB(t)
			if err := db.Create(&model.AddressBook{
				Id: "share-peer", UserId: 7, Username: "alice", Hostname: "workstation",
			}).Error; err != nil {
				t.Fatalf("seed address book: %v", err)
			}
			for i := range tc.peers {
				if err := db.Create(&tc.peers[i]).Error; err != nil {
					t.Fatalf("seed peer: %v", err)
				}
			}
			if err := (&service.ShareRecordService{}).Create(&model.ShareRecord{
				UserId: 7, PeerId: "share-peer", ShareToken: "share-token",
				Password: "share-secret", Expire: 0,
			}); err != nil {
				t.Fatalf("seed share record: %v", err)
			}
			rec, env := callWebClientSharedPeer(t, "share-token")
			if rec.Code != http.StatusOK || env.Code != 0 {
				t.Fatalf("shared-peer status=%d code=%d message=%q", rec.Code, env.Code, env.Message)
			}
			var data struct {
				Peer apiResp.WebClientPeerPayload `json:"peer"`
			}
			if err := json.Unmarshal(env.Data, &data); err != nil {
				t.Fatalf("decode shared-peer data: %v", err)
			}
			if data.Peer.Info.Id != "share-peer" || data.Peer.Info.Username != "alice" ||
				data.Peer.Info.Hostname != "workstation" || data.Peer.Tmppwd != "share-secret" {
				t.Fatalf("shared-peer payload = %+v", data.Peer)
			}
		})
	}
}

func TestSharedPeerRejectsDeletedDeviceWithoutDecrypting(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db := setupWebClientDeletedDB(t)
	if err := db.Create(&model.AddressBook{
		Id: "gone-peer", UserId: 7, Username: "alice", Hostname: "hostname",
	}).Error; err != nil {
		t.Fatalf("seed address book: %v", err)
	}
	if err := db.Create(&model.Peer{
		Id: "gone-peer", MatchState: model.PeerMatchStateRegistrationGone,
	}).Error; err != nil {
		t.Fatalf("seed peer: %v", err)
	}
	// The corrupt stored credential proves the deleted check runs before decrypting.
	if err := db.Create(&model.ShareRecord{
		UserId: 7, PeerId: "gone-peer", ShareToken: "gone-token",
		Password: "corrupt-ciphertext", Expire: 0,
	}).Error; err != nil {
		t.Fatalf("seed share record: %v", err)
	}
	rec, env := callWebClientSharedPeer(t, "gone-token")
	if rec.Code != http.StatusOK || env.Code != 101 || env.Message != "peer not found" || string(env.Data) != "null" {
		t.Fatalf("deleted share response = status %d code %d message %q data %s",
			rec.Code, env.Code, env.Message, env.Data)
	}
	if body := rec.Body.String(); strings.Contains(body, "corrupt-ciphertext") || strings.Contains(body, "alice") {
		t.Fatalf("deleted share leaked data: %s", body)
	}
}

func TestSharedPeerDeletedLookupErrorReturns5xx(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db := setupWebClientDeletedDB(t)
	if err := db.Create(&model.AddressBook{Id: "share-peer", UserId: 7, Username: "alice"}).Error; err != nil {
		t.Fatalf("seed address book: %v", err)
	}
	if err := (&service.ShareRecordService{}).Create(&model.ShareRecord{
		UserId: 7, PeerId: "share-peer", ShareToken: "share-token",
		Password: "share-secret", Expire: 0,
	}); err != nil {
		t.Fatalf("seed share record: %v", err)
	}
	if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
		t.Fatalf("drop peer table: %v", err)
	}
	rec, env := callWebClientSharedPeer(t, "share-token")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body = %s", rec.Code, rec.Body.String())
	}
	if env.Code != http.StatusInternalServerError || env.Message == "" || string(env.Data) != "null" {
		t.Fatalf("error envelope = code %d message %q data %s, want 500/message/null",
			env.Code, env.Message, env.Data)
	}
	if body := rec.Body.String(); strings.Contains(body, "share-secret") || strings.Contains(body, "alice") {
		t.Fatalf("failed lookup leaked credentials: %s", body)
	}
}
