package router

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
)

func TestRegistrationPolicyLoginOptionsAndRegister(t *testing.T) {
	validRegister := `{"username":"public-user","email":"public@example.com","password":"public-pass","confirm_password":"public-pass"}`
	for _, tc := range []struct {
		name       string
		orgEnabled bool
		register   bool
		wantOption bool
		wantClosed bool
	}{
		{"flag off register enabled", false, true, true, false},
		{"flag off register disabled", false, false, false, true},
		{"flag on register enabled stays closed", true, true, false, true},
		{"flag on register disabled stays closed", true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOrgUsersRouterHarness(t, tc.orgEnabled)
			global.ApiInitValidator()
			global.Config.App.Register = tc.register
			status, env, raw := h.request("", http.MethodGet, "/api/admin/login-options", "", nil)
			if status != http.StatusOK || env.Code != 0 {
				t.Fatalf("login-options status=%d code=%d raw=%s", status, env.Code, raw)
			}
			var options struct {
				Register bool `json:"register"`
			}
			if err := json.Unmarshal(env.Data, &options); err != nil {
				t.Fatal(err)
			}
			if options.Register != tc.wantOption {
				t.Fatalf("login-options register = %v, want %v", options.Register, tc.wantOption)
			}
			status, env, raw = h.request("", http.MethodPost, "/api/admin/user/register", validRegister, nil)
			if tc.wantClosed {
				if status != http.StatusOK || env.Code != 101 ||
					(env.Message != "RegisterClosed" && !strings.Contains(strings.ToLower(env.Message), "register")) {
					t.Fatalf("register closed status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
				}
				if h.db.First(&model.User{}, "username = ?", "public-user").Error == nil {
					t.Fatal("closed registration created a user")
				}
				return
			}
			if status != http.StatusOK || env.Code != 0 {
				t.Fatalf("flag-off register status=%d code=%d raw=%s", status, env.Code, raw)
			}
			var stored model.User
			if err := h.db.First(&stored, "username = ?", "public-user").Error; err != nil || stored.OrganizationId != 0 || stored.OrgRole != "" {
				t.Fatalf("flag-off stored user = %+v err=%v", stored, err)
			}
		})
	}
}
