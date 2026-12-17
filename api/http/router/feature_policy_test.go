package router

import (
	"log/slog"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// gatedProbe is one representative existing route per gated feature. It is the
// profile-off preservation and Free-tier denial surface for the policy table.
// native marks routes of the native client API, which keep their own error
// shape instead of the admin envelope.
type gatedProbe struct {
	feature string
	method  string
	path    string
	native  bool
}

var gatedProbes = []gatedProbe{
	{model.LicenseFeatureSSO, http.MethodGet, "/api/admin/oauth/list", false},
	{model.LicenseFeatureAudit, http.MethodGet, "/api/admin/audit_conn/list", false},
	{model.LicenseFeatureAudit, http.MethodGet, "/api/admin/audit_file/list", false},
	{model.LicenseFeatureWebClient, http.MethodGet, "/webclient-config/index.js", false},
	{model.LicenseFeatureWebClient, http.MethodPost, "/api/shared-peer", true},
	{model.LicenseFeatureCustomClientBuilder, http.MethodGet, "/api/admin/custom_build/list", false},
	{model.LicenseFeatureCustomClientBuilder, http.MethodGet, "/api/admin/custom_preset/list", false},
	{model.LicenseFeatureCustomClientBuilder, http.MethodGet, "/api/admin/github_build_config/get", false},
	{model.LicenseFeatureAddressBook, http.MethodGet, "/api/admin/address_book_collection/list", false},
	{model.LicenseFeatureAddressBook, http.MethodGet, "/api/admin/address_book_collection_rule/list", false},
	{model.LicenseFeatureAddressBook, http.MethodGet, "/api/admin/my/address_book_collection/list", false},
	{model.LicenseFeatureAddressBook, http.MethodGet, "/api/admin/my/address_book_collection_rule/list", false},
	{model.LicenseFeatureDeviceGroups, http.MethodGet, "/api/admin/group/list", false},
	{model.LicenseFeatureDeviceGroups, http.MethodGet, "/api/admin/device_group/list", false},
	{model.LicenseFeatureAPITokens, http.MethodGet, "/api/admin/user_token/list", false},
	{model.LicenseFeatureMultiUser, http.MethodGet, "/api/admin/user/list", false},
}

// loginEntryProbe is a sign-in route that must stay reachable at every
// profile/license state, including an SSO-only deployment.
type loginEntryProbe struct {
	method string
	path   string
}

var loginEntryProbes = []loginEntryProbe{
	{http.MethodGet, "/api/oidc/auth-query"},
	{http.MethodGet, "/api/admin/oidc/auth-query"},
	{http.MethodGet, "/api/oauth/msg"},
	{http.MethodGet, "/api/admin/oauth/info"},
}

func TestFeatureGatePolicyIsBounded(t *testing.T) {
	seen := map[string]bool{}
	for _, gate := range FeatureGatePolicy {
		if !model.IsKnownLicenseFeature(gate.Feature) {
			t.Fatalf("policy feature %q is not in the L2-A vocabulary", gate.Feature)
		}
		if seen[gate.Feature] {
			t.Fatalf("policy feature %q is listed twice", gate.Feature)
		}
		seen[gate.Feature] = true
		if len(gate.RouteGroups) == 0 {
			t.Fatalf("policy feature %q documents no route group", gate.Feature)
		}
	}
	// Every feature with a gated route group must be in the table.
	for _, probe := range gatedProbes {
		if !seen[probe.feature] {
			t.Fatalf("gated feature %q is missing from FeatureGatePolicy", probe.feature)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("featureGuard accepted an unknown feature")
		}
	}()
	featureGuard("not_a_feature")
}

// TestGatedRoutesRespectProfile runs the real route tree: with the profile off
// every gated route is preserved, and with commercial mode on and no license
// every gated route is rejected with the distinct feature envelope while the
// never-gated admin console, license management and login entry stay
// reachable.
func TestGatedRoutesRespectProfile(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Chdir("../..")

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.License{}, &model.LicenseActivation{},
		&model.LoginLog{}, &model.MFAChallenge{}); err != nil {
		t.Fatal(err)
	}

	previousServices := service.AllService
	previousDB, previousConfig, previousLogger, previousJwt := service.DB, service.Config, service.Logger, service.Jwt
	previousGlobalDB, previousGlobalConfig := global.DB, global.Config
	previousLocalizer, previousGlobalLogger := global.Localizer, global.Logger
	t.Cleanup(func() {
		service.AllService = previousServices
		service.DB, service.Config, service.Logger, service.Jwt = previousDB, previousConfig, previousLogger, previousJwt
		global.DB, global.Config = previousGlobalDB, previousGlobalConfig
		global.Localizer, global.Logger = previousLocalizer, previousGlobalLogger
	})

	logBuf := &strings.Builder{}
	logger := slog.New(slog.NewTextHandler(logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	global.Config = config.Config{Lang: "en"}
	global.Config.App.WebClient = 1
	global.Config.Gin.ResourcesPath = t.TempDir()
	global.DB = db
	global.Logger = logger
	bundle := i18n.NewBundle(language.English)
	global.Localizer = func(lang string) *i18n.Localizer { return i18n.NewLocalizer(bundle, lang) }
	global.ApiInitValidator()

	licenseService := &service.LicenseService{}
	service.DB = db
	service.Config = &global.Config
	service.Logger = logger
	service.Jwt = jwt.NewJwt("feature-policy-test-key", time.Hour)
	service.AllService = &service.Service{
		UserService: &service.UserService{}, LicenseService: licenseService,
		PeerService: &service.PeerService{}, AddressBookService: &service.AddressBookService{},
		OauthService: &service.OauthService{},
	}

	isAdmin := true
	admin := &model.User{Username: "admin", Status: model.COMMON_STATUS_ENABLE, IsAdmin: &isAdmin}
	if err := db.Create(admin).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserToken{UserId: admin.Id, Token: "admin-token", ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
		t.Fatal(err)
	}

	g := gin.New()
	g.Use(gin.Recovery())
	WebInit(g)
	Init(g)
	ApiInit(g)

	request := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = "203.0.113.9:1234"
		if strings.HasPrefix(path, "/api/admin/") {
			req.Header.Set("api-token", "admin-token")
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}
	envelopeCode := func(w *httptest.ResponseRecorder) (int, string, bool) {
		var envelope struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			return 0, "", false
		}
		return envelope.Code, envelope.Message, true
	}

	// Profile off: every gated route behaves as before (never the license
	// rejection, whatever the handler does on this minimal database).
	for _, probe := range gatedProbes {
		w := request(probe.method, probe.path)
		if code, _, ok := envelopeCode(w); ok && code == 402 {
			t.Fatalf("profile off rejected %s %s: %s", probe.method, probe.path, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "feature not included") {
			t.Fatalf("profile off rejected %s %s: %s", probe.method, probe.path, w.Body.String())
		}
	}

	if err := licenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatal(err)
	}

	// Never gated: license management and the console's own account routes.
	for _, path := range []string{"/api/admin/license/status", "/api/admin/user/current"} {
		if code, _, ok := envelopeCode(request(http.MethodGet, path)); ok && code == 402 {
			t.Fatalf("%s was feature gated", path)
		}
	}
	// Login entry is never gated either: an SSO-only deployment has no other
	// way in.
	for _, probe := range loginEntryProbes {
		w := request(probe.method, probe.path)
		if code, _, ok := envelopeCode(w); ok && code == 402 {
			t.Fatalf("login entry %s %s was feature gated: %s", probe.method, probe.path, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "feature not included") {
			t.Fatalf("login entry %s %s was feature gated: %s", probe.method, probe.path, w.Body.String())
		}
	}
	// Public capability URLs stay usable without the builder feature: an
	// already-issued link must keep downloading after a downgrade.
	for _, path := range []string{
		"/api/admin/custom_build/public/detailByKey/not-a-key",
		"/api/admin/custom_build/public/download/not-a-key",
	} {
		if code, _, ok := envelopeCode(request(http.MethodGet, path)); ok && code == 402 {
			t.Fatalf("capability URL %s was feature gated", path)
		}
	}

	// Profile on without a license: the Free tier rejects every gated route
	// with the distinct code and message. Native routes keep their own shape.
	for _, probe := range gatedProbes {
		w := request(probe.method, probe.path)
		if probe.native {
			var native struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &native); err != nil {
				t.Fatalf("%s %s: invalid native error: %s", probe.method, probe.path, w.Body.String())
			}
			if native.Error != "feature not included in the current license" {
				t.Fatalf("%s %s: native error = %q", probe.method, probe.path, native.Error)
			}
			if w.Code == http.StatusOK {
				t.Fatalf("%s %s: native rejection used HTTP 200", probe.method, probe.path)
			}
			continue
		}
		code, message, ok := envelopeCode(w)
		if !ok {
			t.Fatalf("%s %s: no envelope: %s", probe.method, probe.path, w.Body.String())
		}
		if code != 402 {
			t.Fatalf("%s %s: code = %d, want 402 (%s)", probe.method, probe.path, code, message)
		}
		if message != "feature not included in the current license" {
			t.Fatalf("%s %s: message = %q", probe.method, probe.path, message)
		}
	}

	// /api/server-config checks the web_client feature only after
	// authentication: an unauthenticated Free request is an auth failure,
	// never a license rejection.
	if w := request(http.MethodPost, "/api/server-config"); w.Code != http.StatusUnauthorized ||
		strings.Contains(w.Body.String(), "feature not included") {
		t.Fatalf("unauthenticated /api/server-config = %d %s, want 401 Unauthorized", w.Code, w.Body.String())
	}

	// SSO-only deployment on the Free tier: password login is disabled (so
	// SSO is the only entry), yet both admin and native OIDC sign-in complete,
	// and the status warns that SSO remains the entry.
	global.Config.App.DisablePwdLogin = true
	t.Cleanup(func() { global.Config.App.DisablePwdLogin = false })
	warned := false
	for _, warning := range licenseService.Status().Warnings {
		if warning.Code == "sso_login_entry" {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("status did not warn about the SSO login entry: %+v", licenseService.Status().Warnings)
	}
	for _, tc := range []struct {
		path   string
		native bool
	}{
		{"/api/admin/oidc/auth-query", false},
		{"/api/oidc/auth-query", true},
	} {
		state := "sso-only-" + map[bool]string{true: "native", false: "admin"}[tc.native]
		service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
			UserId: admin.Id, Action: service.OauthActionTypeLogin,
		}, 0)
		w := request(http.MethodGet, tc.path+"?code="+state)
		if code, _, ok := envelopeCode(w); ok && code == 402 {
			t.Fatalf("SSO-only login %s was feature gated: %s", tc.path, w.Body.String())
		}
		if tc.native {
			var res struct {
				AccessToken string `json:"access_token"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.AccessToken == "" {
				t.Fatalf("SSO-only native login %s failed: %s (%v)", tc.path, w.Body.String(), err)
			}
		} else {
			var res struct {
				Code int `json:"code"`
				Data struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Code != 0 || res.Data.Token == "" {
				t.Fatalf("SSO-only admin login %s failed: %s (%v)", tc.path, w.Body.String(), err)
			}
		}
	}

	// A Pro license granting every feature restores every gated route.
	payload := model.LicensePayload{
		Version: service.LicenseArtifactVersion, LicenseId: "lic-router-gates",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "install-1"},
		Features:      model.LicenseFeatureIDs(),
		Quotas:        map[string]uint64{},
		IssuedAt:      time.Now().Add(-time.Hour).Unix(),
		NotBefore:     time.Now().Add(-time.Hour).Unix(),
		ExpiresAt:     time.Now().Add(24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	}
	applyTestLicense(t, licenseService, payload)
	for _, probe := range gatedProbes {
		w := request(probe.method, probe.path)
		if code, _, ok := envelopeCode(w); ok && code == 402 {
			t.Fatalf("Pro license still rejected %s %s: %s", probe.method, probe.path, w.Body.String())
		}
	}

	// The log holds only bounded metadata: no artifact, signature or key.
	logs := logBuf.String()
	for _, secret := range []string{"lic-router-gates", "payload", "signature"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("log leaked %q: %s", secret, logs)
		}
	}
}

// applyTestLicense signs payload with a locally generated key and configures
// the license service to verify it.
func applyTestLicense(t *testing.T, licenseService *service.LicenseService, payload model.LicensePayload) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	service.Config.License.PublicKeys = base64.StdEncoding.EncodeToString(pub)
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	artifact := `{"payload":` + string(payloadBytes) + `,"signature":"` +
		base64.StdEncoding.EncodeToString(ed25519.Sign(priv, payloadBytes)) + `"}`
	if err := licenseService.Import(artifact); err != nil {
		t.Fatalf("import test license: %v", err)
	}
}
