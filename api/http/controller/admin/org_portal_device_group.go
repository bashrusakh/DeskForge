package admin

import (
	"github.com/gin-gonic/gin"

	"rustdesk-server/api/http/response"
)

// DeviceGroupList
// @Tags ORG_PORTAL
// @Summary List organization device groups
// @Description Device groups of the selected organization only. Foreign-organization and organization-0 groups are excluded.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param page query int false "Page number for the device-group list"
// @Param page_size query int false "Number of device groups per page"
// @Param name query string false "Group name filter"
// @Param sort_by query string false "Sort field: name"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.DeviceGroupList}
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/device_group/list [get]
// @Security token
func (ct *OrgPortal) DeviceGroupList(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	query, order, ok := bindDeviceGroupQuery(c)
	if !ok {
		return
	}
	deviceGroupListInScope(c, ctx.Scope, query, order)
}

// DeviceGroupDetail
// @Tags ORG_PORTAL
// @Summary Organization device group detail
// @Description One device group of the selected organization. Foreign-organization, organization-0, missing and invalid ids return the indistinguishable not-found result.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param id path int true "Device group id"
// @Success 200 {object} response.Response{data=model.DeviceGroup}
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/device_group/detail/{id} [get]
// @Security token
func (ct *OrgPortal) DeviceGroupDetail(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	id, ok := parseOrganizationPathID(c.Param("id"))
	if !ok {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	deviceGroupDetailInScope(c, ctx.Scope, id)
}

// DeviceGroupCreate
// @Tags ORG_PORTAL
// @Summary Create an organization device group
// @Description Creates a device group in the selected organization. The organization is forced from the resolved organization context; an enforced expired license is rejected before the feature check.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.DeviceGroupForm true "Device group create payload"
// @Success 200 {object} response.Response
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/device_group/create [post]
// @Security token
func (ct *OrgPortal) DeviceGroupCreate(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	f, ok := bindDeviceGroupCreateForm(c)
	if !ok {
		return
	}
	deviceGroupCreateInScope(c, ctx.Scope, ctx.Organization.Id, f.ToDeviceGroup(), ctx.User)
}

// DeviceGroupUpdate
// @Tags ORG_PORTAL
// @Summary Update an organization device group
// @Description Renames one device group of the selected organization. The organization id is not writable; foreign and missing groups return the indistinguishable not-found result.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.DeviceGroupForm true "Device group update payload"
// @Success 200 {object} response.Response
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/device_group/update [post]
// @Security token
func (ct *OrgPortal) DeviceGroupUpdate(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	f, ok := bindDeviceGroupUpdateForm(c)
	if !ok {
		return
	}
	deviceGroupUpdateInScope(c, ctx.Scope, f.ToDeviceGroup(), ctx.User)
}

// DeviceGroupDelete
// @Tags ORG_PORTAL
// @Summary Delete an organization device group
// @Description Deletes one device group of the selected organization, clears matching peers of the organization, removes device-group grants and writes the device_group_delete audit entry.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.DeviceGroupForm true "Device group deletion payload"
// @Success 200 {object} response.Response
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/device_group/delete [post]
// @Security token
func (ct *OrgPortal) DeviceGroupDelete(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	id, ok := bindDeviceGroupDeleteForm(c)
	if !ok {
		return
	}
	deviceGroupDeleteInScope(c, ctx.Scope, id, ctx.User)
}
