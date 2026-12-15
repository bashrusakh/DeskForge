package http

import (
	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"net/http"
	"os"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/router"
	"strings"
)

// configureTrustedProxies trusts nobody unless a proxy is explicitly
// configured: Gin's default trusts all proxies, which would let clients
// spoof ClientIP() (and every limiter/stamp keyed on it) with forwarding
// headers. Direct TLS (DESKFORGE_DOMAIN) never trusts forwarding headers.
func configureTrustedProxies(g *gin.Engine) error {
	if os.Getenv("DESKFORGE_DOMAIN") != "" {
		return g.SetTrustedProxies(nil)
	}
	if trustProxy := strings.TrimSpace(global.Config.Gin.TrustProxy); trustProxy != "" {
		parts := strings.Split(trustProxy, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return g.SetTrustedProxies(parts)
	}
	return g.SetTrustedProxies(nil)
}

func ApiInit() {
	gin.SetMode(global.Config.Gin.Mode)
	g := gin.New()

	if err := configureTrustedProxies(g); err != nil {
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
	if domain := os.Getenv("DESKFORGE_DOMAIN"); domain != "" {
		if err := runACME(g, domain); err != nil {
			global.Logger.Fatalf("standalone HTTPS: %v", err)
		}
		return
	}
	Run(g, global.Config.Gin.ApiAddr)
}
