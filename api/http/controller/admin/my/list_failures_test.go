package my

import (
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
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/model/custom_types"
	"rustdesk-server/api/service"
)

func newMyListTest(t *testing.T) (*gorm.DB, *model.User) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, caller := newMyPeerTest(t)
	if err := db.AutoMigrate(&model.AddressBook{}, &model.ShareRecord{}); err != nil {
		t.Fatalf("migrate list tables: %v", err)
	}
	service.AllService.AddressBookService = &service.AddressBookService{}
	service.AllService.ShareRecordService = &service.ShareRecordService{}
	previousLogger := global.Logger
	global.Logger = apilogger.Discard()
	t.Cleanup(func() { global.Logger = previousLogger })
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
	); err != nil {
		t.Fatalf("add messages: %v", err)
	}
	previousLocalizer := global.Localizer
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	t.Cleanup(func() { global.Localizer = previousLocalizer })
	return db, caller
}

type myListCallResponse struct {
	Status  int
	Code    int
	Message string
}

func callMyListHandler(t *testing.T, caller *model.User, handler gin.HandlerFunc, body string) myListCallResponse {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("curUser", caller)
	handler(c)
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return myListCallResponse{Status: recorder.Code, Code: payload.Code, Message: payload.Message}
}

func failMyListFind(t *testing.T, db *gorm.DB, dest any) {
	t.Helper()
	name := fmt.Sprintf("test:my_list_find_%T", dest)
	want := reflect.TypeOf(dest)
	if err := db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if reflect.TypeOf(tx.Statement.Dest) == want {
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
}

type myListCase struct {
	name        string
	enabled     bool
	prepare     func(t *testing.T, db *gorm.DB, caller *model.User) string
	verify      func(t *testing.T, db *gorm.DB)
	wantStatus  int
	wantCode    int
	wantMessage string
}

func runMyListCases(t *testing.T, handler gin.HandlerFunc, cases []myListCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, caller := newMyListTest(t)
			if tc.enabled {
				enableMyPeerOrgFlag(t)
			}
			body := tc.prepare(t, db, caller)
			res := callMyListHandler(t, caller, handler, body)
			if res.Status != tc.wantStatus || res.Code != tc.wantCode || res.Message != tc.wantMessage {
				t.Fatalf("response = status %d code %d message %q, want %d/%d/%q",
					res.Status, res.Code, res.Message, tc.wantStatus, tc.wantCode, tc.wantMessage)
			}
			if tc.verify != nil {
				tc.verify(t, db)
			}
		})
	}
}

func TestMyAddressBookBatchUpdateTagsReportsListErrors(t *testing.T) {
	runMyListCases(t, (&AddressBook{}).BatchUpdateTags, []myListCase{
		{
			name: "success updates owned rows",
			prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
				ab := &model.AddressBook{Id: "peer-1", UserId: caller.Id, Tags: custom_types.AutoJson("[]")}
				if err := db.Create(ab).Error; err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf(`{"row_ids":[%d],"tags":["a","b"]}`, ab.RowId)
			},
			verify: func(t *testing.T, db *gorm.DB) {
				var saved model.AddressBook
				if err := db.First(&saved).Error; err != nil {
					t.Fatal(err)
				}
				if string(saved.Tags) != `["a","b"]` {
					t.Fatalf("tags = %s, want [\"a\",\"b\"]", saved.Tags)
				}
			},
			wantStatus: http.StatusOK, wantCode: 0, wantMessage: "success",
		},
		{
			name: "foreign row keeps not found",
			prepare: func(t *testing.T, db *gorm.DB, _ *model.User) string {
				ab := &model.AddressBook{Id: "peer-1", UserId: 2, Tags: custom_types.AutoJson("[]")}
				if err := db.Create(ab).Error; err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf(`{"row_ids":[%d],"tags":["a"]}`, ab.RowId)
			},
			wantStatus: http.StatusOK, wantCode: 101, wantMessage: "Item not found",
		},
		{
			name: "count failure is server error",
			prepare: func(t *testing.T, db *gorm.DB, _ *model.User) string {
				if err := db.Migrator().DropTable(&model.AddressBook{}); err != nil {
					t.Fatal(err)
				}
				return `{"row_ids":[1],"tags":["a"]}`
			},
			wantStatus: http.StatusInternalServerError, wantCode: 500, wantMessage: "failed to load directory",
		},
		{
			name: "find failure is server error",
			prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
				ab := &model.AddressBook{Id: "peer-1", UserId: caller.Id, Tags: custom_types.AutoJson("[]")}
				if err := db.Create(ab).Error; err != nil {
					t.Fatal(err)
				}
				failMyListFind(t, db, (*[]*model.AddressBook)(nil))
				return fmt.Sprintf(`{"row_ids":[%d],"tags":["a"]}`, ab.RowId)
			},
			wantStatus: http.StatusInternalServerError, wantCode: 500, wantMessage: "failed to load directory",
		},
	})
}

func failMyListUpdates(t *testing.T, db *gorm.DB) {
	t.Helper()
	const name = "test:my_list_update_failure"
	if err := db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		_ = tx.AddError(errors.New("injected update failure"))
	}); err != nil {
		t.Fatalf("register update failure: %v", err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(name) })
}

func TestMyAddressBookBatchUpdateTagsAvailability(t *testing.T) {
	seed := func(t *testing.T, db *gorm.DB, caller *model.User) *model.AddressBook {
		t.Helper()
		ab := &model.AddressBook{Id: "peer-1", UserId: caller.Id, Tags: custom_types.AutoJson(`["old"]`)}
		if err := db.Create(ab).Error; err != nil {
			t.Fatal(err)
		}
		return ab
	}
	verifyUnchanged := func(t *testing.T, db *gorm.DB) {
		t.Helper()
		var saved model.AddressBook
		if err := db.First(&saved).Error; err != nil {
			t.Fatalf("load address book: %v", err)
		}
		if string(saved.Tags) != `["old"]` {
			t.Fatalf("tags = %s, want unchanged [\"old\"]", saved.Tags)
		}
	}

	t.Run("flag on", func(t *testing.T) {
		runMyListCases(t, (&AddressBook{}).BatchUpdateTags, []myListCase{
			{
				name: "count failure is unavailable", enabled: true,
				prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
					ab := seed(t, db, caller)
					failMyListFind(t, db, (*int64)(nil))
					return fmt.Sprintf(`{"row_ids":[%d],"tags":["new"]}`, ab.RowId)
				},
				verify:     verifyUnchanged,
				wantStatus: http.StatusServiceUnavailable, wantCode: http.StatusServiceUnavailable,
				wantMessage: "AuthDatabaseUnavailable",
			},
			{
				name: "find failure is unavailable", enabled: true,
				prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
					ab := seed(t, db, caller)
					failMyListFind(t, db, (*[]*model.AddressBook)(nil))
					return fmt.Sprintf(`{"row_ids":[%d],"tags":["new"]}`, ab.RowId)
				},
				verify:     verifyUnchanged,
				wantStatus: http.StatusServiceUnavailable, wantCode: http.StatusServiceUnavailable,
				wantMessage: "AuthDatabaseUnavailable",
			},
			{
				name: "post-list update failure is unavailable", enabled: true,
				prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
					ab := seed(t, db, caller)
					failMyListUpdates(t, db)
					return fmt.Sprintf(`{"row_ids":[%d],"tags":["new"]}`, ab.RowId)
				},
				verify:     verifyUnchanged,
				wantStatus: http.StatusServiceUnavailable, wantCode: http.StatusServiceUnavailable,
				wantMessage: "AuthDatabaseUnavailable",
			},
			{
				name: "zero rows keeps not found", enabled: true,
				prepare: func(t *testing.T, db *gorm.DB, _ *model.User) string {
					return `{"row_ids":[999999],"tags":["new"]}`
				},
				wantStatus: http.StatusOK, wantCode: 101, wantMessage: "Item not found",
			},
		})
	})

	t.Run("flag off update failure keeps legacy error", func(t *testing.T) {
		runMyListCases(t, (&AddressBook{}).BatchUpdateTags, []myListCase{
			{
				name: "update failure keeps operation error",
				prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
					ab := seed(t, db, caller)
					failMyListUpdates(t, db)
					return fmt.Sprintf(`{"row_ids":[%d],"tags":["new"]}`, ab.RowId)
				},
				verify:     verifyUnchanged,
				wantStatus: http.StatusOK, wantCode: 101,
				wantMessage: "Operation failedinjected update failure",
			},
		})
	})
}

func TestMyShareRecordBatchDeleteReportsListErrors(t *testing.T) {
	seedRecord := func(t *testing.T, db *gorm.DB, userId uint) *model.ShareRecord {
		t.Helper()
		record := &model.ShareRecord{
			UserId: userId, PeerId: "peer-1", ShareToken: fmt.Sprintf("token-%d", userId),
			PasswordType: "once", Password: "secret", Expire: 60,
		}
		if err := db.Create(record).Error; err != nil {
			t.Fatal(err)
		}
		return record
	}
	runMyListCases(t, (&ShareRecord{}).BatchDelete, []myListCase{
		{
			name: "success deletes owned row",
			prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
				record := seedRecord(t, db, caller.Id)
				return fmt.Sprintf(`{"ids":[%d]}`, record.Id)
			},
			verify: func(t *testing.T, db *gorm.DB) {
				var count int64
				if err := db.Model(&model.ShareRecord{}).Count(&count).Error; err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Fatalf("share records = %d, want 0", count)
				}
			},
			wantStatus: http.StatusOK, wantCode: 0, wantMessage: "success",
		},
		{
			name: "foreign row keeps not found",
			prepare: func(t *testing.T, db *gorm.DB, _ *model.User) string {
				record := seedRecord(t, db, 2)
				return fmt.Sprintf(`{"ids":[%d]}`, record.Id)
			},
			verify: func(t *testing.T, db *gorm.DB) {
				var count int64
				if err := db.Model(&model.ShareRecord{}).Count(&count).Error; err != nil {
					t.Fatal(err)
				}
				if count != 1 {
					t.Fatalf("share records = %d, want the foreign row preserved", count)
				}
			},
			wantStatus: http.StatusOK, wantCode: 101, wantMessage: "Item not found",
		},
		{
			name: "count failure is server error",
			prepare: func(t *testing.T, db *gorm.DB, _ *model.User) string {
				if err := db.Migrator().DropTable(&model.ShareRecord{}); err != nil {
					t.Fatal(err)
				}
				return `{"ids":[1]}`
			},
			wantStatus: http.StatusInternalServerError, wantCode: 500, wantMessage: "failed to load history",
		},
		{
			name: "find failure is server error",
			prepare: func(t *testing.T, db *gorm.DB, caller *model.User) string {
				record := seedRecord(t, db, caller.Id)
				failMyListFind(t, db, (*[]*model.ShareRecord)(nil))
				return fmt.Sprintf(`{"ids":[%d]}`, record.Id)
			},
			verify: func(t *testing.T, db *gorm.DB) {
				var count int64
				if err := db.Model(&model.ShareRecord{}).Count(&count).Error; err != nil {
					t.Fatal(err)
				}
				if count != 1 {
					t.Fatalf("share records = %d, want the row preserved after load failure", count)
				}
			},
			wantStatus: http.StatusInternalServerError, wantCode: 500, wantMessage: "failed to load history",
		},
	})
}
