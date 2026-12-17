package http

import (
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/router"
)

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
	g.Use(
		middleware.Logger(),
		middleware.Limiter(),
		gin.Recovery(),
		middleware.BodyLimit(bodyLimitConfig()),
	)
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
			{Method: http.MethodPost, Path: "/api/ab", Limit: middleware.AddressBookRequestBodyLimit},
		},
	}
}

// configureTrustedProxies applies the client-IP trust policy. Direct TLS
// (DESKFORGE_DOMAIN) and unconfigured deployments trust no proxy at all: Gin's
// default would trust every client-supplied forwarding header. Reverse-proxy
// deployments must set gin.trust-proxy, otherwise ClientIP is the proxy.
func configureTrustedProxies(g *gin.Engine) error {
	if !global.Config.Gin.TrustedProxyEnabled() {
		return g.SetTrustedProxies(nil)
	}
	var proxies []string
	for _, proxy := range strings.Split(global.Config.Gin.TrustProxy, ",") {
		if proxy = strings.TrimSpace(proxy); proxy != "" {
			proxies = append(proxies, proxy)
		}
	}
	return g.SetTrustedProxies(proxies)
}
