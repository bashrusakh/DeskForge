package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type orgMFALoginPayload struct {
	MFARequired bool   `json:"mfa_required"`
	Challenge   string `json:"challenge"`
	Token       string `json:"token"`
	Enrollment  *struct {
		Secret string `json:"secret"`
		QR     string `json:"qr"`
		Proof  string `json:"proof"`
	} `json:"enrollment"`
}

func decodeOrgMFALogin(t *testing.T, label string, env orgEnvelope) orgMFALoginPayload {
	t.Helper()
	var payload orgMFALoginPayload
	if err := json.Unmarshal(env.Data, &payload); err != nil {
		t.Fatalf("%s decode: %v (%s)", label, err, string(env.Data))
	}
	return payload
}

func TestOrgAdminRequiredMFALoginRoutes(t *testing.T) {
	h := newOrgUsersRouterHarness(t, true)
	global.ApiInitValidator()
	t.Setenv(utils.SecretEncryptionKeyEnv, "org-mfa-router-test-key")
	org := h.createOrg("Org MFA", 0)
	password := "org-mfa-password"
	passwordHash, err := utils.EncryptPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	admin := h.createUser("org-mfa-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	stage5SetPassword(t, h, admin, passwordHash)
	h.grantToken(admin, "pre-policy-org-admin-token")
	global.Config.App.RequireOrgAdminMFA = true

	for _, path := range []string{"/api/admin/org/current", "/api/admin/user/2fa"} {
		status, env, raw := h.request("pre-policy-org-admin-token", http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("pre-policy org-admin %s status=%d code=%d raw=%s, want 403", path, status, env.Code, raw)
		}
	}

	state := "org-mfa-oidc-state"
	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		UserId: admin.Id, Action: service.OauthActionTypeLogin,
	}, 0)
	status, env, raw := h.request("", http.MethodGet, "/api/admin/oidc/auth-query?code="+state, "", nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("admin OIDC enrollment status=%d code=%d raw=%s", status, env.Code, raw)
	}
	oidc := decodeOrgMFALogin(t, "admin OIDC", env)
	if !oidc.MFARequired || !service.IsMFAEnrollmentChallenge(oidc.Challenge) ||
		oidc.Token != "" || oidc.Enrollment == nil || oidc.Enrollment.Secret == "" || oidc.Enrollment.Proof == "" {
		t.Fatalf("admin OIDC enrollment payload = %+v", oidc)
	}

	loginBody := fmt.Sprintf(`{"username":%q,"password":%q}`, admin.Username, password)
	status, env, raw = h.request("", http.MethodPost, "/api/admin/login", loginBody, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org-admin enrollment login status=%d code=%d raw=%s", status, env.Code, raw)
	}
	first := decodeOrgMFALogin(t, "org-admin login", env)
	if !first.MFARequired || !service.IsMFAEnrollmentChallenge(first.Challenge) ||
		first.Token != "" || first.Enrollment == nil || first.Enrollment.QR == "" {
		t.Fatalf("org-admin enrollment payload = %+v", first)
	}
	code, err := totp.GenerateCode(first.Enrollment.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	verifyBody := fmt.Sprintf(`{"challenge":%q,"proof":%q,"code":%q}`,
		first.Challenge, first.Enrollment.Proof, code)
	env = h.mustOK("", http.MethodPost, "/api/admin/login/2fa", verifyBody, nil)
	var enrolled struct {
		Token         string   `json:"token"`
		RecoveryCodes []string `json:"recovery_codes"`
	}
	if err := json.Unmarshal(env.Data, &enrolled); err != nil {
		t.Fatal(err)
	}
	if enrolled.Token != "" || len(enrolled.RecoveryCodes) != 10 {
		t.Fatalf("enrollment payload = %+v", enrolled)
	}

	status, env, raw = h.request("", http.MethodPost, "/api/admin/login", loginBody, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("org-admin factor login status=%d code=%d raw=%s", status, env.Code, raw)
	}
	challenge := decodeOrgMFALogin(t, "org-admin factor login", env)
	if !challenge.MFARequired || challenge.Challenge == "" || service.IsMFAEnrollmentChallenge(challenge.Challenge) ||
		challenge.Enrollment != nil || challenge.Token != "" {
		t.Fatalf("org-admin factor challenge = %+v", challenge)
	}
	verifyBody = fmt.Sprintf(`{"challenge":%q,"code":%q}`, challenge.Challenge, enrolled.RecoveryCodes[0])
	env = h.mustOK("", http.MethodPost, "/api/admin/login/2fa", verifyBody, nil)
	var session struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(env.Data, &session); err != nil || session.Token == "" {
		t.Fatalf("org-admin recovery login = %s (%v)", string(env.Data), err)
	}
	h.mustOK(session.Token, http.MethodGet, "/api/admin/org/current", "", nil)

	env = h.mustOK(session.Token, http.MethodGet, "/api/admin/user/2fa", "", nil)
	var statusPayload struct {
		Enabled    bool `json:"enabled"`
		Configured bool `json:"configured"`
		Required   bool `json:"required"`
	}
	if err := json.Unmarshal(env.Data, &statusPayload); err != nil {
		t.Fatal(err)
	}
	if !statusPayload.Enabled || !statusPayload.Configured || !statusPayload.Required {
		t.Fatalf("org-admin 2FA status = %+v", statusPayload)
	}
	status, env, raw = h.request(session.Token, http.MethodPost, "/api/admin/user/2fa/disable", "", nil)
	if status != http.StatusOK || env.Code != 101 || env.Message != service.ErrMFARequiredByPolicy.Error() {
		t.Fatalf("org-admin disable status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
}

func TestOrgAdminMFAPolicyFlagOffUnchanged(t *testing.T) {
	h := newOrgUsersRouterHarness(t, false)
	global.ApiInitValidator()
	t.Setenv(utils.SecretEncryptionKeyEnv, "org-mfa-router-test-key")
	org := h.createOrg("Flag Off Org MFA", 0)
	password := "org-mfa-password"
	passwordHash, err := utils.EncryptPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	admin := h.createUser("flag-off-org-admin", model.RoleSelfService, org.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	stage5SetPassword(t, h, admin, passwordHash)
	global.Config.App.RequireAdminMFA = false
	global.Config.App.RequireOrgAdminMFA = true
	status, env, raw := h.request("", http.MethodPost, "/api/admin/login",
		fmt.Sprintf(`{"username":%q,"password":%q}`, admin.Username, password), nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("flag-off org-admin login status=%d code=%d raw=%s", status, env.Code, raw)
	}
	login := decodeOrgMFALogin(t, "flag-off login", env)
	if login.Token == "" || login.MFARequired || login.Challenge != "" {
		t.Fatalf("flag-off org-admin login payload = %+v", login)
	}
	stage5AssertLegacyKeysAbsent(t, "flag-off org-admin login", string(env.Data))
	env = h.mustOK(login.Token, http.MethodGet, "/api/admin/user/current", "", nil)
	stage5AssertLegacyKeysAbsent(t, "flag-off org-admin current", string(env.Data))
	env = h.mustOK(login.Token, http.MethodGet, "/api/admin/user/2fa", "", nil)
	var mfaStatus struct {
		Required bool `json:"required"`
	}
	if err := json.Unmarshal(env.Data, &mfaStatus); err != nil || mfaStatus.Required {
		t.Fatalf("flag-off 2FA status = %s (%v)", string(env.Data), err)
	}
	status, env, raw = h.request(login.Token, http.MethodGet, "/api/admin/org/current", "", nil)
	if status != http.StatusNotFound {
		t.Fatalf("flag-off org route status=%d raw=%s, want 404", status, raw)
	}
}
