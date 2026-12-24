package middleware

import (
	"fmt"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// RequireFeature rejects requests for a commercial feature that the effective
// entitlements do not include. With the activation profile off it is a no-op,
// so an existing installation keeps every route and behavior exactly.
//
// It must run after authentication (so an unauthenticated request still fails
// as an auth error) and before the handler. A missing license service means
// commercial mode is not configured (synthetic/test wiring only - production
// always initializes it in service.New), so it is treated like the "off"
// profile.
func RequireFeature(feature string) gin.HandlerFunc {
	return requireFeature(feature, false)
}

// RequireFeatureNative is RequireFeature for native client routes. A
// rejection uses the legacy {"error": ...} shape those clients already parse
// instead of the admin envelope, whose numeric code field would collide with
// the string code of a successful native response.
func RequireFeatureNative(feature string) gin.HandlerFunc {
	return requireFeature(feature, true)
}

func requireFeature(feature string, native bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		license := activeLicenseService()
		if license == nil {
			c.Next()
			return
		}
		if err := license.CheckFeature(feature); err != nil {
			logThrottled("license-feature|"+feature+"|"+requestPath(c),
				"license feature denied: feature=%s path=%s", feature, requestPath(c))
			if native {
				response.ErrorEntitlement(c, err)
			} else {
				response.FailEntitlement(c, err)
			}
			c.Abort()
			return
		}
		c.Next()
	}
}

// RequireOrgMutationEntitlement rejects organization user mutations for an
// enforced expired license before the feature guard; profile off passes.
func RequireOrgMutationEntitlement() gin.HandlerFunc {
	return func(c *gin.Context) {
		license := activeLicenseService()
		if license == nil {
			c.Next()
			return
		}
		if err := license.Entitlements().OrgMutationError(); err != nil {
			logThrottled("license-expired|org-mutation|"+requestPath(c),
				"organization mutation denied by license state: path=%s", requestPath(c))
			response.FailEntitlement(c, err)
			c.Abort()
			return
		}
		c.Next()
	}
}

// activeLicenseService returns the process license service, or nil when a
// synthetic/test wiring never initialized one.
func activeLicenseService() *service.LicenseService {
	if service.AllService == nil {
		return nil
	}
	return service.AllService.LicenseService
}

// requestPath returns the matched route template (never the raw URL, which may
// carry credentials) and falls back to the path of an unmatched request.
func requestPath(c *gin.Context) string {
	if path := c.FullPath(); path != "" {
		return path
	}
	return c.Request.URL.Path
}

const logThrottleInterval = time.Second

// throttledLogState throttles rejection logging so a flood of rejected
// requests cannot flood the log. The map is cleared at a fixed cap.
var throttledLogState struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// logThrottled emits at most one warning per key per interval. Callers pass
// request metadata only, never request bodies or credentials.
func logThrottled(key, format string, args ...any) {
	if global.Logger == nil {
		return
	}
	now := time.Now()
	throttledLogState.mu.Lock()
	if throttledLogState.last == nil {
		throttledLogState.last = make(map[string]time.Time)
	}
	if len(throttledLogState.last) > 2048 {
		throttledLogState.last = make(map[string]time.Time)
	}
	if last, ok := throttledLogState.last[key]; ok && now.Sub(last) < logThrottleInterval {
		throttledLogState.mu.Unlock()
		return
	}
	throttledLogState.last[key] = now
	throttledLogState.mu.Unlock()
	global.Logger.Warn(fmt.Sprintf(format, args...))
}
