package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/utils"
)

func callAbPeersBook(t *testing.T, guid string) (map[string]map[string]json.RawMessage, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/ab/peers?ab="+guid+"&current=1&pageSize=100", nil)
	c.Set("curUser", &model.User{IdModel: model.IdModel{Id: abPeersTestUserId}, GroupId: 1})
	(&Ab{}).Peers(c)
	c.Writer.WriteHeaderNow()
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST /api/ab/peers?ab=%s: status = %d, body = %s", guid, recorder.Code, recorder.Body.String())
	}
	var page struct {
		Total int64                        `json:"total"`
		Data  []map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode address book page: %v (body %s)", err, recorder.Body.String())
	}
	items := make(map[string]map[string]json.RawMessage, len(page.Data))
	for _, item := range page.Data {
		var id string
		if err := json.Unmarshal(item["id"], &id); err != nil {
			t.Fatalf("decode peer id: %v (item %v)", err, item)
		}
		items[id] = item
	}
	return items, recorder.Body.String()
}

func assertAbPeersItem(t *testing.T, row map[string]json.RawMessage, id string, deleted, online bool, credentialKey, credential string) {
	t.Helper()
	rawDeleted, hasDeleted := row["deleted"]
	if hasDeleted != deleted || (deleted && string(rawDeleted) != "true") {
		t.Errorf("%s deleted = %s (present %v), want deleted=%v", id, rawDeleted, hasDeleted, deleted)
	}
	var gotOnline bool
	if raw, ok := row["online"]; !ok || json.Unmarshal(raw, &gotOnline) != nil || gotOnline != online {
		t.Errorf("%s online = %s, want %v", id, row["online"], online)
	}
	for _, key := range []string{"password", "hash"} {
		raw, ok := row[key]
		if key != credentialKey {
			if ok {
				t.Errorf("%s unexpectedly exposed %s", id, key)
			}
			continue
		}
		var got string
		if !ok || json.Unmarshal(raw, &got) != nil || got != credential {
			t.Errorf("%s %s = %s, want %q", id, key, raw, credential)
		}
	}
}

func TestAbPeersDeletedMarkerHidesCredentials(t *testing.T) {
	db := setupAbPeersPresence(t)
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	if err := db.AutoMigrate(&model.AddressBookCollection{}); err != nil {
		t.Fatal(err)
	}
	shared := &model.AddressBookCollection{UserId: abPeersTestUserId, Name: "shared"}
	if err := db.Create(shared).Error; err != nil {
		t.Fatal(err)
	}
	encrypt := func(plain string) string {
		t.Helper()
		value, err := utils.EncryptSecretValue(plain)
		if err != nil {
			t.Fatalf("encrypt %q: %v", plain, err)
		}
		return value
	}
	guid := func(n int) *string {
		value := fmt.Sprintf("%032x", n)
		return &value
	}
	tags := custom_types.AutoJson("[]")
	entries := []model.AddressBook{
		{Id: "personal-gone", UserId: abPeersTestUserId, Alias: "gone", Hash: "corrupt-hash", Password: "corrupt-password", Tags: tags},
		{Id: "personal-live", UserId: abPeersTestUserId, Alias: "live", Hash: encrypt("live-hash"), Tags: tags},
		{Id: "shared-gone", UserId: abPeersTestUserId, CollectionId: shared.Id, Alias: "shared-gone", Password: "corrupt-shared-password", Hash: "corrupt-shared-hash", Tags: tags},
		{Id: "shared-live", UserId: abPeersTestUserId, CollectionId: shared.Id, Alias: "shared-live", Password: encrypt("shared-password"), Tags: tags},
	}
	if err := db.Create(&entries).Error; err != nil {
		t.Fatal(err)
	}
	peers := []model.Peer{
		{Id: "personal-gone", MatchState: model.PeerMatchStateRegistrationGone, Guid: guid(1), HbbsOnline: true},
		{Id: "personal-live", MatchState: model.PeerMatchStateMatched, Guid: guid(2), HbbsOnline: true},
		{Id: "shared-gone", MatchState: model.PeerMatchStateRegistrationGone, Guid: guid(3)},
		{Id: "shared-live", MatchState: model.PeerMatchStateMatched, Guid: guid(4)},
	}
	for i := range peers {
		if err := db.Create(&peers[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	var storedBefore []model.AddressBook
	if err := db.Order("row_id").Find(&storedBefore).Error; err != nil {
		t.Fatal(err)
	}

	personal, personalBody := callAbPeersBook(t, fmt.Sprintf("1-%d-0", abPeersTestUserId))
	if len(personal) != 2 {
		t.Fatalf("personal page returned %d items, want 2", len(personal))
	}
	assertAbPeersItem(t, personal["personal-gone"], "personal-gone", true, false, "", "")
	assertAbPeersItem(t, personal["personal-live"], "personal-live", false, true, "hash", "live-hash")
	if strings.Contains(personalBody, "enc:v1:") || strings.Contains(personalBody, "corrupt-") {
		t.Fatal("personal page leaked stored credentials")
	}

	sharedRows, sharedBody := callAbPeersBook(t, fmt.Sprintf("1-%d-%d", abPeersTestUserId, shared.Id))
	if len(sharedRows) != 2 {
		t.Fatalf("shared page returned %d items, want 2", len(sharedRows))
	}
	assertAbPeersItem(t, sharedRows["shared-gone"], "shared-gone", true, false, "", "")
	assertAbPeersItem(t, sharedRows["shared-live"], "shared-live", false, false, "password", "shared-password")
	if strings.Contains(sharedBody, "enc:v1:") || strings.Contains(sharedBody, "corrupt-") {
		t.Fatal("shared page leaked stored credentials")
	}

	var storedAfter []model.AddressBook
	if err := db.Order("row_id").Find(&storedAfter).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(storedBefore, storedAfter) {
		t.Fatal("native pull wrote to address_books")
	}
}

func TestAbPeersDeletedLookupErrorShape(t *testing.T) {
	db := setupAbPeersDB(t)
	entry := &model.AddressBook{
		Id: "peer-1", UserId: abPeersTestUserId, Hash: "corrupt-hash", Tags: custom_types.AutoJson("[]"),
	}
	if err := db.Create(entry).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/ab/peers?ab=1-7-0", nil)
	c.Set("curUser", &model.User{IdModel: model.IdModel{Id: abPeersTestUserId}, GroupId: 1})
	(&Ab{}).Peers(c)
	c.Writer.WriteHeaderNow()
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body = %s", recorder.Code, recorder.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error response %q: %v", recorder.Body.String(), err)
	}
	if len(payload) != 1 || payload["error"] != "failed to load address book" {
		t.Fatalf("error payload = %v, want the native failed-to-load error shape", payload)
	}
}
