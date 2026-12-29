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
// route. Organization admins address only their own organization from the
// persisted account; global administrators must select an existing enabled
// organization through the validated org_id query parameter. The reloaded
// account must also match the token-auth snapshot's authorization-relevant
// role, MFA and organization membership/role. Missing, invalid or disabled
// selections, stale snapshots and all other roles are denied with the same
// 403 envelope.
func OrgGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		cur := service.AllService.UserService.CurUser(c)
		if cur == nil || cur.Id == 0 {
			response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
			c.Abort()
			return
		}
		raw, provided := c.GetQuery("org_id")
		db := service.DB
		if db != nil {
			db = db.WithContext(c.Request.Context())
		}
		ctx, err := service.ResolveOrgContext(db, cur.Id, raw, provided)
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
		if !orgScopeSnapshotMatches(cur, ctx.User) {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}
		if !ctx.GlobalAdmin && ctx.OrgRole != model.OrgRoleAdmin {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			c.Abort()
			return
		}
		service.AuditOrganizationSelection(ctx)
		c.Set(orgContextKey, ctx)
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
