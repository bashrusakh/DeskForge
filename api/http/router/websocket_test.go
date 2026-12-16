package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"golang.org/x/net/websocket"
)

func TestWebsocketGateway(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, trusted := range []bool{false, true} {
		t.Run(fmt.Sprintf("trusted=%t", trusted), func(t *testing.T) {
			wantIP := "127.0.0.1"
			if trusted {
				wantIP = "203.0.113.8"
			}
			newBackend := func(label string) *httptest.Server {
				return httptest.NewServer(websocket.Server{
					Handshake: func(_ *websocket.Config, req *http.Request) error {
						if req.URL.Path != "/" || req.URL.RawQuery != "" {
							return fmt.Errorf("unexpected backend URL %s", req.URL)
						}
						if req.Header.Get("X-Real-IP") != wantIP || req.Header.Get("X-Forwarded-For") != "" {
							return fmt.Errorf("wrong forwarding headers: %v", req.Header)
						}
						for _, name := range []string{"Cookie", "Authorization", "api-token"} {
							if req.Header.Get(name) != "" {
								return fmt.Errorf("unexpected credential header %s", name)
							}
						}
						return nil
					},
					Handler: func(ws *websocket.Conn) {
						var received string
						if err := websocket.Message.Receive(ws, &received); err != nil {
							return
						}
						_ = websocket.Message.Send(ws, label+":"+received)
					},
				})
			}
			id, relay := newBackend("id"), newBackend("relay")
			defer id.Close()
			defer relay.Close()
			port := func(server *httptest.Server) int {
				u, err := url.Parse(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				p, err := strconv.Atoi(u.Port())
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			g := gin.New()
			var trustedProxies []string
			if trusted {
				trustedProxies = []string{"127.0.0.1"}
			}
			if err := g.SetTrustedProxies(trustedProxies); err != nil {
				t.Fatal(err)
			}
			g.GET("/ws/id", websocketProxy(port(id)))
			g.GET("/ws/relay", websocketProxy(port(relay)))
			server := httptest.NewTLSServer(g)
			defer server.Close()
			for _, label := range []string{"id", "relay"} {
				address := "wss" + strings.TrimPrefix(server.URL, "https") + "/ws/" + label + "?ignored=1"
				cfg, err := websocket.NewConfig(address, server.URL)
				if err != nil {
					t.Fatal(err)
				}
				cfg.TlsConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
				cfg.Header.Set("X-Real-IP", "192.0.2.99")
				cfg.Header.Set("X-Forwarded-For", "203.0.113.8")
				cfg.Header.Set("Cookie", "session=private")
				cfg.Header.Set("Authorization", "Bearer private")
				cfg.Header.Set("api-token", "private")
				ws, err := websocket.DialConfig(cfg)
				if err != nil {
					t.Fatalf("%s: %v", label, err)
				}
				if err := websocket.Message.Send(ws, "hello"); err != nil {
					ws.Close()
					t.Fatal(err)
				}
				var got string
				err = websocket.Message.Receive(ws, &got)
				ws.Close()
				if err != nil || got != label+":hello" {
					t.Fatalf("%s: got %q, err=%v", label, got, err)
				}
			}
		})
	}
}

func TestWebsocketGatewayRejectsOrdinaryAndCrossOriginRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	g := gin.New()
	if err := g.SetTrustedProxies(nil); err != nil {
		t.Fatal(err)
	}
	g.GET("/ws/id", websocketProxy(21118))
	for _, tc := range []struct {
		upgrade, origin string
		want            int
	}{
		{"", "", http.StatusUpgradeRequired},
		{"websocket", "https://other.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://desk.example/ws/id", nil)
		req.Header.Set("Upgrade", tc.upgrade)
		req.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("got %d, want %d", w.Code, tc.want)
		}
	}
}
