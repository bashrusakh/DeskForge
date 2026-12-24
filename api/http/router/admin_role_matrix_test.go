package router

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestAdminRouteRoleMatrix proves the route guard matrix for representative
// groups: the console role, not a token claim, decides access, and a widened
// group never admits a role outside its guard.
func TestAdminRouteRoleMatrix(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "role-router.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{},
	)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(
		&model.User{}, &model.UserToken{}, &model.AccessPolicy{}, &model.UserGroupRule{},
		&model.DeviceGroupGrant{}, &model.Group{}, &model.DeviceGroup{}, &model.ServerAudit{},
		&model.Peer{}, &model.LoginLog{}, &model.PresenceSnapshot{}, &model.AddressBook{},
	); err != nil {
		t.Fatalf("migrate tables: %v", err)
	}

	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalDB, oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger := global.DB, global.Config, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.DB, global.Config, global.Localizer, global.Logger = oldGlobalDB, oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger
	})
	logger := slog.New(slog.DiscardHandler)
	service.DB = db
	service.Config = &config.Config{App: config.App{TokenExpire: time.Hour}}
	service.Logger = logger
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AccessService:      &service.AccessService{MustLogin: routerMustLogin(true)},
		PeerService:        &service.PeerService{},
		GroupService:       &service.GroupService{},
		LoginLogService:    &service.LoginLogService{},
		ServerAuditService: &service.ServerAuditService{},
		AuditService:       &service.AuditService{},
		ShareRecordService: &service.ShareRecordService{},
		DeviceTokenService: &service.DeviceTokenService{},
		TagService:         &service.TagService{},
		AddressBookService: &service.AddressBookService{},
	}
	global.DB = db
	global.Logger = logger
	global.ApiInitValidator()
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed."},
	); err != nil {
		t.Fatalf("add messages: %v", err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }

	for _, role := range []model.Role{model.RoleAdmin, model.RoleOperator, model.RoleAuditor, model.RoleSelfService} {
		u := &model.User{Username: string(role), Status: model.COMMON_STATUS_ENABLE, Role: role}
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("create %s user: %v", role, err)
		}
		if err := db.Create(&model.UserToken{
			UserId: u.Id, Token: string(role), ExpiredAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatalf("create %s token: %v", role, err)
		}
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	group := engine.Group("/api/admin")
	group.Use(middleware.BackendUserAuth())
	AccessBind(group)
	PeerBind(group)
	LoginLogBind(group)
	DashboardBind(group)
	UserBind(group)
	AuditBind(group)
	ShareRecordBind(group)
	TagBind(group)
	DeviceTokenBind(group)
	ServerAuditBind(group)
	MetricsBind(group)
	DeviceGroupBind(group)
	AddressBookBind(group)
	AddressBookCollectionBind(group)
	AddressBookCollectionRuleBind(group)
	FileBind(group)

	call := func(method, path, role, body string) int {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		request.Header.Set("api-token", role)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		var envelope struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s %s as %s: response is not the admin envelope: %v (%q)",
				method, path, role, err, recorder.Body.String())
		}
		return envelope.Code
	}

	admin, operator, auditor := model.RoleAdmin, model.RoleOperator, model.RoleAuditor
	cases := []struct {
		name    string
		method  string
		path    string
		body    string
		allowed []model.Role
	}{
		{"access policy is admin only", http.MethodGet, "/api/admin/access/policy", "", []model.Role{admin}},
		{"peer management is admin and operator", http.MethodGet, "/api/admin/peer/list", "", []model.Role{admin, operator}},
		{"peer simpleData is available to every authenticated role", http.MethodPost, "/api/admin/peer/simpleData", `{"ids":["missing"]}`, []model.Role{admin, operator, auditor, model.RoleSelfService}},
		{"login log read is all privileged roles", http.MethodGet, "/api/admin/login_log/list", "", []model.Role{admin, operator, auditor}},
		{"login log delete stays admin only", http.MethodPost, "/api/admin/login_log/delete", "{}", []model.Role{admin}},
		{"dashboard is all privileged roles", http.MethodGet, "/api/admin/dashboard/stats", "", []model.Role{admin, operator, auditor}},
		{"user directory read is all privileged roles", http.MethodGet, "/api/admin/user/list", "", []model.Role{admin, operator, auditor}},
		{"user picker is admin and operator", http.MethodPost, "/api/admin/user/groupUsers", "", []model.Role{admin, operator}},
		{"user detail stays admin only", http.MethodGet, "/api/admin/user/detail/1", "", []model.Role{admin}},
		{"audit connection read is admin and auditor", http.MethodGet, "/api/admin/audit_conn/list", "", []model.Role{admin, auditor}},
		{"audit connection delete stays admin only", http.MethodPost, "/api/admin/audit_conn/delete", "{}", []model.Role{admin}},
		{"audit file delete stays admin only", http.MethodPost, "/api/admin/audit_file/delete", "{}", []model.Role{admin}},
		{"share record read is admin and auditor", http.MethodGet, "/api/admin/share_record/list", "", []model.Role{admin, auditor}},
		{"share record delete stays admin only", http.MethodPost, "/api/admin/share_record/delete", "{}", []model.Role{admin}},
		{"server audit read is admin and auditor", http.MethodGet, "/api/admin/server_audit/list", "", []model.Role{admin, auditor}},
		{"metrics are all privileged roles", http.MethodGet, "/api/admin/metrics", "", []model.Role{admin, operator, auditor}},
		{"device token read is admin and operator", http.MethodGet, "/api/admin/device_token/list", "", []model.Role{admin, operator}},
		{"device token create is admin and operator", http.MethodPost, "/api/admin/device_token/create", "{}", []model.Role{admin, operator}},
		{"device token revoke is admin and operator", http.MethodPost, "/api/admin/device_token/revoke", "{}", []model.Role{admin, operator}},
		{"tag directory is admin and operator", http.MethodGet, "/api/admin/tag/list", "", []model.Role{admin, operator}},
		{"device group directory is admin and operator", http.MethodGet, "/api/admin/device_group/list", "", []model.Role{admin, operator}},
		{"address book directory is admin and operator", http.MethodGet, "/api/admin/address_book/list", "", []model.Role{admin, operator}},
		{"address book collection is admin and operator", http.MethodGet, "/api/admin/address_book_collection/list", "", []model.Role{admin, operator}},
		{"address book collection rule is admin and operator", http.MethodGet, "/api/admin/address_book_collection_rule/list", "", []model.Role{admin, operator}},
		{"user update stays admin only", http.MethodPost, "/api/admin/user/update", "{}", []model.Role{admin}},
		{"png upload stays admin only", http.MethodPost, "/api/admin/file/upload", "", []model.Role{admin}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, role := range []model.Role{model.RoleAdmin, model.RoleOperator, model.RoleAuditor, model.RoleSelfService} {
				t.Run(string(role), func(t *testing.T) {
					code := call(tc.method, tc.path, string(role), tc.body)
					allowed := false
					for _, candidate := range tc.allowed {
						if role == candidate {
							allowed = true
						}
					}
					if allowed && code == 403 {
						t.Fatalf("%s was denied by the route guard", role)
					}
					if !allowed && code != 403 {
						t.Fatalf("%s reached the handler (code %d), want the 403 guard", role, code)
					}
				})
			}
		})
	}
}
