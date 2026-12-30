package admin

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// adminRequestScope returns GlobalScope for flag-off legacy behavior and the
// persisted actor's scope while organizations are enabled. A denied principal
// writes the standard 403 NoAccess envelope and returns ok=false.
func adminRequestScope(c *gin.Context) (service.Scope, bool) {
	if !service.OrganizationsFeatureEnabled() {
		return service.GlobalScope(), true
	}
	principal, ok := middleware.RequirePrincipal(c, false)
	if !ok {
		return service.Scope{}, false
	}
	return principal.Scope, true
}

// failAdminValidation writes the bounded validation envelope for flag-on
// cross-organization reference failures. It reports whether it handled err.
func failAdminValidation(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return true
	case errors.Is(err, service.ErrPeerOrganizationMismatch),
		errors.Is(err, service.ErrRuleOrganizationInvalid),
		errors.Is(err, service.ErrRuleGranteeGlobalStaff),
		errors.Is(err, service.ErrShareOrganizationMismatch),
		errors.Is(err, gorm.ErrInvalidData):
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return true
	default:
		return false
	}
}
