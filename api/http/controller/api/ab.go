package api

import (
	"encoding/json"
	"errors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"net/http"
	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/http/response/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
	"strconv"
	"strings"
)

type Ab struct {
}

var errAbParams = errors.New("ParamsError")

func abAuthUnavailable(c *gin.Context) {
	c.JSON(http.StatusServiceUnavailable, response.ErrorResponse{Error: "AuthDatabaseUnavailable"})
}

func (a *Ab) requestPrincipal(c *gin.Context, u *model.User) (*service.ScopedPrincipal, error) {
	if !service.OrganizationsFeatureEnabled() {
		return nil, nil
	}
	return service.RequestScopedPrincipal(c, u)
}

func (a *Ab) failRequestScope(c *gin.Context, err error) {
	if service.IsOrgScopeDenial(err) {
		response.Error(c, response.TranslateMsg(c, "ParamsError"))
		return
	}
	abAuthUnavailable(c)
}

func abStoreLoadFailed(c *gin.Context, message string) {
	if service.OrganizationsFeatureEnabled() {
		abAuthUnavailable(c)
		return
	}
	c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: message})
}

func abStoreFailed(c *gin.Context, message string, err error) {
	if service.OrganizationsFeatureEnabled() {
		if response.ErrorEntitlement(c, err) {
			return
		}
		abAuthUnavailable(c)
		return
	}
	response.Error(c, response.TranslateMsg(c, message)+err.Error())
}

func abTagByName(uid uint, name string, cid uint) (*model.Tag, error) {
	if service.OrganizationsFeatureEnabled() {
		return service.AllService.TagService.InfoByUserIdAndNameAndCollectionIdChecked(uid, name, cid)
	}
	return service.AllService.TagService.InfoByUserIdAndNameAndCollectionId(uid, name, cid), nil
}

func abAddressBookEntry(uid uint, id string, cid uint) (*model.AddressBook, error) {
	if service.OrganizationsFeatureEnabled() {
		return service.AllService.AddressBookService.InfoByUserIdAndIdAndCidChecked(uid, id, cid)
	}
	return service.AllService.AddressBookService.InfoByUserIdAndIdAndCid(uid, id, cid), nil
}

func abTagMutationFailed(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if service.OrganizationsFeatureEnabled() &&
		(errors.Is(err, service.ErrTagCollectionOwnerInvalid) || errors.Is(err, gorm.ErrInvalidData)) {
		response.Error(c, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	abStoreFailed(c, "OperationFailed", err)
}

func abAddressBookCreateFailed(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	if errors.Is(err, service.ErrAddressBookCollectionOwnerInvalid) || errors.Is(err, gorm.ErrInvalidData) {
		response.Error(c, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	abStoreFailed(c, "OperationFailed", err)
}

// PTags
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {object} model.TagList
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/tags/{guid} [post]
// @Security BearerAuth
func (a *Ab) PTags(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeRead) {
		return
	}
	tags, err := service.AllService.TagService.ListByUserIdAndCollectionIdChecked(uid, cid)
	if err != nil {
		abStoreLoadFailed(c, "failed to load tags")
		return
	}
	c.JSON(http.StatusOK, tags.Tags)
}

// TagAdd
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/tag/add/{guid} [post]
// @Security BearerAuth
func (a *Ab) TagAdd(c *gin.Context) {

	f := &requstform.TagAddForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeWrite) {
		return
	}

	t := f.ToTag()
	t.UserId = uid
	t.CollectionId = cid
	tag, err := abTagByName(uid, t.Name, cid)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	if tag != nil && tag.Id != 0 {
		response.Error(c, response.TranslateMsg(c, "ItemExists"))
		return
	}
	err = service.AllService.TagService.Create(t)
	if err != nil {
		abTagMutationFailed(c, err)
		return
	}
	c.String(http.StatusOK, "")
}

// TagRename
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/tag/rename/{guid} [put]
// @Security BearerAuth
func (a *Ab) TagRename(c *gin.Context) {

	t := &requstform.TagRenameForm{}
	err := c.ShouldBindJSON(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeWrite) {
		return
	}

	tag, err := abTagByName(uid, t.Old, cid)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	if tag == nil || tag.Id == 0 {
		response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	ntag, err := abTagByName(uid, t.New, cid)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	if ntag != nil && ntag.Id != 0 {
		response.Error(c, response.TranslateMsg(c, "ItemExists"))
		return
	}
	tag.Name = t.New
	err = service.AllService.TagService.UpdateOwnedInCollection(tag, uid, cid)
	if err != nil {
		abTagMutationFailed(c, err)
		return
	}
	c.String(http.StatusOK, "")
}

// TagUpdate
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/tag/update/{guid} [put]
// @Security BearerAuth
func (a *Ab) TagUpdate(c *gin.Context) {
	t := &requstform.TagColorForm{}
	err := c.ShouldBindJSON(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeWrite) {
		return
	}

	tag, err := abTagByName(uid, t.Name, cid)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	if tag == nil || tag.Id == 0 {
		response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	tag.Color = t.Color
	err = service.AllService.TagService.UpdateOwnedInCollection(tag, uid, cid)
	if err != nil {
		abTagMutationFailed(c, err)
		return
	}
	c.String(http.StatusOK, "")
}

// TagDel
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/tag/{guid} [delete]
// @Security BearerAuth
func (a *Ab) TagDel(c *gin.Context) {

	t := &[]string{}
	err := c.ShouldBind(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	//fmt.Println(t)
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeFullControl) {
		return
	}

	for _, name := range *t {
		tag, err := abTagByName(uid, name, cid)
		if err != nil {
			abAuthUnavailable(c)
			return
		}
		if tag == nil || tag.Id == 0 {
			response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		err = service.AllService.TagService.DeleteOwnedInCollection(uid, cid, tag.Id)
		if err != nil {
			abTagMutationFailed(c, err)
			return
		}
	}
	c.String(http.StatusOK, "")
}

// Personal
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param string body string false  "string valid"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /ab/personal [post]
// @Security BearerAuth
func (a *Ab) Personal(c *gin.Context) {
	user := service.AllService.UserService.CurUser(c)
	c.JSON(http.StatusOK, gin.H{
		"guid": a.ComposeGuid(user.GroupId, user.Id, 0),
		"name": user.Username,
		"rule": 3,
	})
}

// Settings
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param string body string false  "string valid"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /ab/settings [post]
// @Security BearerAuth
func (a *Ab) Settings(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"max_peer_one_ab": 0, //peerпјЊ0
	})
}

// SharedProfiles
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param current query int false "Current page number for shared profiles"
// @Param pageSize query int false "Page size for shared profiles"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /ab/shared/profiles [post]
// @Security BearerAuth
func (a *Ab) SharedProfiles(c *gin.Context) {

	var res []*api.SharedProfilesPayload

	user := service.AllService.UserService.CurUser(c)
	if service.OrganizationsFeatureEnabled() {
		a.sharedProfilesScoped(c, user)
		return
	}
	myAbCollectionList, err := service.AllService.AddressBookService.ListCollectionByUserIdChecked(user.Id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
		return
	}
	for _, ab := range myAbCollectionList.AddressBookCollection {
		res = append(res, &api.SharedProfilesPayload{
			Guid:  a.ComposeGuid(user.GroupId, user.Id, ab.Id),
			Name:  ab.Name,
			Owner: user.Username,
			Rule:  model.ShareAddressBookRuleRuleFullControl,
		})
	}

	allAbIds := make(map[uint]int) //mapпјЊRule
	allUserIds := make(map[uint]*model.User)
	rules, err := service.AllService.AddressBookService.CollectionReadRulesChecked(user)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
		return
	}
	for _, rule := range rules {

		r, ok := allAbIds[rule.CollectionId]
		if ok {

			if r < rule.Rule {
				allAbIds[rule.CollectionId] = rule.Rule
			}
		} else {
			allAbIds[rule.CollectionId] = rule.Rule
			allUserIds[rule.UserId] = nil
		}

	}
	abids := utils.Keys(allAbIds)
	collections, err := service.AllService.AddressBookService.ListCollectionByIdsChecked(abids)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
		return
	}

	ids := utils.Keys(allUserIds)
	allUsers, err := service.AllService.UserService.ListByIdsChecked(ids)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
		return
	}
	for _, u := range allUsers {
		allUserIds[u.Id] = u
	}

	for _, collection := range collections {
		_u, ok := allUserIds[collection.UserId]
		if !ok {
			continue
		}
		res = append(res, &api.SharedProfilesPayload{
			Guid:  a.ComposeGuid(_u.GroupId, _u.Id, collection.Id),
			Name:  collection.Name,
			Owner: _u.Username,
			Rule:  allAbIds[collection.Id],
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"total": 0, //len(res),
		"data":  res,
	})
}

func (a *Ab) sharedProfilesScoped(c *gin.Context, user *model.User) {
	principal, err := service.RequestScopedPrincipal(c, user)
	if err != nil {
		if service.IsOrgScopeDenial(err) {
			c.JSON(http.StatusUnauthorized, response.ErrorResponse{Error: "Unauthorized"})
		} else {
			abAuthUnavailable(c)
		}
		return
	}
	var res []*api.SharedProfilesPayload
	myAbCollectionList, err := service.AllService.AddressBookService.ListCollectionByUserIdChecked(principal.User.Id)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	for _, ab := range myAbCollectionList.AddressBookCollection {
		res = append(res, &api.SharedProfilesPayload{
			Guid:  a.ComposeGuid(principal.User.GroupId, principal.User.Id, ab.Id),
			Name:  ab.Name,
			Owner: principal.User.Username,
			Rule:  model.ShareAddressBookRuleRuleFullControl,
		})
	}
	allAbIds := make(map[uint]int)
	allUserIds := make(map[uint]*model.User)
	rules, err := service.AllService.AddressBookService.CollectionReadRulesCheckedForPrincipal(principal)
	if err != nil {
		if service.IsOrgScopeDenial(err) {
			c.JSON(http.StatusUnauthorized, response.ErrorResponse{Error: "Unauthorized"})
		} else {
			abAuthUnavailable(c)
		}
		return
	}
	for _, rule := range rules {
		if r, ok := allAbIds[rule.CollectionId]; ok {
			if r < rule.Rule {
				allAbIds[rule.CollectionId] = rule.Rule
			}
		} else {
			allAbIds[rule.CollectionId] = rule.Rule
			allUserIds[rule.UserId] = nil
		}
	}
	abids := utils.Keys(allAbIds)
	collections, err := service.AllService.AddressBookService.ListCollectionByIdsCheckedInScope(
		principal.Scope, abids)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	ids := utils.Keys(allUserIds)
	allUsers, err := service.AllService.UserService.ListByIdsCheckedInScope(principal.Scope, ids)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	for _, u := range allUsers {
		allUserIds[u.Id] = u
	}
	for _, collection := range collections {
		_u, ok := allUserIds[collection.UserId]
		if !ok || _u == nil {
			continue
		}
		res = append(res, &api.SharedProfilesPayload{
			Guid:  a.ComposeGuid(_u.GroupId, _u.Id, collection.Id),
			Name:  collection.Name,
			Owner: _u.Username,
			Rule:  allAbIds[collection.Id],
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"total": 0,
		"data":  res,
	})
}

// ParseGuid
func (a *Ab) ParseGuid(guid string) (gid, uid, cid uint) {
	//- guid
	guids := strings.Split(guid, "-")
	if len(guids) < 2 {
		return 0, 0, 0
	}
	if len(guids) != 3 {
		cid = 0
	} else {
		s, err := strconv.Atoi(guids[2])
		if err != nil {
			return 0, 0, 0
		}
		cid = uint(s)
	}
	g, err := strconv.Atoi(guids[0])
	if err != nil {
		return 0, 0, 0
	}
	gid = uint(g)
	u, err := strconv.Atoi(guids[1])
	if err != nil {
		return 0, 0, 0
	}
	uid = uint(u)
	return
}

// ComposeGuid
func (a *Ab) ComposeGuid(gid, uid, cid uint) string {
	return strconv.Itoa(int(gid)) + "-" + strconv.Itoa(int(uid)) + "-" + strconv.Itoa(int(cid))
}

// CheckGuid validates one address-book guid for a direct service caller that
// has no stored request principal. Request handlers reuse the stored principal
// through checkGuidForRequest and never call this method on the flag-on path.
func (a *Ab) CheckGuid(cu *model.User, guid string) (gid, uid, cid uint, err error) {
	if !service.OrganizationsFeatureEnabled() {
		return a.checkGuidLegacy(cu, guid)
	}
	if cu == nil || cu.Id == 0 {
		return 0, 0, 0, errAbParams
	}
	principal, resolveErr := service.ResolveScopedPrincipal(service.DB, cu.Id)
	if resolveErr != nil {
		if service.IsOrgScopeDenial(resolveErr) {
			return 0, 0, 0, errAbParams
		}
		return 0, 0, 0, resolveErr
	}
	return a.checkGuidWithPrincipal(cu, principal, guid)
}

func (a *Ab) checkGuidLegacy(cu *model.User, guid string) (gid, uid, cid uint, err error) {
	gid, uid, cid = a.ParseGuid(guid)
	err = nil
	if gid == 0 || uid == 0 {
		err = errAbParams
		return
	}
	u := &model.User{}
	if cu.Id == uid {
		u = cu
	} else {
		u = service.AllService.UserService.InfoById(uid)
	}
	if u == nil || u.Id == 0 {
		err = errAbParams
		return
	}
	if u.GroupId != gid {
		err = errAbParams
		return
	}
	if cid == 0 && cu.Id != uid {
		err = errAbParams
		return
	}
	if cid > 0 {
		c := service.AllService.AddressBookService.CollectionInfoById(cid)
		if c == nil || c.Id == 0 {
			err = errAbParams
			return
		}
		if c.UserId != uid {
			err = errAbParams
			return
		}
	}
	return
}

func (a *Ab) checkGuidWithPrincipal(cu *model.User, principal *service.ScopedPrincipal, guid string) (gid, uid, cid uint, err error) {
	gid, uid, cid = a.ParseGuid(guid)
	if gid == 0 || uid == 0 || cu == nil || cu.Id == 0 ||
		principal == nil || principal.User == nil || principal.User.Id != cu.Id ||
		!principal.Scope.Valid() {
		return gid, uid, cid, errAbParams
	}
	if principal.Scope.Global {
		return a.checkGuidLegacyChecked(principal.User, guid)
	}
	var owner *model.User
	if cu.Id == uid {
		owner = principal.User
	} else {
		owner, err = service.ActiveOrgMember(service.DB, principal.Scope.OrgId, uid)
		if err != nil {
			if service.IsOrgScopeDenial(err) {
				return gid, uid, cid, errAbParams
			}
			return gid, uid, cid, err
		}
	}
	if owner == nil || owner.Id == 0 || owner.GroupId != gid {
		return gid, uid, cid, errAbParams
	}
	if cid == 0 && cu.Id != uid {
		return gid, uid, cid, errAbParams
	}
	if cid > 0 {
		if err := checkGuidCollectionOwnerChecked(cid, uid); err != nil {
			return gid, uid, cid, err
		}
	}
	return gid, uid, cid, nil
}

func (a *Ab) checkGuidLegacyChecked(cu *model.User, guid string) (gid, uid, cid uint, err error) {
	gid, uid, cid = a.ParseGuid(guid)
	if gid == 0 || uid == 0 {
		return gid, uid, cid, errAbParams
	}
	var owner *model.User
	if cu.Id == uid {
		owner = cu
	} else {
		if service.DB == nil {
			return gid, uid, cid, errors.New("organization scope database is nil")
		}
		var queried model.User
		lookupErr := service.DB.Where("id = ?", uid).First(&queried).Error
		if errors.Is(lookupErr, gorm.ErrRecordNotFound) {
			return gid, uid, cid, errAbParams
		}
		if lookupErr != nil {
			return gid, uid, cid, lookupErr
		}
		owner = &queried
	}
	if owner == nil || owner.Id == 0 || owner.GroupId != gid {
		return gid, uid, cid, errAbParams
	}
	if cid == 0 && cu.Id != uid {
		return gid, uid, cid, errAbParams
	}
	if cid > 0 {
		if err := checkGuidCollectionOwnerChecked(cid, uid); err != nil {
			return gid, uid, cid, err
		}
	}
	return gid, uid, cid, nil
}

func checkGuidCollectionOwnerChecked(cid, uid uint) error {
	if service.DB == nil {
		return errors.New("organization scope database is nil")
	}
	var collection model.AddressBookCollection
	err := service.DB.Select("id", "user_id").Where("id = ?", cid).First(&collection).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errAbParams
	}
	if err != nil {
		return err
	}
	if collection.Id == 0 || collection.UserId != uid {
		return errAbParams
	}
	return nil
}

// checkGuidForRequest validates a handler's guid using the principal already
// resolved for this request. Expected invalid/denied requests keep the
// bounded ParamsError response; database failures return 503 availability.
func (a *Ab) checkGuidForRequest(c *gin.Context, u *model.User, principal *service.ScopedPrincipal, guid string) (uid, cid uint, ok bool) {
	if !service.OrganizationsFeatureEnabled() {
		_, uid, cid, err := a.CheckGuid(u, guid)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, err.Error()))
			return 0, 0, false
		}
		return uid, cid, true
	}
	_, uid, cid, err := a.checkGuidWithPrincipal(u, principal, guid)
	if err != nil {
		if errors.Is(err, errAbParams) || service.IsOrgScopeDenial(err) {
			response.Error(c, response.TranslateMsg(c, "ParamsError"))
		} else {
			abAuthUnavailable(c)
		}
		return 0, 0, false
	}
	return uid, cid, true
}

const (
	abPrivilegeRead        = "read"
	abPrivilegeWrite       = "write"
	abPrivilegeFullControl = "full"
)

func (a *Ab) requireAbPrivilege(c *gin.Context, u *model.User, principal *service.ScopedPrincipal, uid, cid uint, kind string) bool {
	if !service.OrganizationsFeatureEnabled() {
		var ok bool
		switch kind {
		case abPrivilegeRead:
			ok = service.AllService.AddressBookService.CheckUserReadPrivilege(u, uid, cid)
		case abPrivilegeWrite:
			ok = service.AllService.AddressBookService.CheckUserWritePrivilege(u, uid, cid)
		case abPrivilegeFullControl:
			ok = service.AllService.AddressBookService.CheckUserFullControlPrivilege(u, uid, cid)
		}
		if !ok {
			response.Error(c, response.TranslateMsg(c, "NoAccess"))
			return false
		}
		return true
	}
	var ok bool
	var err error
	switch kind {
	case abPrivilegeRead:
		ok, err = service.AllService.AddressBookService.CheckUserReadPrivilegeForPrincipal(principal, uid, cid)
	case abPrivilegeWrite:
		ok, err = service.AllService.AddressBookService.CheckUserWritePrivilegeForPrincipal(principal, uid, cid)
	case abPrivilegeFullControl:
		ok, err = service.AllService.AddressBookService.CheckUserFullControlPrivilegeForPrincipal(principal, uid, cid)
	}
	if err != nil {
		abAuthUnavailable(c)
		return false
	}
	if !ok {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return false
	}
	return true
}

// Peers
// @Tags [Personal]
// @Summary List authorized address book peers
// @Description Returns total, data and licensed_devices after the requested book read ACL. Entries whose device registration is deleted set the deleted marker (deleted=true) and omit password and hash. Personal entries may include the original hash; shared entries may include the original password. Credential authentication failure returns HTTP 500 without partial data.
// @Accept  json
// @Produce  json
// @Param current query int false "Current page number for address book peers"
// @Param pageSize query int false "Page size for address book peers"
// @Param ab query string false "guid"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /ab/peers [post]
// @Security BearerAuth
func (a *Ab) Peers(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	guid := c.Query("ab")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeRead) {
		return
	}

	q := &requstform.AddressBookPeerQuery{}
	if err := c.ShouldBindQuery(q); err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	scoped := service.OrganizationsFeatureEnabled()
	var abScope service.Scope
	if scoped {
		abScope = principal.Scope
	}
	al, err := service.AllService.AddressBookService.ListPeersChecked(q.Current, q.PageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", uid, cid)
	})
	if err != nil {
		abStoreLoadFailed(c, "failed to load address book")
		return
	}
	if scoped {
		err = service.AllService.AddressBookService.MarkDeletedPeerDevicesInScope(al.AddressBooks, abScope)
	} else {
		err = service.AllService.AddressBookService.MarkDeletedPeerDevices(al.AddressBooks)
	}
	if err != nil {
		abStoreLoadFailed(c, "failed to load address book")
		return
	}
	peers := make([]*api.AddressBookPeerPayload, 0, len(al.AddressBooks))
	for _, ab := range al.AddressBooks {
		peer, err := api.NewAddressBookPeerPayload(ab, cid == 0)
		if err != nil {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book credentials"})
			return
		}
		peers = append(peers, peer)
	}
	ids := make([]string, 0, len(al.AddressBooks))
	for _, ab := range al.AddressBooks {
		ids = append(ids, ab.Id)
	}
	var onlineById map[string]bool
	if scoped {
		onlineById, err = service.AllService.PeerService.UniqueMatchedOnlineByIdInScope(abScope, ids)
	} else {
		onlineById, err = service.AllService.PeerService.UniqueMatchedOnlineById(ids)
	}
	if err != nil {
		abStoreLoadFailed(c, "failed to load address book")
		return
	}
	for _, peer := range peers {
		peer.Online = onlineById[peer.Id]
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"total":            al.Total,
		"data":             peers,
		"licensed_devices": 99999,
	})
}

// PeerAdd
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/peer/add/{guid} [post]
// @Security BearerAuth
func (a *Ab) PeerAdd(c *gin.Context) {
	// forceAlwaysRelay"false"
	//f := &gin.H{}
	f := &requstform.PersonalAddressBookForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeWrite) {
		return
	}

	//fmt.Println(f)
	f.UserId = uid
	ab := f.ToAddressBook()
	ab.CollectionId = cid
	if ab.Platform == "" || ab.Username == "" || ab.Hostname == "" {
		var peer *model.Peer
		if service.OrganizationsFeatureEnabled() {
			peer, err = service.AllService.PeerService.FindByIdInScopeChecked(ab.Id, principal.Scope)
			if err != nil {
				abAuthUnavailable(c)
				return
			}
			if peer == nil {
				peer = &model.Peer{}
			}
		} else {
			peer = service.AllService.PeerService.FindById(ab.Id)
		}
		if peer.RowId != 0 {
			ab.Platform = service.AllService.AddressBookService.PlatformFromOs(peer.Os)
			ab.Username = peer.Username
			ab.Hostname = peer.Hostname
		}
	}

	err = service.AllService.AddressBookService.AddAddressBook(ab)
	if err != nil {
		abAddressBookCreateFailed(c, err)
		return
	}
	c.String(http.StatusOK, "")
}

// PeerDel
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/peer/{guid} [delete]
// @Security BearerAuth
func (a *Ab) PeerDel(c *gin.Context) {
	f := &[]string{}
	err := c.ShouldBind(f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeFullControl) {
		return
	}

	for _, id := range *f {
		ab, err := abAddressBookEntry(uid, id, cid)
		if err != nil {
			abAuthUnavailable(c)
			return
		}
		if ab == nil || ab.RowId == 0 {
			response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		err = service.AllService.AddressBookService.DeleteInCollection(ab, uid, cid)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
				return
			}
			abStoreFailed(c, "OperationFailed", err)
			return
		}
	}

	c.String(http.StatusOK, "")
}

// PeerUpdate
// @Tags [Personal]
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param guid path string true "guid"
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /ab/peer/update/{guid} [put]
// @Security BearerAuth
func (a *Ab) PeerUpdate(c *gin.Context) {
	f := &requstform.PeerUpdateForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+" "+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	principal, err := a.requestPrincipal(c, u)
	if err != nil {
		a.failRequestScope(c, err)
		return
	}
	uid, cid, ok := a.checkGuidForRequest(c, u, principal, guid)
	if !ok {
		return
	}

	//check privileges
	if !a.requireAbPrivilege(c, u, principal, uid, cid, abPrivilegeWrite) {
		return
	}
	if f.Id == "" {
		response.Error(c, response.TranslateMsg(c, "ParamsError"))
		return
	}

	ab, err := abAddressBookEntry(uid, f.Id, cid)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	if ab == nil || ab.RowId == 0 {
		response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
		return
	}

	updates := map[string]interface{}{}
	if f.Username != nil {
		updates["username"] = *f.Username
	}
	if f.Hostname != nil {
		updates["hostname"] = *f.Hostname
	}
	if f.Platform != nil {
		updates["platform"] = *f.Platform
	}
	if f.Alias != nil {
		updates["alias"] = *f.Alias
	}
	if f.Tags != nil {
		encoded, err := json.Marshal(*f.Tags)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "ParamsError"))
			return
		}
		updates["tags"] = encoded
	}
	if f.Password != nil {
		updates["password"] = *f.Password
	}
	if f.Hash != nil {
		updates["hash"] = *f.Hash
	}
	err = service.AllService.AddressBookService.UpdateByMap(ab, updates)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		abStoreFailed(c, "OperationFailed", err)
		return
	}
	c.String(http.StatusOK, "")
}
