package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	apiResp "rustdesk-server/api/http/response/api"
	"rustdesk-server/api/lib/jwt"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

func TestNativeAndWebClientRouteContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Chdir("../..") // ApiInit loads the production templates relative to the API root.
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })

	for _, enabled := range []int{0, 1} {
		global.Config = config.Config{App: config.App{WebClient: enabled}}
		r := gin.New()
		ApiInit(r)
		routes := make(map[string]bool)
		for _, route := range r.Routes() {
			routes[route.Method+" "+route.Path] = true
		}

		for _, route := range []string{
			"GET /api/", "GET /api/version", "GET /api/login-options",
			"POST /api/login", "POST /api/logout", "POST /api/currentUser",
			"POST /api/oidc/auth", "GET /api/oidc/auth-query",
			"GET /api/oidc/callback", "GET /api/oidc/msg",
			"POST /api/heartbeat", "POST /api/sysinfo", "POST /api/sysinfo_ver",
			"POST /api/audit/conn", "POST /api/audit/file",
			"GET /api/users", "GET /api/peers", "GET /api/device-group/accessible",
		} {
			if !routes[route] {
				t.Errorf("missing supported route %s", route)
			}
		}

		for _, route := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/user/info"},
			{http.MethodGet, "/api/oauth/callback"},
			{http.MethodGet, "/api/oauth/login"},
			{http.MethodGet, "/api/oauth/msg"},
			{http.MethodGet, "/api/oidc/login"},
			{http.MethodPost, "/api/server-config-v2"},
		} {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route.method, route.path, nil))
			if w.Code != http.StatusNotFound {
				t.Errorf("retired %s %s returned %d", route.method, route.path, w.Code)
			}
		}

		for _, path := range []string{"/api/server-config", "/api/shared-peer"} {
			if routes["POST "+path] != (enabled == 1) {
				t.Errorf("%s registration with web client=%d", path, enabled)
			}
		}
		protected := []string{"/api/currentUser", "/api/logout"}
		if enabled == 1 {
			protected = append(protected, "/api/server-config")
		}
		for _, path := range protected {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
			if w.Code != http.StatusUnauthorized {
				t.Errorf("unauthenticated POST %s returned %d", path, w.Code)
			}
		}
	}
}

func TestCanonicalWebClientPeerContracts(t *testing.T) {
	t.Setenv(utils.SecretEncryptionKeyEnv, "installation-key")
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
	defer func() { _ = sqlDB.Close() }()
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.AddressBook{}, &model.Peer{}, &model.ShareRecord{}); err != nil {
		t.Fatal(err)
	}

	oldConfig, oldJWT := global.Config, global.Jwt
	oldDB, oldServices, oldServiceConfig, oldServiceJWT := service.DB, service.AllService, service.Config, service.Jwt
	t.Cleanup(func() {
		global.Config, global.Jwt = oldConfig, oldJWT
		service.DB, service.AllService, service.Config, service.Jwt = oldDB, oldServices, oldServiceConfig, oldServiceJWT
	})
	global.Config = config.Config{
		App:      config.App{WebClient: 1, TokenExpire: time.Hour},
		Rustdesk: config.Rustdesk{IdServer: "id.example.test", Key: "public-key"},
	}
	global.Jwt = jwt.NewJwt("route-test-key", time.Hour)
	service.DB, service.Config, service.Jwt = db, &global.Config, global.Jwt
	service.AllService = &service.Service{
		UserService:        &service.UserService{},
		AddressBookService: &service.AddressBookService{},
	}

	user := &model.User{Username: "web-user", Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(user).Error; err != nil {
		t.Fatal(err)
	}
	otherUser := &model.User{Username: "web-other", Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(otherUser).Error; err != nil {
		t.Fatal(err)
	}
	token := global.Jwt.GenerateToken(user.Id)
	if err := db.Create(&model.UserToken{
		UserId: user.Id, Token: token, ExpiredAt: time.Now().Add(time.Hour).Unix(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	peers := []model.AddressBook{
		{Id: "my-peer", UserId: user.Id, Username: "alice", Hostname: "workstation", Platform: "Linux", Password: "stored-password", Hash: "stored-hash"},
		{Id: "other-peer", UserId: otherUser.Id, Username: "other"},
	}
	for i := range peers {
		if err := service.AllService.AddressBookService.Create(&peers[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := (&service.ShareRecordService{}).Create(&model.ShareRecord{
		UserId: user.Id, PeerId: "my-peer", ShareToken: "test-share", Password: "temporary-share-password",
	}); err != nil {
		t.Fatal(err)
	}

	previousValidator := global.Validator
	global.ApiInitValidator()
	t.Cleanup(func() { global.Validator = previousValidator })
	r := gin.New()
	ApiInit(r)
	group := r.Group("/api/admin")
	group.Use(middleware.BackendUserAuth())
	AddressBookBind(group)
	post := func(path, body, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
			req.Header.Set("api-token", bearer)
		}
		r.ServeHTTP(w, req)
		return w
	}
	type payload struct {
		Code int `json:"code"`
		Data struct {
			IDServer string                                  `json:"id_server"`
			Key      string                                  `json:"key"`
			Peers    map[string]apiResp.WebClientPeerPayload `json:"peers"`
			Peer     apiResp.WebClientPeerPayload            `json:"peer"`
		} `json:"data"`
	}
	decode := func(w *httptest.ResponseRecorder) payload {
		t.Helper()
		var result payload
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || result.Code != 0 {
			t.Fatalf("unexpected web-client response: status=%d body=%s err=%v", w.Code, w.Body, err)
		}
		if result.Data.IDServer != "id.example.test" || result.Data.Key != "public-key" {
			t.Fatalf("missing server configuration: %s", w.Body)
		}
		for _, forbidden := range []string{"stored-password", "stored-hash", `"password"`, `"hash"`} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatalf("response exposed %q", forbidden)
			}
		}
		return result
	}
	conf := decode(post("/api/server-config", "", token))
	peer, exists := conf.Data.Peers["my-peer"]
	if len(conf.Data.Peers) != 1 || !exists || peer.Info.Username != "alice" ||
		peer.Info.Hostname != "workstation" || peer.Info.Platform != "Linux" || peer.Tmppwd != "" {
		t.Fatal("server-config did not return only the authenticated user's peer metadata")
	}
	shared := decode(post("/api/shared-peer", `{"share_token":"test-share"}`, ""))
	if shared.Data.Peer.Info.Id != "my-peer" || shared.Data.Peer.Info.Hostname != "workstation" ||
		shared.Data.Peer.Info.Username != "alice" || shared.Data.Peer.Tmppwd != "temporary-share-password" {
		t.Fatal("share-token exchange did not return the authorized peer and temporary password")
	}
	// Create through the real admin route and exchange through the public route.
	for _, password := range []string{"123456", "p@ssword!", " 密码 🔑 "} {
		body, err := json.Marshal(map[string]any{
			"id": "my-peer", "password_type": "once", "credential_format": "password",
			"password": password, "expire": 0,
		})
		if err != nil {
			t.Fatal(err)
		}
		w := post("/api/admin/address_book/shareByWebClient", string(body), token)
		var created struct {
			Code int `json:"code"`
			Data struct {
				ShareToken string `json:"share_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.Code != 0 || created.Data.ShareToken == "" {
			t.Fatal("raw password share creation failed")
		}
		var stored model.ShareRecord
		if err := db.Where("share_token = ?", created.Data.ShareToken).First(&stored).Error; err != nil ||
			stored.CredentialFormat != model.ShareCredentialPassword || !utils.IsEncryptedSecret(stored.Password) {
			t.Fatal("raw credential format or encrypted storage missing")
		}
		request, _ := json.Marshal(map[string]string{"share_token": created.Data.ShareToken})
		exchange := post("/api/shared-peer", string(request), "")
		result := decode(exchange)
		if result.Data.Peer.DevicePassword != password || result.Data.Peer.Tmppwd != "" ||
			exchange.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("password exchange lost its format or exact bytes")
		}
		if err := db.Model(&stored).Updates(map[string]any{"expire": 1, "created_at": time.Now().Add(-time.Hour)}).Error; err != nil {
			t.Fatal(err)
		}
		var expired payload
		if err := json.Unmarshal(post("/api/shared-peer", string(request), "").Body.Bytes(), &expired); err != nil ||
			expired.Code == 0 || expired.Data.Peer.DevicePassword != "" {
			t.Fatal("expired share exposed a password")
		}
	}
	t.Setenv(utils.SecretEncryptionKeyEnv, "wrong-key")
	rejected := post("/api/shared-peer", `{"share_token":"test-share"}`, "")
	var failure payload
	if err := json.Unmarshal(rejected.Body.Bytes(), &failure); err != nil || failure.Code == 0 ||
		strings.Contains(rejected.Body.String(), "temporary-share-password") || strings.Contains(rejected.Body.String(), "enc:v1:") {
		t.Fatal("wrong key did not fail closed")
	}
	// Ordinary peer metadata is not dependent on decryption.
	decode(post("/api/server-config", "", token))
}
