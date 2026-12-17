package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

func TestConfigJsUsesBrowserOriginAndEscapesValues(t *testing.T) {
	old := global.Config
	t.Cleanup(func(){ global.Config = old })
	gateway := true
	global.Config.Rustdesk = config.Rustdesk{ApiServer:"http://localhost:21114", IdServer:"example';alert(1);//", WsProxy:&gateway}
	g := gin.New()
	g.GET("/config.js", (&Index{}).ConfigJs)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,"/config.js",nil)
	req.Header.Set("X-Forwarded-Host","injected.example")
	g.ServeHTTP(w,req)
	body := w.Body.String()
	if !strings.Contains(body,"window.location.origin") || strings.Contains(body,"injected.example") || !strings.Contains(body,`"example';alert(1);//"`) || !strings.Contains(body,"deskforgeWsProxy = true") {
		t.Fatalf("unexpected generated script: %s",body)
	}
}
