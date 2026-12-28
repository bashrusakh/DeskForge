package my

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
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
	res, err := service.AllService.TagService.ListChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
		tx.Preload("Collection", func(txc *gorm.DB) *gorm.DB {
			return txc.Select("id,name").Where("user_id = ?", query.UserId)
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
	if t.CollectionId > 0 {
		owner, err := service.AllService.AddressBookService.CheckCollectionOwnerChecked(t.UserId, t.CollectionId)
		if err != nil {
			if service.OrganizationsFeatureEnabled() {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			owner = false
		}
		if !owner {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
	}
	err := service.AllService.TagService.Create(t)
	if err != nil {
		if msg := tagMutationDenial(err); msg != "" {
			response.Fail(c, 101, response.TranslateMsg(c, msg))
			return
		}
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

func tagMutationDenial(err error) string {
	switch {
	case errors.Is(err, service.ErrTagCollectionOwnerInvalid), errors.Is(err, gorm.ErrInvalidData):
		return "ParamsError"
	case errors.Is(err, gorm.ErrRecordNotFound):
		return "ItemNotFound"
	default:
		return ""
	}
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
	if f.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}
	var ex *model.Tag
	var lookupErr error
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr = service.AllService.TagService.InfoByIdAndOwnerChecked(u.Id, f.Id)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	} else {
		ex, lookupErr = service.AllService.TagService.InfoByIdChecked(f.Id)
		if lookupErr != nil {
			ex = nil
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if ex.UserId != u.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
			return
		}
	}

	t := f.ToTag()
	if t.CollectionId > 0 {
		owner, err := service.AllService.AddressBookService.CheckCollectionOwnerChecked(t.UserId, t.CollectionId)
		if err != nil {
			if service.OrganizationsFeatureEnabled() {
				response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
				return
			}
			owner = false
		}
		if !owner {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
	}
	err := service.AllService.TagService.Update(t)
	if err != nil {
		if msg := tagMutationDenial(err); msg != "" {
			response.Fail(c, 101, response.TranslateMsg(c, msg))
			return
		}
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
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
	u := service.AllService.UserService.CurUser(c)
	var ex *model.Tag
	var lookupErr error
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr = service.AllService.TagService.InfoByIdAndOwnerChecked(u.Id, f.Id)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	} else {
		ex, lookupErr = service.AllService.TagService.InfoByIdChecked(f.Id)
		if lookupErr != nil {
			ex = nil
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if ex.UserId != u.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
			return
		}
	}
	err := service.AllService.TagService.Delete(ex)
	if err != nil {
		if msg := tagMutationDenial(err); msg != "" {
			response.Fail(c, 101, response.TranslateMsg(c, msg))
			return
		}
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}
