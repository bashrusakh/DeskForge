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

	// Trust no proxy unless the operator names the reverse proxy that forwards
	// requests. With no trusted proxy Gin's ClientIP is RemoteAddr, so a client
	// cannot spoof its address through X-Forwarded-For. Standalone HTTPS
	// terminates TLS in this process, so forwarding headers are never trusted
	// there. A malformed list stops startup instead of silently disabling trust.
	if err := configureTrustedProxies(g, os.Getenv("DESKFORGE_DOMAIN"), global.Config.Gin.TrustProxy); err != nil {
		panic(fmt.Errorf("invalid RUSTDESK_API_GIN_TRUST_PROXY %q: %w", global.Config.Gin.TrustProxy, err))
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

// configureTrustedProxies applies the ClientIP proxy policy: an empty list
// trusts no proxy, otherwise entries are comma-separated IPs or CIDRs.
func configureTrustedProxies(g *gin.Engine, domain, configured string) error {
	proxies, err := parseTrustedProxies(configured, domain != "")
	if err != nil {
		return fmt.Errorf("invalid RUSTDESK_API_GIN_TRUST_PROXY: %w", err)
	}
	if err := g.SetTrustedProxies(proxies); err != nil {
		return fmt.Errorf("invalid RUSTDESK_API_GIN_TRUST_PROXY: %w", err)
	}
	return nil
}

// parseTrustedProxies normalizes RUSTDESK_API_GIN_TRUST_PROXY. Whitespace
// around entries is ignored; an empty entry is malformed rather than silently
// skipped. Standalone TLS ignores the setting because no proxy exists.
func parseTrustedProxies(configured string, standaloneTLS bool) ([]string, error) {
	if standaloneTLS || strings.TrimSpace(configured) == "" {
		return nil, nil
	}
	parts := strings.Split(configured, ",")
	proxies := make([]string, 0, len(parts))
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty entry at position %d in trusted proxy list", i+1)
		}
		proxies = append(proxies, part)
	}
	return proxies, nil
}
