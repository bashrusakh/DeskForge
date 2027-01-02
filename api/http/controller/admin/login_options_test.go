package admin

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func setupAdminLoginOptionsTest(t *testing.T) (*gorm.DB, *sql.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Oauth{}); err != nil {
		t.Fatalf("migrate oauth: %v", err)
	}
	previousDB, previousServices := service.DB, service.AllService
	previousConfig, previousLimiter := global.Config, global.LoginLimiter
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.Config, global.LoginLimiter = previousConfig, previousLimiter
	})
	global.Config = config.Config{}
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: -1})
	service.DB = db
	service.AllService = &service.Service{OauthService: &service.OauthService{}}
	return db, sqlDB
}

func callAdminLoginOptions(t *testing.T) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/admin/login-options", nil)
	(&Login{}).LoginOptions(c)
	c.Writer.WriteHeaderNow()
	return recorder.Code, recorder.Body.String()
}

func TestAdminLoginOptionsReportsProviderLoadFailure(t *testing.T) {
	_, sqlDB := setupAdminLoginOptionsTest(t)
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	status, body := callAdminLoginOptions(t)
	if status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", status, body)
	}
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    any    `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode admin login options error %q: %v", body, err)
	}
	if payload.Code != 500 || payload.Message != "failed to load providers" || payload.Data != nil {
		t.Fatalf("admin login options error = %+v, want code 500 message failed to load providers and null data", payload)
	}
}

func TestAdminLoginOptionsPreservesSuccessShape(t *testing.T) {
	db, _ := setupAdminLoginOptionsTest(t)
	if err := db.Create(&model.Oauth{Op: model.OauthTypeGithub, OauthType: model.OauthTypeGithub}).Error; err != nil {
		t.Fatal(err)
	}
	global.Config.App.Register = true
	global.Config.App.DisablePwdLogin = true
	status, body := callAdminLoginOptions(t)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", status, body)
	}
	var payload struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Ops         []string `json:"ops"`
			Register    bool     `json:"register"`
			NeedCaptcha bool     `json:"need_captcha"`
			DisablePwd  bool     `json:"disable_pwd"`
			AutoOidc    bool     `json:"auto_oidc"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode admin login options %q: %v", body, err)
	}
	if payload.Code != 0 || payload.Message != "success" ||
		len(payload.Data.Ops) != 1 || payload.Data.Ops[0] != model.OauthTypeGithub ||
		!payload.Data.Register || payload.Data.NeedCaptcha || !payload.Data.DisablePwd || !payload.Data.AutoOidc {
		t.Fatalf("admin login options = %+v, want success with github-only OIDC capability", payload)
	}
}

func TestAdminLoginOptionsExcludesLegacyProviders(t *testing.T) {
	db, _ := setupAdminLoginOptionsTest(t)
	global.Config.App.DisablePwdLogin = true
	call := func() (string, bool) {
		t.Helper()
		status, body := callAdminLoginOptions(t)
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", status, body)
		}
		var payload struct {
			Code int `json:"code"`
			Data struct {
				Ops      json.RawMessage `json:"ops"`
				AutoOidc bool            `json:"auto_oidc"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil || payload.Code != 0 {
			t.Fatalf("decode admin login options %q: %v", body, err)
		}
		return string(payload.Data.Ops), payload.Data.AutoOidc
	}
	create := func(rows ...model.Oauth) {
		t.Helper()
		for i := range rows {
			if err := db.Create(&rows[i]).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	create(model.Oauth{Op: model.OauthTypeWebauth, OauthType: model.OauthTypeOidc})
	if ops, auto := call(); ops != "[]" || auto {
		t.Fatalf("legacy-only ops=%s auto_oidc=%v, want [] false", ops, auto)
	}
	create(
		model.Oauth{Op: " WebAuth ", OauthType: model.OauthTypeOidc},
		model.Oauth{Op: "legacy-webauth-type", OauthType: model.OauthTypeWebauth},
		model.Oauth{Op: "legacy-invalid-type", OauthType: "unsupported"},
	)
	if ops, auto := call(); ops != "[]" || auto {
		t.Fatalf("invalid-only ops=%s auto_oidc=%v, want [] false", ops, auto)
	}
	create(model.Oauth{Op: "valid-oidc", OauthType: model.OauthTypeOidc})
	ops, auto := call()
	if ops != `["valid-oidc"]` || !auto {
		t.Fatalf("mixed ops=%s auto_oidc=%v, want [\"valid-oidc\"] true", ops, auto)
	}
}
