package middleware

import (
	"github.com/gin-gonic/gin"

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
// profile, the same way RateLimit treats a missing limiter.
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

// activeLicenseService returns the process license service, or nil when a
// synthetic/test wiring never initialized one.
func activeLicenseService() *service.LicenseService {
	if service.AllService == nil {
		return nil
	}
	return service.AllService.LicenseService
}
