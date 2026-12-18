package admin

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// AllConfig is the admin-panel contract. Feature 2 (issue #82) adds the
// public_* keys additively: they are present whether or not the env-configured
// values are set, and the operational id_server/relay_server/api_server keys
// keep their internal-address semantics unchanged.
func TestAllConfigExposesPublicAddressKeysAdditively(t *testing.T) {
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })

	for name, rustdesk := range map[string]config.Rustdesk{
		"public set": {
			IdServer:          "localhost:21116",
			RelayServer:       "localhost:21117",
			ApiServer:         "http://localhost:21114",
			PublicIdServer:    "relay.example.com:21116",
			PublicRelayServer: "relay.example.com:21117",
			PublicApiServer:   "https://relay.example.com:21114",
			Key:               "test-key",
			WsHost:            "ws://localhost:21118",
		},
		"public absent": {
			IdServer:    "localhost:21116",
			RelayServer: "localhost:21117",
			ApiServer:   "http://localhost:21114",
			Key:         "test-key",
			WsHost:      "ws://localhost:21118",
		},
	} {
		t.Run(name, func(t *testing.T) {
			global.Config = config.Config{Rustdesk: rustdesk}

			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			context, _ := gin.CreateTestContext(recorder)
			(&Config{}).AllConfig(context)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
			}

			var payload struct {
				Data map[string]interface{} `json:"data"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
				t.Fatalf("invalid response: %v", err)
			}
			got := payload.Data
			if _, ok := got["personal"]; ok {
				t.Fatal("obsolete personal address-book mode is still exposed")
			}

			// Additive contract: always present, empty string when unset.
			for key, want := range map[string]string{
				"public_id_server":    rustdesk.PublicIdServer,
				"public_relay_server": rustdesk.PublicRelayServer,
				"public_api_server":   rustdesk.PublicApiServer,
			} {
				value, ok := got[key].(string)
				if !ok {
					t.Fatalf("data.%s missing or not a string: %#v", key, got[key])
				}
				if value != want {
					t.Fatalf("data.%s = %q, want %q", key, value, want)
				}
			}

			// Operational keys keep their exact internal-address values.
			for key, want := range map[string]string{
				"id_server":    rustdesk.IdServer,
				"relay_server": rustdesk.RelayServer,
				"api_server":   rustdesk.ApiServer,
				"key":          rustdesk.Key,
				"ws_host":      rustdesk.WsHost,
			} {
				if got[key] != want {
					t.Fatalf("data.%s = %#v, want %q", key, got[key], want)
				}
			}
		})
	}
}

// ServerAddresses resolves through the injected enumerator, so this test never
// touches the live network.
func TestServerAddressesUsesInjectedEnumerator(t *testing.T) {
	synthetic := []service.NetworkInterface{
		{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{Name: "eth0", Flags: net.FlagUp, Addrs: []netip.Addr{netip.MustParseAddr("192.168.1.66")}},
	}

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	co := &Config{networkEnumerator: func() ([]service.NetworkInterface, error) {
		return synthetic, nil
	}}
	co.ServerAddresses(context)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}

	var payload struct {
		Data struct {
			Addresses []struct {
				Interface string `json:"interface"`
				Address   string `json:"address"`
				Family    string `json:"family"`
			} `json:"addresses"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid response: %v", err)
	}
	if len(payload.Data.Addresses) != 1 {
		t.Fatalf("addresses = %+v, want 1 entry", payload.Data.Addresses)
	}
	entry := payload.Data.Addresses[0]
	if entry.Interface != "eth0" || entry.Address != "192.168.1.66" || entry.Family != "ipv4" {
		t.Fatalf("entry = %+v, want eth0/192.168.1.66/ipv4", entry)
	}
}

func TestServerAddressesEnumerationFailureReturnsHTTP500(t *testing.T) {
	const enumerationDetail = "private interface enumeration detail"

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/admin/config/server_addresses", nil)
	co := &Config{networkEnumerator: func() ([]service.NetworkInterface, error) {
		return nil, errors.New(enumerationDetail)
	}}
	co.ServerAddresses(context)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid response envelope: %v", err)
	}
	if payload.Code != http.StatusInternalServerError {
		t.Fatalf("response code = %d, want 500", payload.Code)
	}
	if payload.Message != "failed to enumerate server addresses" {
		t.Fatalf("response message = %q, want safe enumeration failure", payload.Message)
	}
	if string(payload.Data) != "null" {
		t.Fatalf("response data = %s, want null", payload.Data)
	}
	if strings.Contains(recorder.Body.String(), enumerationDetail) {
		t.Fatalf("response leaked enumerator error: %s", recorder.Body.String())
	}
}

func TestAppConfigReportsSwaggerFlag(t *testing.T) {
	previous := global.Config
	t.Cleanup(func() { global.Config = previous })
	gin.SetMode(gin.TestMode)

	for _, enabled := range []int{0, 1} {
		global.Config.App.ShowSwagger = enabled
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		(&Config{}).AppConfig(c)
		var payload struct {
			Data struct {
				ShowSwagger *int `json:"show_swagger"`
			} `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusOK || payload.Data.ShowSwagger == nil || *payload.Data.ShowSwagger != enabled {
			t.Fatalf("show_swagger=%d: status=%d body=%s", enabled, recorder.Code, recorder.Body.String())
		}
	}
}

// The public admin config response is the admin panel's single source for the
// server version, commit and beta marker; /api/version remains the native-client
// endpoint. All three values come from the resources directory. A valid
// api-token adds the personalized greeting but keeps the same identity values.
func TestAdminConfigReportsVersionCommitAndBeta(t *testing.T) {
	previousConfig := global.Config
	previousServices := service.AllService
	previousDB := service.DB
	t.Cleanup(func() {
		global.Config = previousConfig
		service.AllService = previousServices
		service.DB = previousDB
	})

	resources := t.TempDir()
	if err := os.WriteFile(filepath.Join(resources, "version"), []byte("v2.3.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resources, "commit"), []byte("abcdef0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resources, "beta"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	global.Config.Gin.ResourcesPath = resources
	global.Config.Admin.Title = "DeskForge Test"
	global.Config.Admin.Hello = "Hello {{username}}"
	service.AllService = &service.Service{AppService: &service.AppService{}, UserService: &service.UserService{}}

	type adminConfig struct {
		Title   string  `json:"title"`
		Hello   *string `json:"hello"`
		Version string  `json:"version"`
		Commit  string  `json:"commit"`
		Beta    bool    `json:"beta"`
	}
	gin.SetMode(gin.TestMode)
	call := func(token string) adminConfig {
		t.Helper()
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		context.Request = httptest.NewRequest(http.MethodGet, "/api/admin/config/admin", nil)
		if token != "" {
			context.Request.Header.Set("api-token", token)
		}
		(&Config{}).AdminConfig(context)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var payload struct {
			Data adminConfig `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("invalid response: %v", err)
		}
		return payload.Data
	}

	anonymous := call("")
	if anonymous.Title != "DeskForge Test" {
		t.Fatalf("data.title = %q, want DeskForge Test", anonymous.Title)
	}
	if anonymous.Version != "v2.3.4" {
		t.Fatalf("data.version = %q, want v2.3.4", anonymous.Version)
	}
	if anonymous.Commit != "abcdef0" {
		t.Fatalf("data.commit = %q, want abcdef0", anonymous.Commit)
	}
	if !anonymous.Beta {
		t.Fatal("data.beta = false, want true for a beta marker")
	}
	if anonymous.Hello != nil {
		t.Fatalf("anonymous data.hello = %q, want the key omitted", *anonymous.Hello)
	}

	// AdminConfig resolves a supplied api-token through UserService, so the
	// authenticated branch is stubbed with an in-memory user/token store.
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sqlite handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}); err != nil {
		t.Fatalf("migrate auth tables: %v", err)
	}
	service.DB = db
	greeter := model.User{Username: "greeter", Status: model.COMMON_STATUS_ENABLE}
	if err := db.Create(&greeter).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	const apiToken = "valid-admin-session-token"
	if err := db.Create(&model.UserToken{UserId: greeter.Id, Token: apiToken, ExpiredAt: time.Now().Add(time.Hour).Unix()}).Error; err != nil {
		t.Fatalf("create user token: %v", err)
	}

	authenticated := call(apiToken)
	if authenticated.Hello == nil || *authenticated.Hello != "Hello greeter" {
		t.Fatalf("data.hello = %#v, want the personalized greeting", authenticated.Hello)
	}
	if authenticated.Title != anonymous.Title || authenticated.Version != anonymous.Version ||
		authenticated.Commit != anonymous.Commit || authenticated.Beta != anonymous.Beta {
		t.Fatalf("authenticated data = %+v, want title/version/commit/beta unchanged from %+v", authenticated, anonymous)
	}
}
