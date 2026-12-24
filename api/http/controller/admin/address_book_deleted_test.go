package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

func setupAdminAddressBookDeletedDB(t *testing.T) *gorm.DB {
	t.Helper()
	gin.SetMode(gin.TestMode)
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
	if err := db.AutoMigrate(&model.AddressBook{}, &model.AddressBookCollection{}, &model.Peer{}); err != nil {
		t.Fatal(err)
	}
	previousDB, previousServices := service.DB, service.AllService
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })
	service.DB = db
	service.AllService = &service.Service{
		AddressBookService: &service.AddressBookService{},
		PeerService:        &service.PeerService{},
	}
	return db
}

type adminAddressBookListResponse struct {
	Status  int
	Code    int
	Message string
	Body    string
	Total   int64
	Page    int64
	Rows    []map[string]json.RawMessage
}

func callAdminAddressBookList(t *testing.T, query string) adminAddressBookListResponse {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin/address_book/list?"+query, nil)
	(&AddressBook{}).List(c)
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    *struct {
			Page  int64                        `json:"page"`
			Total int64                        `json:"total"`
			List  []map[string]json.RawMessage `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode admin list response %q: %v", w.Body.String(), err)
	}
	res := adminAddressBookListResponse{
		Status: w.Code, Code: payload.Code, Message: payload.Message, Body: w.Body.String(),
	}
	if payload.Data != nil {
		res.Total, res.Page, res.Rows = payload.Data.Total, payload.Data.Page, payload.Data.List
	}
	return res
}

func assertAdminAddressBookRow(t *testing.T, row map[string]json.RawMessage, alias, id string, deleted bool) {
	t.Helper()
	var gotAlias, gotId string
	_ = json.Unmarshal(row["alias"], &gotAlias)
	_ = json.Unmarshal(row["id"], &gotId)
	if gotAlias != alias || gotId != id {
		t.Errorf("row = {id:%q alias:%q}, want {id:%q alias:%q}", gotId, gotAlias, id, alias)
	}
	raw, hasDeleted := row["deleted"]
	if hasDeleted != deleted || (deleted && string(raw) != "true") {
		t.Errorf("row %s deleted = %s (present %v), want deleted=%v", id, raw, hasDeleted, deleted)
	}
	for _, key := range []string{
		"row_id", "id", "username", "hostname", "alias", "platform", "tags", "user_id",
		"forceAlwaysRelay", "rdpPort", "rdpUsername", "online", "loginName", "sameServer", "collection_id",
	} {
		if _, ok := row[key]; !ok {
			t.Errorf("row %s omitted preserved field %q", id, key)
		}
	}
	for _, key := range []string{"password", "hash"} {
		if _, ok := row[key]; ok {
			t.Errorf("row %s exposed credential field %q", id, key)
		}
	}
}

func TestAdminAddressBookListMarksDeletedPeers(t *testing.T) {
	db := setupAdminAddressBookDeletedDB(t)
	tags := custom_types.AutoJson("[]")
	entries := []*model.AddressBook{
		{Id: "matched", UserId: 7, Alias: "b", Tags: tags},
		{Id: "no-peer", UserId: 7, Alias: "d", Tags: tags},
		{Id: "gone", UserId: 7, Alias: "a", Tags: tags},
		{Id: "quarantined", UserId: 7, Alias: "c", Tags: tags},
	}
	if err := db.Create(&entries).Error; err != nil {
		t.Fatal(err)
	}
	peers := []model.Peer{
		{Id: "gone", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "matched", MatchState: model.PeerMatchStateMatched},
		{Id: "quarantined", MatchState: model.PeerMatchStateQuarantined},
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

	page1 := callAdminAddressBookList(t, "page=1&page_size=2")
	if page1.Status != http.StatusOK || page1.Code != 0 || page1.Total != 4 || page1.Page != 1 || len(page1.Rows) != 2 {
		t.Fatalf("page 1 = status %d code %d total %d page %d rows %d, want 200/0/4/1/2",
			page1.Status, page1.Code, page1.Total, page1.Page, len(page1.Rows))
	}
	assertAdminAddressBookRow(t, page1.Rows[0], "a", "gone", true)
	assertAdminAddressBookRow(t, page1.Rows[1], "b", "matched", false)

	page2 := callAdminAddressBookList(t, "page=2&page_size=2")
	if page2.Status != http.StatusOK || page2.Code != 0 || page2.Total != 4 || page2.Page != 2 || len(page2.Rows) != 2 {
		t.Fatalf("page 2 = status %d code %d total %d page %d rows %d, want 200/0/4/2/2",
			page2.Status, page2.Code, page2.Total, page2.Page, len(page2.Rows))
	}
	assertAdminAddressBookRow(t, page2.Rows[0], "c", "quarantined", false)
	assertAdminAddressBookRow(t, page2.Rows[1], "d", "no-peer", false)
	if strings.Contains(page1.Body+page2.Body, "enc:v1:") {
		t.Fatal("admin list leaked encrypted credentials")
	}

	var storedAfter []model.AddressBook
	if err := db.Order("row_id").Find(&storedAfter).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(storedBefore, storedAfter) {
		t.Fatal("admin list wrote to address_books")
	}

	// Re-registering the gone device as matched clears the response marker.
	if err := db.Model(&model.Peer{}).Where("id = ?", "gone").
		Update("match_state", model.PeerMatchStateMatched).Error; err != nil {
		t.Fatal(err)
	}
	cleared := callAdminAddressBookList(t, "page=1&page_size=10")
	if cleared.Status != http.StatusOK || cleared.Code != 0 || cleared.Total != 4 || len(cleared.Rows) != 4 {
		t.Fatalf("cleared list = status %d code %d total %d rows %d, want all 4 rows",
			cleared.Status, cleared.Code, cleared.Total, len(cleared.Rows))
	}
	assertAdminAddressBookRow(t, cleared.Rows[0], "a", "gone", false)

	// A peer lookup failure is an explicit 500, never an unmarked success.
	if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
		t.Fatal(err)
	}
	failed := callAdminAddressBookList(t, "page=1&page_size=10")
	if failed.Status != http.StatusInternalServerError || failed.Code != 500 || failed.Message != "failed to load directory" {
		t.Fatalf("failed list = status %d code %d message %q, want 500/500/failed to load directory",
			failed.Status, failed.Code, failed.Message)
	}
}
