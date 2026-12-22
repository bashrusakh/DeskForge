package middleware

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// RequireRoles allows only accounts whose persisted role is one of roles. The
// role is read from the authenticated account loaded by BackendUserAuth or
// RustAuth, never from a token claim; an unknown role or a missing account is
// denied. Use as .Use(RequireRoles(model.RoleAdmin)).
func RequireRoles(roles ...model.Role) gin.HandlerFunc {
	return func(c *gin.Context) {
		u := service.AllService.UserService.CurUser(c)

		if !service.AllService.UserService.HasRole(u, roles...) {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}

		c.Next()
	}
}

// AdminPrivilege keeps the administrator-only guard for call sites that have
// no narrower role set.
func AdminPrivilege() gin.HandlerFunc {
	return RequireRoles(model.RoleAdmin)
}
