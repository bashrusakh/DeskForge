package http

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/router"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/service"

)

func ApiInit() {
	gin.SetMode(global.Config.Gin.Mode)
	g := gin.New()

<<<<<<< HEAD
	if err := configureTrustedProxies(g, os.Getenv("DESKFORGE_DOMAIN"), global.Config.Gin.TrustProxy); err != nil {
		panic(err)
# Pre-login report budgets per client IP, in requests per minute (token bucket
# refilled each minute). Heartbeat, sysinfo/audit and switch-grant are
# independent classes so one flood cannot starve the others. Defaults: 1200
# heartbeat, 300 sysinfo/audit, 60 switch-grant. Raise for very large shared NATs.
#RUSTDESK_API_APP_HEARTBEAT_RATE_PER_MINUTE=1200
#RUSTDESK_API_APP_REPORT_RATE_PER_MINUTE=300
#RUSTDESK_API_APP_SWITCH_GRANT_RATE_PER_MINUTE=60

# Language for API responses (en, es, fr, ko, ru, zh_CN, zh_TW)
#RUSTDESK_API_LANG=en

	}

	if global.Config.Gin.Mode == gin.ReleaseMode {
		//gin Recovery logger
		if global.Logger != nil {
			gin.DefaultErrorWriter = apilogger.ErrorWriter(global.Logger)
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
			global.Logger.Error(fmt.Sprintf("standalone HTTPS: %v", err))
			os.Exit(1)
		}
		return
	}
	if restart != nil {
		if err := runManagedHTTP(g, global.Config.Gin.ApiAddr, restart); err != nil {
			global.Logger.Error(fmt.Sprintf("managed API: %v", err))
			os.Exit(1)
		}
		return
	}
	Run(g, global.Config.Gin.ApiAddr)
}

<<<<<<< HEAD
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
	if err := g.SetTrustedProxies(proxies); err != nil {
		return fmt.Errorf("invalid RUSTDESK_API_GIN_TRUST_PROXY: %w", err)
	}
	return nil
# Pre-login report budgets per client IP, in requests per minute (token bucket
# refilled each minute). Heartbeat, sysinfo/audit and switch-grant are
# independent classes so one flood cannot starve the others. Defaults: 1200
# heartbeat, 300 sysinfo/audit, 60 switch-grant. Raise for very large shared NATs.
#RUSTDESK_API_APP_HEARTBEAT_RATE_PER_MINUTE=1200
#RUSTDESK_API_APP_REPORT_RATE_PER_MINUTE=300
#RUSTDESK_API_APP_SWITCH_GRANT_RATE_PER_MINUTE=60

# Language for API responses (en, es, fr, ko, ru, zh_CN, zh_TW)
#RUSTDESK_API_LANG=en

}
