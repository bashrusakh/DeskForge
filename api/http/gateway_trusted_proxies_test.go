package http

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"golang.org/x/net/websocket"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/router"
)

func TestWebsocketGatewayIgnoresForwardedIPWithoutTrust(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("DESKFORGE_WS_PROXY", "1")
	for _, tc := range []struct {
		name, domain, trustProxy, wantIP string
	}{
		{"default rejects spoofing", "", "", "127.0.0.1"},
		{"standalone ignores configured proxy", "desk.example.org", "127.0.0.1", "127.0.0.1"},
		{"whitespace trust proxy is unset", "", "  ", "127.0.0.1"},
		{"configured proxy trusts forwarded IP", "", "127.0.0.1", "203.0.113.8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DESKFORGE_DOMAIN", tc.domain)
			headers := make(chan [2]string, 1)
			backend := httptest.NewServer(websocket.Server{
				Handshake: func(_ *websocket.Config, req *http.Request) error {
					headers <- [2]string{req.Header.Get("X-Real-IP"), req.Header.Get("X-Forwarded-For")}
					return nil
				},
				Handler: func(ws *websocket.Conn) {
					var ignored string
					_ = websocket.Message.Receive(ws, &ignored)
				},
			})
			defer backend.Close()
			u, err := url.Parse(backend.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(u.Port())
			if err != nil {
				t.Fatal(err)
			}

			previous := global.Config
			t.Cleanup(func() { global.Config = previous })
			global.Config = config.Config{
				App:   config.App{WebClient: 1},
				Admin: config.Admin{IdServerPort: port - 2},
				Gin:   config.Gin{ResourcesPath: t.TempDir(), TrustProxy: tc.trustProxy},
			}
			g := gin.New()
			if err := configureTrustedProxies(g, tc.domain, tc.trustProxy); err != nil {
				t.Fatal(err)
			}
			router.WebInit(g)
			server := httptest.NewServer(g)
			defer server.Close()

			cfg, err := websocket.NewConfig("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/id", server.URL)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Header.Set("X-Real-IP", "192.0.2.99")
			cfg.Header.Set("X-Forwarded-For", "203.0.113.8")
			ws, err := websocket.DialConfig(cfg)
			if err != nil {
				t.Fatalf("dial gateway: %v", err)
			}
			ws.Close()
			got := <-headers
			if got[0] != tc.wantIP || got[1] != "" {
				t.Fatalf("backend headers X-Real-IP=%q X-Forwarded-For=%q, want X-Real-IP %q and no forwarded header", got[0], got[1], tc.wantIP)
			}
		})
	}
}
