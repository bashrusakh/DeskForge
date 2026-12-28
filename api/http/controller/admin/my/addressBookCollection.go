package my

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type AddressBookCollection struct {
}

func respondMyCollectionMutationError(c *gin.Context, err error, ownerID, id uint) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if service.OrganizationsFeatureEnabled() {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		ex, lookupErr := service.AllService.AddressBookService.CollectionInfoByIdChecked(id)
		if lookupErr != nil || ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if ex.UserId != ownerID {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if errors.Is(err, service.ErrAddressBookCollectionInvalid) || errors.Is(err, gorm.ErrInvalidData) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if service.OrganizationsFeatureEnabled() {
		respondMyDatabaseUnavailable(c)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body model.AddressBookCollection true "Personal address book collection form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection/create [post]
// @Security token
func (abc *AddressBookCollection) Create(c *gin.Context) {
	f := &model.AddressBookCollection{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.UserService.CurUser(c)
	f.UserId = u.Id
	err := service.AllService.AddressBookService.CreateCollection(f)
	if err != nil {
		if errors.Is(err, service.ErrAddressBookCollectionInvalid) || errors.Is(err, gorm.ErrInvalidData) {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
		if service.OrganizationsFeatureEnabled() {
			respondMyDatabaseUnavailable(c)
			return
		}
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
// @Param page query int false "Page number for the personal address book collection list"
// @Param page_size query int false "Number of personal address book collections per page"
// @Param sort_by query string false "Sort field: name, created_at"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.AddressBookCollectionList}
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection/list [get]
// @Security token
func (abc *AddressBookCollection) List(c *gin.Context) {
	query := &admin.AddressBookCollectionQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	query.UserId = int(u.Id)
	order, err := query.CollectionOrder(false)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.AddressBookService.ListCollectionChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ?", query.UserId)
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
// @Param body body model.AddressBookCollection true "Personal address book collection update form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection/update [post]
// @Security token
func (abc *AddressBookCollection) Update(c *gin.Context) {
	f := &model.AddressBookCollection{}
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
	//if f.UserId != u.Id {
	//	response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
	//	return
	//}
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr := service.AllService.AddressBookService.CollectionInfoByIdAndOwnerChecked(u.Id, f.Id)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if err := service.AllService.AddressBookService.UpdateCollectionOwned(f, u.Id); err != nil {
			respondMyCollectionMutationError(c, err, u.Id, f.Id)
			return
		}
		response.Success(c, nil)
		return
	}
	ex := service.AllService.AddressBookService.CollectionInfoById(f.Id)
	if ex.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if ex.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}

	err := service.AllService.AddressBookService.UpdateCollectionOwned(f, u.Id)
	if err != nil {
		respondMyCollectionMutationError(c, err, u.Id, f.Id)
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
// @Param body body model.AddressBookCollection true "Personal address book collection deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection/delete [post]
// @Security token
func (abc *AddressBookCollection) Delete(c *gin.Context) {
	f := &model.AddressBookCollection{}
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
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr := service.AllService.AddressBookService.CollectionInfoByIdAndOwnerChecked(u.Id, f.Id)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		if err := service.AllService.AddressBookService.DeleteCollectionOwned(ex, u.Id); err != nil {
			respondMyCollectionMutationError(c, err, u.Id, f.Id)
			return
		}
		response.Success(c, nil)
		return
	}
	ex := service.AllService.AddressBookService.CollectionInfoById(f.Id)
	if ex.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if ex.UserId != u.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		return
	}
	err := service.AllService.AddressBookService.DeleteCollectionOwned(ex, u.Id)
	if err == nil {
		response.Success(c, nil)
		return
	}
	respondMyCollectionMutationError(c, err, u.Id, f.Id)
}
