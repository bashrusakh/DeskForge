package api

import (
	"errors"
	"fmt"
	"log/slog"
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
)

func newAbScopeFailureFixture(t *testing.T) (*gorm.DB, *model.User, *service.ScopedPrincipal, *model.User, *model.AddressBookCollection, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.Organization{}, &model.Group{}, &model.User{},
		&model.AddressBookCollection{}, &model.AddressBookCollectionRule{},
		&model.AddressBook{}, &model.Tag{}, &model.Peer{}, &model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	previousDB, previousServices, previousConfig := service.DB, service.AllService, service.Config
	previousGlobalConfig, previousLogger, previousLocalizer := global.Config, global.Logger, global.Localizer
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = previousDB, previousServices, previousConfig
		global.Config, global.Logger, global.Localizer = previousGlobalConfig, previousLogger, previousLocalizer
	})
	cfg := &config.Config{App: config.App{OrganizationsEnabled: true}}
	global.Config = *cfg
	global.Logger = slog.New(slog.DiscardHandler)
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Invalid parameters"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "ItemExists", Other: "Item already exists"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	service.DB = db
	service.Config = cfg
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
		TagService:         &service.TagService{},
		PeerService:        &service.PeerService{},
		GroupService:       &service.GroupService{},
		AccessService:      &service.AccessService{},
	}
	org := &model.Organization{Name: "Ab Failure Org", Status: model.OrganizationStatusEnabled}
	if err := db.Create(org).Error; err != nil {
		t.Fatal(err)
	}
	group := &model.Group{OrganizationId: org.Id, Name: "default", Type: model.GroupTypeDefault}
	if err := db.Create(group).Error; err != nil {
		t.Fatal(err)
	}
	user := &model.User{
		Username: "ab-failure-user", Role: model.RoleSelfService,
		OrganizationId: org.Id, OrgRole: model.OrgRoleMember,
		GroupId: group.Id, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	other := &model.User{
		Username: "ab-failure-owner", Role: model.RoleSelfService,
		OrganizationId: org.Id, OrgRole: model.OrgRoleMember,
		GroupId: group.Id, Status: model.COMMON_STATUS_ENABLE,
	}
	if err := db.Create(other).Error; err != nil {
		t.Fatal(err)
	}
	collection := &model.AddressBookCollection{UserId: other.Id, Name: "owned"}
	if err := db.Create(collection).Error; err != nil {
		t.Fatal(err)
	}
	principal, err := service.ResolveScopedPrincipal(db, user.Id)
	if err != nil {
		t.Fatalf("resolve principal: %v", err)
	}
	return db, user, principal, other, collection, fmt.Sprintf("%d-%d-0", group.Id, user.Id)
}

func callAbScopeHandler(t *testing.T, handler gin.HandlerFunc, method, target, guid, body string, user *model.User, principal *service.ScopedPrincipal) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		c.Request.Header.Set("Content-Type", "application/json")
	}
	c.Set("curUser", user)
	service.StoreRequestPrincipal(c, principal)
	if guid != "" {
		c.Params = gin.Params{{Key: "guid", Value: guid}}
	}
	handler(c)
	c.Writer.WriteHeaderNow()
	return recorder.Code, recorder.Body.String()
}

func TestAbHandlersMapDatabaseFailureToAvailability(t *testing.T) {
	db, user, principal, other, collection, ownGuid := newAbScopeFailureFixture(t)
	failing := false
	const callbackName = "test:ab_scope_query_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(callbackName, func(tx *gorm.DB) {
		if failing {
			_ = tx.AddError(errors.New("injected query failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })
	failing = true

	cases := []struct {
		name    string
		handler gin.HandlerFunc
		method  string
		target  string
		guid    string
		body    string
	}{
		{"shared profiles", (&Ab{}).SharedProfiles, http.MethodPost, "/api/ab/shared/profiles", "", ""},
		{"personal tags", (&Ab{}).PTags, http.MethodPost, "/api/ab/tags/" + ownGuid, ownGuid, ""},
		{"tag add", (&Ab{}).TagAdd, http.MethodPost, "/api/ab/tag/add/" + ownGuid, ownGuid, `{"name":"tag","color":1}`},
		{"tag rename", (&Ab{}).TagRename, http.MethodPut, "/api/ab/tag/rename/" + ownGuid, ownGuid, `{"old":"a","new":"b"}`},
		{"tag update", (&Ab{}).TagUpdate, http.MethodPut, "/api/ab/tag/update/" + ownGuid, ownGuid, `{"name":"a","color":1}`},
		{"tag delete", (&Ab{}).TagDel, http.MethodDelete, "/api/ab/tag/" + ownGuid, ownGuid, `["a"]`},
		{"peers", (&Ab{}).Peers, http.MethodPost, "/api/ab/peers?ab=" + ownGuid, "", ""},
		{"peer add", (&Ab{}).PeerAdd, http.MethodPost, "/api/ab/peer/add/" + ownGuid, ownGuid, `{"id":"peer-1"}`},
		{"peer delete", (&Ab{}).PeerDel, http.MethodDelete, "/api/ab/peer/" + ownGuid, ownGuid, `["peer-1"]`},
		{"peer update", (&Ab{}).PeerUpdate, http.MethodPut, "/api/ab/peer/update/" + ownGuid, ownGuid, `{"id":"peer-1","alias":"changed"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := callAbScopeHandler(t, tc.handler, tc.method, tc.target, tc.guid, tc.body, user, principal)
			if status != http.StatusServiceUnavailable {
				t.Fatalf("status = %d body=%s, want 503 AuthDatabaseUnavailable", status, body)
			}
			if body != `{"error":"AuthDatabaseUnavailable"}` || strings.Contains(body, "injected") {
				t.Fatalf("body = %q, want bounded availability error", body)
			}
		})
	}

	// A privilege-rule query failure must propagate as availability, not
	// collapse into NoAccess through UserMaxRule returning 0.
	failing = false
	const privilegeFaultName = "test:ab_privilege_rule_query_failure"
	if err := db.Callback().Query().Before("gorm:query").Register(privilegeFaultName, func(tx *gorm.DB) {
		table := tx.Statement.Table
		if tx.Statement.Schema != nil {
			table = tx.Statement.Schema.Table
		}
		if table == "address_book_collection_rules" {
			_ = tx.AddError(errors.New("injected rule query failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Query().Remove(privilegeFaultName) })
	otherGuid := fmt.Sprintf("%d-%d-%d", other.GroupId, other.Id, collection.Id)
	status, body := callAbScopeHandler(t, (&Ab{}).Peers, http.MethodPost,
		"/api/ab/peers?ab="+otherGuid, "", "", user, principal)
	if status != http.StatusServiceUnavailable || body != `{"error":"AuthDatabaseUnavailable"}` {
		t.Fatalf("privilege-rule failure status=%d body=%s, want 503 availability", status, body)
	}
}

func TestPeerAddMapsCollectionOwnerRaceToBoundedFailure(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "flag_off"
		if enabled {
			name = "flag_on"
		}
		t.Run(name, func(t *testing.T) {
			db, user, principal, _, _, _ := newAbScopeFailureFixture(t)
			if !enabled {
				cfg := &config.Config{App: config.App{OrganizationsEnabled: false}}
				service.Config = cfg
				global.Config = *cfg
			}
			collection := &model.AddressBookCollection{UserId: user.Id, Name: "peer-add-race"}
			if err := db.Create(collection).Error; err != nil {
				t.Fatal(err)
			}
			armed := true
			const callbackName = "test:ab_peer_add_collection_removed_after_precheck"
			if err := db.Callback().Query().After("gorm:query").Register(callbackName, func(tx *gorm.DB) {
				if !armed || tx.Statement.Schema == nil || tx.Statement.Schema.Table != "address_book_collections" ||
					len(tx.Statement.Vars) == 0 || fmt.Sprint(tx.Statement.Vars[0]) != fmt.Sprint(collection.Id) {
					return
				}
				armed = false
				if _, err := tx.Statement.ConnPool.ExecContext(tx.Statement.Context,
					"DELETE FROM address_book_collections WHERE id = ?", collection.Id); err != nil {
					_ = tx.AddError(err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Callback().Query().Remove(callbackName) })

			guid := fmt.Sprintf("%d-%d-%d", user.GroupId, user.Id, collection.Id)
			status, body := callAbScopeHandler(t, (&Ab{}).PeerAdd, http.MethodPost,
				"/api/ab/peer/add/"+guid, guid,
				`{"id":"peer-add-race","platform":"Linux","username":"user","hostname":"host"}`, user, principal)
			if armed {
				t.Fatal("collection removal callback did not run")
			}
			if status != http.StatusBadRequest || body != `{"error":"Operation failed"}` {
				t.Fatalf("collection race status=%d body=%q, want bounded Operation failed", status, body)
			}
			if strings.Contains(body, "invalid address book collection owner") || strings.Contains(body, "AuthDatabaseUnavailable") {
				t.Fatalf("collection race leaked raw error: %q", body)
			}
			var rows int64
			if err := db.Model(&model.AddressBook{}).Count(&rows).Error; err != nil || rows != 0 {
				t.Fatalf("collection race rows = %d err=%v, want 0", rows, err)
			}
		})
	}
}
