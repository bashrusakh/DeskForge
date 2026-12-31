package admin

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

type Group struct {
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
// @Router /admin/group/detail/{id} [get]
// @Security token
func (ct *Group) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	u := service.AllService.GroupService.InfoById(uint(iid))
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
// @Param body body admin.GroupForm true "Group form payload"
// @Success 200 {object} response.Response{data=model.Group}
// @Failure 500 {object} response.Response
// @Router /admin/group/create [post]
// @Security token
func (ct *Group) Create(c *gin.Context) {
	f := &admin.GroupForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.ToGroup()
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		orgID, ok := adminTenantCreateOrganization(c, scope)
		if !ok {
			return
		}
		err := service.AllService.GroupService.CreateInScope(scope, orgID, u)
		if err != nil {
			switch {
			case errors.Is(err, service.ErrOrganizationDisabled),
				errors.Is(err, service.ErrOrgContextDenied),
				errors.Is(err, service.ErrOrgSelectionRequired),
				errors.Is(err, service.ErrOrgSelectionInvalid),
				errors.Is(err, service.ErrScopeInvalid),
				errors.Is(err, service.ErrOrgScopeRequired):
				response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			default:
				response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
			}
			return
		}
		response.Success(c, nil)
		return
	}
	err := service.AllService.GroupService.Create(u)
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
// @Param page query int false "Page number for the group list"
// @Param page_size query int false "Number of groups per page"
// @Param name query string false "Group name filter"
// @Param sort_by query string false "Sort field: name"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.GroupList}
// @Failure 500 {object} response.Response
// @Router /admin/group/list [get]
// @Security token
func (ct *Group) List(c *gin.Context) {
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
	res, err := service.AllService.GroupService.ListChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
		if query.Name != "" {
			tx.Where("name like ?", "%"+query.Name+"%")
		}
		tx.Clauses(order)
	})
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
// @Param body body admin.GroupForm true "Group update form payload"
// @Success 200 {object} response.Response{data=model.Group}
// @Failure 500 {object} response.Response
// @Router /admin/group/update [post]
// @Security token
func (ct *Group) Update(c *gin.Context) {
	f := &admin.GroupForm{}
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
	u := f.ToGroup()
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		err := service.AllService.GroupService.UpdateInScope(scope, u)
		if err != nil {
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			case errors.Is(err, service.ErrOrgContextDenied),
				errors.Is(err, service.ErrOrgScopeRequired),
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
	err := service.AllService.GroupService.Update(u)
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
// @Param body body admin.GroupForm true "Group deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/group/delete [post]
// @Security token
func (ct *Group) Delete(c *gin.Context) {
	f := &admin.GroupForm{}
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
		err := service.AllService.GroupService.DeleteInScope(scope, f.Id, service.AllService.UserService.CurUser(c))
		if err != nil {
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			case errors.Is(err, service.ErrOrgContextDenied),
				errors.Is(err, service.ErrOrgScopeRequired),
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
	u := service.AllService.GroupService.InfoById(f.Id)
	if u.Id > 0 {
		err := service.AllService.GroupService.Delete(u, service.AllService.UserService.CurUser(c))
		if err == nil {
			response.Success(c, nil)
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
}
