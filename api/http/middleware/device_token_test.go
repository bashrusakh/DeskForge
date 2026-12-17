package middleware

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/sirupsen/logrus"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// newDeviceTokenMiddlewareDB wires an isolated SQLite database and the globals
// the device-token and user-session middlewares read.
func newDeviceTokenMiddlewareDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "device-token-middleware.db")+"?_txlock=immediate&_busy_timeout=5000"),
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
		&model.User{}, &model.UserToken{}, &model.DeviceApiToken{}, &model.ServerAudit{},
	); err != nil {
		t.Fatalf("migrate middleware tables: %v", err)
	}

	previousDB, previousServices, previousConfig := service.DB, service.AllService, service.Config
	previousJwt, previousLocalizer, previousLogger := global.Jwt, global.Localizer, global.Logger
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config = previousDB, previousServices, previousConfig
		global.Jwt, global.Localizer, global.Logger = previousJwt, previousLocalizer, previousLogger
	})
	service.DB = db
	service.Config = &config.Config{}
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		DeviceTokenService: &service.DeviceTokenService{},
	}
	global.Jwt = &jwt.Jwt{}
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	global.Logger = logger
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English,
		&i18n.Message{ID: "NeedLogin", Other: "Need login"},
		&i18n.Message{ID: "NoAccess", Other: "No access"},
	); err != nil {
		t.Fatalf("add messages: %v", err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	return db
}

func serveAuthRequest(engine *gin.Engine, path, header, value string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if header != "" {
		request.Header.Set(header, value)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func envelopeCode(t *testing.T, recorder *httptest.ResponseRecorder) int {
	t.Helper()
	var envelope struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope %q: %v", recorder.Body.String(), err)
	}
	return envelope.Code
}

// TestDeviceTokenAuthAcceptsOnlyDeviceBearerTokens proves the credential class:
// a device token in the exact Bearer form passes, while a user session token,
// a raw token, a different scheme or another header never does.
func TestDeviceTokenAuthAcceptsOnlyDeviceBearerTokens(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	deviceToken, secret, err := service.AllService.DeviceTokenService.Create(
		"device", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create device token: %v", err)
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

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/device", DeviceTokenAuth(model.DeviceTokenScopeDevicesRead), func(c *gin.Context) {
		token := service.AllService.DeviceTokenService.CurDeviceToken(c)
		if token == nil || token.Id != deviceToken.Id {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "device token missing from context"})
			return
		}
		c.Status(http.StatusOK)
	})

	cases := []struct {
		name   string
		header string
		value  string
		want   int
	}{
		{"device bearer token", "Authorization", "Bearer " + secret, http.StatusOK},
		{"user session token", "Authorization", "Bearer " + userSession, http.StatusUnauthorized},
		{"raw device token", "Authorization", secret, http.StatusUnauthorized},
		{"lowercase scheme", "Authorization", "bearer " + secret, http.StatusUnauthorized},
		{"trailing part", "Authorization", "Bearer " + secret + " extra", http.StatusUnauthorized},
		{"wrong header", "api-token", secret, http.StatusUnauthorized},
		{"missing header", "", "", http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := serveAuthRequest(engine, "/device", tc.header, tc.value).Code; got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestDeviceTokenAuthRequiresScope pins that authentication alone is not
// authorization: a read token is denied the write route.
func TestDeviceTokenAuthRequiresScope(t *testing.T) {
	newDeviceTokenMiddlewareDB(t)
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
	engine.GET("/read", DeviceTokenAuth(model.DeviceTokenScopeDevicesRead), func(c *gin.Context) { c.Status(http.StatusOK) })
	engine.GET("/write", DeviceTokenAuth(model.DeviceTokenScopeDevicesWrite), func(c *gin.Context) { c.Status(http.StatusOK) })

	cases := []struct {
		name   string
		path   string
		secret string
		want   int
	}{
		{"read token on read", "/read", readSecret, http.StatusOK},
		{"read token on write", "/write", readSecret, http.StatusForbidden},
		{"write token on write", "/write", writeSecret, http.StatusOK},
		{"write token on read", "/read", writeSecret, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := serveAuthRequest(engine, tc.path, "Authorization", "Bearer "+tc.secret).Code; got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestDeviceTokenAuthFailsClosedWithoutKnownScope pins that a route wired
// with an empty or unknown required scope denies every request instead of
// skipping authorization. A token whose stored scope list contains the same
// unknown value must not pass either.
func TestDeviceTokenAuthFailsClosedWithoutKnownScope(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	_, readSecret, err := service.AllService.DeviceTokenService.Create(
		"reader", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create read token: %v", err)
	}
	stored, secret, err := service.AllService.DeviceTokenService.Create(
		"device", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create device token: %v", err)
	}
	// Simulate a stored non-canonical scope list: without the fail-closed
	// check, a required scope equal to it would be "found".
	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", stored.Id).
		Update("scopes", "devices:admin").Error; err != nil {
		t.Fatalf("store unknown scope: %v", err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	engine.GET("/empty", DeviceTokenAuth(""), ok)
	engine.GET("/unknown", DeviceTokenAuth("devices:admin"), ok)
	engine.GET("/known", DeviceTokenAuth(model.DeviceTokenScopeDevicesRead), ok)

	cases := []struct {
		name   string
		path   string
		secret string
		want   int
	}{
		{"empty required scope", "/empty", secret, http.StatusForbidden},
		{"unknown required scope matching stored", "/unknown", secret, http.StatusForbidden},
		{"known required scope", "/known", readSecret, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := serveAuthRequest(engine, tc.path, "Authorization", "Bearer "+tc.secret).Code; got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestDeviceTokenAuthRejectsRevokedAndExpiredTokens maps the remaining token
// state classes to the same 401 as an invalid token, so the response never
// distinguishes why a credential is unusable.
func TestDeviceTokenAuthRejectsRevokedAndExpiredTokens(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	revoked, revokedSecret, err := service.AllService.DeviceTokenService.Create(
		"revoked", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create revoked token: %v", err)
	}
	expired, expiredSecret, err := service.AllService.DeviceTokenService.Create(
		"expired", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create expired token: %v", err)
	}
	_, validSecret, err := service.AllService.DeviceTokenService.Create(
		"valid", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create valid token: %v", err)
	}
	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", revoked.Id).
		Update("revoked_at", time.Now().Unix()).Error; err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	if err := db.Model(&model.DeviceApiToken{}).Where("id = ?", expired.Id).
		Update("expires_at", time.Now().Add(-time.Minute).Unix()).Error; err != nil {
		t.Fatalf("expire token: %v", err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/device", DeviceTokenAuth(model.DeviceTokenScopeDevicesRead), func(c *gin.Context) { c.Status(http.StatusOK) })

	cases := []struct {
		name   string
		secret string
		want   int
	}{
		{"revoked", revokedSecret, http.StatusUnauthorized},
		{"expired", expiredSecret, http.StatusUnauthorized},
		{"unknown", model.DeviceTokenPrefix + "unknown", http.StatusUnauthorized},
		{"valid", validSecret, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := serveAuthRequest(engine, "/device", "Authorization", "Bearer "+tc.secret)
			if recorder.Code != tc.want {
				t.Fatalf("status = %d, want %d", recorder.Code, tc.want)
			}
			if tc.want == http.StatusUnauthorized && recorder.Body.String() != `{"error":"Unauthorized"}` {
				t.Fatalf("body = %q, want the fixed Unauthorized answer", recorder.Body.String())
			}
		})
	}
}

// TestUserSessionMiddlewaresRejectDeviceToken proves the reverse direction:
// RustAuth, BackendUserAuth and AdminPrivilege never accept a device token,
// while the same routes still accept an actual user session.
func TestUserSessionMiddlewaresRejectDeviceToken(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	_, deviceSecret, err := service.AllService.DeviceTokenService.Create(
		"device", []string{model.DeviceTokenScopeDevicesRead}, 0, nil,
	)
	if err != nil {
		t.Fatalf("create device token: %v", err)
	}
	isAdmin := true
	admin := &model.User{Username: "admin", Status: model.COMMON_STATUS_ENABLE, IsAdmin: &isAdmin}
	if err := db.Create(admin).Error; err != nil {
		t.Fatalf("create admin: %v", err)
	}
	const adminSession = "admin-session-token"
	if err := db.Create(&model.UserToken{
		UserId: admin.Id, Token: adminSession, ExpiredAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatalf("create admin token: %v", err)
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	engine.GET("/rust", RustAuth(), ok)
	engine.GET("/backend", BackendUserAuth(), ok)
	engine.GET("/admin", BackendUserAuth(), AdminPrivilege(), ok)
	engine.GET("/privilege", AdminPrivilege(), ok)

	rust := serveAuthRequest(engine, "/rust", "Authorization", "Bearer "+deviceSecret)
	if rust.Code != http.StatusUnauthorized {
		t.Fatalf("RustAuth with device token status = %d, want 401", rust.Code)
	}
	backend := serveAuthRequest(engine, "/backend", "api-token", deviceSecret)
	if backend.Code != http.StatusOK || envelopeCode(t, backend) != http.StatusForbidden {
		t.Fatalf("BackendUserAuth with device token = HTTP %d code %d, want the 403 envelope",
			backend.Code, envelopeCode(t, backend))
	}
	adminRoute := serveAuthRequest(engine, "/admin", "api-token", deviceSecret)
	if adminRoute.Code != http.StatusOK || envelopeCode(t, adminRoute) != http.StatusForbidden {
		t.Fatalf("AdminPrivilege with device token = HTTP %d code %d, want the 403 envelope",
			adminRoute.Code, envelopeCode(t, adminRoute))
	}
	privilege := serveAuthRequest(engine, "/privilege", "Authorization", "Bearer "+deviceSecret)
	if privilege.Code != http.StatusOK || envelopeCode(t, privilege) != http.StatusForbidden {
		t.Fatalf("AdminPrivilege alone with device token = HTTP %d code %d, want the 403 envelope",
			privilege.Code, envelopeCode(t, privilege))
	}

	if got := serveAuthRequest(engine, "/rust", "Authorization", "Bearer "+adminSession).Code; got != http.StatusOK {
		t.Fatalf("RustAuth with user session status = %d, want 200", got)
	}
	backend = serveAuthRequest(engine, "/backend", "api-token", adminSession)
	if backend.Code != http.StatusOK {
		t.Fatalf("BackendUserAuth with user session = HTTP %d, want success", backend.Code)
	}
	adminRoute = serveAuthRequest(engine, "/admin", "api-token", adminSession)
	if adminRoute.Code != http.StatusOK {
		t.Fatalf("AdminPrivilege with admin session = HTTP %d, want success", adminRoute.Code)
	}
}
