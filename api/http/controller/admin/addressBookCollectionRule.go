package admin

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
	"strconv"
)

type AddressBookCollectionRule struct {
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the collection-rule list"
// @Param page_size query int false "Number of collection rules per page"
// @Param is_my query int false "Filter for rules owned by the current user"
// @Param user_id query int false "id"
// @Param collection_id query int false "id"
// @Success 200 {object} response.Response{data=model.AddressBookCollectionRuleList}
// @Failure 500 {object} response.Response
// @Router /admin/address_book_collection_rule/list [get]
// @Security token
func (abcr *AddressBookCollectionRule) List(c *gin.Context) {
	query := &admin.AddressBookCollectionRuleQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	res, err := service.AllService.AddressBookService.ListRulesChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
		if query.UserId > 0 {
			tx.Where("user_id = ?", query.UserId)
		}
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

// Detail
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param id path int true "ID"
// @Success 200 {object} response.Response{data=model.AddressBookCollectionRule}
// @Failure 500 {object} response.Response
// @Router /admin/address_book_collection_rule/detail/{id} [get]
// @Security token
func (abcr *AddressBookCollectionRule) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	t := service.AllService.AddressBookService.RuleInfoById(uint(iid))
	if t.Id > 0 {
		response.Success(c, t)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body model.AddressBookCollectionRule true "Address book collection rule form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book_collection_rule/create [post]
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
	t := f
	msg, res, checkErr := abcr.checkForm(t)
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

func (abcr *AddressBookCollectionRule) CheckForm(t *model.AddressBookCollectionRule) (string, bool) {
	msg, res, err := abcr.checkForm(t)
	if err != nil {
		return "ParamsError", false
	}
	return msg, res
}

func (abcr *AddressBookCollectionRule) checkForm(t *model.AddressBookCollectionRule) (string, bool, error) {
	if t.UserId == 0 {
		return "ParamsError", false, nil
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
	} else if t.Type == model.ShareAddressBookRuleTypeGroup {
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
// @Param body body model.AddressBookCollectionRule true "Address book collection rule update form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book_collection_rule/update [post]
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
	t := f
	msg, res, checkErr := abcr.checkForm(t)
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
// @Param body body model.AddressBookCollectionRule true "Address book collection rule deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/address_book_collection_rule/delete [post]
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
	ex, lookupErr := service.AllService.AddressBookService.RuleInfoByIdChecked(f.Id)
	if lookupErr != nil {
		if service.OrganizationsFeatureEnabled() {
			response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "AuthDatabaseUnavailable")
			return
		}
		ex = nil
	}
	if ex == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	err := service.AllService.AddressBookService.DeleteRule(ex)
	if err == nil {
		response.Success(c, nil)
		return
	}
	respondRuleMutationError(c, err)
}
