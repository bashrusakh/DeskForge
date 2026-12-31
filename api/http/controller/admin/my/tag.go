package my

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

type Tag struct{}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the personal tag list"
// @Param page_size query int false "Number of personal tags per page"
// @Param is_my query int false "Filter for tags owned by the current user"
// @Param user_id query int false "id"
// @Param collection_id query int false "Filter by address book collection ID"
// @Param sort_by query string false "Sort field: name"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.TagList}
// @Failure 500 {object} response.Response
// @Router /admin/my/tag/list [get]
// @Security token
func (ct *Tag) List(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	query := &admin.TagQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	query.UserId = int(u.Id)
	order, err := query.TagOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.TagService.ListInScope(scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		tx.Preload("Collection", func(txc *gorm.DB) *gorm.DB {
			return txc.Select("id,name")
		})
		tx.Where("user_id = ?", query.UserId)
		if query.CollectionId != nil && *query.CollectionId >= 0 {
			tx.Where("collection_id = ?", query.CollectionId)
		}
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	response.Success(c, res)
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.TagForm true "Personal tag form payload"
// @Success 200 {object} response.Response{data=model.Tag}
// @Failure 500 {object} response.Response
// @Router /admin/my/tag/create [post]
// @Security token
func (ct *Tag) Create(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &admin.TagForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	t := f.ToTag()
	u := service.AllService.UserService.CurUser(c)
	t.UserId = u.Id
	if service.OrganizationsFeatureEnabled() {
		t.Id = 0
		if t.CollectionId > 0 && !service.AllService.AddressBookService.CheckCollectionOwner(t.UserId, t.CollectionId) {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
	}
	var err error
	if service.OrganizationsFeatureEnabled() {
		err = service.AllService.TagService.CreateInScope(scope, t)
	} else {
		err = service.AllService.TagService.Create(t)
	}
	if err != nil {
		if service.OrganizationsFeatureEnabled() && errors.Is(err, gorm.ErrInvalidData) {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.TagForm true "Personal tag update form payload"
// @Success 200 {object} response.Response{data=model.Tag}
// @Failure 500 {object} response.Response
// @Router /admin/my/tag/update [post]
// @Security token
func (ct *Tag) Update(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &admin.TagForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	u := service.AllService.UserService.CurUser(c)
	flagOn := service.OrganizationsFeatureEnabled()
	if flagOn {
		f.UserId = u.Id
	} else if f.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}
	ex := service.AllService.TagService.InfoById(f.Id)
	if ex.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if ex.UserId != u.Id {
		if flagOn {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		}
		return
	}

	t := f.ToTag()
	t.UserId = u.Id
	if t.CollectionId > 0 && !service.AllService.AddressBookService.CheckCollectionOwner(t.UserId, t.CollectionId) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	var err error
	if flagOn {
		err = service.AllService.TagService.UpdateInScope(scope, t)
	} else {
		err = service.AllService.TagService.Update(t)
	}
	if err != nil {
		if flagOn && errors.Is(err, gorm.ErrInvalidData) {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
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
// @Param body body admin.TagForm true "Personal tag deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/tag/delete [post]
// @Security token
func (ct *Tag) Delete(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &admin.TagForm{}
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
	ex := service.AllService.TagService.InfoById(f.Id)
	if ex.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if ex.UserId != u.Id {
		if service.OrganizationsFeatureEnabled() {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		}
		return
	}
	var err error
	if service.OrganizationsFeatureEnabled() {
		err = service.AllService.TagService.DeleteInScope(scope, ex)
	} else {
		err = service.AllService.TagService.Delete(ex)
	}
	if err == nil {
		response.Success(c, nil)
		return
	}
	response.Fail(c, 101, err.Error())
	return
}
