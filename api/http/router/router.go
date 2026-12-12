package router

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/web"
	"net/http"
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
		g.StaticFS("/webclient", http.Dir(global.Config.Gin.ResourcesPath+"/web"))
	}
	g.StaticFS("/admin", http.Dir(global.Config.Gin.ResourcesPath+"/admin"))
}
