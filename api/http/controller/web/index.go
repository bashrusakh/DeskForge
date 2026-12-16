package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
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

func (i *Index) ConfigJs(c *gin.Context) {
	configured := global.Config.Rustdesk.ApiServer
	api, _ := json.Marshal(configured)
	id, _ := json.Marshal(global.Config.Rustdesk.IdServer)
	expression := string(api)
	if useBrowserOrigin(configured) { expression = "window.location.origin" }
	tmp := fmt.Sprintf(`localStorage.setItem('api-server', %s);
localStorage.setItem('rendezvous-server', %s);
window.deskforgeWsProxy = %t;
`, expression, id, global.Config.Rustdesk.GatewayEnabled())

	c.Header("Cache-Control", "no-store")
	c.Header("Content-Type", "application/javascript")
	c.String(200, tmp)
}
