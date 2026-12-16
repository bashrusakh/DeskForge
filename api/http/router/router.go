package router

import (
	"github.com/gin-gonic/gin"
	"net/http"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/web"
)

func WebInit(g *gin.Engine) {
	i := &web.Index{}
	g.GET("/", i.Index)

	if global.Config.App.WebClient == 1 {
		g.GET("/webclient-config/index.js", i.ConfigJs)
		if config.WebsocketProxyEnabled() {
			trustProxy := global.Config.Gin.TrustProxy != ""
			g.GET("/ws/id", websocketProxy(global.Config.Admin.IdServerPort+2, trustProxy))
			g.GET("/ws/relay", websocketProxy(global.Config.Admin.RelayServerPort+2, trustProxy))
		}
	}

	if global.Config.App.WebClient == 1 {
		// The Vue web client is served from /webclient/ui/. /webclient/ is the
		// canonical entry point and must redirect instead of listing the shared
		// media root. The exact /webclient/ path cannot be registered next to
		// StaticFS's /webclient/*filepath route, so the group middleware covers
		// it while the bare /webclient path gets its own route.
		g.GET("/webclient", redirectWebClientUI)
		webclient := g.Group("/webclient")
		webclient.Use(redirectWebClientRoot)
		webclient.StaticFS("/", http.Dir(global.Config.Gin.ResourcesPath+"/web"))
	}
	g.StaticFS("/admin", http.Dir(global.Config.Gin.ResourcesPath+"/admin"))
}

func redirectWebClientUI(c *gin.Context) {
	c.Redirect(http.StatusFound, "/webclient/ui/")
}

// redirectWebClientRoot sends the static root to the Vue entry point; every
// other path (media workers, /webclient/ui/ assets) keeps being served by
// StaticFS.
func redirectWebClientRoot(c *gin.Context) {
	if c.Request.URL.Path == "/webclient/" {
		redirectWebClientUI(c)
		c.Abort()
		return
	}
	c.Next()
}
