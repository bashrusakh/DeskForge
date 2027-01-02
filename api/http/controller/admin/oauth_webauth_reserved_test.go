package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func TestOauthCreateRejectsReservedWebauth(t *testing.T) {
	previousValidator, previousConfig := global.Validator, global.Config
	previousLocalizer, previousLogger := global.Localizer, global.Logger
	previousServices := service.AllService
	t.Cleanup(func() {
		global.Validator, global.Config = previousValidator, previousConfig
		global.Localizer, global.Logger = previousLocalizer, previousLogger
		service.AllService = previousServices
	})

	global.Config = config.Config{Lang: "en"}
	global.Config.Gin.ResourcesPath = "../../../resources"
	global.Logger = logger.Discard()
	global.InitI18n()
	global.ApiInitValidator()
	// A nil service proves the handler rejects the request before touching OAuth storage.
	service.AllService = nil

	for _, tc := range []struct {
		name      string
		body      string
		wantError string
	}{
		{
			name:      "webauth provider type",
			body:      `{"oauth_type":"webauth","client_id":"client","client_secret":"secret"}`,
			wantError: "invalid Oauth type",
		},
		{
			name:      "webauth op",
			body:      `{"oauth_type":"oidc","op":"webauth","client_id":"client","client_secret":"secret"}`,
			wantError: "webauth is reserved for web SSO",
		},
		{
			name:      "webauth op trimmed and case-folded",
			body:      `{"oauth_type":"oidc","op":" WebAuth ","client_id":"client","client_secret":"secret"}`,
			wantError: "webauth is reserved for web SSO",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			context.Request = httptest.NewRequest(http.MethodPost, "/api/admin/oauth/create", strings.NewReader(tc.body))
			context.Request.Header.Set("Content-Type", "application/json")
			(&Oauth{}).Create(context)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
			}
			var payload struct {
				Code    int             `json:"code"`
				Message string          `json:"message"`
				Data    json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
				t.Fatalf("invalid response: %v", err)
			}
			if payload.Code != 101 || !strings.Contains(payload.Message, tc.wantError) {
				t.Fatalf("response = %+v, want code 101 containing %q", payload, tc.wantError)
			}
			if string(payload.Data) != "null" {
				t.Fatalf("data = %s, want null", payload.Data)
			}
			if strings.Contains(recorder.Body.String(), "secret") {
				t.Fatalf("response echoed the client secret: %s", recorder.Body.String())
			}
		})
	}
}

func TestOauthAdminListsAndCleansLegacyProviders(t *testing.T) {
	t.Setenv("SECRET_ENCRYPTION_KEY", "oauth-test-key")
	db, _ := setupAdminLoginOptionsTest(t)
	if err := db.AutoMigrate(&model.UserThird{}); err != nil {
		t.Fatal(err)
	}
	previousValidator := global.Validator
	t.Cleanup(func() { global.Validator = previousValidator })
	global.ApiInitValidator()

	legacyOp := &model.Oauth{Op: model.OauthTypeWebauth, OauthType: model.OauthTypeOidc, ClientId: "legacy-op", ClientSecret: "legacy-secret"}
	legacyType := &model.Oauth{Op: "legacy-webauth-type", OauthType: model.OauthTypeWebauth, ClientId: "legacy-type", ClientSecret: "legacy-secret"}
	for _, row := range []*model.Oauth{legacyOp, legacyType} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	call := func(handler func(*gin.Context), method, path, body string, params gin.Params) json.RawMessage {
		t.Helper()
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(method, path, strings.NewReader(body))
		context.Request.Header.Set("Content-Type", "application/json")
		context.Params = params
		handler(context)
		var payload struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s %s response: %v", method, path, err)
		}
		if recorder.Code != http.StatusOK || payload.Code != 0 {
			t.Fatalf("%s %s = HTTP %d code %d message %q", method, path, recorder.Code, payload.Code, payload.Message)
		}
		return payload.Data
	}

	ct := &Oauth{}
	type providerRow struct {
		Id        uint   `json:"id"`
		Op        string `json:"op"`
		OauthType string `json:"oauth_type"`
	}
	var listed struct {
		List []providerRow `json:"list"`
	}
	if err := json.Unmarshal(call(ct.List, http.MethodGet, "/api/admin/oauth/list", "", nil), &listed); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, row := range listed.List {
		seen[row.Op] = row.OauthType
	}
	if len(seen) != 2 || seen[legacyOp.Op] != legacyOp.OauthType || seen[legacyType.Op] != model.OauthTypeWebauth {
		t.Fatalf("admin oauth list = %+v, want both legacy rows", listed.List)
	}

	id := strconv.FormatUint(uint64(legacyOp.Id), 10)
	call(ct.Delete, http.MethodPost, "/api/admin/oauth/delete", `{"id":`+id+`}`, nil)
	var remaining int64
	if err := db.Model(&model.Oauth{}).Where("id = ?", legacyOp.Id).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("legacy provider delete left %d rows (err=%v)", remaining, err)
	}

	id = strconv.FormatUint(uint64(legacyType.Id), 10)
	updateBody := `{"id":` + id + `,"op":"repaired-oidc","oauth_type":"oidc","client_id":"repaired"}`
	call(ct.Update, http.MethodPost, "/api/admin/oauth/update", updateBody, nil)
	repaired, err := service.AllService.OauthService.InfoById(legacyType.Id)
	if err != nil || repaired.Op != "repaired-oidc" || repaired.OauthType != model.OauthTypeOidc || repaired.ClientId != "repaired" {
		t.Fatalf("repaired provider = %+v err=%v", repaired, err)
	}
}
