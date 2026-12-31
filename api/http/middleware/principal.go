package middleware

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

const principalContextKey = "principalContext"

func principalDeniedError(err error) bool {
	return errors.Is(err, service.ErrOrgContextDenied) ||
		errors.Is(err, service.ErrOrgScopeRequired) ||
		errors.Is(err, service.ErrOrganizationDisabled) ||
		errors.Is(err, service.ErrScopeInvalid) ||
		errors.Is(err, gorm.ErrRecordNotFound)
}

func failAdminPrincipal(c *gin.Context, err error) {
	if principalDeniedError(err) {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	if global.Logger != nil {
		global.Logger.Error("principal context unavailable", "error", err)
	}
	response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "principal context unavailable")
}

func failNativePrincipal(c *gin.Context, err error) {
	if principalDeniedError(err) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	if global.Logger != nil {
		global.Logger.Error("principal context unavailable", "error", err)
	}
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": "AuthDatabaseUnavailable"})
}

func resolveRequestPrincipal(c *gin.Context) (*service.Principal, error) {
	cur := service.AllService.UserService.CurUser(c)
	if cur == nil || cur.Id == 0 {
		return nil, service.ErrOrgContextDenied
	}
	return service.ResolvePrincipal(service.DB, cur.Id)
}

// RequestPrincipal returns the persisted principal resolved for the current
// request. It uses the per-request context value when present, otherwise it
// reloads the actor row from the database; request fields are never trusted.
func RequestPrincipal(c *gin.Context) (*service.Principal, error) {
	if value, ok := c.Get(principalContextKey); ok {
		if principal, ok := value.(*service.Principal); ok && principal != nil {
			return principal, nil
		}
	}
	return resolveRequestPrincipal(c)
}

// RequestScope returns the persisted principal's service scope for the current
// request. While organizations are enabled an authenticated device API token
// is a separate principal whose scope is its own organization.
func RequestScope(c *gin.Context) (service.Scope, error) {
	if service.OrganizationsFeatureEnabled() && service.AllService != nil {
		if token := service.AllService.DeviceTokenService.CurDeviceToken(c); token != nil {
			return service.DeviceTokenScope(token)
		}
	}
	principal, err := RequestPrincipal(c)
	if err != nil {
		return service.Scope{}, err
	}
	return principal.Scope, nil
}

// RequirePrincipal resolves the request principal and writes a fail-closed
// response when it is invalid. Admin routes use the standard 403 NoAccess
// envelope; native routes use the auth-style 401 error shape. It returns false
// when it has already written the response.
func RequirePrincipal(c *gin.Context, native bool) (*service.Principal, bool) {
	principal, err := RequestPrincipal(c)
	if err != nil {
		if native {
			failNativePrincipal(c, err)
		} else {
			failAdminPrincipal(c, err)
		}
		return nil, false
	}
	c.Set(principalContextKey, principal)
	return principal, true
}

// PrincipalScope resolves the persisted principal of an authenticated admin
// request while organizations are enabled and stores it in the request
// context. Invalid, disabled or unscoped tenant principals fail closed. When
// the feature is off it is a no-op, preserving the legacy middleware chain.
func PrincipalScope() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !service.OrganizationsFeatureEnabled() {
			c.Next()
			return
		}
		principal, err := resolveRequestPrincipal(c)
		if err != nil {
			failAdminPrincipal(c, err)
			c.Abort()
			return
		}
		c.Set(principalContextKey, principal)
		c.Next()
	}
}

// NativePrincipalScope is PrincipalScope for the native /api group with the
// auth-style denial shape. It is a no-op when organizations are disabled.
func NativePrincipalScope() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !service.OrganizationsFeatureEnabled() {
			c.Next()
			return
		}
		principal, err := resolveRequestPrincipal(c)
		if err != nil {
			failNativePrincipal(c, err)
			c.Abort()
			return
		}
		c.Set(principalContextKey, principal)
		c.Next()
	}
}

// RequireRolesOrOrgAdmin is the dual-role guard for whitelisted admin routes.
// With organizations disabled it performs exactly the original RequireRoles
// check. With organizations enabled it admits either a global staff account
// whose persisted role is in allowed (GlobalScope) or a persisted org_admin of
// its own enabled organization (that organization's scope); org_member and
// unknown roles are denied with the same 403 NoAccess envelope.
func RequireRolesOrOrgAdmin(allowed ...model.Role) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !service.OrganizationsFeatureEnabled() {
			u := service.AllService.UserService.CurUser(c)
			if !service.AllService.UserService.HasRole(u, allowed...) {
				response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
				c.Abort()
				return
			}
			c.Next()
			return
		}
		principal, err := resolveRequestPrincipal(c)
		if err != nil {
			failAdminPrincipal(c, err)
			c.Abort()
			return
		}
		if principal.GlobalStaff {
			allowedRole := false
			for _, role := range allowed {
				if principal.Role == role {
					allowedRole = true
					break
				}
			}
			if !allowedRole {
				response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
				c.Abort()
				return
			}
		} else if !principal.IsOrgAdmin() || principal.Scope.Global || !principal.Scope.Valid() {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}
		c.Set(principalContextKey, principal)
		c.Next()
	}
}
