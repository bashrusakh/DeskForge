package admin

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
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

// orgPortalRequestContext returns the organization context resolved by
// OrgGuard without re-checking authorization. A missing or malformed context
// writes the standard 403 NoAccess envelope and reports ok=false.
func orgPortalRequestContext(c *gin.Context) (*service.OrgContext, bool) {
	ctx := middleware.OrgContext(c)
	if ctx == nil || ctx.Organization == nil ||
		ctx.Scope.RequireOrg() != nil || ctx.Scope.OrgId != ctx.Organization.Id {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return nil, false
	}
	return ctx, true
}

// adminTenantCreateOrganization resolves the target organization of a tenant
// object created without an owner (device group, device token) while
// organizations are enabled. An organization principal always targets its own
// organization and any org_id query value is ignored. Global staff must supply
// a validated org_id query selecting an existing enabled organization; missing,
// malformed, unknown or disabled selections are a bounded validation error.
func adminTenantCreateOrganization(c *gin.Context, scope service.Scope) (uint, bool) {
	raw, provided := c.GetQuery("org_id")
	orgID, err := service.ResolveTenantCreateOrganization(service.DB, scope, raw, provided)
	if err == nil {
		return orgID, true
	}
	switch {
	case errors.Is(err, service.ErrOrgSelectionRequired),
		errors.Is(err, service.ErrOrgSelectionInvalid),
		errors.Is(err, service.ErrOrgContextDenied),
		errors.Is(err, service.ErrScopeInvalid),
		errors.Is(err, gorm.ErrRecordNotFound),
		errors.Is(err, gorm.ErrInvalidData):
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
	default:
		if global.Logger != nil {
			global.Logger.Error("tenant organization selection unavailable", "error", err)
		}
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "failed to resolve organization")
	}
	return 0, false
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
