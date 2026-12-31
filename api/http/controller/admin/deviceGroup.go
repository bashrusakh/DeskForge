package admin

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type DeviceGroup struct {
}

// Detail
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param id path int true "ID"
// @Success 200 {object} response.Response{data=model.Group}
// @Failure 500 {object} response.Response
// @Router /admin/device_group/detail/{id} [get]
// @Security token
func (ct *DeviceGroup) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		u, err := service.AllService.GroupService.DeviceGroupInfoByIdInScope(scope, uint(iid))
		if err == nil {
			response.Success(c, u)
			return
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		response.FailStatus(c, 500, 500, "failed to load device group")
		return
	}
	u := service.AllService.GroupService.DeviceGroupInfoById(uint(iid))
	if u.Id > 0 {
		response.Success(c, u)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	return
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.DeviceGroupForm true "Device group form payload"
// @Success 200 {object} response.Response{data=model.DeviceGroup}
// @Failure 500 {object} response.Response
// @Router /admin/device_group/create [post]
// @Security token
func (ct *DeviceGroup) Create(c *gin.Context) {
	f := &admin.DeviceGroupForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		orgID, ok := adminTenantCreateOrganization(c, scope)
		if !ok {
			return
		}
		u := f.ToDeviceGroup()
		err := service.AllService.GroupService.DeviceGroupCreateInScope(scope, orgID, u)
		if err != nil {
			if response.FailEntitlement(c, err) {
				return
			}
			switch {
			case errors.Is(err, service.ErrOrganizationDisabled),
				errors.Is(err, service.ErrOrgContextDenied),
				errors.Is(err, service.ErrOrgSelectionRequired),
				errors.Is(err, service.ErrOrgSelectionInvalid),
				errors.Is(err, service.ErrScopeInvalid):
				response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			default:
				response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
			}
			return
		}
		response.Success(c, nil)
		return
	}
	u := f.ToDeviceGroup()
	err := service.AllService.GroupService.DeviceGroupCreate(u)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the device-group list"
// @Param page_size query int false "Number of device groups per page"
// @Param name query string false "Group name filter"
// @Param sort_by query string false "Sort field: name"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.GroupList}
// @Failure 500 {object} response.Response
// @Router /admin/device_group/list [get]
// @Security token
func (ct *DeviceGroup) List(c *gin.Context) {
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
	where := func(tx *gorm.DB) {
		if query.Name != "" {
			tx.Where("name like ?", "%"+query.Name+"%")
		}
		tx.Clauses(order)
	}
	var res *model.DeviceGroupList
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		res, err = service.AllService.GroupService.DeviceGroupListInScope(scope, query.Page, query.PageSize, where)
	} else {
		res, err = service.AllService.GroupService.DeviceGroupListChecked(query.Page, query.PageSize, where)
	}
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	response.Success(c, res)
}

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.DeviceGroupForm true "Device group update form payload"
// @Success 200 {object} response.Response{data=model.Group}
// @Failure 500 {object} response.Response
// @Router /admin/device_group/update [post]
// @Security token
func (ct *DeviceGroup) Update(c *gin.Context) {
	f := &admin.DeviceGroupForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		err := service.AllService.GroupService.DeviceGroupUpdateInScope(scope, f.ToDeviceGroup())
		if err != nil {
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			case errors.Is(err, service.ErrOrganizationDisabled),
				errors.Is(err, service.ErrOrgContextDenied),
				errors.Is(err, service.ErrScopeInvalid):
				response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			default:
				response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
			}
			return
		}
		response.Success(c, nil)
		return
	}
	u := f.ToDeviceGroup()
	err := service.AllService.GroupService.DeviceGroupUpdate(u)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Delete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.DeviceGroupForm true "Device group deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/device_group/delete [post]
// @Security token
func (ct *DeviceGroup) Delete(c *gin.Context) {
	f := &admin.DeviceGroupForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.Id
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		err := service.AllService.GroupService.DeviceGroupDeleteInScope(scope, id, service.AllService.UserService.CurUser(c))
		if err != nil {
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			case errors.Is(err, service.ErrOrganizationDisabled),
				errors.Is(err, service.ErrOrgContextDenied),
				errors.Is(err, service.ErrScopeInvalid):
				response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			default:
				response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
			}
			return
		}
		response.Success(c, nil)
		return
	}
	u := service.AllService.GroupService.DeviceGroupInfoById(f.Id)
	if u.Id > 0 {
		err := service.AllService.GroupService.DeviceGroupDelete(u, service.AllService.UserService.CurUser(c))
		if err == nil {
			response.Success(c, nil)
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
}
