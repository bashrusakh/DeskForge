package middleware

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// deviceTokenAuthScheme is the only accepted Authorization form. The scheme is
// matched exactly: a raw token or a different scheme is never treated as one.
const deviceTokenAuthScheme = "Bearer "

// DeviceTokenAuth authenticates a device API token for the device management
// group. It accepts exactly `Authorization: Bearer <token>` where the token is
// a device API token (`dfd_...`) and requires requiredScope.
//
// requiredScope must be one known device API scope. An empty or unknown value
// would make authorization unenforceable (an empty scope skips the check, and an
// unknown scope matches a stored scope list containing the same unknown value),
// so such a route denies every request instead.
//
// It never accepts a user session token or a JWT: the service looks the
// presented secret up only in the device token table by its SHA-256 hash, and
// the user-token middlewares never read that table. The authenticated token is
// stored in the gin context under service.DeviceTokenContextKey.
func DeviceTokenAuth(requiredScope string) gin.HandlerFunc {
	scopeKnown := model.DeviceTokenScopeValid(requiredScope)
	return func(c *gin.Context) {
		if !scopeKnown {
			// Fixed message: the configured scope is not echoed.
			if global.Logger != nil {
				global.Logger.Warn("device token auth: route requires an empty or unknown scope; denying")
			}
			c.JSON(http.StatusForbidden, gin.H{"error": "Forbidden"})
			c.Abort()
			return
		}
		secret, ok := parseDeviceBearer(c.GetHeader("Authorization"))
		if !ok {
			deviceTokenUnauthorized(c)
			return
		}
		token, scopes, err := service.AllService.DeviceTokenService.Authenticate(secret)
		if err != nil {
			switch {
			case errors.Is(err, service.ErrDeviceTokenInvalid),
				errors.Is(err, service.ErrDeviceTokenRevoked),
				errors.Is(err, service.ErrDeviceTokenExpired):
				deviceTokenUnauthorized(c)
			default:
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal Server Error"})
				c.Abort()
			}
			return
		}
		if !model.DeviceTokenHasScope(scopes, requiredScope) {
			c.JSON(http.StatusForbidden, gin.H{"error": "Forbidden"})
			c.Abort()
			return
		}
		if service.OrganizationsFeatureEnabled() {
			tokenScope, err := service.DeviceTokenScope(token)
			if err != nil {
				deviceTokenUnauthorized(c)
				return
			}
			c.Set(service.DeviceTokenScopeContextKey, tokenScope)
		}
		c.Set(service.DeviceTokenContextKey, token)
		c.Next()
	}
}

// parseDeviceBearer accepts exactly `Bearer <token>` with a non-empty token and
// no surrounding or embedded whitespace.
func parseDeviceBearer(header string) (string, bool) {
	if !strings.HasPrefix(header, deviceTokenAuthScheme) {
		return "", false
	}
	secret := header[len(deviceTokenAuthScheme):]
	if secret == "" || strings.ContainsAny(secret, " \t\r\n") {
		return "", false
	}
	return secret, true
}

// deviceTokenUnauthorized answers every missing or unusable credential the
// same way, so the response never distinguishes unknown, revoked or expired.
func deviceTokenUnauthorized(c *gin.Context) {
	c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
	c.Abort()
}
