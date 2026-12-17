package router

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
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
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type deviceTokenEnvelope struct {
	Code int             `json:"code"`
	Data json.RawMessage `json:"data"`
}

type deviceTokenCreatedPayload struct {
	Token struct {
		Id     uint   `json:"id"`
		Name   string `json:"name"`
		Scopes string `json:"scopes"`
	} `json:"token"`
	Secret string `json:"secret"`
}

// TestDeviceTokenAdminRoutes covers the administrator-only token management:
// authorization, the one-time secret, the redacted list, revocation and the
// server-observed audit rows.
func TestDeviceTokenAdminRoutes(t *testing.T) {
	db, err := gorm.Open(
		sqlite.Open(filepath.Join(t.TempDir(), "device-token-router.db")+"?_txlock=immediate&_busy_timeout=5000"),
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
		&model.User{}, &model.UserToken{}, &model.DeviceApiToken{}, &model.ServerAudit{}, &model.DeviceDeployment{},
	); err != nil {
		t.Fatalf("migrate tables: %v", err)
	}

	oldDB, oldServices, oldConfig, oldLogger := service.DB, service.AllService, service.Config, service.Logger
	oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger, oldGlobalValidator := global.Config, global.Localizer, global.Logger, global.Validator
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Logger = oldDB, oldServices, oldConfig, oldLogger
		global.Config, global.Localizer, global.Logger, global.Validator = oldGlobalConfig, oldGlobalLocalizer, oldGlobalLogger, oldGlobalValidator
	})
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	service.DB = db
	service.Config = &config.Config{}
	service.Logger = logger
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		DeviceTokenService: &service.DeviceTokenService{},
	}
	global.Config = config.Config{Lang: "en"}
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

	adminUser := &model.User{Username: "admin", Status: model.COMMON_STATUS_ENABLE, IsAdmin: boolPointer(true)}
	ordinary := &model.User{Username: "ordinary", Status: model.COMMON_STATUS_ENABLE, IsAdmin: boolPointer(false)}
	for _, user := range []*model.User{adminUser, ordinary} {
		if err := db.Create(user).Error; err != nil {
			t.Fatalf("create user: %v", err)
		}
		if err := db.Create(&model.UserToken{
			UserId: user.Id, Token: user.Username + "-session", ExpiredAt: time.Now().Add(time.Hour).Unix(),
		}).Error; err != nil {
			t.Fatalf("create user token: %v", err)
		}
	}

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	group := engine.Group("/api/admin")
	group.Use(middleware.BackendUserAuth())
	DeviceTokenBind(group)

	call := func(method, path, token, body string) (deviceTokenEnvelope, *httptest.ResponseRecorder) {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			request.Header.Set("api-token", token)
		}
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		var envelope deviceTokenEnvelope
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("%s %s: decode response %q: %v", method, path, recorder.Body.String(), err)
		}
		return envelope, recorder
	}

	// Anonymous and ordinary accounts never reach any token route.
	for _, session := range []string{"", "ordinary-session"} {
		for _, route := range []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodGet, "/api/admin/device_token/list", ""},
			{http.MethodPost, "/api/admin/device_token/create", `{"name":"x","scopes":["devices:read"]}`},
			{http.MethodPost, "/api/admin/device_token/revoke", `{"id":1}`},
		} {
			envelope, _ := call(route.method, route.path, session, route.body)
			if envelope.Code != http.StatusForbidden {
				t.Fatalf("%s %s with session %q: code = %d, want 403", route.method, route.path, session, envelope.Code)
			}
		}
	}

	// A device API token is not a user session.
	if err := db.Create(&model.DeviceApiToken{
		Name: "device", TokenHash: service.HashDeviceTokenSecret("dfd_not-a-session"),
		Scopes: model.DeviceTokenScopeDevicesRead,
	}).Error; err != nil {
		t.Fatalf("create device token: %v", err)
	}
	envelope, _ := call(http.MethodGet, "/api/admin/device_token/list", "dfd_not-a-session", "")
	if envelope.Code != http.StatusForbidden {
		t.Fatalf("device token on admin route: code = %d, want 403", envelope.Code)
	}

	// Administrator create returns the secret exactly once.
	envelope, _ = call(http.MethodPost, "/api/admin/device_token/create", "admin-session",
		`{"name":"deploy","scopes":["devices:write","devices:read"],"expires_at":0}`)
	if envelope.Code != 0 {
		t.Fatalf("create: code = %d, want success", envelope.Code)
	}
	var created deviceTokenCreatedPayload
	if err := json.Unmarshal(envelope.Data, &created); err != nil {
		t.Fatalf("decode created payload %s: %v", envelope.Data, err)
	}
	if !strings.HasPrefix(created.Secret, model.DeviceTokenPrefix) {
		t.Fatalf("create response secret %q lacks the device token prefix", created.Secret)
	}
	if created.Token.Scopes != "devices:read,devices:write" {
		t.Fatalf("create response scopes = %q, want canonical values", created.Token.Scopes)
	}
	var stored model.DeviceApiToken
	if err := db.First(&stored, created.Token.Id).Error; err != nil {
		t.Fatalf("load created token: %v", err)
	}
	sum := sha256.Sum256([]byte(created.Secret))
	wantHash := hex.EncodeToString(sum[:])
	if stored.TokenHash != wantHash {
		t.Fatalf("stored hash = %q, want the SHA-256 of the returned secret", stored.TokenHash)
	}
	if stored.TokenHash == created.Secret {
		t.Fatal("stored the plaintext secret")
	}

	// The list is redacted.
	envelope, recorder := call(http.MethodGet, "/api/admin/device_token/list?page=1&page_size=10", "admin-session", "")
	if envelope.Code != 0 {
		t.Fatalf("list: code = %d, want success", envelope.Code)
	}
	for _, leaked := range []string{created.Secret, wantHash, "token_hash"} {
		if strings.Contains(recorder.Body.String(), leaked) {
			t.Fatalf("list exposed %q: %s", leaked, recorder.Body.String())
		}
	}
	var listed struct {
		List []struct {
			Id     uint   `json:"id"`
			Name   string `json:"name"`
			Scopes string `json:"scopes"`
		} `json:"list"`
		Total int64 `json:"total"`
	}
	if err := json.Unmarshal(envelope.Data, &listed); err != nil {
		t.Fatalf("decode list %s: %v", envelope.Data, err)
	}
	if listed.Total != 2 || len(listed.List) != 2 {
		t.Fatalf("list = total %d rows %d, want the 2 created rows", listed.Total, len(listed.List))
	}

	// Administrator revoke.
	envelope, _ = call(http.MethodPost, "/api/admin/device_token/revoke", "admin-session",
		`{"id":`+strconv.FormatUint(uint64(created.Token.Id), 10)+`}`)
	if envelope.Code != 0 {
		t.Fatalf("revoke: code = %d, want success", envelope.Code)
	}
	if err := db.First(&stored, created.Token.Id).Error; err != nil {
		t.Fatalf("reload revoked token: %v", err)
	}
	if stored.RevokedAt == 0 {
		t.Fatal("revoke did not set revoked_at")
	}

	// Unknown ids are a request rejection, not a silent success.
	envelope, _ = call(http.MethodPost, "/api/admin/device_token/revoke", "admin-session", `{"id":99999}`)
	if envelope.Code != 101 {
		t.Fatalf("revoke unknown: code = %d, want the error envelope", envelope.Code)
	}
	// Invalid scopes are rejected before any row is written.
	envelope, _ = call(http.MethodPost, "/api/admin/device_token/create", "admin-session",
		`{"name":"bad","scopes":["devices:admin"]}`)
	if envelope.Code != 101 {
		t.Fatalf("create with an unknown scope: code = %d, want the error envelope", envelope.Code)
	}

	// The audit rows name the operator and result, never the secret or hash.
	var audits []model.ServerAudit
	if err := db.Order("id asc").Find(&audits).Error; err != nil {
		t.Fatalf("load audit rows: %v", err)
	}
	if len(audits) != 2 {
		t.Fatalf("audit rows = %d, want create + revoke", len(audits))
	}
	for i, wantAction := range []string{model.ServerAuditActionDeviceTokenCreate, model.ServerAuditActionDeviceTokenRevoke} {
		row := audits[i]
		if row.Action != wantAction || row.Result != model.ServerAuditResultSuccess {
			t.Fatalf("audit %d = %q/%q, want %q/success", i, row.Action, row.Result, wantAction)
		}
		if row.OperatorUserId != adminUser.Id || row.OperatorName != adminUser.Username {
			t.Fatalf("audit %d operator = %d/%q, want the administrator", i, row.OperatorUserId, row.OperatorName)
		}
		for _, value := range []string{row.Action, row.ObjectId, row.Result, row.Context} {
			if strings.Contains(value, created.Secret) || strings.Contains(value, wantHash) {
				t.Fatalf("audit %d field %q leaked the secret or hash", i, value)
			}
		}
	}
}

func boolPointer(value bool) *bool { return &value }
