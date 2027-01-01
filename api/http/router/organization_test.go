package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type orgHarness struct {
	t      *testing.T
	db     *gorm.DB
	engine *gin.Engine
	logBuf *strings.Builder
}

type orgEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func newOrgHarness(t *testing.T, enabled bool) *orgHarness {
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
		&model.Organization{}, &model.Group{}, &model.DeviceGroup{},
		&model.User{}, &model.UserToken{}, &model.LoginLog{}, &model.ServerAudit{},
		&model.Peer{}, &model.PresenceSnapshot{}, &model.AddressBook{},
		&model.AddressBookCollection{}, &model.AddressBookCollectionRule{},
		&model.Tag{}, &model.ShareRecord{}, &model.License{}, &model.LicenseActivation{},
		&model.MFAChallenge{}, &model.MutationGuard{}, &model.DeviceApiToken{}, &model.DeviceDeployment{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Where("name = ?", model.MutationGuardGlobal).
		FirstOrCreate(&model.MutationGuard{Name: model.MutationGuardGlobal}).Error; err != nil {
		t.Fatalf("seed global mutation guard: %v", err)
	}
	oldDB, oldServices, oldServiceConfig, oldServiceLogger, oldServiceJwt := service.DB, service.AllService, service.Config, service.Logger, service.Jwt
	oldGlobalDB, oldGlobalConfig, oldGlobalLogger, oldGlobalJwt := global.DB, global.Config, global.Logger, global.Jwt
	oldLocalizer, oldRateLimiter, oldLoginLimiter := global.Localizer, global.RateLimiter, global.LoginLimiter
	oldValidStruct, oldValidVar := global.Validator.ValidStruct, global.Validator.ValidVar
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger, service.Jwt = oldDB, oldServices, oldServiceConfig, oldServiceLogger, oldServiceJwt
		global.DB, global.Config, global.Logger, global.Jwt = oldGlobalDB, oldGlobalConfig, oldGlobalLogger, oldGlobalJwt
		global.Localizer, global.RateLimiter, global.LoginLimiter = oldLocalizer, oldRateLimiter, oldLoginLimiter
		global.Validator.ValidStruct, global.Validator.ValidVar = oldValidStruct, oldValidVar
	})
	logBuf := &strings.Builder{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	global.Config = config.Config{App: config.App{OrganizationsEnabled: enabled, TokenExpire: time.Hour}}
	global.DB = db
	global.Logger = logger
	global.RateLimiter = nil
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: 10, BanThreshold: 20})
	jwtService := jwt.NewJwt("organization-route-test-jwt", time.Hour)
	global.Jwt = jwtService
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "NoAccess", Other: "No access"},
		&i18n.Message{ID: "ParamsError", Other: "Params error"},
		&i18n.Message{ID: "ItemNotFound", Other: "Item not found"},
		&i18n.Message{ID: "OperationFailed", Other: "Operation failed"},
	); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	service.DB = db
	service.Config = &global.Config
	service.Logger = logger
	service.Jwt = jwtService
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		GroupService:       &service.GroupService{},
		PeerService:        &service.PeerService{},
		LicenseService:     &service.LicenseService{},
		ServerAuditService: &service.ServerAuditService{},
		AuditService:       &service.AuditService{},
		AddressBookService: &service.AddressBookService{},
		OauthService:       &service.OauthService{},
		LoginLogService:    &service.LoginLogService{},
		TagService:         &service.TagService{},
		AccessService:      &service.AccessService{},
		ShareRecordService: &service.ShareRecordService{},
		DeviceTokenService: &service.DeviceTokenService{},
	}
	h := &orgHarness{t: t, db: db, logBuf: logBuf}
	h.engine = gin.New()
	Init(h.engine)
	return h
}

func (h *orgHarness) request(token, method, path, body string, headers map[string]string) (int, orgEnvelope, string) {
	h.t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, reader)
	req.RemoteAddr = "203.0.113.77:4567"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("api-token", token)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	h.engine.ServeHTTP(rec, req)
	var env orgEnvelope
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
	}
	return rec.Code, env, rec.Body.String()
}

func (h *orgHarness) mustOK(token, method, path, body string, headers map[string]string) orgEnvelope {
	h.t.Helper()
	status, env, raw := h.request(token, method, path, body, headers)
	if status != http.StatusOK || env.Code != 0 {
		h.t.Fatalf("%s %s status=%d code=%d raw=%s", method, path, status, env.Code, raw)
	}
	return env
}

func (h *orgHarness) createOrg(name string, seatLimit int) *model.Organization {
	h.t.Helper()
	org, err := service.CreateOrganization(h.db, &model.Organization{Name: name, SeatLimit: seatLimit})
	if err != nil {
		h.t.Fatalf("create org %q: %v", name, err)
	}
	return org
}

func (h *orgHarness) createUser(username string, role model.Role, orgID uint, orgRole string, status model.StatusCode) *model.User {
	h.t.Helper()
	u := &model.User{
		Username: username, Role: role, OrganizationId: orgID, OrgRole: orgRole,
		Status: status, GroupId: 0,
	}
	if err := h.db.Create(u).Error; err != nil {
		h.t.Fatalf("create user %s: %v", username, err)
	}
	return u
}

func (h *orgHarness) grantToken(user *model.User, token string) {
	h.t.Helper()
	if err := h.db.Create(&model.UserToken{
		UserId: user.Id, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		h.t.Fatalf("grant token: %v", err)
	}
}

func (h *orgHarness) setOrgStatus(id uint, status int) {
	h.t.Helper()
	if err := h.db.Model(&model.Organization{}).Where("id = ?", id).Update("status", status).Error; err != nil {
		h.t.Fatal(err)
	}
}

func (h *orgHarness) addDeviceGroup(orgID uint, name string) *model.DeviceGroup {
	h.t.Helper()
	dg := &model.DeviceGroup{OrganizationId: orgID, Name: name}
	if err := h.db.Create(dg).Error; err != nil {
		h.t.Fatal(err)
	}
	return dg
}

func (h *orgHarness) auditRows(orgID uint, action string) []model.ServerAudit {
	h.t.Helper()
	var rows []model.ServerAudit
	query := h.db.Where("action = ?", action)
	if orgID != 0 {
		query = query.Where("organization_id = ?", orgID)
	}
	if err := query.Order("id asc").Find(&rows).Error; err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func TestOrganizationFlagOffPreservesRoutesAndShadowPrivacy(t *testing.T) {
	h := newOrgHarness(t, false)
	org := h.createOrg("SensitiveOrgName", 3)
	orgAdmin := h.createUser("sensitive-username", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdmin, "secret-org-admin-token")
	admin := h.createUser("global-admin-secret-name", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "global-admin-secret-token")
	disabledOrg := h.createOrg("DisabledSensitiveOrg", 0)
	h.setOrgStatus(disabledOrg.Id, model.OrganizationStatusDisabled)
	disabledMember := h.createUser("disabled-org-username", model.RoleSelfService, disabledOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(disabledMember, "disabled-org-token")

	for _, path := range []string{"/api/admin/org/current", "/api/admin/org/license", "/api/admin/org/users", "/api/admin/org/dashboard"} {
		if status, _, raw := h.request("secret-org-admin-token", http.MethodGet, path, "", nil); status != http.StatusNotFound {
			t.Fatalf("flag off %s status=%d raw=%s, want 404", path, status, raw)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/admin/organization/list"},
		{http.MethodPost, "/api/admin/organization/create"},
		{http.MethodGet, "/api/admin/organization/detail/1"},
		{http.MethodPost, "/api/admin/organization/update"},
		{http.MethodPost, "/api/admin/organization/disable"},
		{http.MethodPost, "/api/admin/organization/delete"},
	} {
		if status, _, raw := h.request("global-admin-secret-token", tc.method, tc.path, "{}", nil); status != http.StatusNotFound {
			t.Fatalf("flag off %s %s status=%d raw=%s, want 404", tc.method, tc.path, status, raw)
		}
	}

	middleware.ResetOrganizationShadow()
	env := h.mustOK("secret-org-admin-token", http.MethodGet, "/api/admin/user/current?query_secret=QUERY_SECRET", "", map[string]string{
		"X-Org-Id": "header-secret", "X-Organization-Id": "header-secret-2",
	})
	if env.Code != 0 {
		t.Fatalf("existing route failed flag off: %+v", env)
	}
	h.mustOK("global-admin-secret-token", http.MethodGet, "/api/admin/user/current", "", nil)
	// Flag off keeps the legacy behavior even when the account's organization
	// is disabled.
	h.mustOK("disabled-org-token", http.MethodGet, "/api/admin/user/current", "", nil)

	snapshot := middleware.OrganizationShadowSnapshot()
	if snapshot.UnexpectedDivergences != 0 || snapshot.RoutesWithoutScope != 0 || snapshot.RowsWouldFilter != 0 {
		t.Fatalf("shadow baseline = %+v, want zero divergences/routes-without-scope/row-filter", snapshot)
	}
	if snapshot.Requests < 3 || len(snapshot.Cells) == 0 {
		t.Fatalf("shadow snapshot = %+v", snapshot)
	}
	kinds := map[string]bool{}
	for _, cell := range snapshot.Cells {
		if cell.RouteClass == "" || cell.ScopeKind == "" {
			t.Fatalf("incomplete shadow cell %+v", cell)
		}
		kinds[cell.ScopeKind] = true
		if cell.Route != "GET /api/admin/user/current" {
			t.Fatalf("shadow route = %q, want route template", cell.Route)
		}
	}
	if !kinds[service.ScopeKindOrg] || !kinds[service.ScopeKindGlobal] {
		t.Fatalf("shadow scope kinds = %v, want org and global", kinds)
	}
	logs := h.logBuf.String()
	for _, field := range []string{"organization shadow", "route_class=", "scope_kind=", "rows_would_filter=", "routes_without_scope=", "unexpected_divergences=0"} {
		if !strings.Contains(logs, field) {
			t.Fatalf("shadow log missing %q: %s", field, logs)
		}
	}
	for _, secret := range []string{
		"SensitiveOrgName", "DisabledSensitiveOrg", "sensitive-username", "disabled-org-username",
		"secret-org-admin-token", "global-admin-secret-name", "global-admin-secret-token",
		"disabled-org-token", "QUERY_SECRET", "header-secret", "203.0.113.77", "http://",
	} {
		if strings.Contains(logs, secret) {
			t.Fatalf("shadow log leaked %q: %s", secret, logs)
		}
	}
}

func TestOrganizationGuardAccessMatrix(t *testing.T) {
	h := newOrgHarness(t, true)
	orgA := h.createOrg("Alpha", 5)
	orgB := h.createOrg("Beta", 5)
	orgDisabled := h.createOrg("Gamma", 5)
	h.setOrgStatus(orgDisabled.Id, model.OrganizationStatusDisabled)

	admin := h.createUser("admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	operator := h.createUser("operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(operator, "operator-token")
	auditor := h.createUser("auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(auditor, "auditor-token")
	orgAdminA := h.createUser("org-admin-a", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminA, "org-admin-a-token")
	memberA := h.createUser("member-a", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(memberA, "member-a-token")
	orgAdminB := h.createUser("org-admin-b", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminB, "org-admin-b-token")
	disabledAdmin := h.createUser("disabled-org-admin", model.RoleSelfService, orgDisabled.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(disabledAdmin, "disabled-org-token")
	unscoped := h.createUser("unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(unscoped, "unscoped-token")

	orgRoutes := []string{
		"/api/admin/org/current", "/api/admin/org/license", "/api/admin/org/users",
		"/api/admin/org/group/list", "/api/admin/org/dashboard",
		"/api/admin/org/peer/list", "/api/admin/org/device_group/list",
	}
	assertCode := func(token, path string, want int) {
		t.Helper()
		status, env, raw := h.request(token, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != want {
			t.Fatalf("GET %s (%s) status=%d code=%d raw=%s, want code %d", path, token, status, env.Code, raw, want)
		}
	}
	for _, path := range orgRoutes {
		assertCode("org-admin-a-token", path, 0)
		assertCode("org-admin-a-token", path+"?org_id="+fmt.Sprint(orgB.Id), 0)
		assertCode("member-a-token", path, 403)
		assertCode("operator-token", path, 403)
		assertCode("auditor-token", path, 403)
		assertCode("unscoped-token", path, 403)
		assertCode("disabled-org-token", path, 403)
		assertCode("", path, 403)
		assertCode("admin-token", path, 403)
		assertCode("admin-token", path+"?org_id=0", 403)
		assertCode("admin-token", path+"?org_id=abc", 403)
		assertCode("admin-token", path+"?org_id=999999", 403)
		assertCode("admin-token", path+"?org_id="+fmt.Sprint(orgDisabled.Id), 403)
		assertCode("admin-token", path+"?org_id="+fmt.Sprint(orgA.Id), 0)
		assertCode("admin-token", path+"?org_id="+fmt.Sprint(orgB.Id), 0)
	}

	currentA := h.mustOK("org-admin-a-token", http.MethodGet, "/api/admin/org/current?org_id="+fmt.Sprint(orgB.Id), "", map[string]string{
		"org_id": fmt.Sprint(orgB.Id), "X-Organization-Id": fmt.Sprint(orgB.Id),
	})
	var orgView struct {
		Id        uint   `json:"id"`
		Name      string `json:"name"`
		Status    int    `json:"status"`
		SeatLimit int    `json:"seat_limit"`
	}
	if err := json.Unmarshal(currentA.Data, &orgView); err != nil || orgView.Id != orgA.Id || orgView.Name != "Alpha" {
		t.Fatalf("org admin current = %+v err=%v", orgView, err)
	}
	bodyInjected := h.mustOK("org-admin-a-token", http.MethodGet, "/api/admin/org/current?org_id=not-a-number",
		fmt.Sprintf(`{"organization_id":%d}`, orgB.Id), nil)
	orgView.Id, orgView.Name = 0, ""
	if err := json.Unmarshal(bodyInjected.Data, &orgView); err != nil || orgView.Id != orgA.Id {
		t.Fatalf("org admin injected body/query current = %+v err=%v", orgView, err)
	}
	selectedB := h.mustOK("admin-token", http.MethodGet, "/api/admin/org/current?org_id="+fmt.Sprint(orgB.Id), "", nil)
	orgView.Id, orgView.Name = 0, ""
	if err := json.Unmarshal(selectedB.Data, &orgView); err != nil || orgView.Id != orgB.Id || orgView.Name != "Beta" {
		t.Fatalf("global admin selected current = %+v err=%v", orgView, err)
	}
	// Headers are never an organization selection authority.
	assertCode("admin-token", "/api/admin/org/current", 403)
	status, env, raw := h.request("admin-token", http.MethodGet, "/api/admin/org/current", "", map[string]string{"org_id": fmt.Sprint(orgB.Id), "X-Org-Id": fmt.Sprint(orgB.Id)})
	if status != http.StatusOK || env.Code != 403 {
		t.Fatalf("header selected org status=%d code=%d raw=%s", status, env.Code, raw)
	}

	// Global administrator CRUD and global staff routes.
	h.mustOK("admin-token", http.MethodGet, "/api/admin/user/list", "", nil)
	h.mustOK("admin-token", http.MethodGet, "/api/admin/organization/list", "", nil)
	// The org_admin log reads are own-organization read-only (stage 4 P5).
	h.mustOK("org-admin-a-token", http.MethodGet, "/api/admin/server_audit/list", "", nil)
	for _, path := range []string{
		"/api/admin/user/list", "/api/admin/user/current", "/api/admin/license/status",
		"/api/admin/config/all", "/api/admin/backup",
		"/api/admin/organization/list",
	} {
		if path == "/api/admin/user/current" {
			// This route is personal for every authenticated account.
			h.mustOK("org-admin-a-token", http.MethodGet, path, "", nil)
			continue
		}
		status, env, raw := h.request("org-admin-a-token", http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("org admin reached global route %s: status=%d code=%d raw=%s", path, status, env.Code, raw)
		}
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/admin/organization/create", `{"name":"Nope"}`},
		{http.MethodGet, "/api/admin/organization/detail/" + fmt.Sprint(orgA.Id), ""},
		{http.MethodPost, "/api/admin/organization/update", fmt.Sprintf(`{"id":%d,"name":"Nope"}`, orgA.Id)},
		{http.MethodPost, "/api/admin/organization/disable", fmt.Sprintf(`{"id":%d}`, orgA.Id)},
		{http.MethodPost, "/api/admin/organization/delete", fmt.Sprintf(`{"id":%d}`, orgA.Id)},
	} {
		status, env, raw := h.request("org-admin-a-token", tc.method, tc.path, tc.body, nil)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("org admin reached %s %s: status=%d code=%d raw=%s", tc.method, tc.path, status, env.Code, raw)
		}
	}

	// Context is reloaded from persisted rows on every request.
	if err := h.db.Model(&model.User{}).Where("id = ?", orgAdminA.Id).Update("org_role", model.OrgRoleMember).Error; err != nil {
		t.Fatal(err)
	}
	assertCode("org-admin-a-token", "/api/admin/org/current", 403)
	if err := h.db.Model(&model.User{}).Where("id = ?", orgAdminA.Id).Updates(map[string]any{
		"org_role": model.OrgRoleAdmin, "organization_id": orgB.Id,
	}).Error; err != nil {
		t.Fatal(err)
	}
	switched := h.mustOK("org-admin-a-token", http.MethodGet, "/api/admin/org/current", "", nil)
	orgView.Id, orgView.Name = 0, ""
	if err := json.Unmarshal(switched.Data, &orgView); err != nil || orgView.Id != orgB.Id {
		t.Fatalf("reloaded org context = %+v err=%v", orgView, err)
	}
	if err := h.db.Model(&model.User{}).Where("id = ?", orgAdminA.Id).Update("status", model.COMMON_STATUS_DISABLED).Error; err != nil {
		t.Fatal(err)
	}
	status, _, raw = h.request("org-admin-a-token", http.MethodGet, "/api/admin/org/current", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("disabled user org route status=%d raw=%s, want 401", status, raw)
	}
	for _, token := range []string{"member-a-token", "operator-token", "auditor-token"} {
		status, env, raw := h.request(token, http.MethodGet, "/api/admin/organization/list", "", nil)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("non-admin %s organization list status=%d code=%d raw=%s", token, status, env.Code, raw)
		}
	}
	selectionAudits := h.auditRows(orgA.Id, model.ServerAuditActionOrganizationSelect)
	if len(selectionAudits) == 0 {
		t.Fatal("global admin organization selection was not audited")
	}
	for _, row := range selectionAudits {
		if row.OperatorUserId != admin.Id || row.OrganizationId != orgA.Id ||
			!strings.Contains(row.Context, "scope=admin_selected") || strings.Contains(row.Context, "Alpha") {
			t.Fatalf("selection audit = %+v", row)
		}
	}
}

func TestOrganizationPortalReadOnlyAndTenantBoundary(t *testing.T) {
	h := newOrgHarness(t, true)
	orgA := h.createOrg("Alpha", 5)
	orgB := h.createOrg("Beta", 2)
	orgAdminA := h.createUser("a-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminA, "org-admin-a-token")
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	h.createUser("a-member-1", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.createUser("a-member-2", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	staffInjected := h.createUser("a-staff", model.RoleAdmin, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(staffInjected, "staff-token")
	orgAdminB := h.createUser("b-admin", model.RoleSelfService, orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminB, "org-admin-b-token")
	memberB := h.createUser("b-member", model.RoleSelfService, orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.createUser("unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)

	var usersView struct {
		List []struct {
			Id             uint   `json:"id"`
			Username       string `json:"username"`
			Role           string `json:"role"`
			OrganizationId uint   `json:"organization_id"`
			OrgRole        string `json:"org_role"`
			Status         int    `json:"status"`
		} `json:"list"`
		Total    int64 `json:"total"`
		Page     int64 `json:"page"`
		PageSize int64 `json:"page_size"`
	}
	env := h.mustOK("org-admin-a-token", http.MethodGet,
		"/api/admin/org/users?org_id="+fmt.Sprint(orgB.Id)+"&organization_id="+fmt.Sprint(orgB.Id)+"&user_id="+fmt.Sprint(memberB.Id)+"&page=1&page_size=2",
		"", map[string]string{"X-Org-Id": fmt.Sprint(orgB.Id)})
	if err := json.Unmarshal(env.Data, &usersView); err != nil {
		t.Fatal(err)
	}
	if usersView.Total != 3 || usersView.Page != 1 || usersView.PageSize != 2 || len(usersView.List) != 2 {
		t.Fatalf("org users page 1 = %+v", usersView)
	}
	seen := map[string]bool{}
	for _, u := range usersView.List {
		if u.OrganizationId != orgA.Id || u.OrgRole == "" || u.Username == "a-staff" || u.Username == "b-member" {
			t.Fatalf("org users leaked row %+v", u)
		}
		seen[u.Username] = true
	}
	if !seen["a-admin"] || !seen["a-member-1"] {
		t.Fatalf("org users page 1 rows = %v, want sorted a-admin then a-member-1", seen)
	}
	env = h.mustOK("org-admin-a-token", http.MethodGet, "/api/admin/org/users?page=2&page_size=2", "", nil)
	usersView = struct {
		List []struct {
			Id             uint   `json:"id"`
			Username       string `json:"username"`
			Role           string `json:"role"`
			OrganizationId uint   `json:"organization_id"`
			OrgRole        string `json:"org_role"`
			Status         int    `json:"status"`
		} `json:"list"`
		Total    int64 `json:"total"`
		Page     int64 `json:"page"`
		PageSize int64 `json:"page_size"`
	}{}
	if err := json.Unmarshal(env.Data, &usersView); err != nil {
		t.Fatal(err)
	}
	if usersView.Total != 3 || len(usersView.List) != 1 || usersView.List[0].Username != "a-member-2" {
		t.Fatalf("org users page 2 = %+v", usersView)
	}
	env = h.mustOK("admin-token", http.MethodGet, "/api/admin/org/users?org_id="+fmt.Sprint(orgB.Id), "", nil)
	usersView = struct {
		List []struct {
			Id             uint   `json:"id"`
			Username       string `json:"username"`
			Role           string `json:"role"`
			OrganizationId uint   `json:"organization_id"`
			OrgRole        string `json:"org_role"`
			Status         int    `json:"status"`
		} `json:"list"`
		Total    int64 `json:"total"`
		Page     int64 `json:"page"`
		PageSize int64 `json:"page_size"`
	}{}
	if err := json.Unmarshal(env.Data, &usersView); err != nil {
		t.Fatal(err)
	}
	if usersView.Total != 2 || len(usersView.List) != 2 {
		t.Fatalf("global admin org B users = %+v", usersView)
	}
	for _, u := range usersView.List {
		if u.OrganizationId != orgB.Id {
			t.Fatalf("global admin org B users included %+v", u)
		}
	}

	var dashboard struct {
		OrganizationId    uint  `json:"organization_id"`
		TotalUsers        int64 `json:"total_users"`
		EnabledUsers      int64 `json:"enabled_users"`
		DisabledUsers     int64 `json:"disabled_users"`
		TotalGroups       int64 `json:"total_groups"`
		TotalDeviceGroups int64 `json:"total_device_groups"`
		TotalDevices      int64 `json:"total_devices"`
	}
	env = h.mustOK("org-admin-a-token", http.MethodGet,
		"/api/admin/org/dashboard?org_id="+fmt.Sprint(orgB.Id)+"&organization_id="+fmt.Sprint(orgB.Id),
		"", map[string]string{"org_id": fmt.Sprint(orgB.Id)})
	if err := json.Unmarshal(env.Data, &dashboard); err != nil {
		t.Fatal(err)
	}
	if dashboard.OrganizationId != orgA.Id || dashboard.TotalUsers != 3 || dashboard.EnabledUsers != 2 ||
		dashboard.DisabledUsers != 1 || dashboard.TotalGroups != 2 || dashboard.TotalDeviceGroups != 0 || dashboard.TotalDevices != 0 {
		t.Fatalf("org A dashboard = %+v", dashboard)
	}
	env = h.mustOK("admin-token", http.MethodGet, "/api/admin/org/dashboard?org_id="+fmt.Sprint(orgB.Id), "", nil)
	dashboard = struct {
		OrganizationId    uint  `json:"organization_id"`
		TotalUsers        int64 `json:"total_users"`
		EnabledUsers      int64 `json:"enabled_users"`
		DisabledUsers     int64 `json:"disabled_users"`
		TotalGroups       int64 `json:"total_groups"`
		TotalDeviceGroups int64 `json:"total_device_groups"`
		TotalDevices      int64 `json:"total_devices"`
	}{}
	if err := json.Unmarshal(env.Data, &dashboard); err != nil {
		t.Fatal(err)
	}
	if dashboard.OrganizationId != orgB.Id || dashboard.TotalUsers != 2 || dashboard.TotalDevices != 0 {
		t.Fatalf("org B dashboard = %+v", dashboard)
	}

	// License projection is scoped to the caller's organization and contains
	// no forbidden global license fields even without a commercial license.
	env = h.mustOK("org-admin-a-token", http.MethodGet, "/api/admin/org/license?org_id="+fmt.Sprint(orgB.Id), "", nil)
	raw := string(env.Data)
	for _, forbidden := range []string{"artifact_hash", "license_id", "scope_type", "scope_identifier", "public_keys_configured", "policy_version", "revoked_at"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("org license leaked %q: %s", forbidden, raw)
		}
	}
	var licenseView map[string]json.RawMessage
	if err := json.Unmarshal(env.Data, &licenseView); err != nil {
		t.Fatal(err)
	}
	var usage map[string]uint64
	if err := json.Unmarshal(licenseView["usage"], &usage); err != nil {
		t.Fatalf("license usage: %v (%s)", err, raw)
	}
	if usage[model.LicenseQuotaUsers] != 3 {
		t.Fatalf("org A users usage = %d, want 3 (%s)", usage[model.LicenseQuotaUsers], raw)
	}
}

func TestOrganizationCRUDAuditDisableAndReenable(t *testing.T) {
	h := newOrgHarness(t, true)
	admin := h.createUser("admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	otherOrg := h.createOrg("Other", 0)
	otherAdmin := h.createUser("other-admin", model.RoleSelfService, otherOrg.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(otherAdmin, "other-token")

	var orgView struct {
		Id        uint   `json:"id"`
		Name      string `json:"name"`
		Status    int    `json:"status"`
		SeatLimit int    `json:"seat_limit"`
	}
	env := h.mustOK("admin-token", http.MethodPost, "/api/admin/organization/create",
		`{"id":123,"name":"  Acme Corp  ","seat_limit":7,"status":0,"organization_id":999}`, nil)
	if err := json.Unmarshal(env.Data, &orgView); err != nil {
		t.Fatal(err)
	}
	if orgView.Id == 0 || orgView.Id == 123 || orgView.Name != "Acme Corp" || orgView.Status != model.OrganizationStatusEnabled || orgView.SeatLimit != 7 {
		t.Fatalf("created org = %+v", orgView)
	}
	created := &model.Organization{}
	if err := h.db.First(created, orgView.Id).Error; err != nil {
		t.Fatal(err)
	}
	if created.Name != "Acme Corp" || created.Status != model.OrganizationStatusEnabled || created.SeatLimit != 7 {
		t.Fatalf("persisted created org = %+v", created)
	}
	var groups []model.Group
	if err := h.db.Where("organization_id = ?", created.Id).Order("id asc").Find(&groups).Error; err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].Type != model.GroupTypeDefault || groups[1].Type != model.GroupTypeShare {
		t.Fatalf("created org groups = %+v", groups)
	}
	if _, err := service.DefaultGroupIdFor(h.db, created.Id); err != nil {
		t.Fatalf("DefaultGroupIdFor(created): %v", err)
	}
	createAudits := h.auditRows(created.Id, model.ServerAuditActionOrganizationCreate)
	if len(createAudits) != 1 || createAudits[0].OrganizationId != created.Id ||
		createAudits[0].OperatorUserId != admin.Id || createAudits[0].Result != model.ServerAuditResultSuccess ||
		!strings.Contains(createAudits[0].Context, "seat_limit=7") || strings.Contains(createAudits[0].Context, "Acme") {
		t.Fatalf("create audit = %+v", createAudits)
	}

	var orgCount int64
	if err := h.db.Model(&model.Organization{}).Count(&orgCount).Error; err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"name":"   "}`,
		`{"seat_limit":2}`,
		fmt.Sprintf(`{"name":%q}`, strings.Repeat("x", 129)),
		`{"name":"Neg","seat_limit":-1}`,
	} {
		status, env, raw := h.request("admin-token", http.MethodPost, "/api/admin/organization/create", body, nil)
		if status != http.StatusOK || env.Code == 0 {
			t.Fatalf("invalid create %s accepted: status=%d raw=%s", body, status, raw)
		}
	}
	var afterCount int64
	if err := h.db.Model(&model.Organization{}).Count(&afterCount).Error; err != nil {
		t.Fatal(err)
	}
	if afterCount != orgCount {
		t.Fatalf("invalid creates changed org count %d -> %d", orgCount, afterCount)
	}
	if audits := h.auditRows(created.Id, model.ServerAuditActionOrganizationCreate); len(audits) != 1 {
		t.Fatalf("invalid creates wrote audits: %+v", audits)
	}

	var listView struct {
		List []struct {
			Id        uint   `json:"id"`
			Name      string `json:"name"`
			Status    int    `json:"status"`
			SeatLimit int    `json:"seat_limit"`
		} `json:"list"`
		Total    int64 `json:"total"`
		Page     int64 `json:"page"`
		PageSize int64 `json:"page_size"`
	}
	env = h.mustOK("admin-token", http.MethodGet, "/api/admin/organization/list?page=1&page_size=1", "", nil)
	if err := json.Unmarshal(env.Data, &listView); err != nil {
		t.Fatal(err)
	}
	if listView.Total < 2 || listView.Page != 1 || listView.PageSize != 1 || len(listView.List) != 1 {
		t.Fatalf("organization list = %+v", listView)
	}
	env = h.mustOK("admin-token", http.MethodGet, "/api/admin/organization/detail/"+fmt.Sprint(created.Id), "", nil)
	orgView = struct {
		Id        uint   `json:"id"`
		Name      string `json:"name"`
		Status    int    `json:"status"`
		SeatLimit int    `json:"seat_limit"`
	}{}
	if err := json.Unmarshal(env.Data, &orgView); err != nil || orgView.Id != created.Id || orgView.Name != "Acme Corp" {
		t.Fatalf("organization detail = %+v err=%v", orgView, err)
	}
	for _, path := range []string{"/api/admin/organization/detail/999999", "/api/admin/organization/detail/not-a-number"} {
		status, env, raw := h.request("admin-token", http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code == 0 {
			t.Fatalf("detail %s status=%d raw=%s", path, status, raw)
		}
	}

	env = h.mustOK("admin-token", http.MethodPost, "/api/admin/organization/update",
		fmt.Sprintf(`{"id":%d,"name":"  Acme Two  ","seat_limit":9,"organization_id":%d}`, created.Id, otherOrg.Id), nil)
	orgView = struct {
		Id        uint   `json:"id"`
		Name      string `json:"name"`
		Status    int    `json:"status"`
		SeatLimit int    `json:"seat_limit"`
	}{}
	if err := json.Unmarshal(env.Data, &orgView); err != nil || orgView.Name != "Acme Two" || orgView.SeatLimit != 9 {
		t.Fatalf("updated org = %+v err=%v", orgView, err)
	}
	updateAudits := h.auditRows(created.Id, model.ServerAuditActionOrganizationUpdate)
	if len(updateAudits) != 1 || !strings.Contains(updateAudits[0].Context, "seat_limit=7->9") ||
		!strings.Contains(updateAudits[0].Context, "name_changed=1") || strings.Contains(updateAudits[0].Context, "Acme") {
		t.Fatalf("update audit = %+v", updateAudits)
	}
	for _, body := range []string{
		fmt.Sprintf(`{"id":%d,"name":"   "}`, created.Id),
		fmt.Sprintf(`{"id":%d,"seat_limit":-1}`, created.Id),
		fmt.Sprintf(`{"id":%d,"status":2}`, created.Id),
		fmt.Sprintf(`{"id":%d}`, created.Id),
	} {
		status, env, raw := h.request("admin-token", http.MethodPost, "/api/admin/organization/update", body, nil)
		if status != http.StatusOK || env.Code == 0 {
			t.Fatalf("invalid update %s accepted: status=%d raw=%s", body, status, raw)
		}
	}
	persisted := &model.Organization{}
	if err := h.db.First(persisted, created.Id).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.Name != "Acme Two" || persisted.SeatLimit != 9 || persisted.Status != model.OrganizationStatusEnabled {
		t.Fatalf("invalid updates changed org: %+v", persisted)
	}

	// Disable revokes member tokens transactionally, excludes global staff,
	// and leaves other organizations untouched.
	target := h.createOrg("Target Org", 3)
	targetAdmin := h.createUser("target-admin", model.RoleSelfService, target.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(targetAdmin, "target-admin-token")
	targetMember := h.createUser("target-member", model.RoleSelfService, target.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(targetMember, "target-member-token")
	staffInTarget := h.createUser("target-staff", model.RoleAdmin, target.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(staffInTarget, "target-staff-token")
	env = h.mustOK("admin-token", http.MethodPost, "/api/admin/organization/disable", fmt.Sprintf(`{"id":%d,"organization_id":%d}`, target.Id, otherOrg.Id), nil)
	orgView = struct {
		Id        uint   `json:"id"`
		Name      string `json:"name"`
		Status    int    `json:"status"`
		SeatLimit int    `json:"seat_limit"`
	}{}
	if err := json.Unmarshal(env.Data, &orgView); err != nil || orgView.Id != target.Id || orgView.Status != model.OrganizationStatusDisabled {
		t.Fatalf("disabled org = %+v err=%v", orgView, err)
	}
	var remainingTokens int64
	if err := h.db.Model(&model.UserToken{}).Where("token IN ?", []string{"target-admin-token", "target-member-token"}).Count(&remainingTokens).Error; err != nil {
		t.Fatal(err)
	}
	if remainingTokens != 0 {
		t.Fatalf("member tokens remain after disable: %d", remainingTokens)
	}
	for _, kept := range []string{"target-staff-token", "other-token"} {
		var count int64
		if err := h.db.Model(&model.UserToken{}).Where("token = ?", kept).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("token %s count=%d err=%v, want preserved", kept, count, err)
		}
	}
	disableAudits := h.auditRows(target.Id, model.ServerAuditActionOrganizationDisable)
	if len(disableAudits) != 1 || !strings.Contains(disableAudits[0].Context, "status=enabled->disabled") ||
		!strings.Contains(disableAudits[0].Context, "revoked_sessions=2") {
		t.Fatalf("disable audit = %+v", disableAudits)
	}
	for _, token := range []string{"target-admin-token", "target-member-token"} {
		for _, path := range []string{"/api/admin/org/current", "/api/admin/user/current"} {
			status, env, raw := h.request(token, http.MethodGet, path, "", nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("revoked token %s %s status=%d env=%+v raw=%s", token, path, status, env, raw)
			}
		}
	}
	h.grantToken(targetAdmin, "fresh-disabled-token")
	status, env, raw := h.request("fresh-disabled-token", http.MethodGet, "/api/admin/org/current", "", nil)
	if status != http.StatusOK || env.Code != 403 {
		t.Fatalf("fresh disabled org token status=%d env=%+v raw=%s", status, env, raw)
	}
	loadedTargetAdmin := service.AllService.UserService.InfoById(targetAdmin.Id)
	if _, _, err := service.AllService.UserService.BeginLogin(loadedTargetAdmin, &model.LoginLog{
		UserId: targetAdmin.Id, Client: model.LoginLogClientWebAdmin, Ip: "127.0.0.1", Type: model.LoginLogTypeAccount,
	}); !errors.Is(err, service.ErrOrganizationDisabled) {
		t.Fatalf("login for disabled org = %v, want ErrOrganizationDisabled", err)
	}

	env = h.mustOK("admin-token", http.MethodPost, "/api/admin/organization/update",
		fmt.Sprintf(`{"id":%d,"status":1}`, target.Id), nil)
	orgView = struct {
		Id        uint   `json:"id"`
		Name      string `json:"name"`
		Status    int    `json:"status"`
		SeatLimit int    `json:"seat_limit"`
	}{}
	if err := json.Unmarshal(env.Data, &orgView); err != nil || orgView.Status != model.OrganizationStatusEnabled {
		t.Fatalf("re-enabled org = %+v err=%v", orgView, err)
	}
	reenableAudits := h.auditRows(target.Id, model.ServerAuditActionOrganizationUpdate)
	foundReenable := false
	for _, row := range reenableAudits {
		if strings.Contains(row.Context, "status=disabled->enabled") {
			foundReenable = true
		}
	}
	if !foundReenable {
		t.Fatalf("re-enable audit missing transition: %+v", reenableAudits)
	}
	oldTokenStatus, oldTokenEnv, oldRaw := h.request("target-admin-token", http.MethodGet, "/api/admin/org/current", "", nil)
	if oldTokenStatus != http.StatusOK || oldTokenEnv.Code != 403 {
		t.Fatalf("revoked token after re-enable status=%d env=%+v raw=%s", oldTokenStatus, oldTokenEnv, oldRaw)
	}
	ut, challenge, err := service.AllService.UserService.BeginLogin(loadedTargetAdmin, &model.LoginLog{
		UserId: targetAdmin.Id, Client: model.LoginLogClientWebAdmin, Ip: "127.0.0.1", Type: model.LoginLogTypeAccount,
	})
	if err != nil || challenge != "" || ut == nil || ut.Token == "" {
		t.Fatalf("login after re-enable ut=%+v challenge=%q err=%v", ut, challenge, err)
	}
	h.mustOK(ut.Token, http.MethodGet, "/api/admin/org/current", "", nil)
	status, env, raw = h.request("admin-token", http.MethodPost, "/api/admin/organization/disable", `{"id":999999}`, nil)
	if status != http.StatusOK || env.Code == 0 {
		t.Fatalf("disable missing org status=%d raw=%s", status, raw)
	}
}

type attributionFixture struct {
	orgA, orgB     *model.Organization
	adminToken     string
	orgAdminAToken string
	orgAdminBToken string
	memberA1       *model.User
	memberA2       *model.User
	memberB1       *model.User
	staffInjected  *model.User
	deviceGroupA   *model.DeviceGroup
	deviceGroupB   *model.DeviceGroup
}

func seedAttributionFixture(t *testing.T, h *orgHarness) *attributionFixture {
	t.Helper()
	f := &attributionFixture{}
	f.orgA = h.createOrg("Alpha", 5)
	f.orgB = h.createOrg("Beta", 2)
	admin := h.createUser("global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	h.grantToken(admin, "admin-token")
	f.adminToken = "admin-token"
	orgAdminA := h.createUser("a-org-admin", model.RoleSelfService, f.orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminA, "org-admin-a-token")
	f.orgAdminAToken = "org-admin-a-token"
	f.memberA1 = h.createUser("a-member-1", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	f.memberA2 = h.createUser("a-member-2", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	orgAdminB := h.createUser("b-org-admin", model.RoleSelfService, f.orgB.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	h.grantToken(orgAdminB, "org-admin-b-token")
	f.orgAdminBToken = "org-admin-b-token"
	f.memberB1 = h.createUser("b-member-1", model.RoleSelfService, f.orgB.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	f.staffInjected = h.createUser("injected-staff", model.RoleAdmin, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	h.grantToken(f.staffInjected, "staff-token")
	h.createUser("unscoped", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE)
	f.deviceGroupA = h.addDeviceGroup(f.orgA.Id, "A Devices")
	f.deviceGroupB = h.addDeviceGroup(f.orgB.Id, "B Devices")

	addPeer := func(id string, orgID, userID, groupID uint, assignment, match int, guid string) {
		t.Helper()
		peer := &model.Peer{
			Id: id, OrganizationId: orgID, UserId: userID, GroupId: groupID,
			AssignmentState: assignment, MatchState: match,
		}
		if guid != "" {
			value := guid
			peer.Guid = &value
		}
		if err := h.db.Create(peer).Error; err != nil {
			t.Fatalf("create peer %s: %v", id, err)
		}
	}
	guid := func(n int) string { return fmt.Sprintf("%032d", n) }
	// A owned: verified-a, group-a, unverified-group-a, unverified-no-group,
	// verified-a-group-b, verified-a2 (matched catalog: 6; managed: 7
	// including quarantine-a; assignments: 5). B owned: owner-b-group-a,
	// group-b (catalog/managed: 2; assignments: 1). Server-level (org 0):
	// staff-owner, unassigned. Non-catalog: gone-a, quarantine-a.
	addPeer("verified-a", f.orgA.Id, f.memberA1.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, guid(101))
	addPeer("group-a", f.orgA.Id, 0, f.deviceGroupA.Id, model.PeerAssignmentStateNone, model.PeerMatchStateMatched, guid(102))
	addPeer("unverified-group-a", f.orgA.Id, f.memberA1.Id, f.deviceGroupA.Id, model.PeerAssignmentStateUnverified, model.PeerMatchStateMatched, guid(103))
	addPeer("unverified-no-group", f.orgA.Id, f.memberA1.Id, 0, model.PeerAssignmentStateUnverified, model.PeerMatchStateMatched, guid(104))
	addPeer("owner-b-group-a", f.orgB.Id, f.memberB1.Id, f.deviceGroupA.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, guid(105))
	addPeer("staff-owner", 0, f.staffInjected.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, guid(106))
	addPeer("gone-a", f.orgA.Id, f.memberA1.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateRegistrationGone, guid(107))
	addPeer("quarantine-a", f.orgA.Id, 0, f.deviceGroupA.Id, model.PeerAssignmentStateNone, model.PeerMatchStateQuarantined, guid(108))
	addPeer("verified-a-group-b", f.orgA.Id, f.memberA1.Id, f.deviceGroupB.Id, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, guid(109))
	addPeer("group-b", f.orgB.Id, 0, f.deviceGroupB.Id, model.PeerAssignmentStateNone, model.PeerMatchStateMatched, guid(110))
	addPeer("unassigned", 0, 0, 0, model.PeerAssignmentStateNone, model.PeerMatchStateMatched, guid(111))
	addPeer("verified-a2", f.orgA.Id, f.memberA1.Id, 0, model.PeerAssignmentStateVerified, model.PeerMatchStateMatched, guid(112))

	for _, book := range []struct {
		id     string
		userID uint
	}{
		{"ab-a1", f.memberA1.Id}, {"ab-a2", f.memberA1.Id}, {"ab-a3", f.memberA2.Id}, {"ab-b1", f.memberB1.Id},
	} {
		if err := h.db.Create(&model.AddressBook{
			Id: book.id, UserId: book.userID, Password: "x", Hash: "y",
		}).Error; err != nil {
			t.Fatalf("create address book %s: %v", book.id, err)
		}
	}
	return f
}

func TestOrganizationLicenseProjectionAndDashboardAttribution(t *testing.T) {
	h := newOrgHarness(t, true)
	f := seedAttributionFixture(t, h)
	licenseService := service.AllService.LicenseService
	if err := licenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	env := h.mustOK(f.orgAdminAToken, http.MethodGet,
		"/api/admin/org/license?org_id="+fmt.Sprint(f.orgB.Id), "", map[string]string{"org_id": fmt.Sprint(f.orgB.Id)})
	var noLicenseStatus service.OrgLicenseStatus
	if err := json.Unmarshal(env.Data, &noLicenseStatus); err != nil {
		t.Fatalf("decode no-license org license: %v (%s)", err, string(env.Data))
	}
	if noLicenseStatus.Profile != model.LicenseProfileSelfHosted ||
		noLicenseStatus.State != model.LicenseStateNotActivated ||
		len(noLicenseStatus.Features) != 0 ||
		!slices.Equal(noLicenseStatus.DeniedFeatures, model.LicenseFeatureIDs()) {
		t.Fatalf("no-license org license = %+v, want every known feature denied", noLicenseStatus)
	}
	if noLicenseStatus.Usage[model.LicenseQuotaUsers] != 3 ||
		noLicenseStatus.Usage[model.LicenseQuotaManagedDevices] != 7 ||
		noLicenseStatus.Usage[model.LicenseQuotaAddressBookEntries] != 3 ||
		noLicenseStatus.Usage[model.LicenseQuotaAssignments] != 5 {
		t.Fatalf("no-license org A usage = %v", noLicenseStatus.Usage)
	}
	if _, ok := noLicenseStatus.Usage[model.LicenseQuotaRelayChannels]; ok {
		t.Fatalf("no-license relay_channels must not report row usage: %v", noLicenseStatus.Usage)
	}
	noLicenseRaw := string(env.Data)

	payload := model.LicensePayload{
		Version: service.LicenseArtifactVersion, LicenseId: "secret-license-id",
		Scope:    model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "secret-scope-id"},
		Features: model.LicenseFeatureIDs(),
		Quotas: map[string]uint64{
			model.LicenseQuotaUsers:              10,
			model.LicenseQuotaManagedDevices:     10,
			model.LicenseQuotaAddressBookEntries: 4,
			model.LicenseQuotaAssignments:        3,
			model.LicenseQuotaRelayChannels:      2,
		},
		IssuedAt:      time.Now().Add(-time.Hour).Unix(),
		NotBefore:     time.Now().Add(-time.Hour).Unix(),
		ExpiresAt:     time.Now().Add(24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	}
	applyTestLicense(t, licenseService, payload)

	env = h.mustOK(f.orgAdminAToken, http.MethodGet,
		"/api/admin/org/license?org_id="+fmt.Sprint(f.orgB.Id), "", map[string]string{"org_id": fmt.Sprint(f.orgB.Id)})
	var status service.OrgLicenseStatus
	if err := json.Unmarshal(env.Data, &status); err != nil {
		t.Fatalf("decode org license: %v (%s)", err, string(env.Data))
	}
	if !status.Enforced || !status.Pro || status.Profile != model.LicenseProfileSelfHosted || status.State != model.LicenseStateValid {
		t.Fatalf("license state = %+v", status)
	}
	if status.SeatLimit != 5 || status.SeatsUsed != 2 {
		t.Fatalf("seats = %d/%d, want 2/5", status.SeatsUsed, status.SeatLimit)
	}
	if status.Usage[model.LicenseQuotaUsers] != 3 ||
		status.Usage[model.LicenseQuotaManagedDevices] != 7 ||
		status.Usage[model.LicenseQuotaAddressBookEntries] != 3 ||
		status.Usage[model.LicenseQuotaAssignments] != 5 {
		t.Fatalf("org A usage = %v", status.Usage)
	}
	if _, ok := status.Usage[model.LicenseQuotaRelayChannels]; ok {
		t.Fatalf("relay_channels must not report row usage: %v", status.Usage)
	}
	if status.Quotas[model.LicenseQuotaUsers] != 10 || status.Quotas[model.LicenseQuotaRelayChannels] != 2 {
		t.Fatalf("org license quotas = %v", status.Quotas)
	}
	if status.ExpiresAt != payload.ExpiresAt || status.ExpiresAt <= time.Now().Unix() {
		t.Fatalf("org license expiry = %d, want %d", status.ExpiresAt, payload.ExpiresAt)
	}
	granted := map[string]bool{}
	for _, feature := range status.Features {
		granted[feature] = true
	}
	for _, want := range model.LicenseFeatureIDs() {
		if !granted[want] {
			t.Fatalf("org license missing granted feature %s: %v", want, status.Features)
		}
	}
	if len(status.Features) != len(model.LicenseFeatureIDs()) || len(status.DeniedFeatures) != 0 {
		t.Fatalf("org license features=%v denied_features=%v, want all known features granted", status.Features, status.DeniedFeatures)
	}
	raw := string(env.Data)
	for _, body := range []string{noLicenseRaw, raw} {
		for _, forbiddenKey := range []string{
			`"artifact_hash"`, `"license_id"`, `"scope_type"`, `"scope_identifier"`,
			`"public_keys_configured"`, `"source"`, `"policy_version"`, `"revoked_at"`,
			`"imported_at"`, `"last_seen_at"`, `"relay_caps"`,
		} {
			if strings.Contains(body, forbiddenKey) {
				t.Fatalf("org license leaked %s: %s", forbiddenKey, body)
			}
		}
	}
	var stored model.License
	if err := h.db.First(&stored).Error; err != nil || stored.ArtifactHash == "" {
		t.Fatalf("stored license hash = %q err=%v", stored.ArtifactHash, err)
	}
	for _, secret := range []string{payload.LicenseId, payload.Scope.Identifier, stored.ArtifactHash, "2026.1"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("org license leaked secret %q: %s", secret, raw)
		}
	}

	env = h.mustOK(f.orgAdminBToken, http.MethodGet, "/api/admin/org/license?org_id="+fmt.Sprint(f.orgA.Id), "", nil)
	status = service.OrgLicenseStatus{}
	if err := json.Unmarshal(env.Data, &status); err != nil {
		t.Fatal(err)
	}
	if status.Usage[model.LicenseQuotaUsers] != 2 || status.Usage[model.LicenseQuotaManagedDevices] != 2 ||
		status.Usage[model.LicenseQuotaAddressBookEntries] != 1 || status.Usage[model.LicenseQuotaAssignments] != 1 ||
		status.SeatsUsed != 2 || status.SeatLimit != 2 {
		t.Fatalf("org B license = %+v", status)
	}

	var dashboard struct {
		OrganizationId    uint  `json:"organization_id"`
		TotalUsers        int64 `json:"total_users"`
		EnabledUsers      int64 `json:"enabled_users"`
		DisabledUsers     int64 `json:"disabled_users"`
		TotalGroups       int64 `json:"total_groups"`
		TotalDeviceGroups int64 `json:"total_device_groups"`
		TotalDevices      int64 `json:"total_devices"`
	}
	env = h.mustOK(f.orgAdminAToken, http.MethodGet,
		"/api/admin/org/dashboard?org_id="+fmt.Sprint(f.orgB.Id), "", nil)
	if err := json.Unmarshal(env.Data, &dashboard); err != nil {
		t.Fatal(err)
	}
	if dashboard.OrganizationId != f.orgA.Id || dashboard.TotalUsers != 3 || dashboard.EnabledUsers != 2 ||
		dashboard.DisabledUsers != 1 || dashboard.TotalGroups != 2 || dashboard.TotalDeviceGroups != 1 ||
		dashboard.TotalDevices != 6 {
		t.Fatalf("org A dashboard = %+v", dashboard)
	}
	env = h.mustOK(f.orgAdminBToken, http.MethodGet, "/api/admin/org/dashboard", "", nil)
	dashboard = struct {
		OrganizationId    uint  `json:"organization_id"`
		TotalUsers        int64 `json:"total_users"`
		EnabledUsers      int64 `json:"enabled_users"`
		DisabledUsers     int64 `json:"disabled_users"`
		TotalGroups       int64 `json:"total_groups"`
		TotalDeviceGroups int64 `json:"total_device_groups"`
		TotalDevices      int64 `json:"total_devices"`
	}{}
	if err := json.Unmarshal(env.Data, &dashboard); err != nil {
		t.Fatal(err)
	}
	if dashboard.OrganizationId != f.orgB.Id || dashboard.TotalUsers != 2 || dashboard.EnabledUsers != 2 ||
		dashboard.DisabledUsers != 0 || dashboard.TotalGroups != 2 || dashboard.TotalDeviceGroups != 1 ||
		dashboard.TotalDevices != 2 {
		t.Fatalf("org B dashboard = %+v", dashboard)
	}
	env = h.mustOK(f.adminToken, http.MethodGet, "/api/admin/org/dashboard?org_id="+fmt.Sprint(f.orgB.Id), "", nil)
	dashboard = struct {
		OrganizationId    uint  `json:"organization_id"`
		TotalUsers        int64 `json:"total_users"`
		EnabledUsers      int64 `json:"enabled_users"`
		DisabledUsers     int64 `json:"disabled_users"`
		TotalGroups       int64 `json:"total_groups"`
		TotalDeviceGroups int64 `json:"total_device_groups"`
		TotalDevices      int64 `json:"total_devices"`
	}{}
	if err := json.Unmarshal(env.Data, &dashboard); err != nil || dashboard.OrganizationId != f.orgB.Id || dashboard.TotalDevices != 2 {
		t.Fatalf("global admin org B dashboard = %+v err=%v", dashboard, err)
	}
}
