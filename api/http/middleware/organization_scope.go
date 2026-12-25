package middleware

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// OrgScopeNative resolves the persisted-principal scope for authenticated
// native API requests. With the organization feature off it is a no-op. An
// invalid, disabled or unscoped principal is rejected with the native 401
// envelope before any handler can trust request-supplied organization values.
// Database failures are distinct 503 AuthDatabaseUnavailable answers, matching
// RustAuth.
func OrgScopeNative() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !service.OrganizationsFeatureEnabled() {
			c.Next()
			return
		}
		if service.AllService == nil || service.DB == nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			c.Abort()
			return
		}
		cur := service.AllService.UserService.CurUser(c)
		if cur == nil || cur.Id == 0 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			c.Abort()
			return
		}
		principal, err := service.ResolveScopedPrincipal(service.DB, cur.Id)
		if err != nil {
			if isExpectedOrgScopeDenial(err) {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			} else {
				if global.Logger != nil {
					global.Logger.Error("organization scope unavailable", "error", err)
				}
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "AuthDatabaseUnavailable"})
			}
			c.Abort()
			return
		}
		service.StoreRequestScope(c, principal.Scope)
		c.Next()
	}
}

// isExpectedOrgScopeDenial classifies expected persisted-principal scope
// denials shared by the native and admin scope middlewares.
func isExpectedOrgScopeDenial(err error) bool {
	return errors.Is(err, service.ErrOrgContextDenied) ||
		errors.Is(err, service.ErrOrgScopeRequired) ||
		errors.Is(err, service.ErrScopeInvalid) ||
		errors.Is(err, service.ErrOrganizationDisabled) ||
		errors.Is(err, gorm.ErrRecordNotFound)
}

// OrgScopeAdmin resolves the persisted-principal scope for authenticated admin
// API requests. With the organization feature off it is a no-op. Invalid,
// disabled or unscoped principals keep the existing 403 NoAccess envelope.
func OrgScopeAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !service.OrganizationsFeatureEnabled() {
			c.Next()
			return
		}
		if service.AllService == nil || service.DB == nil {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}
		cur := service.AllService.UserService.CurUser(c)
		if cur == nil || cur.Id == 0 {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}
		principal, err := service.ResolveScopedPrincipal(service.DB, cur.Id)
		if err != nil {
			if isExpectedOrgScopeDenial(err) {
				response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			} else {
				if global.Logger != nil {
					global.Logger.Error("organization scope unavailable", "error", err)
				}
				response.FailStatus(c, 500, 500, "organization scope unavailable")
			}
			c.Abort()
			return
		}
		service.StoreRequestScope(c, principal.Scope)
		c.Next()
	}
}
