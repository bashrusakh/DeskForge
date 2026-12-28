package my

import (
	"fmt"
	"net/http"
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
)

type myAddressBookFixture struct {
	db               *gorm.DB
	caller, other    *model.User
	target1, target2 *model.User
}

func newMyAddressBookFixture(t *testing.T, enabled bool) *myAddressBookFixture {
	t.Helper()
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
	previousConfig, previousGlobalConfig, previousLocalizer := service.Config, global.Config, global.Localizer
	t.Cleanup(func() {
		service.DB, global.DB, service.AllService = previousDB, previousGlobalDB, previousServices
		service.Config, global.Config, global.Localizer = previousConfig, previousGlobalConfig, previousLocalizer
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
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "ItemExists", Other: "Item exists"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
		&i18n.Message{ID: "CannotShareToSelf", Other: "Cannot share to self"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	org := &model.Organization{Name: "My AB Org", Status: model.OrganizationStatusEnabled}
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
	return &myAddressBookFixture{
		db: db, caller: user("caller"), other: user("other"),
		target1: user("target1"), target2: user("target2"),
	}
}

func myABTable(tx *gorm.DB) string {
	if tx.Statement.Schema != nil {
		return tx.Statement.Schema.Table
	}
	return tx.Statement.Table
}

func armMyABOwnerReassignment(t *testing.T, db *gorm.DB, armed *bool, operation, table, keyColumn string, id, newOwnerID uint) {
	t.Helper()
	name := fmt.Sprintf("test:my_ab_owner_reassigned_%s_%s", operation, table)
	callback := func(tx *gorm.DB) {
		if !*armed || myABTable(tx) != table {
			return
		}
		*armed = false
		if err := tx.Exec("UPDATE "+table+" SET user_id = ? WHERE "+keyColumn+" = ?", newOwnerID, id).Error; err != nil {
			_ = tx.AddError(err)
		}
	}
	register := db.Callback().Update().Before("gorm:update")
	if operation == "delete" {
		register = db.Callback().Delete().Before("gorm:delete")
	}
	if err := register.Register(name, callback); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if operation == "delete" {
			_ = db.Callback().Delete().Remove(name)
			return
		}
		_ = db.Callback().Update().Remove(name)
	})
}

func TestMyAddressBookOwnerPredicateInterleavings(t *testing.T) {
	f := newMyAddressBookFixture(t, true)
	collection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "own collection"}
	if err := f.db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	updateBook := &model.AddressBook{UserId: f.caller.Id, CollectionId: collection.Id, Id: "update-book", Alias: "before"}
	deleteBook := &model.AddressBook{UserId: f.caller.Id, CollectionId: collection.Id, Id: "delete-book", Alias: "before"}
	for _, row := range []*model.AddressBook{updateBook, deleteBook} {
		if err := f.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	armedBookUpdate := false
	armMyABOwnerReassignment(t, f.db, &armedBookUpdate, "update", "address_books", "row_id", updateBook.RowId, f.other.Id)
	armedBookUpdate = true
	res := callMyListHandler(t, f.caller, (&AddressBook{}).Update,
		fmt.Sprintf(`{"row_id":%d,"id":%q,"user_id":%d,"collection_id":%d,"alias":"hijacked"}`,
			updateBook.RowId, updateBook.Id, f.caller.Id, collection.Id))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" || armedBookUpdate {
		t.Fatalf("reassigned book update = %+v armed=%v, want Item not found", res, armedBookUpdate)
	}
	var storedBook model.AddressBook
	if err := f.db.First(&storedBook, updateBook.RowId).Error; err != nil ||
		storedBook.UserId != f.caller.Id || storedBook.Alias != "before" {
		t.Fatalf("reassigned book update stored = %+v err=%v", storedBook, err)
	}

	armedBookDelete := false
	armMyABOwnerReassignment(t, f.db, &armedBookDelete, "delete", "address_books", "row_id", deleteBook.RowId, f.other.Id)
	armedBookDelete = true
	res = callMyListHandler(t, f.caller, (&AddressBook{}).Delete, fmt.Sprintf(`{"row_id":%d}`, deleteBook.RowId))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" || armedBookDelete {
		t.Fatalf("reassigned book delete = %+v armed=%v, want Item not found", res, armedBookDelete)
	}
	var deletedCheck model.AddressBook
	if err := f.db.First(&deletedCheck, deleteBook.RowId).Error; err != nil ||
		deletedCheck.UserId != f.caller.Id || deletedCheck.Alias != "before" {
		t.Fatalf("reassigned book delete stored = %+v err=%v", deletedCheck, err)
	}

	updateCollection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "collection-update"}
	deleteCollection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "collection-delete"}
	for _, row := range []*model.AddressBookCollection{updateCollection, deleteCollection} {
		if err := f.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	armedCollectionUpdate := false
	armMyABOwnerReassignment(t, f.db, &armedCollectionUpdate, "update", "address_book_collections", "id", updateCollection.Id, f.other.Id)
	armedCollectionUpdate = true
	res = callMyListHandler(t, f.caller, (&AddressBookCollection{}).Update,
		fmt.Sprintf(`{"id":%d,"name":"hijacked"}`, updateCollection.Id))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" || armedCollectionUpdate {
		t.Fatalf("reassigned collection update = %+v armed=%v, want Item not found", res, armedCollectionUpdate)
	}
	var storedCollection model.AddressBookCollection
	if err := f.db.First(&storedCollection, updateCollection.Id).Error; err != nil ||
		storedCollection.UserId != f.caller.Id || storedCollection.Name != "collection-update" {
		t.Fatalf("reassigned collection update stored = %+v err=%v", storedCollection, err)
	}

	armedCollectionDelete := false
	armMyABOwnerReassignment(t, f.db, &armedCollectionDelete, "delete", "address_book_collections", "id", deleteCollection.Id, f.other.Id)
	armedCollectionDelete = true
	res = callMyListHandler(t, f.caller, (&AddressBookCollection{}).Delete,
		fmt.Sprintf(`{"id":%d}`, deleteCollection.Id))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item not found" || armedCollectionDelete {
		t.Fatalf("reassigned collection delete = %+v armed=%v, want Item not found", res, armedCollectionDelete)
	}
	var deletedCollection model.AddressBookCollection
	if err := f.db.First(&deletedCollection, deleteCollection.Id).Error; err != nil || deletedCollection.UserId != f.caller.Id {
		t.Fatalf("reassigned collection delete stored = %+v err=%v", deletedCollection, err)
	}
}

func TestMyCollectionCreateExplicitID(t *testing.T) {
	on := newMyAddressBookFixture(t, true)
	existing := &model.AddressBookCollection{UserId: on.caller.Id, Name: "existing"}
	if err := on.db.Create(existing).Error; err != nil {
		t.Fatal(err)
	}
	res := callMyListHandler(t, on.caller, (&AddressBookCollection{}).Create,
		fmt.Sprintf(`{"id":%d,"name":"explicit"}`, existing.Id))
	if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
		t.Fatalf("flag-on explicit collection create = %+v, want Params error", res)
	}
	var count int64
	if err := on.db.Model(&model.AddressBookCollection{}).Where("name = ?", "explicit").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("flag-on explicit collection inserted count=%d err=%v", count, err)
	}

	off := newMyAddressBookFixture(t, false)
	res = callMyListHandler(t, off.caller, (&AddressBookCollection{}).Create, `{"id":777,"name":"legacy-explicit"}`)
	if res.Status != http.StatusOK || res.Code != 0 {
		t.Fatalf("flag-off explicit collection create = %+v, want success", res)
	}
	var legacy model.AddressBookCollection
	if err := off.db.First(&legacy, 777).Error; err != nil ||
		legacy.UserId != off.caller.Id || legacy.Name != "legacy-explicit" {
		t.Fatalf("flag-off explicit collection stored = %+v err=%v", legacy, err)
	}
}

func TestMyRuleCreateExplicitIDAndDuplicateConflictMapping(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			f := newMyAddressBookFixture(t, enabled)
			collection := &model.AddressBookCollection{UserId: f.caller.Id, Name: "rule collection"}
			if err := f.db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
			res := callMyListHandler(t, f.caller, (&AddressBookCollectionRule{}).Create,
				fmt.Sprintf(`{"id":999999,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
					collection.Id, f.target1.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Params error" {
				t.Fatalf("explicit rule id create = %+v, want Params error", res)
			}
			existing := &model.AddressBookCollectionRule{
				UserId: f.caller.Id, CollectionId: collection.Id, Rule: 1,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: f.target1.Id,
			}
			if err := f.db.Create(existing).Error; err != nil {
				t.Fatal(err)
			}
			armed := false
			const createCallback = "test:my_rule_duplicate_create"
			if err := f.db.Callback().Create().Before("gorm:create").Register(createCallback, func(tx *gorm.DB) {
				if armed && myABTable(tx) == "address_book_collection_rules" {
					armed = false
					_ = tx.AddError(gorm.ErrDuplicatedKey)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Create().Remove(createCallback) })
			armed = true
			res = callMyListHandler(t, f.caller, (&AddressBookCollectionRule{}).Create,
				fmt.Sprintf(`{"collection_id":%d,"rule":1,"type":1,"to_id":%d}`, collection.Id, f.target2.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item exists" || armed {
				t.Fatalf("duplicate rule create = %+v armed=%v, want Item exists", res, armed)
			}
			second := &model.AddressBookCollectionRule{
				UserId: f.caller.Id, CollectionId: collection.Id, Rule: 1,
				Type: model.ShareAddressBookRuleTypePersonal, ToId: f.target2.Id,
			}
			if err := f.db.Create(second).Error; err != nil {
				t.Fatal(err)
			}
			armed = false
			const updateCallback = "test:my_rule_duplicate_update"
			if err := f.db.Callback().Update().Before("gorm:update").Register(updateCallback, func(tx *gorm.DB) {
				if armed && myABTable(tx) == "address_book_collection_rules" {
					armed = false
					_ = tx.AddError(gorm.ErrDuplicatedKey)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = f.db.Callback().Update().Remove(updateCallback) })
			armed = true
			res = callMyListHandler(t, f.caller, (&AddressBookCollectionRule{}).Update,
				fmt.Sprintf(`{"id":%d,"user_id":%d,"collection_id":%d,"rule":1,"type":1,"to_id":%d}`,
					second.Id, f.caller.Id, collection.Id, f.target2.Id))
			if res.Status != http.StatusOK || res.Code != 101 || res.Message != "Item exists" || armed {
				t.Fatalf("duplicate rule update = %+v armed=%v, want Item exists", res, armed)
			}
		})
	}
}
