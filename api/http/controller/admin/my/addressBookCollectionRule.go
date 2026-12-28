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
	query := &admin.AddressBookCollectionRuleQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	query.UserId = int(u.Id)

	res, err := service.AllService.AddressBookService.ListRulesChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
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
	f := &model.AddressBookCollectionRule{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id != 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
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
	msg, res, checkErr := abcr.checkForm(u, t)
	if checkErr != nil {
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
		return
	}
	if !res {
		response.Fail(c, 101, response.TranslateMsg(c, msg))
		return
	}
	err := service.AllService.AddressBookService.CreateRule(t)
	if err != nil {
		respondRuleMutationError(c, err)
		return
	}
	response.Success(c, nil)
}

func respondRuleMutationError(c *gin.Context, err error) {
	flagOn := service.OrganizationsFeatureEnabled()
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	case errors.Is(err, service.ErrAddressBookCollectionRuleExists):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemExists"))
	case errors.Is(err, service.ErrAddressBookCollectionRuleInvalid), errors.Is(err, gorm.ErrInvalidData):
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
	case service.IsOrgScopeDenial(err):
		if flagOn {
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		}
	case flagOn:
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
	default:
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
	}
}

func (abcr *AddressBookCollectionRule) CheckForm(u *model.User, t *model.AddressBookCollectionRule) (string, bool) {
	msg, res, err := abcr.checkForm(u, t)
	if err != nil {
		return "ParamsError", false
	}
	return msg, res
}

func (abcr *AddressBookCollectionRule) checkForm(u *model.User, t *model.AddressBookCollectionRule) (string, bool, error) {
	if t.UserId != u.Id {
		return "NoAccess", false, nil
	}
	flagOn := service.OrganizationsFeatureEnabled()
	if flagOn {
		if service.DB == nil {
			return "", false, errors.New("validate address book collection rule: database is nil")
		}
		if err := service.ValidateAddressBookCollectionRuleWrite(service.DB, t); err != nil {
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				return "ItemNotFound", false, nil
			case errors.Is(err, service.ErrAddressBookCollectionRuleInvalid), service.IsOrgScopeDenial(err):
				return "ParamsError", false, nil
			default:
				return "", false, err
			}
		}
	}
	if t.CollectionId > 0 {
		if flagOn {
			owner, err := service.AllService.AddressBookService.CheckCollectionOwnerChecked(t.UserId, t.CollectionId)
			if err != nil {
				return "", false, err
			}
			if !owner {
				return "ParamsError", false, nil
			}
		} else if !service.AllService.AddressBookService.CheckCollectionOwner(t.UserId, t.CollectionId) {
			return "ParamsError", false, nil
		}
	}

	//check to_id
	if t.Type == model.ShareAddressBookRuleTypePersonal {
		if t.ToId == t.UserId {
			return "CannotShareToSelf", false, nil
		}
		if flagOn {
			tou, err := service.AllService.UserService.InfoByIdChecked(t.ToId)
			if err != nil {
				return "", false, err
			}
			if tou == nil {
				return "ItemNotFound", false, nil
			}
		} else {
			tou := service.AllService.UserService.InfoById(t.ToId)
			if tou.Id == 0 {
				return "ItemNotFound", false, nil
			}
		}

		//if tou.GroupId != u.GroupId {
		//	return "NoAccess", false
		//}
	} else if t.Type == model.ShareAddressBookRuleTypeGroup {

		//if t.ToId != u.GroupId {
		//	return "NoAccess", false
		//}

		if flagOn {
			tog, err := service.AllService.GroupService.InfoByIdChecked(t.ToId)
			if err != nil {
				return "", false, err
			}
			if tog == nil {
				return "ItemNotFound", false, nil
			}
		} else {
			tog := service.AllService.GroupService.InfoById(t.ToId)
			if tog.Id == 0 {
				return "ItemNotFound", false, nil
			}
		}
	} else {
		return "ParamsError", false, nil
	}

	if flagOn {
		ex, err := service.AllService.AddressBookService.RuleInfoByToIdAndCidChecked(t.Type, t.ToId, t.CollectionId)
		if err != nil {
			return "", false, err
		}
		if t.Id == 0 && ex != nil {
			return "ItemExists", false, nil
		}
		if t.Id > 0 && ex != nil && t.Id != ex.Id {
			return "ItemExists", false, nil
		}
	} else {
		ex := service.AllService.AddressBookService.RuleInfoByToIdAndCid(t.Type, t.ToId, t.CollectionId)
		if t.Id == 0 && ex.Id > 0 {
			return "ItemExists", false, nil
		}
		if t.Id > 0 && ex.Id > 0 && t.Id != ex.Id {
			return "ItemExists", false, nil
		}
	}
	return "", true, nil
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

	var ex *model.AddressBookCollectionRule
	var lookupErr error
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr = service.AllService.AddressBookService.RuleInfoByIdAndOwnerChecked(u.Id, f.Id)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	} else {
		ex, lookupErr = service.AllService.AddressBookService.RuleInfoByIdChecked(f.Id)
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
	t := f
	msg, res, checkErr := abcr.checkForm(u, t)
	if checkErr != nil {
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
		return
	}
	if !res {
		response.Fail(c, 101, response.TranslateMsg(c, msg))
		return
	}
	err := service.AllService.AddressBookService.UpdateRule(t)
	if err != nil {
		respondRuleMutationError(c, err)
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
	u := service.AllService.UserService.CurUser(c)
	var ex *model.AddressBookCollectionRule
	var lookupErr error
	if service.OrganizationsFeatureEnabled() {
		ex, lookupErr = service.AllService.AddressBookService.RuleInfoByIdAndOwnerChecked(u.Id, f.Id)
		if lookupErr != nil {
			respondMyDatabaseUnavailable(c)
			return
		}
		if ex == nil {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
	} else {
		ex, lookupErr = service.AllService.AddressBookService.RuleInfoByIdChecked(f.Id)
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

	err := service.AllService.AddressBookService.DeleteRule(ex)
	if err == nil {
		response.Success(c, nil)
		return
	}
	respondRuleMutationError(c, err)
}
