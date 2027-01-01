package router

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type stage5PrincipalPayload struct {
	Id                   uint     `json:"id"`
	Token                string   `json:"token"`
	RouteNames           []string `json:"route_names"`
	OrganizationId       *uint    `json:"organization_id"`
	OrgRole              *string  `json:"org_role"`
	OrganizationsEnabled *bool    `json:"organizations_enabled"`
	OrganizationName     *string  `json:"organization_name"`
	MFARequired          bool     `json:"mfa_required"`
	Challenge            string   `json:"challenge"`
}

type stage5ActorExpect struct {
	name       string
	routeNames []string
	orgID      uint
	orgRole    string
}

func stage5SetPassword(t *testing.T, h *orgHarness, u *model.User, hash string) {
	t.Helper()
	key := service.CanonicalIdentityKey(u.Username)
	if key == nil {
		t.Fatalf("canonical key for %q is nil", u.Username)
	}
	if err := h.db.Model(&model.User{}).Where("id = ?", u.Id).Updates(map[string]any{
		"password": hash, "username_key": *key,
	}).Error; err != nil {
		t.Fatal(err)
	}
	u.Password, u.UsernameKey = hash, key
}

func stage5EnableMFA(t *testing.T, h *orgHarness, u *model.User, recovery string) {
	t.Helper()
	secret, err := utils.EncryptSecret("JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(recovery))
	recoveryHash := hex.EncodeToString(digest[:])
	if err := h.db.Model(&model.User{}).Where("id = ?", u.Id).Updates(map[string]any{
		"mfa_secret": secret, "mfa_recovery": recoveryHash,
	}).Error; err != nil {
		t.Fatal(err)
	}
	u.MFASecret, u.MFARecovery = secret, recoveryHash
}

func stage5DecodePayload(t *testing.T, label string, status int, env orgEnvelope, raw string) stage5PrincipalPayload {
	t.Helper()
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("%s status=%d code=%d raw=%s", label, status, env.Code, raw)
	}
	var p stage5PrincipalPayload
	if err := json.Unmarshal(env.Data, &p); err != nil {
		t.Fatalf("%s decode data: %v (%s)", label, err, string(env.Data))
	}
	return p
}

func stage5AssertPrincipal(t *testing.T, label string, p stage5PrincipalPayload, want stage5ActorExpect) {
	t.Helper()
	if !slices.Equal(p.RouteNames, want.routeNames) {
		t.Fatalf("%s %s route_names = %v, want %v", want.name, label, p.RouteNames, want.routeNames)
	}
	if p.OrganizationName != nil || p.OrganizationsEnabled == nil || !*p.OrganizationsEnabled {
		t.Fatalf("%s %s org context = enabled:%v name:%v", want.name, label, p.OrganizationsEnabled, p.OrganizationName)
	}
	if want.orgID == 0 {
		if p.OrganizationId != nil || p.OrgRole != nil {
			t.Fatalf("%s %s leaked org fields org_id=%v org_role=%v", want.name, label, p.OrganizationId, p.OrgRole)
		}
		return
	}
	if p.OrganizationId == nil || *p.OrganizationId != want.orgID || p.OrgRole == nil || *p.OrgRole != want.orgRole {
		t.Fatalf("%s %s org fields org_id=%v org_role=%v, want %d/%q", want.name, label, p.OrganizationId, p.OrgRole, want.orgID, want.orgRole)
	}
}

func stage5CheckPrincipal(t *testing.T, h *orgHarness, want stage5ActorExpect, requestToken, label, method, path, body string, headers map[string]string) stage5PrincipalPayload {
	t.Helper()
	status, env, raw := h.request(requestToken, method, path, body, headers)
	p := stage5DecodePayload(t, want.name+" "+label, status, env, raw)
	stage5AssertPrincipal(t, label, p, want)
	if p.Token == "" {
		t.Fatalf("%s %s did not issue a token", want.name, label)
	}
	return p
}

func TestStage5LoginCurrentPrincipalContext(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	global.ApiInitValidator()
	t.Setenv(utils.SecretEncryptionKeyEnv, "stage5-principal-test-key")
	orgA := h.createOrg("Stage5 Alpha", 0)
	orgB := h.createOrg("Stage5 Beta", 0)
	password := "stage5-valid-password"
	passwordHash, err := utils.EncryptPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	selfService := model.RouteNamesForRole(model.RoleSelfService)
	orgAdminRoutes := append(append([]string{}, selfService...),
		"OrgHome", "OrgUsers", "OrgUserAdd", "OrgUserEdit", "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups")
	orgAdmin := h.createUser("stage5-org-admin", model.RoleSelfService, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	orgMember := h.createUser("stage5-org-member", model.RoleSelfService, orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	globalAdmin := h.createUser("stage5-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	operator := h.createUser("stage5-operator", model.RoleOperator, orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	auditor := h.createUser("stage5-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	actors := []struct {
		expect stage5ActorExpect
		user   *model.User
		token  string
		oidc   bool
	}{
		{stage5ActorExpect{"org_admin", orgAdminRoutes, orgA.Id, model.OrgRoleAdmin}, orgAdmin, "stage5-token-org-admin", true},
		{stage5ActorExpect{"org_member", selfService, orgA.Id, model.OrgRoleMember}, orgMember, "stage5-token-org-member", true},
		{stage5ActorExpect{"global_admin", []string{"*"}, 0, ""}, globalAdmin, "stage5-token-global-admin", false},
		{stage5ActorExpect{"operator", model.RouteNamesForRole(model.RoleOperator), 0, ""}, operator, "stage5-token-operator", false},
		{stage5ActorExpect{"auditor", model.RouteNamesForRole(model.RoleAuditor), 0, ""}, auditor, "stage5-token-auditor", false},
	}
	for i := range actors {
		stage5SetPassword(t, h, actors[i].user, passwordHash)
		h.grantToken(actors[i].user, actors[i].token)
	}
	for i, actor := range actors {
		name := actor.expect.name
		p := stage5CheckPrincipal(t, h, actor.expect, actor.token, "current", http.MethodGet,
			fmt.Sprintf("/api/admin/user/current?org_id=%d", orgB.Id), "", map[string]string{
				"X-Org-Id": fmt.Sprint(orgB.Id), "X-Organization-Id": fmt.Sprint(orgB.Id),
			})
		if p.Token != actor.token {
			t.Fatalf("%s current token = %q, want %q", name, p.Token, actor.token)
		}
		body := fmt.Sprintf(`{"username":%q,"password":%q,"organization_id":%d,"org_role":"org_admin"}`,
			actor.user.Username, password, orgB.Id)
		stage5CheckPrincipal(t, h, actor.expect, "", "login", http.MethodPost, "/api/admin/login", body, nil)

		state := fmt.Sprintf("stage5-oidc-state-%d", i)
		service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
			UserId: actor.user.Id, Action: service.OauthActionTypeLogin,
		}, 0)
		if actor.oidc {
			stage5CheckPrincipal(t, h, actor.expect, "", "oidc", http.MethodGet, "/api/admin/oidc/auth-query?code="+state, "", nil)
		} else {
			status, _, raw := h.request("", http.MethodGet, "/api/admin/oidc/auth-query?code="+state, "", nil)
			var failed struct {
				Error string `json:"error"`
			}
			if status != http.StatusBadRequest || json.Unmarshal([]byte(raw), &failed) != nil || failed.Error != "LoginFailed" {
				t.Fatalf("%s ineligible oidc status=%d raw=%s", name, status, raw)
			}
		}

		recovery := strings.Repeat(string(rune('a'+i)), 32)
		stage5EnableMFA(t, h, actor.user, recovery)
		status, env, raw := h.request("", http.MethodPost, "/api/admin/login",
			fmt.Sprintf(`{"username":%q,"password":%q}`, actor.user.Username, password), nil)
		challenge := stage5DecodePayload(t, name+" mfa challenge", status, env, raw)
		if !challenge.MFARequired || challenge.Challenge == "" || challenge.Token != "" {
			t.Fatalf("%s mfa challenge = %+v", name, challenge)
		}
		stage5CheckPrincipal(t, h, actor.expect, "", "2fa", http.MethodPost, "/api/admin/login/2fa",
			fmt.Sprintf(`{"challenge":%q,"code":%q}`, challenge.Challenge, recovery), nil)
	}
}

func stage5AssertLegacyKeysAbsent(t *testing.T, label, raw string) {
	t.Helper()
	for _, key := range []string{
		`"organization_id"`, `"org_role"`, `"organizations_enabled"`, `"organization_name"`,
		`"org_permissions"`, `"org_assignable_roles"`,
	} {
		if strings.Contains(raw, key) {
			t.Fatalf("%s leaked new key %s: %s", label, key, raw)
		}
	}
}

func TestStage5FlagOffPrincipalPayloadSnapshot(t *testing.T) {
	h := newOrgUsersRouterHarness(t, false)
	global.ApiInitValidator()
	org := h.createOrg("FlagOff Org", 0)
	password := "stage5-valid-password"
	passwordHash, err := utils.EncryptPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	orgAdmin := h.createUser("stage5-off-org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	orgOperator := h.createUser("stage5-off-org-operator", model.RoleSelfService, org.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	orgAuditor := h.createUser("stage5-off-org-auditor", model.RoleSelfService, org.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)
	orgMember := h.createUser("stage5-off-org-member", model.RoleSelfService, org.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	globalAdmin := h.createUser("stage5-off-global-admin", model.RoleAdmin, 0, "", model.COMMON_STATUS_ENABLE)
	actors := []struct {
		name  string
		user  *model.User
		token string
		role  model.Role
	}{
		{"org_admin", orgAdmin, "stage5-off-org-admin-token", model.RoleSelfService},
		{"org_operator", orgOperator, "stage5-off-org-operator-token", model.RoleSelfService},
		{"org_auditor", orgAuditor, "stage5-off-org-auditor-token", model.RoleSelfService},
		{"org_member", orgMember, "stage5-off-org-member-token", model.RoleSelfService},
		{"global_admin", globalAdmin, "stage5-off-global-admin-token", model.RoleAdmin},
	}
	for _, actor := range actors {
		stage5SetPassword(t, h, actor.user, passwordHash)
		h.grantToken(actor.user, actor.token)
		status, env, raw := h.request(actor.token, http.MethodGet, "/api/admin/user/current", "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("%s current status=%d code=%d raw=%s", actor.name, status, env.Code, raw)
		}
		dataRaw := string(env.Data)
		stage5AssertLegacyKeysAbsent(t, actor.name+" flag-off current", dataRaw)
		routes := model.RouteNamesForRole(actor.role)
		routeJSON, err := json.Marshal(routes)
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf(`{"id":%d,"username":%q,"email":"","avatar":"","token":%q,"route_names":%s,"nickname":"","role":%q,"has_local_password":true}`,
			actor.user.Id, actor.user.Username, actor.token, routeJSON, actor.role)
		if dataRaw != want {
			t.Fatalf("%s flag-off current JSON = %s, want byte-identical legacy %s", actor.name, dataRaw, want)
		}

		status, env, raw = h.request("", http.MethodPost, "/api/admin/login",
			fmt.Sprintf(`{"username":%q,"password":%q}`, actor.user.Username, password), nil)
		loginPayload := stage5DecodePayload(t, actor.name+" flag-off login", status, env, raw)
		stage5AssertLegacyKeysAbsent(t, actor.name+" flag-off login", string(env.Data))
		if loginPayload.Token == "" || !slices.Equal(loginPayload.RouteNames, routes) {
			t.Fatalf("%s flag-off login token/route_names = %+v, want routes %v", actor.name, loginPayload, routes)
		}
	}
}
