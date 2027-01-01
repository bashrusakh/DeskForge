package middleware

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

const orgContextKey = "orgContext"

// OrgGuard resolves and enforces the organization context of an org portal
// route. Organization principals address only their own organization from the
// persisted account; global administrators must select an existing enabled
// organization through the validated org_id query parameter. Missing, invalid
// or disabled selections, org_member/unknown roles and all other principals
// are denied with the same 403 envelope. Per-route permissions are checked by
// RequireOrgPermission after this guard.
func OrgGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		cur := service.AllService.UserService.CurUser(c)
		if cur == nil || cur.Id == 0 {
			response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
			c.Abort()
			return
		}
		raw, provided := c.GetQuery("org_id")
		ctx, err := service.ResolveOrgContext(service.DB, cur.Id, raw, provided)
		if err != nil {
			switch {
			case errors.Is(err, service.ErrOrgContextDenied),
				errors.Is(err, service.ErrOrgSelectionRequired),
				errors.Is(err, service.ErrOrgSelectionInvalid),
				errors.Is(err, gorm.ErrRecordNotFound):
				response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			default:
				if global.Logger != nil {
					global.Logger.Error("organization context unavailable", "error", err)
				}
				response.FailStatus(c, 500, 500, "organization context unavailable")
			}
			c.Abort()
			return
		}
		if !ctx.GlobalAdmin && len(model.OrgPermissions(ctx.OrgRole)) == 0 {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}
		service.AuditOrganizationSelection(ctx)
		c.Set(orgContextKey, ctx)
		c.Next()
	}
}

// RequireOrgPermission enforces one organization portal permission against the
// organization context resolved by OrgGuard. Global administrators hold every
// permission implicitly; other principals must hold the permission through
// their persisted organization role. A missing context or permission fails
// closed with the standard 403 NoAccess envelope.
func RequireOrgPermission(permission model.OrgPermission) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := OrgContext(c)
		if ctx == nil || (!ctx.GlobalAdmin && !model.HasOrgPermission(ctx.OrgRole, permission)) {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}
		c.Next()
	}
}

// OrgContext returns the resolved organization context set by OrgGuard.
func OrgContext(c *gin.Context) *service.OrgContext {
	value, ok := c.Get(orgContextKey)
	if !ok {
		return nil
	}
	ctx, _ := value.(*service.OrgContext)
	return ctx
}
