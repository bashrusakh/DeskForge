package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type adminAddressBookFixture struct {
	db                      *gorm.DB
	owner, target1, target2 *model.User
	collection              *model.AddressBookCollection
}

func newAdminAddressBookFixture(t *testing.T, enabled bool) *adminAddressBookFixture {
	t.Helper()
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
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
		&model.Organization{}, &model.Group{}, &model.User{},
		&model.AddressBook{}, &model.AddressBookCollection{}, &model.AddressBookCollectionRule{}, &model.Tag{},
	); err != nil {
		t.Fatal(err)
	}
	previousDB, previousGlobalDB, previousServices := service.DB, global.DB, service.AllService
	previousConfig, previousGlobalConfig, previousLocalizer, previousValidator := service.Config, global.Config, global.Localizer, global.Validator
	t.Cleanup(func() {
		service.DB, global.DB, service.AllService = previousDB, previousGlobalDB, previousServices
		service.Config, global.Config, global.Localizer, global.Validator = previousConfig, previousGlobalConfig, previousLocalizer, previousValidator
	})
	cfg := &config.Config{App: config.App{OrganizationsEnabled: enabled}}
	service.Config, global.Config = cfg, *cfg
	service.DB, global.DB = db, db
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		GroupService:       &service.GroupService{},
		AddressBookService: &service.AddressBookService{},
	}
	global.ApiInitValidator()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "ItemExists", Other: "Item exists"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
		&i18n.Message{ID: "CannotShareToSelf", Other: "Cannot share to self"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	org := &model.Organization{Name: "Admin AB Org", Status: model.OrganizationStatusEnabled}
	if err := db.Create(org).Error; err != nil {
		t.Fatal(err)
	}
	group := &model.Group{OrganizationId: org.Id, Name: "default", Type: model.GroupTypeDefault}
	if err := db.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	user := func(name string) *model.User {
		u := &model.User{
			Username: name, Role: model.RoleSelfService, OrganizationId: org.Id,
			OrgRole: model.OrgRoleMember, GroupId: group.Id, Status: model.COMMON_STATUS_ENABLE,
		}
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
		return u
	}
	f := &adminAddressBookFixture{db: db, owner: user("owner"), target1: user("target1"), target2: user("target2")}
	user("batch-owner-4")
	user("batch-owner-5")
	f.collection = &model.AddressBookCollection{UserId: f.owner.Id, Name: "admin rule collection"}
	if err := db.Create(f.collection).Error; err != nil {
		t.Fatal(err)
	}
	return f
}

type adminABResponse struct {
	Status  int
	Code    int
	Message string
	Data    json.RawMessage
}

func callAdminAB(t *testing.T, handler gin.HandlerFunc, path, body string) adminABResponse {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	handler(c)
	var payload struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return adminABResponse{Status: recorder.Code, Code: payload.Code, Message: payload.Message, Data: payload.Data}
}

func adminABTable(tx *gorm.DB) string {
	if tx.Statement.Schema != nil {
		return tx.Statement.Schema.Table
	}
	return tx.Statement.Table
}

func TestAdminCollectionCreateExplicitID(t *testing.T) {
	on := newAdminAddressBookFixture(t, true)
	res := callAdminAB(t, (&AddressBookCollection{}).Create, "/admin/address_book_collection/create",
		fmt.Sprintf(`{"id":777,"user_id":%d,"name":"explicit"}`, on.owner.Id))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
		t.Fatalf("flag-on admin explicit collection = %+v, want Params error", res)
	}
	var count int64
	if err := on.db.Model(&model.AddressBookCollection{}).Where("id = ?", 777).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("flag-on admin explicit collection inserted count=%d err=%v", count, err)
	}

	off := newAdminAddressBookFixture(t, false)
	res = callAdminAB(t, (&AddressBookCollection{}).Create, "/admin/address_book_collection/create",
		fmt.Sprintf(`{"id":778,"user_id":%d,"name":"legacy"}`, off.owner.Id))
	if res.Status != http.StatusOK || res.Code != 0 {
		t.Fatalf("flag-off admin explicit collection = %+v, want success", res)
	}
	var legacy model.AddressBookCollection
	if err := off.db.First(&legacy, 778).Error; err != nil || legacy.UserId != off.owner.Id || legacy.Name != "legacy" {
		t.Fatalf("flag-off admin explicit collection stored = %+v err=%v", legacy, err)
	}
}

func TestAdminRuleCreateExplicitID(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			res := callAdminAB(t, (&AddressBookCollectionRule{}).Create, "/admin/address_book_collection_rule/create",
				fmt.Sprintf(`{"id":999999,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
					f.owner.Id, f.collection.Id, f.target1.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
				t.Fatalf("admin explicit rule id = %+v, want Params error", res)
			}
			var count int64
			if err := f.db.Model(&model.AddressBookCollectionRule{}).Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("admin explicit rule inserted count=%d err=%v", count, err)
			}
		})
	}
}

func TestAdminRuleDuplicateConflictMapping(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newAdminAddressBookFixture(t, enabled)
			existing := &model.AddressBookCollectionRule{
				UserId: f.owner.Id, CollectionId: f.collection.Id, Rule: 1,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: f.target1.Id,
			}
			if err := f.db.Create(existing).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			const createCallback = "test:admin_rule_duplicate_create"
			if err := f.db.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
				if armed && adminABTable(tx) == "address_book_collection_rules" {
					armed = false
					_ = tx.AddError(gorm.ErrDuplicatedKey)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Create().Remove(createCallback) })
			armed = true
			res := callAdminAB(t, (&AddressBookCollectionRule{}).Create, "/admin/address_book_collection_rule/create",
				fmt.Sprintf(`{"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
					f.owner.Id, f.collection.Id, f.target2.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item exists" || armed {
				t.Fatalf("admin duplicate rule create = %+v armed=%v, want Item exists", res, armed)
			}
			second := &model.AddressBookCollectionRule{
				UserId: f.owner.Id, CollectionId: f.collection.Id, Rule: 1,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: f.target2.Id,
			}
			if err := f.db.Create(second).Error; err != nil {
				t.Fatal(err)
			}
			armed = false
			const updateCallback = "test:admin_rule_duplicate_update"
			if err := f.db.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
				if armed && adminABTable(tx) == "address_book_collection_rules" {
					armed = false
					_ = tx.AddError(gorm.ErrDuplicatedKey)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Update().Remove(updateCallback) })
			armed = true
			res = callAdminAB(t, (&AddressBookCollectionRule{}).Update, "/admin/address_book_collection_rule/update",
				fmt.Sprintf(`{"id":%d,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
					second.Id, f.owner.Id, f.collection.Id, f.target2.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item exists" || armed {
				t.Fatalf("admin duplicate rule update = %+v armed=%v, want Item exists", res, armed)
			}
		})
	}
}

func TestAdminBatchCreateDuplicateUserIDsAndRollback(t *testing.T) {
	t.Run("flag_on duplicates dedupe and failures roll back", func(t *testing.T) {
		f := newAdminAddressBookFixture(t, true)
		res := callAdminAB(t, (&AddressBook{}).BatchCreate, "/admin/address_book/batchCreate",
			`{"id":"duplicate-peer","user_ids":[2,2,3],"tags":[]}`)
		if res.Status != http.StatusOK || res.Code != 0 {
			t.Fatalf("flag-on duplicate batch = %+v", res)
		}
		var data struct {
			Created int `json:"created"`
			Skipped int `json:"skipped"`
			Failed  int `json:"failed"`
		}
		if err := json.Unmarshal(res.Data, &data); err != nil ||
			data.Created != 2 || data.Skipped != 0 || data.Failed != 0 {
			t.Fatalf("flag-on duplicate batch counts = %+v err=%v, want 2/0/0", data, err)
		}
		var rows []model.AddressBook
		if err := f.db.Where("id = ?", "duplicate-peer").Order("user_id").Find(&rows).Error; err != nil ||
			len(rows) != 2 || rows[0].UserId != 2 || rows[1].UserId != 3 {
			t.Fatalf("flag-on duplicate rows = %+v err=%v", rows, err)
		}

		armed, creates := false, 0
		const rollbackCallback = "test:admin_batch_rollback"
		if err := f.db.Callback().Create().Before("gorm:create").Register(rollbackCallback, func(tx *gorm.DB) {
			if !armed || adminABTable(tx) != "address_books" {
				return
			}
			creates++
			if creates == 2 {
				_ = tx.AddError(errors.New("injected second batch failure"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.db.Callback().Create().Remove(rollbackCallback) })
		armed = true
		res = callAdminAB(t, (&AddressBook{}).BatchCreate, "/admin/address_book/batchCreate",
			`{"id":"rollback-peer","user_ids":[4,5],"tags":[]}`)
		armed = false
		if creates != 2 || res.Status != http.StatusServiceUnavailable || res.Code != 503 || res.Message != "AuthDatabaseUnavailable" {
			t.Fatalf("flag-on rollback batch creates=%d response=%+v, want bounded 503", creates, res)
		}
		var rolled int64
		if err := f.db.Model(&model.AddressBook{}).Where("id = ?", "rollback-peer").Count(&rolled).Error; err != nil || rolled != 0 {
			t.Fatalf("flag-on failed batch committed %d rows, want 0", rolled)
		}
	})

	t.Run("flag_off duplicates dedupe", func(t *testing.T) {
		f := newAdminAddressBookFixture(t, false)
		res := callAdminAB(t, (&AddressBook{}).BatchCreate, "/admin/address_book/batchCreate",
			`{"id":"legacy-duplicate","user_ids":[2,2],"tags":[]}`)
		if res.Status != http.StatusOK || res.Code != 0 {
			t.Fatalf("flag-off duplicate batch = %+v", res)
		}
		var data struct {
			Created int `json:"created"`
			Skipped int `json:"skipped"`
			Failed  int `json:"failed"`
		}
		if err := json.Unmarshal(res.Data, &data); err != nil ||
			data.Created != 1 || data.Skipped != 0 || data.Failed != 0 {
			t.Fatalf("flag-off duplicate batch counts = %+v err=%v, want 1/0/0", data, err)
		}
		var count int64
		if err := f.db.Model(&model.AddressBook{}).Where("id = ?", "legacy-duplicate").Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("flag-off duplicate rows = %d err=%v, want 1", count, err)
		}
	})
}
