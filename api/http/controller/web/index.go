package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
)

type Index struct {}

func (i *Index) Index(c *gin.Context) {
	c.Redirect(302, "/admin/")
}

// For a local or unspecified API endpoint use the browser's real origin.
// This works through external TLS termination without trusting Host or
// forwarded headers to build executable JavaScript.
func useBrowserOrigin(configured string) bool {
	if strings.TrimSpace(configured) == "" { return true }
	u, err := url.Parse(configured)
	if err != nil { return false }
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "127.0.0.1", "::1": return true
	}
	return false
}

func stunPort(configured int) int {
	if configured < 1 || configured > 65535 {
		return config.DefaultIdServerPort
	}
	return configured
}

func (i *Index) ConfigJs(c *gin.Context) {
	configured := global.Config.Rustdesk.ApiServer
	api, _ := json.Marshal(configured)
	id, _ := json.Marshal(global.Config.Rustdesk.IdServer)
	expression := string(api)
	if useBrowserOrigin(configured) { expression = "window.location.origin" }
	tmp := fmt.Sprintf(`localStorage.setItem('api-server', %s);
localStorage.setItem('rendezvous-server', %s);
window.deskforgeWsProxy = %t;
window.deskforgeStun = %t;
window.deskforgeStunPort = %d;
`, expression, id, global.Config.Rustdesk.GatewayEnabled(), config.STUNEnabled(), stunPort(global.Config.Admin.IdServerPort))

	c.Header("Cache-Control", "no-store")
	c.Header("Content-Type", "application/javascript")
	c.String(200, tmp)
}
