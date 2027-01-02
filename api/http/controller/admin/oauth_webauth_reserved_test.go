package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/logger"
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
