package http

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/router"
	"rustdesk-server/api/service"
	"github.com/sirupsen/logrus"
	"net/http"
	"os"
	"strings"
)

func ApiInit() {
	gin.SetMode(global.Config.Gin.Mode)
	g := gin.New()

	//[WARNING] You trusted all proxies, this is NOT safe. We recommend you to set a value.
	//Please check https://pkg.go.dev/github.com/gin-gonic/gin#readme-don-t-trust-all-proxies for details.
	if os.Getenv("DESKFORGE_DOMAIN") != "" {
		// Direct TLS: do not trust client-supplied forwarding headers.
		if err := g.SetTrustedProxies(nil); err != nil {
			panic(err)
		}
	} else if global.Config.Gin.TrustProxy != "" {
		pro := strings.Split(global.Config.Gin.TrustProxy, ",")
		err := g.SetTrustedProxies(pro)
		if err != nil {
			panic(err)
		}
	}

	if global.Config.Gin.Mode == gin.ReleaseMode {
		//gin Recovery logger
		if global.Logger != nil {
			gin.DefaultErrorWriter = global.Logger.WriterLevel(logrus.ErrorLevel)
		}
	}
	g.NoRoute(func(c *gin.Context) {
		c.String(http.StatusNotFound, "404 not found")
	})
	g.Use(middleware.Logger(), middleware.Limiter(), gin.Recovery())
	router.WebInit(g)
	router.Init(g)
	router.ApiInit(g)
	var restart <-chan struct{}
	if service.RuntimeProductSettings != nil {
		restart = service.RuntimeProductSettings.RestartSignal()
	}
	if domain := os.Getenv("DESKFORGE_DOMAIN"); domain != "" {
		if err := runACME(g, domain, restart); err != nil {
			global.Logger.Fatalf("standalone HTTPS: %v", err)
		}
		return
	}
	if restart != nil {
		if err := runManagedHTTP(g, global.Config.Gin.ApiAddr, restart); err != nil {
			global.Logger.Fatalf("managed API: %v", err)
		}
		return
	}
	Run(g, global.Config.Gin.ApiAddr)
}
