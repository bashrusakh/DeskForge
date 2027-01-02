package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/service"
)

// AllConfig reports the effective registration policy, not the raw app.register
// value, so it stays consistent with login-options and POST /api/admin/user/register.
func TestAllConfigReportsEffectiveRegistration(t *testing.T) {
	previousGlobal, previousServiceConfig := global.Config, service.Config
	previousAll := service.AllService
	t.Cleanup(func() {
		global.Config, service.Config = previousGlobal, previousServiceConfig
		service.AllService = previousAll
	})
	service.AllService = nil

	readData := func(t *testing.T) map[string]any {
		t.Helper()
		gin.SetMode(gin.TestMode)
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodGet, "/api/admin/config/all", nil)
		(&Config{}).AllConfig(context)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("invalid response: %v", err)
		}
		return payload.Data
	}

	for _, tc := range []struct {
		name       string
		orgEnabled bool
		register   bool
		want       bool
	}{
		{name: "flag off register enabled", orgEnabled: false, register: true, want: true},
		{name: "flag off register disabled", orgEnabled: false, register: false, want: false},
		{name: "flag on register enabled stays closed", orgEnabled: true, register: true, want: false},
		{name: "flag on register disabled stays closed", orgEnabled: true, register: false, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				App:      config.App{OrganizationsEnabled: tc.orgEnabled, Register: tc.register},
				Rustdesk: config.Rustdesk{RelayServer: "relay.example.com:21117"},
			}
			service.Config = cfg
			global.Config = *cfg

			data := readData(t)
			value, ok := data["register"].(bool)
			if !ok || value != tc.want {
				t.Fatalf("data.register = %#v, want %v", data["register"], tc.want)
			}
		})
	}

	t.Run("nil service config falls back to global", func(t *testing.T) {
		service.Config = nil
		global.Config = config.Config{
			App:      config.App{Register: true},
			Rustdesk: config.Rustdesk{RelayServer: "relay.example.com:21117"},
		}
		data := readData(t)
		value, ok := data["register"].(bool)
		if !ok || !value {
			t.Fatalf("data.register = %#v, want true", data["register"])
		}
	})
}
