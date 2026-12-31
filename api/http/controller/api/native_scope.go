package api

import (
	"github.com/gin-gonic/gin"

	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/service"
)

// requestScope returns GlobalScope for flag-off legacy behavior and the
// persisted actor's scope while organizations are enabled. A denied principal
// writes the native auth-style response and returns ok=false.
func requestScope(c *gin.Context) (service.Scope, bool) {
	if !service.OrganizationsFeatureEnabled() {
		return service.GlobalScope(), true
	}
	principal, ok := middleware.RequirePrincipal(c, true)
	if !ok {
		return service.Scope{}, false
	}
	return principal.Scope, true
}
