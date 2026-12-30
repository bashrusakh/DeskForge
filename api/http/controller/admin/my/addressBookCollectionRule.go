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

type AddressBookCollectionRule struct {
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for personal address book collection rules"
// @Param page_size query int false "Number of personal collection rules per page"
// @Param is_my query int false "Filter for rules owned by the current user"
// @Param user_id query int false "id"
// @Param collection_id query int false "id"
// @Success 200 {object} response.Response{data=model.AddressBookCollectionRuleList}
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection_rule/list [get]
// @Security token
func (abcr *AddressBookCollectionRule) List(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	query := &admin.AddressBookCollectionRuleQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	query.UserId = int(u.Id)

	res, err := service.AllService.AddressBookService.ListRulesInScope(scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ?", query.UserId)
		if query.CollectionId > 0 {
			tx.Where("collection_id = ?", query.CollectionId)
		}
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load access rules")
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
// @Param body body model.AddressBookCollectionRule true "Personal address book collection rule form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection_rule/create [post]
// @Security token
func (abcr *AddressBookCollectionRule) Create(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &model.AddressBookCollectionRule{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if f.Type != model.ShareAddressBookRuleTypePersonal && f.Type != model.ShareAddressBookRuleTypeGroup {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	//t := f.ToAddressBookCollection()
	t := f
	u := service.AllService.UserService.CurUser(c)
	t.UserId = u.Id
	if service.OrganizationsFeatureEnabled() {
		t.Id = 0
	}
	msg, res := abcr.CheckForm(u, t)
	if !res {
		response.Fail(c, 101, response.TranslateMsg(c, msg))
		return
	}
	var err error
	if service.OrganizationsFeatureEnabled() {
		err = service.AllService.AddressBookService.CreateRuleInScope(scope, t)
		if errors.Is(err, service.ErrRuleOrganizationInvalid) || errors.Is(err, service.ErrRuleGranteeGlobalStaff) {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
	} else {
		err = service.AllService.AddressBookService.CreateRule(t)
	}
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

func (abcr *AddressBookCollectionRule) CheckForm(u *model.User, t *model.AddressBookCollectionRule) (string, bool) {
	if t.UserId != u.Id {
		return "NoAccess", false
	}
	if t.CollectionId > 0 && !service.AllService.AddressBookService.CheckCollectionOwner(t.UserId, t.CollectionId) {
		return "ParamsError", false
	}

	//check to_id
	if t.Type == model.ShareAddressBookRuleTypePersonal {
		if t.ToId == t.UserId {
			return "CannotShareToSelf", false
		}
		tou := service.AllService.UserService.InfoById(t.ToId)
		if tou.Id == 0 {
			return "ItemNotFound", false
		}

		//if tou.GroupId != u.GroupId {
		//	return "NoAccess", false
		//}
	} else if t.Type == model.ShareAddressBookRuleTypeGroup {

		//if t.ToId != u.GroupId {
		//	return "NoAccess", false
		//}

		tog := service.AllService.GroupService.InfoById(t.ToId)
		if tog.Id == 0 {
			return "ItemNotFound", false
		}
	} else {
		return "ParamsError", false
	}

	ex := service.AllService.AddressBookService.RuleInfoByToIdAndCid(t.Type, t.ToId, t.CollectionId)
	if t.Id == 0 && ex.Id > 0 {
		return "ItemExists", false
	}
	if t.Id > 0 && ex.Id > 0 && t.Id != ex.Id {
		return "ItemExists", false
	}
	return "", true
}

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body model.AddressBookCollectionRule true "Personal address book collection rule update form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection_rule/update [post]
// @Security token
func (abcr *AddressBookCollectionRule) Update(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &model.AddressBookCollectionRule{}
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

	ex := service.AllService.AddressBookService.RuleInfoById(f.Id)
	if ex.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if ex.UserId != u.Id {
		if service.OrganizationsFeatureEnabled() {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "NoAccess"))
		}
		return
	}
	t := f
	if service.OrganizationsFeatureEnabled() {
		t.UserId = u.Id
	}
	msg, res := abcr.CheckForm(u, t)
	if !res {
		response.Fail(c, 101, response.TranslateMsg(c, msg))
		return
	}
	var err error
	if service.OrganizationsFeatureEnabled() {
		err = service.AllService.AddressBookService.UpdateRuleInScope(scope, t)
		if errors.Is(err, service.ErrRuleOrganizationInvalid) || errors.Is(err, service.ErrRuleGranteeGlobalStaff) {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
			return
		}
	} else {
		err = service.AllService.AddressBookService.UpdateRule(t)
	}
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
// @Param body body model.AddressBookCollectionRule true "Personal address book collection rule deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/address_book_collection_rule/delete [post]
// @Security token
func (abcr *AddressBookCollectionRule) Delete(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &model.AddressBookCollectionRule{}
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
	ex := service.AllService.AddressBookService.RuleInfoById(f.Id)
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
		err = service.AllService.AddressBookService.DeleteRuleInScope(scope, ex)
	} else {
		err = service.AllService.AddressBookService.DeleteRule(ex)
	}
	if err == nil {
		response.Success(c, nil)
		return
	}
	if service.OrganizationsFeatureEnabled() && errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
}
