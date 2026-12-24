package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

func renderConfigJs(t *testing.T, gateway bool, port int, apiServer, idServer string) string {
	t.Helper()
	old := global.Config
	t.Cleanup(func() { global.Config = old })
	global.Config.Rustdesk = config.Rustdesk{ApiServer: apiServer, IdServer: idServer, WsProxy: &gateway}
	global.Config.Admin.IdServerPort = port
	g := gin.New()
	g.GET("/config.js", (&Index{}).ConfigJs)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/config.js", nil)
	req.Header.Set("X-Forwarded-Host", "injected.example")
	g.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	return w.Body.String()
}

func TestConfigJsUsesBrowserOriginAndEscapesValues(t *testing.T) {
	t.Setenv("STUN", "Y")
	body := renderConfigJs(t, true, 23456, "http://localhost:21114", "example';alert(1);//")
	if !strings.Contains(body, "window.location.origin") || strings.Contains(body, "injected.example") ||
		!strings.Contains(body, `"example';alert(1);//"`) || !strings.Contains(body, "deskforgeWsProxy = true") ||
		!strings.Contains(body, "deskforgeStun = true") || !strings.Contains(body, "deskforgeStunPort = 23456") {
		t.Fatalf("unexpected generated script: %s", body)
	}
}

func TestConfigJsStunOptInAndPort(t *testing.T) {
	cases := []struct {
		name     string
		stun     string
		set      bool
		port     int
		wantStun string
		wantPort string
	}{
		{"unset", "", false, 23456, "deskforgeStun = false", "deskforgeStunPort = 23456"},
		{"N", "N", true, 23456, "deskforgeStun = false", "deskforgeStunPort = 23456"},
		{"trimmed lowercase Y", " y ", true, 23456, "deskforgeStun = true", "deskforgeStunPort = 23456"},
		{"invalid", "true", true, 21116, "deskforgeStun = false", "deskforgeStunPort = 21116"},
		{"unset port defaults", "Y", true, 0, "deskforgeStun = true", "deskforgeStunPort = 21116"},
		{"out of range port defaults", "Y", true, 70000, "deskforgeStun = true", "deskforgeStunPort = 21116"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.set {
				t.Setenv("STUN", tc.stun)
			} else {
				t.Setenv("STUN", "")
				if err := os.Unsetenv("STUN"); err != nil {
					t.Fatal(err)
				}
			}
			body := renderConfigJs(t, true, tc.port, "https://desk.example.test", "desk.example.test")
			if !strings.Contains(body, tc.wantStun) || !strings.Contains(body, tc.wantPort) {
				t.Fatalf("unexpected generated script: %s", body)
			}
		})
	}
}
