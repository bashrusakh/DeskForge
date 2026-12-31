package admin

import (
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// GroupList
// @Tags ORG_PORTAL
// @Summary List organization user groups
// @Description Read-only directory of user groups belonging to the selected organization only. Foreign-organization and organization-0 groups are excluded; no user-group mutations are exposed.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param page query int false "Page number for the group list"
// @Param page_size query int false "Number of groups per page"
// @Param name query string false "Group name filter"
// @Param sort_by query string false "Sort field: name"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.GroupList}
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/group/list [get]
// @Security token
func (ct *OrgPortal) GroupList(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	query := &admin.GroupQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	order, err := query.GroupOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.GroupService.ListInScope(ctx.Scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		if query.Name != "" {
			tx.Where("name like ?", "%"+query.Name+"%")
		}
		tx.Clauses(order)
	})
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, res)
}
