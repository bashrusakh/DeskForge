package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/utils"
)

func setDisabledLoginPassword(t *testing.T, h *orgHarness, u *model.User, password string) {
	t.Helper()
	hash, err := utils.EncryptPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	stage5SetPassword(t, h, u, hash)
}

func TestAdminLoginDisabledOrganizationErrorContract(t *testing.T) {
	const password = "org-login-password"
	login := func(t *testing.T, enabled bool, orgStatus int, userStatus model.StatusCode, orgRole, password string) (int, orgEnvelope, string, *model.User) {
		t.Helper()
		h := newOrgUsersRouterHarness(t, enabled)
		global.ApiInitValidator()
		org := h.createOrg("Disabled Org Name", 0)
		if orgStatus == model.OrganizationStatusDisabled {
			h.setOrgStatus(org.Id, model.OrganizationStatusDisabled)
		}
		user := h.createUser("org-login-user", model.RoleSelfService, org.Id, orgRole, userStatus)
		setDisabledLoginPassword(t, h, user, "org-login-password")
		status, env, raw := h.request("", http.MethodPost, "/api/admin/login",
			fmt.Sprintf(`{"username":"org-login-user","password":%q}`, password), nil)
		return status, env, raw, user
	}

	for _, orgRole := range []string{model.OrgRoleAdmin, model.OrgRoleMember, model.OrgRoleOperator, model.OrgRoleAuditor} {
		t.Run("valid credentials and disabled organization "+orgRole, func(t *testing.T) {
			status, env, raw, user := login(t, true, model.OrganizationStatusDisabled, model.COMMON_STATUS_ENABLE, orgRole, password)
			if status != http.StatusOK || env.Code != 101 || env.Message != "organization is disabled" || string(env.Data) != "null" {
				t.Fatalf("%s disabled org login status=%d code=%d msg=%q data=%s raw=%s",
					orgRole, status, env.Code, env.Message, env.Data, raw)
			}
			if strings.Contains(raw, "Disabled Org Name") || strings.Contains(raw, user.Username) {
				t.Fatalf("%s disabled org login leaked identity detail: %s", orgRole, raw)
			}
		})
	}

	t.Run("wrong password stays generic", func(t *testing.T) {
		status, env, raw, _ := login(t, true, model.OrganizationStatusDisabled, model.COMMON_STATUS_ENABLE, model.OrgRoleMember, "wrong-password")
		if status != http.StatusOK || env.Code != 101 || env.Message != "UsernameOrPasswordError" || strings.Contains(raw, "organization is disabled") {
			t.Fatalf("wrong-password login status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
		}
	})

	t.Run("disabled user stays UserDisabled", func(t *testing.T) {
		status, env, raw, _ := login(t, true, model.OrganizationStatusDisabled, model.COMMON_STATUS_DISABLED, model.OrgRoleMember, password)
		if status != http.StatusOK || env.Code != 101 || env.Message != "UserDisabled" || strings.Contains(raw, "organization is disabled") {
			t.Fatalf("disabled-user login status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
		}
	})

	t.Run("captcha code 110 unchanged", func(t *testing.T) {
		h := newOrgUsersRouterHarness(t, true)
		global.ApiInitValidator()
		org := h.createOrg("Captcha Org", 0)
		user := h.createUser("captcha-user", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		setDisabledLoginPassword(t, h, user, password)
		global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: 1, BanThreshold: 20})
		status, env, raw := h.request("", http.MethodPost, "/api/admin/login",
			`{"username":"captcha-user","password":"wrong-password"}`, nil)
		if status != http.StatusOK || env.Code != 110 || env.Message != "UsernameOrPasswordError" {
			t.Fatalf("captcha login status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
		}
	})

	t.Run("flag off ignores organization status", func(t *testing.T) {
		status, env, raw, _ := login(t, false, model.OrganizationStatusDisabled, model.COMMON_STATUS_ENABLE, model.OrgRoleMember, password)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("flag-off login status=%d code=%d raw=%s", status, env.Code, raw)
		}
		var payload struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(env.Data, &payload); err != nil || payload.Token == "" {
			t.Fatalf("flag-off login payload = %s (%v)", string(env.Data), err)
		}
		stage5AssertLegacyKeysAbsent(t, "flag-off disabled-org login", string(env.Data))
	})
}
