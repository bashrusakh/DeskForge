package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func setupNativeLoginOptionsTest(t *testing.T) (*gorm.DB, *sql.DB) {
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
	previousConfig := global.Config
	t.Cleanup(func() {
		service.DB, service.AllService = previousDB, previousServices
		global.Config = previousConfig
	})
	service.DB = db
	service.AllService = &service.Service{OauthService: &service.OauthService{}}
	global.Config = config.Config{}
	return db, sqlDB
}

func callNativeLoginOptions(t *testing.T) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/login-options", nil)
	(&Login{}).LoginOptions(c)
	c.Writer.WriteHeaderNow()
	return recorder.Code, recorder.Body.String()
}

func TestLoginOptionsReportsProviderLoadFailure(t *testing.T) {
	_, sqlDB := setupNativeLoginOptionsTest(t)
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	status, body := callNativeLoginOptions(t)
	assertNativeListError(t, status, body, "failed to load providers")
}

func TestLoginOptionsPreservesOIDCOutput(t *testing.T) {
	db, _ := setupNativeLoginOptionsTest(t)
	if err := db.Create(&model.Oauth{Op: model.OauthTypeGithub, OauthType: model.OauthTypeGithub}).Error; err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		webSso bool
		want   []string
	}{
		{"providers", false, []string{`common-oidc/[{"name":"github"}]`, "oidc/github"}},
		{"web sso", true, []string{`common-oidc/[{"name":"github"},{"name":"webauth"}]`, "oidc/github", "oidc/webauth"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			global.Config.App.WebSso = tc.webSso
			status, body := callNativeLoginOptions(t)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", status, body)
			}
			var got []string
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("decode login options %q: %v", body, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("login options = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLoginOptionsExcludesLegacyProviders(t *testing.T) {
	legacy := []model.Oauth{
		{Op: model.OauthTypeWebauth, OauthType: model.OauthTypeOidc},
		{Op: " WebAuth ", OauthType: model.OauthTypeOidc},
		{Op: "legacy-webauth-type", OauthType: model.OauthTypeWebauth},
		{Op: "legacy-invalid-type", OauthType: "unsupported"},
	}
	mixed := append(append([]model.Oauth{}, legacy...), model.Oauth{Op: model.OauthTypeGithub, OauthType: model.OauthTypeGithub})
	for _, tc := range []struct {
		name   string
		seed   []model.Oauth
		webSso bool
		want   []string
	}{
		{"legacy rows without web sso", legacy, false, []string{"common-oidc/null"}},
		{"legacy rows with web sso", legacy, true, []string{`common-oidc/[{"name":"webauth"}]`, "oidc/webauth"}},
		{"mixed rows without web sso", mixed, false, []string{`common-oidc/[{"name":"github"}]`, "oidc/github"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := setupNativeLoginOptionsTest(t)
			for i := range tc.seed {
				row := tc.seed[i]
				if err := db.Create(&row).Error; err != nil {
					t.Fatal(err)
				}
			}
			global.Config.App.WebSso = tc.webSso
			status, body := callNativeLoginOptions(t)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", status, body)
			}
			var got []string
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("decode login options %q: %v", body, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("login options = %v, want %v", got, tc.want)
			}
		})
	}
}
