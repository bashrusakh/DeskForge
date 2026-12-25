package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type rustAuthProbe struct {
	handlerCalled bool
	handlerUser   *model.User
	handlerToken  string
	contextKeys   map[any]any
}

func newRustAuthTestEngine(probe *rustAuthProbe) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Next()
		probe.contextKeys = c.Keys
	})
	engine.GET("/native", RustAuth(), func(c *gin.Context) {
		probe.handlerCalled = true
		probe.handlerUser = service.AllService.UserService.CurUser(c)
		probe.handlerToken = c.GetString("token")
		c.Status(http.StatusOK)
	})
	return engine
}

func createRustAuthUser(t *testing.T, db *gorm.DB, username string, status model.StatusCode) *model.User {
	t.Helper()
	user := &model.User{Username: username, Status: status}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user %q: %v", username, err)
	}
	return user
}

func seedRustAuthToken(t *testing.T, db *gorm.DB, userID uint, token string, expiresAt time.Time) {
	t.Helper()
	if err := db.Create(&model.UserToken{
		UserId:    userID,
		Token:     token,
		ExpiredAt: expiresAt.Unix(),
	}).Error; err != nil {
		t.Fatalf("create token %q: %v", token, err)
	}
}

func assertRustAuthRejected(t *testing.T, probe *rustAuthProbe, recorder *httptest.ResponseRecorder, wantStatus int, wantBody string) {
	t.Helper()
	if recorder.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", recorder.Code, wantStatus, recorder.Body.String())
	}
	if recorder.Body.String() != wantBody {
		t.Fatalf("body = %q, want %q", recorder.Body.String(), wantBody)
	}
	if probe.handlerCalled {
		t.Fatal("handler ran for a rejected request")
	}
	if _, ok := probe.contextKeys["curUser"]; ok {
		t.Fatalf("rejected request set curUser: %#v", probe.contextKeys["curUser"])
	}
	if _, ok := probe.contextKeys["token"]; ok {
		t.Fatalf("rejected request set token: %#v", probe.contextKeys["token"])
	}
}

func TestRustAuthAcceptsValidSession(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	user := createRustAuthUser(t, db, "rustauth-valid", model.COMMON_STATUS_ENABLE)
	const token = "valid-rustauth-token"
	initialExpiry := time.Now().Add(time.Hour)
	seedRustAuthToken(t, db, user.Id, token, initialExpiry)

	probe := &rustAuthProbe{}
	engine := newRustAuthTestEngine(probe)
	recorder := serveAuthRequest(engine, "/native", "Authorization", "Bearer "+token)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	if !probe.handlerCalled {
		t.Fatal("handler did not run for a valid session")
	}
	if probe.handlerUser == nil || probe.handlerUser.Id != user.Id {
		t.Fatalf("handler curUser = %#v, want user %d", probe.handlerUser, user.Id)
	}
	if probe.handlerToken != token {
		t.Fatalf("handler token = %q, want %q", probe.handlerToken, token)
	}
	var refreshed model.UserToken
	if err := db.Where("token = ?", token).First(&refreshed).Error; err != nil {
		t.Fatalf("reload token: %v", err)
	}
	if refreshed.ExpiredAt <= initialExpiry.Unix() {
		t.Fatalf("token expiry = %d, want refresh beyond %d", refreshed.ExpiredAt, initialExpiry.Unix())
	}
}

func TestRustAuthRejectsUnusableCredentials(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	enabled := createRustAuthUser(t, db, "rustauth-enabled", model.COMMON_STATUS_ENABLE)
	disabled := createRustAuthUser(t, db, "rustauth-disabled", model.COMMON_STATUS_DISABLED)
	const (
		expiredToken  = "expired-rustauth-token"
		disabledToken = "disabled-rustauth-token"
	)
	seedRustAuthToken(t, db, enabled.Id, expiredToken, time.Now().Add(-time.Minute))
	seedRustAuthToken(t, db, disabled.Id, disabledToken, time.Now().Add(time.Hour))

	cases := []struct {
		name   string
		header string
		value  string
	}{
		{"missing header", "", ""},
		{"short bearer header", "Authorization", "Bearer"},
		{"unknown token", "Authorization", "Bearer unknown-rustauth-token"},
		{"expired token", "Authorization", "Bearer " + expiredToken},
		{"disabled user", "Authorization", "Bearer " + disabledToken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe := &rustAuthProbe{}
			engine := newRustAuthTestEngine(probe)
			recorder := serveAuthRequest(engine, "/native", tc.header, tc.value)
			assertRustAuthRejected(t, probe, recorder, http.StatusUnauthorized, `{"error":"Unauthorized"}`)
		})
	}
}

func TestRustAuthPreservesJWTPrecheck(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	previousServiceJwt := service.Jwt
	t.Cleanup(func() { service.Jwt = previousServiceJwt })
	global.Jwt = jwt.NewJwt("rustauth-test-secret", time.Hour)
	service.Jwt = global.Jwt

	// The invalid bearer string has a matching database row so acceptance would
	// prove the JWT pre-check was skipped.
	const invalidJWT = "invalid-jwt-token"
	invalidJWTUser := createRustAuthUser(t, db, "rustauth-invalid-jwt", model.COMMON_STATUS_ENABLE)
	seedRustAuthToken(t, db, invalidJWTUser.Id, invalidJWT, time.Now().Add(time.Hour))

	validJWTUser := createRustAuthUser(t, db, "rustauth-valid-jwt", model.COMMON_STATUS_ENABLE)
	signedJWT := global.Jwt.GenerateToken(validJWTUser.Id)
	if signedJWT == "" {
		t.Fatal("generate JWT")
	}
	seedRustAuthToken(t, db, validJWTUser.Id, signedJWT, time.Now().Add(time.Hour))

	rejectedProbe := &rustAuthProbe{}
	rejected := serveAuthRequest(newRustAuthTestEngine(rejectedProbe), "/native", "Authorization", "Bearer "+invalidJWT)
	assertRustAuthRejected(t, rejectedProbe, rejected, http.StatusUnauthorized, `{"error":"Unauthorized"}`)

	acceptedProbe := &rustAuthProbe{}
	accepted := serveAuthRequest(newRustAuthTestEngine(acceptedProbe), "/native", "Authorization", "Bearer "+signedJWT)
	if accepted.Code != http.StatusOK || !acceptedProbe.handlerCalled {
		t.Fatalf("valid JWT status = %d, handler called = %v; body=%s", accepted.Code, acceptedProbe.handlerCalled, accepted.Body.String())
	}
	if acceptedProbe.handlerUser == nil || acceptedProbe.handlerUser.Id != validJWTUser.Id {
		t.Fatalf("valid JWT curUser = %#v, want user %d", acceptedProbe.handlerUser, validJWTUser.Id)
	}
}

func TestRustAuthReturns503OnTokenLookupDatabaseFailure(t *testing.T) {
	db := newDeviceTokenMiddlewareDB(t)
	user := createRustAuthUser(t, db, "rustauth-db-failure", model.COMMON_STATUS_ENABLE)
	const token = "db-failure-rustauth-token"
	seedRustAuthToken(t, db, user.Id, token, time.Now().Add(time.Hour))

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sqlite handle: %v", err)
	}

	probe := &rustAuthProbe{}
	engine := newRustAuthTestEngine(probe)
	recorder := serveAuthRequest(engine, "/native", "Authorization", "Bearer "+token)
	assertRustAuthRejected(t, probe, recorder, http.StatusServiceUnavailable, `{"error":"AuthDatabaseUnavailable"}`)
}
