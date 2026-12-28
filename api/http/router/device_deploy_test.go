package router

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"log/slog"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// deployRouterLookup is the HBBS point-read seam for the device deployment
// route test.
type deployRouterLookup struct {
	registrations map[string]service.PeerRegistration
	err           error
}

func (f *deployRouterLookup) GetRegistrationById(id string) (*service.PeerRegistration, error) {
	if f.err != nil {
		return nil, f.err
	}
	registration, ok := f.registrations[id]
	if !ok {
		return nil, service.ErrPeerNotFound
	}
	return &registration, nil
}

func deployTestUuid(seed byte) string {
	raw := make([]byte, 16)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func deployTestUuidHex(seed byte) string {
	raw := make([]byte, 16)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return hex.EncodeToString(raw)
}

func deployTestPk(seed byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func deployTestPkHex(seed byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return hex.EncodeToString(raw)
}

// TestDeviceDeployRouteCredentialClass proves the deploy route accepts exactly
// a device API token with devices:write: no token, a user session, a read-scope
// device token and the wrong header never reach it, and the body contract is
// the exact result JSON.
func TestDeviceDeployRouteCredentialClass(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "device-deploy-router.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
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
		&model.DeviceApiToken{}, &model.AccessPolicy{}, &model.DeviceDeployment{}, &model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate tables: %v", err)
	}

	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalConfig, oldGlobalLogger := global.Config, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.Config, global.Logger = oldGlobalConfig, oldGlobalLogger
	})
	logger := slog.New(slog.DiscardHandler)
	lookup := &deployRouterLookup{registrations: map[string]service.PeerRegistration{}}
	service.DB = db
	service.Config = &config.Config{}
	service.Logger = logger
	service.AllService = &service.Service{
		DeviceTokenService:      &service.DeviceTokenService{},
		DeviceDeploymentService: &service.DeviceDeploymentService{},
		PeerService:             &service.PeerService{ClaimLookup: lookup},
	}
	global.Config = config.Config{Lang: "en"}
	global.Logger = logger

	_, readSecret, err := service.AllService.DeviceTokenService.Create(
		"reader", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create read token: %v", err)
	}
	_, writeSecret, err := service.AllService.DeviceTokenService.Create(
		"writer", []string{model.DeviceTokenScopeDevicesWrite}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create write token: %v", err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	DeviceBind(engine.Group("/api"))

	validBody := `{"id":"peer-1","uuid":"` + deployTestUuid(1) + `","pk":"` + deployTestPk(1) + `"}`
	call := func(header, value, body string) (int, string, string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/devices/deploy", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if header != "" {
			request.Header.Set(header, value)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		var answer struct {
			Result string `json:"result"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
		return recorder.Code, answer.Result, recorder.Body.String()
	}

	for _, tc := range []struct {
		name   string
		header string
		value  string
		want   int
	}{
		{"missing token", "", "", http.StatusUnauthorized},
		{"user session", "Authorization", "Bearer user-session", http.StatusUnauthorized},
		{"read scope", "Authorization", "Bearer " + readSecret, http.StatusForbidden},
		{"wrong header", "api-token", writeSecret, http.StatusUnauthorized},
		{"raw token", "Authorization", writeSecret, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, _, _ := call(tc.header, tc.value, validBody); status != tc.want {
				t.Fatalf("status = %d, want %d", status, tc.want)
			}
		})
	}

	// Gate off: the write token reaches the handler, which answers the exact
	// stock contract.
	status, result, body := call("Authorization", "Bearer "+writeSecret, validBody)
	if status != http.StatusOK || result != string(service.DeviceDeployResultNotEnabled) {
		t.Fatalf("deploy = HTTP %d %q, want 200 NOT_ENABLED", status, result)
	}
	if body != `{"result":"NOT_ENABLED"}` {
		t.Fatalf("body = %q, want the exact result JSON", body)
	}
	// A malformed body is the same 200 contract with INVALID_INPUT.
	if _, result, _ := call("Authorization", "Bearer "+writeSecret, `{"id":`); result != string(service.DeviceDeployResultInvalidInput) {
		t.Fatalf("malformed body result = %q, want INVALID_INPUT", result)
	}
	// The body is bounded to 64 KiB like the CLI route: a larger well-formed
	// body (valid fields plus a large ignored field) is rejected at binding
	// instead of being read and deployed.
	oversized := `{"id":"peer-1","uuid":"` + deployTestUuid(1) + `","pk":"` + deployTestPk(1) +
		`","padding":"` + strings.Repeat("a", 64<<10) + `"}`
	if _, result, _ := call("Authorization", "Bearer "+writeSecret, oversized); result != string(service.DeviceDeployResultInvalidInput) {
		t.Fatalf("oversized body result = %q, want INVALID_INPUT", result)
	}

	// Gate on: a matching new deployment is stored and OK, and a second
	// identity for the same id is ID_TAKEN.
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: true,
	}).Error; err != nil {
		t.Fatalf("enable gate: %v", err)
	}
	status, result, _ = call("Authorization", "Bearer "+writeSecret, validBody)
	if status != http.StatusOK || result != string(service.DeviceDeployResultOK) {
		t.Fatalf("gated deploy = HTTP %d %q, want 200 OK", status, result)
	}
	otherBody := `{"id":"peer-1","uuid":"` + deployTestUuid(2) + `","pk":"` + deployTestPk(2) + `"}`
	if _, result, _ := call("Authorization", "Bearer "+writeSecret, otherBody); result != string(service.DeviceDeployResultIDTaken) {
		t.Fatalf("different tuple result = %q, want ID_TAKEN", result)
	}

	// An existing HBBS registration decides the identity before the gate.
	lookup.registrations["peer-2"] = service.PeerRegistration{
		Guid: strings.Repeat("0a", 16), Id: "peer-2", Uuid: deployTestUuidHex(3), Pk: deployTestPkHex(3),
	}
	matchingBody := `{"id":"peer-2","uuid":"` + deployTestUuid(3) + `","pk":"` + deployTestPk(3) + `"}`
	if _, result, _ := call("Authorization", "Bearer "+writeSecret, matchingBody); result != string(service.DeviceDeployResultOK) {
		t.Fatalf("matching registration result = %q, want OK", result)
	}
}

func TestDeviceDeployRouteExpiredBoundTokenRetry(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "device-deploy-expired-bound-token.db")+"?_txlock=immediate&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)},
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
		&model.Organization{}, &model.DeviceApiToken{}, &model.AccessPolicy{},
		&model.DeviceDeployment{}, &model.ServerAudit{}, &model.Peer{}, &model.User{},
	); err != nil {
		t.Fatalf("migrate tables: %v", err)
	}

	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalDB, oldGlobalConfig, oldGlobalLogger := global.DB, global.Config, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.DB, global.Config, global.Logger = oldGlobalDB, oldGlobalConfig, oldGlobalLogger
	})
	logger := slog.New(slog.DiscardHandler)
	global.Config = config.Config{App: config.App{OrganizationsEnabled: true}}
	global.DB = db
	global.Logger = logger
	service.DB = db
	service.Config = &global.Config
	service.Logger = logger
	service.AllService = &service.Service{
		DeviceTokenService:      &service.DeviceTokenService{},
		DeviceDeploymentService: &service.DeviceDeploymentService{},
		PeerService:             &service.PeerService{ClaimLookup: &deployRouterLookup{registrations: map[string]service.PeerRegistration{}}},
	}

	org := model.Organization{Name: "deploy-expired-bound-token", Status: model.OrganizationStatusEnabled}
	if err := db.Create(&org).Error; err != nil {
		t.Fatalf("create organization: %v", err)
	}
	tokenAdmin := &model.User{
		Username: "deploy-expired-bound-token-admin", Role: model.RoleAdmin,
		Status: model.COMMON_STATUS_ENABLE,
	}
	if err := db.Create(tokenAdmin).Error; err != nil {
		t.Fatalf("create token administrator: %v", err)
	}
	scope, err := service.OrgScope(org.Id)
	if err != nil {
		t.Fatalf("organization scope: %v", err)
	}
	tokenA, secretA, err := service.AllService.DeviceTokenService.CreateForScope(
		scope, "deploy-expired-bound-token-a", []string{model.DeviceTokenScopeDevicesWrite}, 0, tokenAdmin,
	)
	if err != nil {
		t.Fatalf("create original token: %v", err)
	}
	_, secretB, err := service.AllService.DeviceTokenService.CreateForScope(
		scope, "deploy-expired-bound-token-b", []string{model.DeviceTokenScopeDevicesWrite}, 0, tokenAdmin,
	)
	if err != nil {
		t.Fatalf("create retry token: %v", err)
	}
	if err := db.Create(&model.AccessPolicy{
		Id: model.AccessPolicyID, Unassigned: model.AccessUnassignedAny, RequireDeployment: true,
	}).Error; err != nil {
		t.Fatalf("enable deployment gate: %v", err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	DeviceBind(engine.Group("/api"))
	body := `{"id":"expired-bound-token-peer","uuid":"` + deployTestUuid(9) + `","pk":"` + deployTestPk(9) + `"}`
	call := func(secret string) (int, string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/devices/deploy", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+secret)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		return recorder.Code, recorder.Body.String()
	}

	if status, response := call(secretA); status != http.StatusOK || response != `{"result":"OK"}` {
		t.Fatalf("initial deployment = HTTP %d %q, want 200 {\"result\":\"OK\"}", status, response)
	}
	if status, response := call(secretB); status != http.StatusOK || response != `{"result":"OK"}` {
		t.Fatalf("active same-org retry = HTTP %d %q, want 200 {\"result\":\"OK\"}", status, response)
	}
	var before model.DeviceDeployment
	if err := db.Where("id = ?", "expired-bound-token-peer").First(&before).Error; err != nil {
		t.Fatalf("load live deployment: %v", err)
	}
	if before.TokenId != tokenA.Id || before.ConsumedAt != 0 || before.ExpiresAt <= time.Now().Unix() {
		t.Fatalf("initial deployment state = %+v, want live unconsumed row bound to token A", before)
	}
	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", tokenA.Id).
		Update("expires_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
		t.Fatalf("expire bound token: %v", err)
	}
	if status, response := call(secretB); status != http.StatusOK || response != `{"result":"SERVER_ERROR"}` {
		t.Fatalf("expired-bound-token retry = HTTP %d %q, want 200 {\"result\":\"SERVER_ERROR\"}", status, response)
	}
	var after model.DeviceDeployment
	if err := db.Where("id = ?", before.Id).First(&after).Error; err != nil {
		t.Fatalf("reload deployment: %v", err)
	}
	if after.TokenId != before.TokenId || after.OrganizationId != before.OrganizationId ||
		after.UuidHex != before.UuidHex || after.PkHex != before.PkHex ||
		after.ConsumedAt != before.ConsumedAt || after.ExpiresAt != before.ExpiresAt {
		t.Fatalf("expired-token retry changed deployment: before %+v after %+v", before, after)
	}
}
