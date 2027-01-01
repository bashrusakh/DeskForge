package admin

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type DeviceGroup struct {
}

// deviceGroupDetailInScope renders one device group inside scope.
func deviceGroupDetailInScope(c *gin.Context, scope service.Scope, id uint) {
	u, err := service.AllService.GroupService.DeviceGroupInfoByIdInScope(scope, id)
	if err == nil {
		response.Success(c, u)
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	response.FailStatus(c, 500, 500, "failed to load device group")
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
		deviceGroupDetailInScope(c, scope, uint(iid))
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
func bindDeviceGroupCreateForm(c *gin.Context) (*admin.DeviceGroupForm, bool) {
	f := &admin.DeviceGroupForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return nil, false
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return nil, false
	}
	return f, true
}

// deviceGroupCreateInScope creates one device group inside scope's organization.
func deviceGroupCreateInScope(c *gin.Context, scope service.Scope, orgID uint, u *model.DeviceGroup, actor *model.User) {
	err := service.AllService.GroupService.DeviceGroupCreateInScope(scope, orgID, u, actor)
	if err != nil {
		if response.FailEntitlement(c, err) {
			return
		}
		switch {
		case errors.Is(err, service.ErrOrgPermissionDenied):
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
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
}

func (ct *DeviceGroup) Create(c *gin.Context) {
	f, ok := bindDeviceGroupCreateForm(c)
	if !ok {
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
		deviceGroupCreateInScope(c, scope, orgID, f.ToDeviceGroup(), service.AllService.UserService.CurUser(c))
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
func bindDeviceGroupQuery(c *gin.Context) (*admin.GroupQuery, clause.OrderBy, bool) {
	query := &admin.GroupQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return nil, clause.OrderBy{}, false
	}
	order, err := query.GroupOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return nil, clause.OrderBy{}, false
	}
	return query, order, true
}

func deviceGroupListWhere(query *admin.GroupQuery, order clause.OrderBy) func(*gorm.DB) {
	return func(tx *gorm.DB) {
		if query.Name != "" {
			tx.Where("name like ?", "%"+query.Name+"%")
		}
		tx.Clauses(order)
	}
}

// deviceGroupListInScope renders the device-group directory inside scope.
func deviceGroupListInScope(c *gin.Context, scope service.Scope, query *admin.GroupQuery, order clause.OrderBy) {
	res, err := service.AllService.GroupService.DeviceGroupListInScope(
		scope, query.Page, query.PageSize, deviceGroupListWhere(query, order),
	)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	response.Success(c, res)
}

func (ct *DeviceGroup) List(c *gin.Context) {
	query, order, ok := bindDeviceGroupQuery(c)
	if !ok {
		return
	}
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		deviceGroupListInScope(c, scope, query, order)
		return
	}
	res, err := service.AllService.GroupService.DeviceGroupListChecked(
		query.Page, query.PageSize, deviceGroupListWhere(query, order),
	)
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
func bindDeviceGroupUpdateForm(c *gin.Context) (*admin.DeviceGroupForm, bool) {
	f := &admin.DeviceGroupForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return nil, false
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return nil, false
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return nil, false
	}
	return f, true
}

// deviceGroupUpdateInScope renames one device group inside scope.
func deviceGroupUpdateInScope(c *gin.Context, scope service.Scope, u *model.DeviceGroup, actor *model.User) {
	err := service.AllService.GroupService.DeviceGroupUpdateInScope(scope, u, actor)
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		case errors.Is(err, service.ErrOrganizationDisabled),
			errors.Is(err, service.ErrOrgContextDenied),
			errors.Is(err, service.ErrOrgPermissionDenied),
			errors.Is(err, service.ErrScopeInvalid):
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		default:
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		}
		return
	}
	response.Success(c, nil)
}

func (ct *DeviceGroup) Update(c *gin.Context) {
	f, ok := bindDeviceGroupUpdateForm(c)
	if !ok {
		return
	}
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		deviceGroupUpdateInScope(c, scope, f.ToDeviceGroup(), service.AllService.UserService.CurUser(c))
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
func bindDeviceGroupDeleteForm(c *gin.Context) (uint, bool) {
	f := &admin.DeviceGroupForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return 0, false
	}
	id := f.Id
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return 0, false
	}
	return id, true
}

// deviceGroupDeleteInScope deletes one device group inside scope.
func deviceGroupDeleteInScope(c *gin.Context, scope service.Scope, id uint, operator *model.User) {
	err := service.AllService.GroupService.DeviceGroupDeleteInScope(scope, id, operator)
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		case errors.Is(err, service.ErrOrganizationDisabled),
			errors.Is(err, service.ErrOrgContextDenied),
			errors.Is(err, service.ErrOrgPermissionDenied),
			errors.Is(err, service.ErrScopeInvalid):
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		default:
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		}
		return
	}
	response.Success(c, nil)
}

func (ct *DeviceGroup) Delete(c *gin.Context) {
	id, ok := bindDeviceGroupDeleteForm(c)
	if !ok {
		return
	}
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		deviceGroupDeleteInScope(c, scope, id, service.AllService.UserService.CurUser(c))
		return
	}
	u := service.AllService.GroupService.DeviceGroupInfoById(id)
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
