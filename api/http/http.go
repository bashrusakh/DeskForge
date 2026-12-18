package http

import (
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/config"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/router"
	apilogger "rustdesk-server/api/lib/logger"
	"rustdesk-server/api/service"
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
			gin.DefaultErrorWriter = apilogger.ErrorWriter(global.Logger)
		}
	}
	g.NoRoute(func(c *gin.Context) {
		c.String(http.StatusNotFound, "404 not found")
	})
	g.Use(
		middleware.Logger(),
		middleware.Limiter(),
		gin.Recovery(),
		middleware.BodyLimit(bodyLimitConfig()),
	)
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

// bodyLimitConfig resolves the global request-body bounds and their route
// overrides. A missing or non-positive upload limit must not silently drop the
// upload rule: the admin upload would then inherit the 1 MiB global default
// and reject legitimate PNG uploads up to the controller's 5 MiB cap.
func bodyLimitConfig() middleware.BodyLimitConfig {
	uploadLimit := global.Config.App.RequestBodyLimitUpload
	if uploadLimit <= 0 {
		uploadLimit = middleware.DefaultRequestBodyLimitUpload
	}
	return middleware.BodyLimitConfig{
		Default: global.Config.App.RequestBodyLimit,
		Rules: []middleware.BodyLimitRule{
			{Method: http.MethodPost, Path: "/api/admin/file/upload", Limit: uploadLimit},
		},
	}
}

// configureTrustedProxies disables forwarded-header trust unless the operator
// explicitly configures proxies. Standalone TLS always uses the peer address.
// A configured list is validated by config.ValidateTrustedProxies, so a
// zero-length prefix (trust every peer) is rejected wherever it is applied.
func configureTrustedProxies(g *gin.Engine, domain, configured string) error {
	if domain != "" || strings.TrimSpace(configured) == "" {
		return g.SetTrustedProxies(nil)
	}
	if err := config.ValidateTrustedProxies(configured); err != nil {
		return fmt.Errorf("invalid RUSTDESK_API_GIN_TRUST_PROXY: %w", err)
	}
	proxies := strings.Split(configured, ",")
	for i := range proxies {
		proxies[i] = strings.TrimSpace(proxies[i])
	}
	if err := g.SetTrustedProxies(proxies); err != nil {
		return fmt.Errorf("invalid RUSTDESK_API_GIN_TRUST_PROXY: %w", err)
	}
	return nil
}
