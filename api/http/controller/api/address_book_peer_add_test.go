package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

// TestPeerAddKeepsOneRowPerPeer drives the reported endpoint: repeated adds of
// one peer id to one book must leave a single row holding the last payload.
// Pre-fix, each add inserted another row (3 adds -> 3 rows).
func TestPeerAddKeepsOneRowPerPeer(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.AddressBook{}); err != nil {
		t.Fatalf("migrate address book: %v", err)
	}
	owner := &model.User{Id: 1, Username: "owner", GroupId: 1, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(owner).Error; err != nil {
		t.Fatalf("seed owner user: %v", err)
	}
	previousDB, previousServices := service.DB, service.AllService
	service.DB = db
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
		PeerService:        &service.PeerService{},
	}
	t.Cleanup(func() { service.DB, service.AllService = previousDB, previousServices })

	guid := fmt.Sprintf("%d-%d-0", owner.GroupId, owner.Id)
	add := func(alias string) {
		t.Helper()
		body := fmt.Sprintf(`{"id":"peer-1","alias":%q,"platform":"Linux","username":"user","hostname":"host","hash":"hash-%s"}`, alias, alias)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/ab/peer/add/"+guid, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "guid", Value: guid}}
		c.Set("curUser", owner)
		(&Ab{}).PeerAdd(c)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("add %q: status=%d body=%s", alias, rec.Code, rec.Body.String())
		}
	}
	add("first")
	add("second")
	add("third")

	var rows []model.AddressBook
	if err := db.Order("row_id").Find(&rows).Error; err != nil {
		t.Fatalf("list address book: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("address_books rows after 3 adds of one peer = %d, want 1", len(rows))
	}
	if rows[0].Alias != "third" || rows[0].UserId != owner.Id || rows[0].CollectionId != 0 {
		t.Fatalf("kept row = %+v, want the last add for the same identity", rows[0])
	}
}
