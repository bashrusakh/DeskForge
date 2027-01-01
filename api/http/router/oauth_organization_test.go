package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type orgOAuthProvider struct {
	server  *httptest.Server
	mu      sync.Mutex
	subject string
}

func newOrgOAuthProvider(t *testing.T, subject string) *orgOAuthProvider {
	t.Helper()
	p := &orgOAuthProvider{subject: subject}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		issuer := "http://" + r.Host
		var body any
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			body = map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "userinfo_endpoint": issuer + "/userinfo", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}}
		case "/token":
			body = map[string]any{"access_token": "org-access", "token_type": "Bearer"}
		case "/userinfo":
			p.mu.Lock()
			sub := p.subject
			p.mu.Unlock()
			body = map[string]any{"sub": sub, "preferred_username": "oauth-" + sub, "email": sub + "@example.com"}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode provider response: %v", err)
		}
	}))
	t.Cleanup(p.server.Close)
	return p
}

func (p *orgOAuthProvider) setSubject(subject string) {
	p.mu.Lock()
	p.subject = subject
	p.mu.Unlock()
}

type orgOAuthFixture struct {
	*p4Harness
	provider *orgOAuthProvider
	op       string
}

func newOrgOAuthFixture(t *testing.T, enabled bool) *orgOAuthFixture {
	t.Helper()
	h := newP4Harness(t, enabled)
	global.Config.Rustdesk.ApiServer = "http://deskforge.test"
	provider := newOrgOAuthProvider(t, "unused")
	auto, pkce := false, false
	row := &model.Oauth{Op: "org-oidc", OauthType: model.OauthTypeOidc, Issuer: provider.server.URL, ClientId: "org-client", ClientSecret: "org-secret", AutoRegister: &auto, PkceEnable: &pkce}
	if err := h.db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	return &orgOAuthFixture{p4Harness: h, provider: provider, op: row.Op}
}

func (f *orgOAuthFixture) third(t *testing.T, user *model.User, subject string) {
	t.Helper()
	if err := f.db.Create(&model.UserThird{UserId: user.Id, Op: f.op, OauthUser: model.OauthUser{OpenId: subject}}).Error; err != nil {
		t.Fatal(err)
	}
}

func (f *orgOAuthFixture) start(t *testing.T, admin bool, subject string) string {
	t.Helper()
	f.provider.setSubject(subject)
	body := fmt.Sprintf(`{"op":%q}`, f.op)
	var raw string
	if admin {
		status, env, resp := f.request("", http.MethodPost, "/api/admin/oidc/auth", body, nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("start status=%d code=%d raw=%s", status, env.Code, resp)
		}
		raw = string(env.Data)
	} else {
		var status int
		status, raw = f.callNative("", http.MethodPost, "/api/oidc/auth", body)
		if status != http.StatusOK {
			t.Fatalf("start status=%d raw=%s", status, raw)
		}
	}
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil || payload.Code == "" {
		t.Fatalf("start payload=%s err=%v", raw, err)
	}
	return payload.Code
}

func (f *orgOAuthFixture) callback(t *testing.T, state string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	f.apiEngine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/oidc/callback?state="+url.QueryEscape(state)+"&code=test-code", nil))
	return w
}

func (f *orgOAuthFixture) query(t *testing.T, admin bool, state string) (int, string, string) {
	t.Helper()
	path := "/api/oidc/auth-query?code=" + url.QueryEscape(state)
	var status int
	var raw string
	if admin {
		path = "/api/admin/oidc/auth-query?code=" + url.QueryEscape(state)
		status, _, raw = f.request("", http.MethodGet, path, "", nil)
	} else {
		status, raw = f.callNative("", http.MethodGet, path, "")
	}
	var token string
	if status == http.StatusOK {
		if admin {
			var env struct {
				Code int `json:"code"`
				Data struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			if json.Unmarshal([]byte(raw), &env) == nil && env.Code == 0 {
				token = env.Data.Token
			}
		} else {
			var payload struct {
				Token string `json:"access_token"`
			}
			if json.Unmarshal([]byte(raw), &payload) == nil {
				token = payload.Token
			}
		}
	}
	return status, token, raw
}

func (f *orgOAuthFixture) tokenCount(t *testing.T) int64 {
	t.Helper()
	var count int64
	if err := f.db.Model(&model.UserToken{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func (f *orgOAuthFixture) recent(t *testing.T, token string) (string, uint) {
	t.Helper()
	if err := f.db.Model(&model.UserToken{}).Where("token = ?", token).Update("authenticated_at", time.Now().Unix()).Error; err != nil {
		t.Fatal(err)
	}
	var row model.UserToken
	if err := f.db.Where("token = ?", token).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	return token, row.Id
}

func (f *orgOAuthFixture) requireToken(t *testing.T, admin bool, state string, userID uint, before int64) {
	t.Helper()
	status, token, raw := f.query(t, admin, state)
	if status != http.StatusOK || token == "" {
		t.Fatalf("completion status=%d raw=%s", status, raw)
	}
	var row model.UserToken
	if err := f.db.Where("token = ?", token).First(&row).Error; err != nil || row.UserId != userID {
		t.Fatalf("token row=%+v err=%v want user %d", row, err, userID)
	}
	if got := f.tokenCount(t); got != before+1 {
		t.Fatalf("token count=%d want %d", got, before+1)
	}
}

func (f *orgOAuthFixture) requireFailure(t *testing.T, admin bool, state string, before int64, user *model.User) {
	t.Helper()
	status, token, raw := f.query(t, admin, state)
	var failed struct {
		Error string `json:"error"`
	}
	if status != http.StatusBadRequest || token != "" || json.Unmarshal([]byte(raw), &failed) != nil ||
		failed.Error != "LoginFailed" || (user != nil && strings.Contains(raw, user.Username)) {
		t.Fatalf("completion rejection status=%d raw=%s", status, raw)
	}
	if f.tokenCount(t) != before {
		t.Fatal("rejected completion issued a token")
	}
	if item := service.AllService.OauthService.GetOauthCache(state); item != nil {
		t.Fatalf("rejected completion retained cache: %+v", item)
	}
}

func (f *orgOAuthFixture) requireThird(t *testing.T, userID uint, subject string) {
	t.Helper()
	var count int64
	if err := f.db.Model(&model.UserThird{}).Where("op = ? AND open_id = ? AND user_id = ?", f.op, subject, userID).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("user third count=%d err=%v", count, err)
	}
}

func TestOrgOAuthExistingBindingFlagOn(t *testing.T) {
	f := newOrgOAuthFixture(t, true)
	eligible := f.createUser("oauth-eligible", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	f.third(t, eligible, "sub-eligible")
	before := f.tokenCount(t)
	state := f.start(t, true, "sub-eligible")
	if w := f.callback(t, state); w.Code != http.StatusFound || w.Header().Get("Location") != "/admin/#/" {
		t.Fatalf("admin callback status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
	if item := service.AllService.OauthService.GetOauthCache(state); item == nil || item.UserId != eligible.Id {
		t.Fatalf("admin callback cache=%+v", item)
	}
	f.requireToken(t, true, state, eligible.Id, before)
	state = f.start(t, false, "sub-eligible")
	if w := f.callback(t, state); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "OauthSuccess") {
		t.Fatalf("native callback status=%d body=%s", w.Code, w.Body.String())
	}
	f.requireToken(t, false, state, eligible.Id, before+1)

	ineligible := []*model.User{
		f.memberB, f.globalAdmin,
		f.createUser("oauth-global-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE),
		f.createUser("oauth-global-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE),
		f.createUser("oauth-org0", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE),
		f.createUser("oauth-empty-role", model.RoleSelfService, f.orgA.Id, "", model.COMMON_STATUS_ENABLE),
		f.createUser("oauth-invalid-role", model.RoleSelfService, f.orgA.Id, "bad_role", model.COMMON_STATUS_ENABLE),
		f.createUser("oauth-disabled-user", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED),
	}
	for i, user := range ineligible {
		subject := fmt.Sprintf("sub-reject-%d", i)
		f.third(t, user, subject)
		before = f.tokenCount(t)
		state = f.start(t, true, subject)
		w := f.callback(t, state)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, service.ErrOauthLoginDenied.Error()) ||
			strings.Contains(body, user.Username) || w.Header().Get("Location") != "" {
			t.Fatalf("case %d callback status=%d location=%q body=%s", i, w.Code, w.Header().Get("Location"), body)
		}
		if item := service.AllService.OauthService.GetOauthCache(state); item == nil || item.UserId != 0 {
			t.Fatalf("case %d callback cache=%+v", i, item)
		}
		if f.tokenCount(t) != before {
			t.Fatalf("case %d issued token", i)
		}
		service.AllService.OauthService.DeleteOauthCache(state)
	}

	disabledOrg := f.createUser("oauth-disabled-org", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	f.third(t, disabledOrg, "sub-disabled-org")
	f.setOrgStatus(f.orgA.Id, model.OrganizationStatusDisabled)
	before = f.tokenCount(t)
	state = f.start(t, true, "sub-disabled-org")
	w := f.callback(t, state)
	f.setOrgStatus(f.orgA.Id, model.OrganizationStatusEnabled)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), service.ErrOauthLoginDenied.Error()) {
		t.Fatalf("disabled-org callback status=%d body=%s", w.Code, w.Body.String())
	}
	if item := service.AllService.OauthService.GetOauthCache(state); item == nil || item.UserId != 0 {
		t.Fatalf("disabled-org callback cache=%+v", item)
	}
	if f.tokenCount(t) != before {
		t.Fatal("disabled-org callback issued token")
	}
	service.AllService.OauthService.DeleteOauthCache(state)
}

func TestOrgOAuthCompletionDefenseInDepthFlagOn(t *testing.T) {
	f := newOrgOAuthFixture(t, true)
	ineligible := []*model.User{
		f.memberB, f.globalAdmin,
		f.createUser("oauth-c-org0", model.RoleSelfService, 0, "", model.COMMON_STATUS_ENABLE),
		f.createUser("oauth-c-invalid", model.RoleSelfService, f.orgA.Id, "bad_role", model.COMMON_STATUS_ENABLE),
		f.createUser("oauth-c-disabled", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED),
	}
	for i, user := range ineligible {
		for _, admin := range []bool{true, false} {
			state := fmt.Sprintf("org-oauth-pending-fail-%d-%t", i, admin)
			service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{UserId: user.Id, Action: service.OauthActionTypeLogin}, 0)
			f.requireFailure(t, admin, state, f.tokenCount(t), user)
		}
	}
	changes := []struct {
		name    string
		mutate  func(*model.User) error
		restore func()
	}{
		{"moved organization", func(u *model.User) error {
			return f.db.Model(&model.User{}).Where("id = ?", u.Id).Update("organization_id", f.orgB.Id).Error
		}, nil},
		{"invalid role", func(u *model.User) error {
			return f.db.Model(&model.User{}).Where("id = ?", u.Id).Update("org_role", "").Error
		}, nil},
		{"disabled user", func(u *model.User) error {
			return f.db.Model(&model.User{}).Where("id = ?", u.Id).Update("status", model.COMMON_STATUS_DISABLED).Error
		}, nil},
		{"disabled default organization", func(*model.User) error {
			f.setOrgStatus(f.orgA.Id, model.OrganizationStatusDisabled)
			return nil
		}, func() { f.setOrgStatus(f.orgA.Id, model.OrganizationStatusEnabled) }},
	}
	for i, tc := range changes {
		user := f.createUser(fmt.Sprintf("oauth-changed-%d", i), model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
		subject := fmt.Sprintf("sub-changed-%d", i)
		f.third(t, user, subject)
		before := f.tokenCount(t)
		state := f.start(t, true, subject)
		if w := f.callback(t, state); w.Code != http.StatusFound {
			t.Fatalf("%s callback status=%d", tc.name, w.Code)
		}
		if err := tc.mutate(user); err != nil {
			t.Fatal(err)
		}
		f.requireFailure(t, true, state, before, user)
		if tc.restore != nil {
			tc.restore()
		}
	}
}

func TestOrgOAuthBindFlagOn(t *testing.T) {
	f := newOrgOAuthFixture(t, true)
	token, sessionID := f.recent(t, f.tokens["member-a"])
	status, env, raw := f.request(token, http.MethodPost, "/api/admin/oauth/bind", fmt.Sprintf(`{"op":%q}`, f.op), nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("eligible bind start status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var start struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(env.Data, &start); err != nil || start.Code == "" {
		t.Fatalf("eligible bind start payload=%s err=%v", env.Data, err)
	}
	if item := service.AllService.OauthService.GetOauthCache(start.Code); item == nil ||
		item.Action != service.OauthActionTypeBind || item.UserId != f.memberA.Id || item.SourceSessionID != sessionID {
		t.Fatalf("eligible bind cache=%+v", item)
	}
	f.provider.setSubject("sub-bind-eligible")
	if w := f.callback(t, start.Code); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "BindSuccess") {
		t.Fatalf("eligible bind callback status=%d body=%s", w.Code, w.Body.String())
	}
	f.requireThird(t, f.memberA.Id, "sub-bind-eligible")

	for i, tc := range []struct {
		user  *model.User
		token string
	}{{f.memberB, f.tokens["member-b"]}, {f.globalAdmin, f.tokens["global-admin"]}} {
		token, sessionID = f.recent(t, tc.token)
		status, env, raw = f.request(token, http.MethodPost, "/api/admin/oauth/bind", fmt.Sprintf(`{"op":%q}`, f.op), nil)
		if status != http.StatusOK || env.Code == 0 || strings.Contains(raw, tc.user.Username) || string(env.Data) != "null" {
			t.Fatalf("case %d bind start status=%d code=%d raw=%s", i, status, env.Code, raw)
		}
		subject := fmt.Sprintf("sub-bind-denied-%d", i)
		f.provider.setSubject(subject)
		state := fmt.Sprintf("bind-denied-%d", i)
		service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{Action: service.OauthActionTypeBind, Op: f.op, UserId: tc.user.Id, SourceSessionID: sessionID}, 0)
		if w := f.callback(t, state); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "BindFail") {
			t.Fatalf("case %d bind callback status=%d body=%s", i, w.Code, w.Body.String())
		}
		var count int64
		if err := f.db.Model(&model.UserThird{}).Where("op = ? AND open_id = ?", f.op, subject).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("case %d bind stored third count=%d err=%v", i, count, err)
		}
	}

	pending := f.createUser("oauth-pending", model.RoleSelfService, f.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	f.grantToken(pending, "pending-token")
	pendingToken, _ := f.recent(t, "pending-token")
	const pendingState = "pending-bind-eligible"
	service.AllService.OauthService.SetOauthCache(pendingState, &service.OauthCacheItem{Action: service.OauthActionTypeLogin, Op: f.op, OpenId: "sub-pending-eligible", DeviceType: "webadmin"}, 0)
	status, env, raw = f.request(pendingToken, http.MethodPost, "/api/admin/oauth/bindConfirm", `{"code":"`+pendingState+`"}`, nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("eligible bindConfirm status=%d code=%d raw=%s", status, env.Code, raw)
	}
	f.requireThird(t, pending.Id, "sub-pending-eligible")
	f.requireToken(t, true, pendingState, pending.Id, f.tokenCount(t))

	token, _ = f.recent(t, f.tokens["member-b"])
	const deniedPending = "pending-bind-denied"
	service.AllService.OauthService.SetOauthCache(deniedPending, &service.OauthCacheItem{Action: service.OauthActionTypeLogin, Op: f.op, OpenId: "sub-pending-denied"}, 0)
	status, env, raw = f.request(token, http.MethodPost, "/api/admin/oauth/bindConfirm", `{"code":"`+deniedPending+`"}`, nil)
	if status != http.StatusOK || env.Code == 0 || strings.Contains(raw, f.memberB.Username) {
		t.Fatalf("ineligible bindConfirm status=%d code=%d raw=%s", status, env.Code, raw)
	}
	if item := service.AllService.OauthService.GetOauthCache(deniedPending); item == nil || item.UserId != 0 {
		t.Fatalf("ineligible bindConfirm cache=%+v", item)
	}
	var count int64
	if err := f.db.Model(&model.UserThird{}).Where("op = ? AND open_id = ?", f.op, "sub-pending-denied").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("ineligible bindConfirm stored third count=%d err=%v", count, err)
	}
}

func TestOrgOAuthExistingBindingFlagOffLegacy(t *testing.T) {
	f := newOrgOAuthFixture(t, false)
	f.third(t, f.globalAdmin, "legacy-staff")
	before := f.tokenCount(t)
	state := f.start(t, true, "legacy-staff")
	if w := f.callback(t, state); w.Code != http.StatusFound || w.Header().Get("Location") != "/admin/#/" {
		t.Fatalf("legacy admin callback status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
	f.requireToken(t, true, state, f.globalAdmin.Id, before)
	f.third(t, f.memberB, "legacy-foreign")
	before = f.tokenCount(t)
	state = f.start(t, false, "legacy-foreign")
	if w := f.callback(t, state); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "OauthSuccess") {
		t.Fatalf("legacy native callback status=%d body=%s", w.Code, w.Body.String())
	}
	f.requireToken(t, false, state, f.memberB.Id, before)
}
