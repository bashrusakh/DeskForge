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

	if err := configureTrustedProxies(g, os.Getenv("DESKFORGE_DOMAIN"), global.Config.Gin.TrustProxy); err != nil {
		panic(err)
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

// configureTrustedProxies disables forwarded-header trust unless the operator
// explicitly configures proxies. Standalone TLS always uses the peer address.
func configureTrustedProxies(g *gin.Engine, domain, configured string) error {
	if domain != "" || strings.TrimSpace(configured) == "" {
		return g.SetTrustedProxies(nil)
	}
	proxies := strings.Split(configured, ",")
	for i := range proxies {
		proxies[i] = strings.TrimSpace(proxies[i])
	}
	return g.SetTrustedProxies(proxies)
}
