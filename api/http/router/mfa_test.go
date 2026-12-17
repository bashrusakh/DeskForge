package router

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/pquerna/otp/totp"
	"golang.org/x/text/language"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/api"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/lib/logger"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func TestAccountMFALoginRoutes(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testAccountMFALoginRoutes(t, sqlite.Open(filepath.Join(t.TempDir(), "mfa.sqlite")+"?_journal_mode=WAL&_busy_timeout=5000"))
	})
	for _, tc := range []struct {
		name string
		env  string
		open func(string) gorm.Dialector
	}{
		{"mysql", "DESKFORGE_TEST_MYSQL_DSN", func(dsn string) gorm.Dialector {
			return mysql.New(mysql.Config{DSN: dsn, DefaultStringSize: 256})
		}},
		{"postgresql", "DESKFORGE_TEST_POSTGRES_DSN", postgres.Open},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if dsn == "" {
				t.Skip("external test database not configured")
			}
			testAccountMFALoginRoutes(t, tc.open(dsn))
		})
	}
}

func testAccountMFALoginRoutes(t *testing.T, dialector gorm.Dialector) {
	t.Helper()
	t.Setenv("SECRET_ENCRYPTION_KEY", "mfa-route-test-key")
	db, err := gorm.Open(dialector, &gorm.Config{
		DisableForeignKeyConstraintWhenMigrating: true,
		Logger:                                  gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = sqlDB.Close() })
	tables, err := db.Migrator().GetTables()
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 0 {
		t.Fatal("MFA fixture requires a disposable empty database")
	}
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.LoginLog{}, &model.MFAChallenge{}, &model.Oauth{}, &model.UserThird{}, &model.AddressBook{}); err != nil {
		t.Fatal(err)
	}
	oldDB, oldServices, oldConfig, oldJWT := service.DB, service.AllService, service.Config, service.Jwt
	oldServiceLogger := service.Logger
	oldGlobalConfig, oldGlobalJWT := global.Config, global.Jwt
	oldLimiter, oldLogger, oldLocalizer, oldValidator := global.LoginLimiter, global.Logger, global.Localizer, global.Validator.ValidStruct
	t.Cleanup(func() {
		service.DB, service.AllService, service.Config, service.Jwt = oldDB, oldServices, oldConfig, oldJWT
		service.Logger = oldServiceLogger
		global.Config, global.Jwt = oldGlobalConfig, oldGlobalJWT
		global.LoginLimiter, global.Logger, global.Localizer, global.Validator.ValidStruct = oldLimiter, oldLogger, oldLocalizer, oldValidator
	})
	global.Config = config.Config{App: config.App{TokenExpire: time.Hour}}
	global.Jwt = jwt.NewJwt("route-test-jwt", time.Hour)
	global.Logger = logger.Discard()
	service.Logger = global.Logger
	global.Config.Rustdesk.ApiServer = "http://deskforge.test"
	global.Config.Rustdesk.IdServer = "id.deskforge.test"
	global.Config.Rustdesk.Key = "fixture-public-key"
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: 10, BanThreshold: 20})
	global.Validator.ValidStruct = func(*gin.Context, interface{}) []string { return nil }
	bundle := i18n.NewBundle(language.English)
	if err := bundle.AddMessages(language.English, &i18n.Message{ID: "NeedLogin", Other: "Need login"}, &i18n.Message{ID: "OauthExpired", Other: "OAuth expired"}, &i18n.Message{ID: "MFATemporarilyBlocked", Other: "MFA temporarily blocked"}, &i18n.Message{ID: "PwdLoginDisabled", Other: "Password login disabled"}); err != nil {
		t.Fatal(err)
	}
	global.Localizer = func(string) *i18n.Localizer { return i18n.NewLocalizer(bundle, "en") }
	service.DB, service.Config, service.Jwt = db, &global.Config, global.Jwt
	service.AllService = &service.Service{UserService: &service.UserService{}, OauthService: &service.OauthService{}, AddressBookService: &service.AddressBookService{}}

	key, err := totp.Generate(totp.GenerateOpts{Issuer: "DeskForge", AccountName: "test"})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := utils.EncryptSecret(key.Secret())
	if err != nil {
		t.Fatal(err)
	}
	password, err := utils.EncryptPassword("valid-password")
	if err != nil {
		t.Fatal(err)
	}
	var codes, hashes []string
	for _, ch := range []string{"a", "b", "c", "d", "e"} {
		code := strings.Repeat(ch, 32)
		digest := sha256.Sum256([]byte(code))
		codes = append(codes, code)
		hashes = append(hashes, hex.EncodeToString(digest[:]))
	}
	isAdmin := true
	u := &model.User{Username: "test", Password: password, IsAdmin: &isAdmin,
		Status: model.COMMON_STATUS_ENABLE, MFASecret: seed, MFARecovery: strings.Join(hashes, ",")}
	if err := db.Create(u).Error; err != nil {
		t.Fatal(err)
	}

	issuer := newMFAOIDCProvider(t)
	pkce := true
	if err := db.Create(&model.Oauth{Op: "mfa-oidc", OauthType: model.OauthTypeOidc, Issuer: issuer.URL, ClientId: "mfa-client", ClientSecret: "mfa-client-secret", PkceEnable: &pkce, PkceMethod: model.PKCEMethodS256}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.AllService.OauthService.BindOauthUser(u.Id, &model.OauthUser{OpenId: "mfa-subject"}, "mfa-oidc"); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	templates := template.Must(template.New("oauth_success.html").Parse("{{.message}}"))
	template.Must(templates.New("oauth_fail.html").Parse("{{.message}}"))
	r.SetHTMLTemplate(templates)
	LoginBind(r.Group("/api/admin"))
	r.POST("/api/login", (&api.Login{}).Login)
	r.GET("/api/oidc/auth-query", (&api.Oauth{}).OidcAuthQuery)
	r.POST("/api/oidc/auth", (&api.Oauth{}).OidcAuth)
	r.GET("/api/oidc/callback", (&api.Oauth{}).OauthCallback)
	r.POST("/api/currentUser", middleware.RustAuth(), (&api.User{}).Info)
	WebClientRoutes(r.Group("/api"))
	authenticated := r.Group("/api/admin")
	authenticated.Use(middleware.BackendUserAuth())
	OauthBind(authenticated)
	UserBind(authenticated)
	r.GET("/protected", middleware.BackendUserAuth(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	request := func(method, path, body string) map[string]interface{} {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		var result map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, w.Body.String())
		}
		return result
	}
	checkProtected := func(token string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/protected", nil)
		req.Header.Set("api-token", token)
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("protected status %d, want %d", w.Code, want)
		}
		if want == http.StatusOK && !strings.Contains(w.Body.String(), "\"code\":403") {
			t.Fatal("challenge authorized")
		}
	}

	checkNativeEndpoints := func(token string, want int) {
		t.Helper()
		for _, path := range []string{"/api/currentUser", "/api/server-config"} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			r.ServeHTTP(w, req)
			if w.Code != want {
				t.Fatalf("%s status %d, want %d", path, w.Code, want)
			}
			if want != http.StatusOK {
				continue
			}
			var result map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if path == "/api/currentUser" {
				if result["name"] != u.Username {
					t.Fatal("native current-user returned the wrong identity")
				}
			} else {
				data, _ := result["data"].(map[string]interface{})
				if result["code"] != float64(0) || data["id_server"] != global.Config.Rustdesk.IdServer || data["key"] != global.Config.Rustdesk.Key {
					t.Fatal("WebClient did not receive authenticated server configuration")
				}
			}
		}
	}

	for i, entry := range []struct {
		path   string
		native bool
		oidc   bool
	}{
		{"/api/admin/login", false, false},
		{"/api/login", true, false},
		{"/api/admin/oidc/auth-query", false, true},
		{"/api/oidc/auth-query", true, true},
	} {
		var first map[string]interface{}
		if entry.oidc {
			// Run the actual start, provider authorization, callback and polling
			// handlers; never seed a completed authorization state.
			start := request(http.MethodPost, strings.TrimSuffix(entry.path, "/auth-query")+"/auth", `{"op":"mfa-oidc"}`)
			if !entry.native {
				start, _ = start["data"].(map[string]interface{})
			}
			state, _ := start["code"].(string)
			authorizationURL, _ := start["url"].(string)
			if state == "" || !strings.HasPrefix(authorizationURL, issuer.URL+"/authorize?") {
				t.Fatal("OIDC start did not return the provider authorization URL")
			}
			poll := entry.path + "?code=" + url.QueryEscape(state)
			if pending := request(http.MethodGet, poll, ""); pending["access_token"] != nil || pending["secret"] != nil || pending["data"] != nil {
				t.Fatal("unfinished provider authorization returned credentials")
			}
			client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := client.Get(authorizationURL)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			callback, err := resp.Location()
			if err != nil || resp.StatusCode != http.StatusFound || callback.Host != "deskforge.test" || callback.Path != "/api/oidc/callback" || callback.Query().Get("state") != state {
				t.Fatal("test provider returned an invalid callback")
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, callback.RequestURI(), nil))
			if entry.native {
				if w.Code != http.StatusOK || w.Body.String() != "OauthSuccess" {
					t.Fatalf("native provider callback failed: %d %s", w.Code, w.Body.String())
				}
			} else if w.Code != http.StatusFound || w.Header().Get("Location") != "/admin/#/" {
				t.Fatalf("admin provider callback failed: %d %s", w.Code, w.Body.String())
			}
			first = request(http.MethodGet, poll, "")
			if replay := request(http.MethodGet, entry.path+"?code="+state, ""); replay["access_token"] != nil || replay["secret"] != nil || replay["data"] != nil {
				t.Fatalf("OIDC state was reusable: %v", replay)
			}
		} else {
			first = request(http.MethodPost, entry.path, `{"username":"test","password":"valid-password","type":"account"}`)
		}
		var challenge string
		if entry.native {
			if first["type"] != "email_check" || first["tfa_type"] != "tfa_check" || first["access_token"] != "" {
				t.Fatalf("native first factor returned wrong response: %v", first)
			}
			challenge, _ = first["secret"].(string)
		} else {
			data, _ := first["data"].(map[string]interface{})
			if data["mfa_required"] != true || data["token"] != nil {
				t.Fatalf("web first factor returned wrong response: %v", first)
			}
			challenge, _ = data["challenge"].(string)
		}
		if challenge == "" {
			t.Fatal("missing challenge")
		}
		var count int64
		if err := db.Model(&model.UserToken{}).Count(&count).Error; err != nil || count != int64(i) {
			t.Fatalf("token issued before second factor: count=%d, err=%v", count, err)
		}
		checkProtected(challenge, http.StatusOK)
		checkNativeEndpoints(challenge, http.StatusUnauthorized)

		var token string
		if entry.native {
			payload, _ := json.Marshal(map[string]string{"type": "email_code", "secret": challenge, "tfaCode": codes[i]})
			result := request(http.MethodPost, "/api/login", string(payload))
			token, _ = result["access_token"].(string)
		} else {
			payload, _ := json.Marshal(map[string]string{"challenge": challenge, "code": codes[i]})
			result := request(http.MethodPost, "/api/admin/login/2fa", string(payload))
			data, _ := result["data"].(map[string]interface{})
			token, _ = data["token"].(string)
		}
		if token == "" {
			t.Fatalf("second factor did not issue token for %s", entry.path)
		}
		checkProtected(token, http.StatusNoContent)
		checkNativeEndpoints(token, http.StatusOK)
	}

	// Race web and native completion on separate database connections.
	first := request(http.MethodPost, "/api/admin/login", `{"username":"test","password":"valid-password","type":"account"}`)
	data, _ := first["data"].(map[string]interface{})
	challenge, _ := data["challenge"].(string)
	if challenge == "" {
		t.Fatal("missing concurrent challenge")
	}
	web, _ := json.Marshal(map[string]string{"challenge": challenge, "code": codes[4]})
	native, _ := json.Marshal(map[string]string{"type": "email_code", "secret": challenge, "tfaCode": codes[4]})
	start := make(chan struct{})
	results := make(chan string, 2)
	var wg sync.WaitGroup
	for _, entry := range []struct {
		path string
		body []byte
	}{
		{"/api/admin/login/2fa", web},
		{"/api/login", native},
	} {
		wg.Add(1)
		go func(path string, body []byte) {
			defer wg.Done()
			<-start
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
			var result map[string]interface{}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Errorf("completion response: %v", err)
				results <- ""
				return
			}
			token, _ := result["access_token"].(string)
			if d, ok := result["data"].(map[string]interface{}); ok {
				token, _ = d["token"].(string)
			}
			if token == "" && result["error"] == nil && result["code"] == nil {
				t.Errorf("completion returned neither session nor error")
			}
			results <- token
		}(entry.path, entry.body)
	}
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for token := range results {
		if token != "" {
			successes++
			checkProtected(token, http.StatusNoContent)
		}
	}
	var count int64
	if err := db.Model(&model.UserToken{}).Count(&count).Error; err != nil || successes != 1 || count != 5 {
		t.Fatalf("concurrent completion: successes=%d sessions=%d err=%v", successes, count, err)
	}

	// A temporary account lock must be distinguishable after valid first
	// factor authentication, without issuing a new challenge or token.
	first = request(http.MethodPost, "/api/admin/login", `{"username":"test","password":"valid-password","type":"account"}`)
	data, _ = first["data"].(map[string]interface{})
	challenge, _ = data["challenge"].(string)
	if challenge == "" {
		t.Fatal("missing challenge for blocked completion")
	}
	// Missing or whitespace-only codes must not consume account attempts.
	for _, body := range []string{
		`{"challenge":"` + challenge + `"}`,
		`{"challenge":"` + challenge + `","code":"   "}`,
		`{"code":"123456"}`,
	} {
		result := request(http.MethodPost, "/api/admin/login/2fa", body)
		if result["message"] != "Invalid verification" {
			t.Fatalf("malformed MFA response: %v", result)
		}
	}
	var current model.User
	if err := db.First(&current, u.Id).Error; err != nil || current.MFAFailures != 0 {
		t.Fatalf("malformed MFA consumed an attempt: %v, %d", err, current.MFAFailures)
	}
	if err := db.Model(u).Update("mfa_blocked_until", time.Now().Add(time.Minute).Unix()).Error; err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		path string
		body string
		key  string
	}{
		{"/api/admin/login", `{"username":"test","password":"valid-password","type":"account"}`, "message"},
		{"/api/login", `{"username":"test","password":"valid-password","type":"account"}`, "error"},
		{"/api/admin/login/2fa", `{"challenge":"` + challenge + `","code":"123456"}`, "message"},
		{"/api/login", `{"type":"email_code","secret":"` + challenge + `","tfaCode":"123456"}`, "error"},
	} {
		result := request(http.MethodPost, entry.path, entry.body)
		if result[entry.key] != "MFA temporarily blocked" || result["data"] != nil || result["secret"] != nil || result["access_token"] != nil {
			t.Fatalf("blocked login response for %s: %v", entry.path, result)
		}
	}
	for _, path := range []string{"/api/admin/oidc/auth-query", "/api/oidc/auth-query"} {
		state := "blocked-" + path
		service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
			UserId: u.Id, Action: service.OauthActionTypeLogin,
		}, 0)
		result := request(http.MethodGet, path+"?code="+state, "")
		if strings.HasPrefix(path, "/api/admin/") {
			if result["code"] != float64(http.StatusLocked) || result["message"] != "MFA temporarily blocked" {
				t.Fatalf("blocked admin OIDC response: %v", result)
			}
		} else if result["error"] != "MFA temporarily blocked" {
			t.Fatalf("blocked native OIDC response: %v", result)
		}
		if result["access_token"] != nil || result["data"] != nil {
			t.Fatalf("blocked OIDC issued credentials: %v", result)
		}
	}
	if err := db.Model(&model.UserToken{}).Count(&count).Error; err != nil || count != 5 {
		t.Fatalf("blocked login issued a session: %d, %v", count, err)
	}

	// Exercise actual authenticated Web SSO approval, not just seeded
	// completed states. A stale/legacy session must not gain fresh MFA rights.
	global.Config.App.WebSso = true
	plain := &model.User{Username: "delegated", Password: password, IsAdmin: &isAdmin, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(plain).Error; err != nil {
		t.Fatal(err)
	}
	os := service.AllService.OauthService
	for _, stamp := range []int64{0, time.Now().Add(-time.Hour).Unix(), time.Now().Unix()} {
		sourceToken, _, err := service.AllService.UserService.BeginLogin(plain, &model.LoginLog{})
		if err != nil || sourceToken == nil {
			t.Fatalf("source login: %v", err)
		}
		if err := db.Model(sourceToken).Update("authenticated_at", stamp).Error; err != nil {
			t.Fatal(err)
		}
		start := request(http.MethodPost, "/api/oidc/auth", `{"op":"webauth"}`)
		state, _ := start["code"].(string)
		if state == "" {
			t.Fatal("missing Web SSO state")
		}
		defer os.DeleteOauthCache(state)
		approve := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/admin/oauth/confirm", strings.NewReader(`{"code":"`+state+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("api-token", sourceToken.Token)
		r.ServeHTTP(approve, req)
		var approved map[string]interface{}
		if err := json.Unmarshal(approve.Body.Bytes(), &approved); err != nil || approved["code"] != float64(0) {
			t.Fatal("Web SSO approval failed")
		}
		result := request(http.MethodGet, "/api/oidc/auth-query?code="+state, "")
		token, _ := result["access_token"].(string)
		var delegated model.UserToken
		if token == "" || db.Where("token = ?", token).First(&delegated).Error != nil || delegated.AuthenticatedAt != stamp {
			t.Fatal("Web SSO changed source authentication time")
		}
		setup := httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/admin/user/2fa/setup", nil)
		req.Header.Set("api-token", token)
		r.ServeHTTP(setup, req)
		var denied map[string]interface{}
		if err := json.Unmarshal(setup.Body.Bytes(), &denied); err != nil {
			t.Fatal(err)
		}
		if (denied["code"] == float64(0)) != (stamp > time.Now().Add(-5*time.Minute).Unix()) {
			t.Fatal("Web SSO changed MFA enrollment eligibility")
		}
	}
	// A binding handoff also relies on the existing session. Exercise the
	// real database insert and authenticated route, and reject a second bind.
	if err := db.Create(&model.Oauth{Op: "test-provider", OauthType: model.OauthTypeOidc}).Error; err != nil {
		t.Fatal(err)
	}
	sourceToken, _, err := service.AllService.UserService.BeginLogin(plain, &model.LoginLog{})
	if err != nil || sourceToken == nil {
		t.Fatalf("source login: %v", err)
	}
	stamp := time.Now().Add(-time.Hour).Unix()
	if err := db.Model(sourceToken).Update("authenticated_at", stamp).Error; err != nil {
		t.Fatal(err)
	}
	const bindState = "test-provider-binding"
	os.SetOauthCache(bindState, &service.OauthCacheItem{
		Action: service.OauthActionTypeLogin, Op: "test-provider", OpenId: "verified-subject",
	}, 0)
	defer os.DeleteOauthCache(bindState)
	approveBinding := func(path string) map[string]interface{} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"code":"`+bindState+`","op":"test-provider"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("api-token", sourceToken.Token)
		r.ServeHTTP(w, req)
		var result map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := approveBinding("/api/admin/oauth/confirm"); result["code"] == float64(0) {
		t.Fatal("Web SSO approval accepted an independent provider state")
	}
	if result := approveBinding("/api/admin/oauth/bindConfirm"); result["code"] == float64(0) {
		t.Fatal("stale session bound a provider")
	}
	if result := approveBinding("/api/admin/oauth/bind"); result["message"] != service.ErrRecentLogin.Error() {
		t.Fatal("stale session could start provider binding")
	}
	stamp = time.Now().Unix()
	if err := db.Model(sourceToken).Update("authenticated_at", stamp).Error; err != nil {
		t.Fatal(err)
	}
	if result := approveBinding("/api/admin/oauth/bindConfirm"); result["code"] != float64(0) {
		t.Fatal("fresh provider binding failed")
	}
	if result := approveBinding("/api/admin/oauth/bindConfirm"); result["code"] == float64(0) {
		t.Fatal("binding state was reusable")
	}
	var bindings int64
	if err := db.Model(&model.UserThird{}).Where("op = ? AND open_id = ? AND user_id = ?", "test-provider", "verified-subject", plain.Id).Count(&bindings).Error; err != nil || bindings != 1 {
		t.Fatal("expected exactly one persisted binding")
	}
	result := request(http.MethodGet, "/api/oidc/auth-query?code="+bindState, "")
	token, _ := result["access_token"].(string)
	var bound model.UserToken
	if token == "" || db.Where("token = ?", token).First(&bound).Error != nil || bound.AuthenticatedAt != stamp {
		t.Fatal("provider binding changed original authentication time")
	}
	// A second independent handoff for the same provider identity cannot
	// attach it to any other account, even with a fresh authorizing session.
	if err := os.BindOauthUser(u.Id, &model.OauthUser{OpenId: "verified-subject"}, "test-provider"); err == nil {
		t.Fatal("duplicate provider identity accepted")
	}
	if err := db.Create(&model.UserThird{UserId: u.Id, Op: "test-provider", OauthUser: model.OauthUser{OpenId: "verified-subject"}}).Error; err == nil {
		t.Fatal("database uniqueness constraint missing")
	}
	// An approved SSO handoff must not survive revocation of its source.
	revocationStart := request(http.MethodPost, "/api/oidc/auth", `{"op":"webauth"}`)
	state, _ := revocationStart["code"].(string)
	if state == "" {
		t.Fatal("missing revocation test handoff")
	}
	defer os.DeleteOauthCache(state)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/admin/oauth/confirm", strings.NewReader(`{"code":"`+state+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("api-token", sourceToken.Token)
	r.ServeHTTP(w, req)
	var approved map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &approved); err != nil || approved["code"] != float64(0) {
		t.Fatal("approval failed")
	}
	if err := service.AllService.UserService.UpdatePassword(plain, "changed-password"); err != nil {
		t.Fatal(err)
	}
	if result := request(http.MethodGet, "/api/oidc/auth-query?code="+state, ""); result["access_token"] != nil || result["secret"] != nil {
		t.Fatal("revoked source session issued credentials")
	}

	// OIDC-only accounts must not create a first password using a stale token.
	oidcOnly := &model.User{Username: "oidc-only", IsAdmin: &isAdmin, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(oidcOnly).Error; err != nil {
		t.Fatal(err)
	}
	oidcToken, _, err := service.AllService.UserService.BeginLogin(oidcOnly, &model.LoginLog{})
	if err != nil || oidcToken == nil {
		t.Fatalf("OIDC-only login: %v", err)
	}
	changePassword := func() map[string]interface{} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/admin/user/changeCurPwd", strings.NewReader(`{"new_password":"new-local-password"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("api-token", oidcToken.Token)
		r.ServeHTTP(w, req)
		var result map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if err := db.Model(oidcToken).Update("authenticated_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
		t.Fatal(err)
	}
	if result := changePassword(); result["code"] == float64(0) || service.AllService.UserService.InfoById(oidcOnly.Id).Password != "" {
		t.Fatal("stale session created a local password")
	}
	if err := db.Model(oidcToken).Update("authenticated_at", time.Now().Unix()).Error; err != nil {
		t.Fatal(err)
	}
	if result := changePassword(); result["code"] != float64(0) {
		t.Fatal("fresh session could not create first password")
	}
	if got, _ := service.AllService.UserService.InfoByAccessToken(oidcToken.Token); got.Id != 0 {
		t.Fatal("first password change did not revoke the source session")
	}
	global.Config.App.WebSso = false
	if err, _, _, _, _ := os.BeginAuth(model.OauthTypeWebauth); err == nil {
		t.Fatal("disabled Web SSO remained available")
	}

	// Malformed requests to a disabled password route must not ban the IP.
	global.Config.App.DisablePwdLogin = true
	global.LoginLimiter = utils.NewLoginLimiter(utils.SecurityPolicy{CaptchaThreshold: 1, BanThreshold: 1})
	for i := 0; i < 2; i++ {
		result := request(http.MethodPost, "/api/login", "{")
		if result["error"] != "Password login disabled" {
			t.Fatalf("malformed disabled login: %v", result)
		}
	}
	if banned, captcha := global.LoginLimiter.CheckSecurityStatus("192.0.2.1"); banned || captcha {
		t.Fatal("disabled password route counted a failed attempt")
	}
	// Required administrator enrollment is a pre-authentication flow,
	// not a password-only session. Test both independent first factors.
	global.Config.App.DisablePwdLogin = false
	required := &model.User{Username: "required-admin", Password: password, IsAdmin: &isAdmin, Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(required).Error; err != nil {
		t.Fatal(err)
	}
	legacy, _, err := service.AllService.UserService.BeginLogin(required, &model.LoginLog{})
	if err != nil || legacy == nil {
		t.Fatalf("legacy login: %v", err)
	}
	global.Config.App.RequireAdminMFA = true
	checkProtected(legacy.Token, http.StatusOK)
	if result := request(http.MethodPost, "/api/login", `{"username":"required-admin","password":"valid-password","type":"account"}`); result["error"] != service.ErrMFAEnrollmentRequired.Error() || result["access_token"] != nil {
		t.Fatal("native password login bypassed enrollment")
	}
	for _, native := range []bool{true, false} {
		state := "required-admin-oidc-" + map[bool]string{true: "native", false: "admin"}[native]
		os.SetOauthCache(state, &service.OauthCacheItem{UserId: required.Id, Action: service.OauthActionTypeLogin}, 0)
		path := "/api/admin/oidc/auth-query"
		if native {
			path = "/api/oidc/auth-query"
		}
		result := request(http.MethodGet, path+"?code="+state, "")
		if native {
			if result["error"] != service.ErrMFAEnrollmentRequired.Error() || result["access_token"] != nil {
				t.Fatal("native OIDC bypassed enrollment")
			}
		} else {
			payload, ok := result["data"].(map[string]interface{})
			if !ok || payload["mfa_required"] != true || payload["token"] != nil || payload["enrollment"] == nil {
				t.Fatal("admin OIDC did not return an enrollment-only challenge")
			}
		}
	}
	first = request(http.MethodPost, "/api/admin/login", `{"username":"required-admin","password":"valid-password"}`)
	data, _ = first["data"].(map[string]interface{})
	enrollment, ok := data["enrollment"].(map[string]interface{})
	challenge, _ = data["challenge"].(string)
	if !ok || !service.IsMFAEnrollmentChallenge(challenge) || data["token"] != nil {
		t.Fatal("password login did not return enrollment-only response")
	}
	checkProtected(challenge, http.StatusOK)
	confirmation, err := totp.GenerateCode(enrollment["secret"].(string), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	setupPayload, _ := json.Marshal(map[string]string{"challenge": challenge, "proof": enrollment["proof"].(string), "code": confirmation})
	// Redeem the same enrollment proof concurrently. Both requests enter the
	// real HTTP handler using separate database connections.
	enrollmentStart := make(chan struct{})
	enrollmentResults := make(chan *httptest.ResponseRecorder, 2)
	var enrollmentReady sync.WaitGroup
	enrollmentReady.Add(2)
	for range 2 {
		go func() {
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/admin/login/2fa", strings.NewReader(string(setupPayload)))
			req.Header.Set("Content-Type", "application/json")
			enrollmentReady.Done()
			<-enrollmentStart
			r.ServeHTTP(recorder, req)
			enrollmentResults <- recorder
		}()
	}
	enrollmentReady.Wait()
	close(enrollmentStart)
	var recovery []interface{}
	enrollmentSuccesses := 0
	for range 2 {
		recorder := <-enrollmentResults
		var result map[string]interface{}
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatalf("invalid enrollment response: %v", err)
		}
		completed, _ := result["data"].(map[string]interface{})
		if completed["token"] != nil || completed["access_token"] != nil ||
			result["token"] != nil || result["access_token"] != nil {
			t.Fatal("required enrollment issued a session")
		}
		if result["code"] == float64(0) {
			codes, ok := completed["recovery_codes"].([]interface{})
			if !ok || len(codes) != 10 {
				t.Fatal("successful enrollment did not return ten recovery codes")
			}
			recovery = codes
			enrollmentSuccesses++
		} else if completed["recovery_codes"] != nil {
			t.Fatal("failed enrollment returned recovery codes")
		}
	}
	var enrollmentSessions int64
	if err := db.Model(&model.UserToken{}).Where("user_id = ?", required.Id).Count(&enrollmentSessions).Error; err != nil || enrollmentSuccesses != 1 || enrollmentSessions != 0 {
		t.Fatalf("concurrent enrollment: successes=%d sessions=%d err=%v", enrollmentSuccesses, enrollmentSessions, err)
	}
	if replay := request(http.MethodPost, "/api/admin/login/2fa", string(setupPayload)); replay["code"] == float64(0) {
		t.Fatal("required enrollment was replayable")
	}
	first = request(http.MethodPost, "/api/admin/login", `{"username":"required-admin","password":"valid-password"}`)
	data, _ = first["data"].(map[string]interface{})
	challenge, _ = data["challenge"].(string)
	if challenge == "" || service.IsMFAEnrollmentChallenge(challenge) || data["enrollment"] != nil {
		t.Fatal("enrolled account did not return a regular factor challenge")
	}
	verifyPayload, _ := json.Marshal(map[string]string{"challenge": challenge, "code": recovery[0].(string)})
	verified := request(http.MethodPost, "/api/admin/login/2fa", string(verifyPayload))
	verifiedData, _ := verified["data"].(map[string]interface{})
	requiredToken, _ := verifiedData["token"].(string)
	if requiredToken == "" {
		t.Fatal("regular second factor did not issue token")
	}
	checkProtected(requiredToken, http.StatusNoContent)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/admin/user/2fa/disable", nil)
	req.Header.Set("api-token", requiredToken)
	r.ServeHTTP(w, req)
	var disabled map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &disabled); err != nil || disabled["code"] == float64(0) {
		t.Fatal("required administrator could disable MFA")
	}

	// The first account was blocked above. Exercise operator unlock, a real
	// authenticator login, cross-challenge replay protection and persisted
	// escalation using the same account on every database engine.
	us := service.AllService.UserService
	if err := us.UnlockMFA(u.Username); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&current, u.Id).Error; err != nil || current.MFASecret == "" || current.MFAFailures != 0 || current.MFABlockedUntil != 0 {
		t.Fatal("operator unlock changed the factor or failed to clear lockout")
	}
	nativeChallenge := func() string {
		t.Helper()
		result := request(http.MethodPost, "/api/login", `{"username":"test","password":"valid-password","type":"account"}`)
		value, _ := result["secret"].(string)
		if value == "" || result["access_token"] != "" {
			t.Fatal("native login did not return an MFA challenge")
		}
		return value
	}
	nativeVerify := func(challenge, code string) map[string]interface{} {
		t.Helper()
		payload, err := json.Marshal(map[string]string{"type": "email_code", "secret": challenge, "tfaCode": code})
		if err != nil {
			t.Fatal(err)
		}
		return request(http.MethodPost, "/api/login", string(payload))
	}
	challenge = nativeChallenge()
	authenticatorCode, err := totp.GenerateCode(key.Secret(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	verifiedTOTP := nativeVerify(challenge, authenticatorCode)
	totpToken, _ := verifiedTOTP["access_token"].(string)
	if totpToken == "" {
		t.Fatal("authenticator login failed")
	}
	checkProtected(totpToken, http.StatusNoContent)
	if replay := nativeVerify(nativeChallenge(), authenticatorCode); replay["error"] == nil {
		t.Fatal("authenticator code replay accepted")
	}
	for i := 0; i < 4; i++ {
		if result := nativeVerify(nativeChallenge(), "invalid"); result["error"] == nil {
			t.Fatal("invalid second factor accepted")
		}
	}
	if err := db.First(&current, u.Id).Error; err != nil || current.MFAFailures != 5 || current.MFABlockedUntil <= time.Now().Unix() {
		t.Fatal("account lockout did not persist across challenges")
	}

	// Recovery regeneration and local reset must invalidate persisted
	// credentials and sessions without disabling mandatory enrollment policy.
	replacement, err := us.RegenerateRecoveryCodes(required.Id, requiredToken)
	if err != nil || len(replacement) != 10 {
		t.Fatalf("recovery regeneration failed: %v", err)
	}
	checkProtected(requiredToken, http.StatusOK)
	first = request(http.MethodPost, "/api/admin/login", `{"username":"required-admin","password":"valid-password"}`)
	data, _ = first["data"].(map[string]interface{})
	challenge, _ = data["challenge"].(string)
	if challenge == "" || service.IsMFAEnrollmentChallenge(challenge) {
		t.Fatal("recovery regeneration changed enrollment")
	}
	verifyPayload, _ = json.Marshal(map[string]string{"challenge": challenge, "code": recovery[1].(string)})
	if result := request(http.MethodPost, "/api/admin/login/2fa", string(verifyPayload)); result["code"] == float64(0) {
		t.Fatal("replaced recovery code accepted")
	}
	verifyPayload, _ = json.Marshal(map[string]string{"challenge": challenge, "code": replacement[0]})
	verified = request(http.MethodPost, "/api/admin/login/2fa", string(verifyPayload))
	verifiedData, _ = verified["data"].(map[string]interface{})
	requiredToken, _ = verifiedData["token"].(string)
	if requiredToken == "" {
		t.Fatal("replacement recovery code did not authorize")
	}
	if err := us.ResetMFA(required.Username); err != nil {
		t.Fatal(err)
	}
	checkProtected(requiredToken, http.StatusOK)
	if result := request(http.MethodPost, "/api/login", `{"username":"required-admin","password":"valid-password","type":"account"}`); result["error"] != service.ErrMFAEnrollmentRequired.Error() {
		t.Fatal("operator reset bypassed mandatory enrollment")
	}
}
