package router

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// TestDeviceCliRouteCredentialClass proves /api/devices/cli accepts exactly a
// device API token with devices:write (never a user session, a read token or a
// different header) and answers the stock contract as plain text.
func TestDeviceCliRouteCredentialClass(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "device-cli-router.db")+"?_txlock=immediate&_busy_timeout=5000"),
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
		&model.DeviceApiToken{}, &model.DeviceDeployment{}, &model.User{}, &model.UserToken{},
		&model.Peer{}, &model.DeviceGroup{}, &model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate tables: %v", err)
	}

	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalConfig, oldGlobalLogger := global.Config, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.Config, global.Logger = oldGlobalConfig, oldGlobalLogger
	})
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	lookup := &deployRouterLookup{registrations: map[string]service.PeerRegistration{}}
	service.DB = db
	service.Config = &config.Config{}
	service.Logger = logger
	service.AllService = &service.Service{
		DeviceTokenService: &service.DeviceTokenService{},
		PeerService:        &service.PeerService{ClaimLookup: lookup},
	}
	global.Config = config.Config{Lang: "en"}
	global.Logger = logger

	_, readSecret, err := service.AllService.DeviceTokenService.Create(
		"reader", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create read token: %v", err)
	}
	writeToken, writeSecret, err := service.AllService.DeviceTokenService.Create(
		"writer", []string{model.DeviceTokenScopeDevicesWrite}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create write token: %v", err)
	}
	revokedToken, revokedSecret, err := service.AllService.DeviceTokenService.Create(
		"revoked", []string{model.DeviceTokenScopeDevicesWrite}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create revoked token: %v", err)
	}
	if err := service.AllService.DeviceTokenService.Revoke(revokedToken.Id, nil); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	expiredToken, expiredSecret, err := service.AllService.DeviceTokenService.Create(
		"expired", []string{model.DeviceTokenScopeDevicesWrite}, time.Now().Add(time.Hour).Unix(), nil,
	)
	if err != nil {
		t.Fatalf("create expiring token: %v", err)
	}
	// Creation rejects an already-passed expiry, so age the row afterwards to
	// exercise the authentication rejection.
	if err := db.Model(expiredToken).Update("expires_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
		t.Fatalf("expire token: %v", err)
	}
	user := &model.User{Username: "user", Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	const userSession = "user-session-token"
	if err := db.Create(&model.UserToken{
		UserId: user.Id, Token: userSession, ExpiredAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("create user token: %v", err)
	}
	guid := strings.Repeat("0a", 16)
	peer := &model.Peer{
		Id: "peer-1", Uuid: deployTestUuid(1), Guid: &guid, MatchState: model.PeerMatchStateMatched,
	}
	if err := db.Create(peer).Error; err != nil {
		t.Fatalf("create peer: %v", err)
	}
	lookup.registrations[peer.Id] = service.PeerRegistration{
		Guid: guid, Id: peer.Id, Uuid: deployTestUuidHex(1),
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	DeviceBind(engine.Group("/api"))

	call := func(header, value, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/devices/cli", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if header != "" {
			request.Header.Set(header, value)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	validBody := `{"id":"peer-1","uuid":"` + deployTestUuid(1) + `"}`

	for _, tc := range []struct {
		name   string
		header string
		value  string
		want   int
	}{
		{"missing token", "", "", http.StatusUnauthorized},
		{"user session", "Authorization", "Bearer " + userSession, http.StatusUnauthorized},
		{"read scope", "Authorization", "Bearer " + readSecret, http.StatusForbidden},
		{"revoked token", "Authorization", "Bearer " + revokedSecret, http.StatusUnauthorized},
		{"expired token", "Authorization", "Bearer " + expiredSecret, http.StatusUnauthorized},
		{"wrong header", "api-token", writeSecret, http.StatusUnauthorized},
		{"raw token", "Authorization", writeSecret, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := call(tc.header, tc.value, validBody).Code; got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}

	recorder := call("Authorization", "Bearer "+writeSecret, validBody)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "result: nothing to do\n" {
		t.Fatalf("cli = HTTP %d %q, want 200 with the no-op line", recorder.Code, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("content type = %q, want plain text", contentType)
	}

	unsupported := call("Authorization", "Bearer "+writeSecret,
		`{"id":"peer-1","uuid":"`+deployTestUuid(1)+`","strategy_name":"default","address_book_name":"book"}`)
	if unsupported.Code != http.StatusOK ||
		!strings.Contains(unsupported.Body.String(), "strategy_name: not supported") ||
		!strings.Contains(unsupported.Body.String(), "address_book_name: not supported") {
		t.Fatalf("unsupported answer = HTTP %d %q", unsupported.Code, unsupported.Body.String())
	}

	mismatch := call("Authorization", "Bearer "+writeSecret,
		`{"id":"peer-1","uuid":"`+deployTestUuid(2)+`"}`)
	if mismatch.Code != http.StatusOK ||
		!strings.Contains(mismatch.Body.String(), "uuid: does not match the registration") {
		t.Fatalf("mismatch answer = HTTP %d %q", mismatch.Code, mismatch.Body.String())
	}

	var saved model.Peer
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("load peer: %v", err)
	}
	if saved.UserId != 0 || saved.GroupId != 0 || saved.Alias != "" || saved.Note != "" ||
		saved.Username != "" || saved.Uuid != peer.Uuid || saved.Guid == nil || *saved.Guid != guid {
		t.Fatalf("cli changed the peer: %+v", saved)
	}

	// The applied path writes the owner and one audit entry naming the token.
	applied := call("Authorization", "Bearer "+writeSecret,
		`{"id":"peer-1","uuid":"`+deployTestUuid(1)+`","user_name":"user","device_name":"office"}`)
	if applied.Code != http.StatusOK ||
		!strings.Contains(applied.Body.String(), "user_name: assigned") ||
		!strings.Contains(applied.Body.String(), "device_name: applied") {
		t.Fatalf("applied answer = HTTP %d %q", applied.Code, applied.Body.String())
	}
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("reload peer: %v", err)
	}
	if saved.UserId != user.Id || saved.AssignmentState != model.PeerAssignmentStateVerified ||
		saved.Alias != "office" {
		t.Fatalf("applied assignment not saved: %+v", saved)
	}
	var audit model.ServerAudit
	if err := db.Where("action = ?", model.ServerAuditActionDeviceCli).
		Order("id desc").First(&audit).Error; err != nil {
		t.Fatalf("load cli audit: %v", err)
	}
	if !strings.Contains(audit.Context, "token_id="+strconv.FormatUint(uint64(writeToken.Id), 10)) {
		t.Fatalf("audit context = %q, want the token id", audit.Context)
	}

	// Case-variant keys are applied and never also reported unsupported.
	variant := call("Authorization", "Bearer "+writeSecret,
		`{"ID":"peer-1","UUID":"`+deployTestUuid(1)+`","NOTE":"variant note"}`)
	if variant.Code != http.StatusOK ||
		strings.Contains(variant.Body.String(), "not supported") ||
		!strings.Contains(variant.Body.String(), "note: applied") {
		t.Fatalf("case-variant answer = HTTP %d %q", variant.Code, variant.Body.String())
	}
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("reload peer: %v", err)
	}
	if saved.Note != "variant note" {
		t.Fatalf("case-variant note not applied: %+v", saved)
	}

	// Several case variants of one field are ambiguous and rejected whole.
	ambiguous := call("Authorization", "Bearer "+writeSecret,
		`{"id":"peer-1","uuid":"`+deployTestUuid(1)+`","note":"a","NOTE":"b"}`)
	if ambiguous.Code != http.StatusOK ||
		!strings.Contains(ambiguous.Body.String(), "error: invalid request") {
		t.Fatalf("ambiguous answer = HTTP %d %q", ambiguous.Code, ambiguous.Body.String())
	}
	if err := db.Where("row_id = ?", peer.RowId).First(&saved).Error; err != nil {
		t.Fatalf("reload peer: %v", err)
	}
	if saved.Note != "variant note" {
		t.Fatalf("ambiguous request changed the peer: %+v", saved)
	}

	// A registration without an API projection row is a plain-text error and is
	// never created by this endpoint.
	lookup.registrations["peer-missing"] = service.PeerRegistration{
		Guid: strings.Repeat("0b", 16), Id: "peer-missing", Uuid: deployTestUuidHex(3),
	}
	missing := call("Authorization", "Bearer "+writeSecret,
		`{"id":"peer-missing","uuid":"`+deployTestUuid(3)+`","note":"must not be written"}`)
	if missing.Code != http.StatusOK ||
		!strings.Contains(missing.Body.String(), "device: registration not found") ||
		!strings.Contains(missing.Body.String(), "note: aborted") {
		t.Fatalf("missing projection answer = HTTP %d %q", missing.Code, missing.Body.String())
	}
	var missingRows int64
	if err := db.Model(&model.Peer{}).Where("id = ?", "peer-missing").Count(&missingRows).Error; err != nil {
		t.Fatalf("count missing peer: %v", err)
	}
	if missingRows != 0 {
		t.Fatalf("projection rows for peer-missing = %d, want none created", missingRows)
	}
}
