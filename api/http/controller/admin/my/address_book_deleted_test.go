package my

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

func setupMyAddressBookDeletedDB(t *testing.T) *gorm.DB {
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
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
		PeerService:        &service.PeerService{},
	}
	return db
}

type myAddressBookListResponse struct {
	Status  int
	Code    int
	Message string
	Total   int64
	Rows    []map[string]json.RawMessage
}

func callMyAddressBookList(t *testing.T, query string, userId uint) myAddressBookListResponse {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin/my/address_book/list?"+query, nil)
	c.Set("curUser", &model.User{IdModel: model.IdModel{Id: userId}})
	(&AddressBook{}).List(c)
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    *struct {
			Total int64                        `json:"total"`
			List  []map[string]json.RawMessage `json:"list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode my list response %q: %v", w.Body.String(), err)
	}
	res := myAddressBookListResponse{Status: w.Code, Code: payload.Code, Message: payload.Message}
	if payload.Data != nil {
		res.Total, res.Rows = payload.Data.Total, payload.Data.List
	}
	return res
}

func assertMyAddressBookRow(t *testing.T, row map[string]json.RawMessage, alias, id string, deleted bool) {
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
	if _, ok := row["online"]; !ok {
		t.Errorf("row %s omitted preserved online field", id)
	}
	for _, key := range []string{"password", "hash"} {
		if _, ok := row[key]; ok {
			t.Errorf("row %s exposed credential field %q", id, key)
		}
	}
}

func TestMyAddressBookListMarksDeletedPeers(t *testing.T) {
	db := setupMyAddressBookDeletedDB(t)
	tags := custom_types.AutoJson("[]")
	entries := []*model.AddressBook{
		{Id: "matched", UserId: 7, Alias: "b", Tags: tags},
		{Id: "no-peer", UserId: 7, Alias: "c", Tags: tags},
		{Id: "gone", UserId: 7, Alias: "a", Tags: tags},
		{Id: "other-gone", UserId: 8, Alias: "0", Tags: tags},
	}
	if err := db.Create(&entries).Error; err != nil {
		t.Fatal(err)
	}
	peers := []model.Peer{
		{Id: "gone", MatchState: model.PeerMatchStateRegistrationGone},
		{Id: "matched", MatchState: model.PeerMatchStateMatched},
		{Id: "other-gone", MatchState: model.PeerMatchStateRegistrationGone},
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

	page1 := callMyAddressBookList(t, "page=1&page_size=2", 7)
	if page1.Status != http.StatusOK || page1.Code != 0 || page1.Total != 3 || len(page1.Rows) != 2 {
		t.Fatalf("page 1 = status %d code %d total %d rows %d, want 200/0/3/2",
			page1.Status, page1.Code, page1.Total, len(page1.Rows))
	}
	assertMyAddressBookRow(t, page1.Rows[0], "a", "gone", true)
	assertMyAddressBookRow(t, page1.Rows[1], "b", "matched", false)

	page2 := callMyAddressBookList(t, "page=2&page_size=2", 7)
	if page2.Status != http.StatusOK || page2.Code != 0 || page2.Total != 3 || len(page2.Rows) != 1 {
		t.Fatalf("page 2 = status %d code %d total %d rows %d, want 200/0/3/1",
			page2.Status, page2.Code, page2.Total, len(page2.Rows))
	}
	assertMyAddressBookRow(t, page2.Rows[0], "c", "no-peer", false)

	var storedAfter []model.AddressBook
	if err := db.Order("row_id").Find(&storedAfter).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(storedBefore, storedAfter) {
		t.Fatal("my list wrote to address_books")
	}

	if err := db.Migrator().DropTable(&model.Peer{}); err != nil {
		t.Fatal(err)
	}
	failed := callMyAddressBookList(t, "page=1&page_size=10", 7)
	if failed.Status != http.StatusInternalServerError || failed.Code != 500 || failed.Message != "failed to load directory" {
		t.Fatalf("failed list = status %d code %d message %q, want 500/500/failed to load directory",
			failed.Status, failed.Code, failed.Message)
	}
}
