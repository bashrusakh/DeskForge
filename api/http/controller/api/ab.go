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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserReadPrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}
	tags, err := service.AllService.TagService.ListByUserIdAndCollectionIdInScope(scope, uid, cid)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load tags"})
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	t := &model.Tag{}
	err := c.ShouldBindJSON(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserWritePrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}

	tag := service.AllService.TagService.InfoByUserIdAndNameAndCollectionId(uid, t.Name, cid)
	if tag != nil && tag.Id != 0 {
		response.Error(c, response.TranslateMsg(c, "ItemExists"))
		return
	}
	if service.OrganizationsFeatureEnabled() {
		t.Id = 0
	}
	t.UserId = uid
	t.CollectionId = cid
	err = service.AllService.TagService.Create(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	t := &requstform.TagRenameForm{}
	err := c.ShouldBindJSON(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserWritePrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}

	tag := service.AllService.TagService.InfoByUserIdAndNameAndCollectionId(uid, t.Old, cid)
	if tag == nil || tag.Id == 0 {
		response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	ntag := service.AllService.TagService.InfoByUserIdAndNameAndCollectionId(uid, t.New, cid)
	if ntag != nil && ntag.Id != 0 {
		response.Error(c, response.TranslateMsg(c, "ItemExists"))
		return
	}
	tag.Name = t.New
	err = service.AllService.TagService.Update(tag)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	t := &requstform.TagColorForm{}
	err := c.ShouldBindJSON(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserWritePrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}

	tag := service.AllService.TagService.InfoByUserIdAndNameAndCollectionId(uid, t.Name, cid)
	if tag == nil || tag.Id == 0 {
		response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	tag.Color = t.Color
	err = service.AllService.TagService.Update(tag)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	t := &[]string{}
	err := c.ShouldBind(t)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserFullControlPrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}

	if service.OrganizationsFeatureEnabled() {
		rows, err := service.AllService.TagService.TagsByNamesInScope(scope, uid, cid, *t)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
				return
			}
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
			return
		}
		for _, tag := range rows {
			if err := service.AllService.TagService.Delete(tag); err != nil {
				response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
				return
			}
		}
		c.String(http.StatusOK, "")
		return
	}
	for _, name := range *t {
		tag := service.AllService.TagService.InfoByUserIdAndNameAndCollectionId(uid, name, cid)
		if tag == nil || tag.Id == 0 {
			response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		err = service.AllService.TagService.Delete(tag)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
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
	if _, ok := requestScope(c); !ok {
		return
	}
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
	if _, ok := requestScope(c); !ok {
		return
	}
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	var res []*api.SharedProfilesPayload

	user := service.AllService.UserService.CurUser(c)
	myAbCollectionList, err := service.AllService.AddressBookService.ListCollectionByUserIdInScope(scope, user.Id)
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
	rules, err := service.AllService.AddressBookService.CollectionReadRulesInScope(scope, user)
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
	collections, err := service.AllService.AddressBookService.ListCollectionByIdsInScope(scope, abids)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
		return
	}

	ids := utils.Keys(allUserIds)
	allUsers, err := service.AllService.UserService.ListByIdsInScope(scope, ids)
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

// CheckGuid
func (a *Ab) CheckGuid(scope service.Scope, cu *model.User, guid string) (gid, uid, cid uint, err error) {
	gid, uid, cid = a.ParseGuid(guid)
	err = nil
	if gid == 0 || uid == 0 {
		err = errors.New("ParamsError")
		return
	}
	u := &model.User{}
	if cu.Id == uid {
		u = cu
	} else {
		u = service.AllService.UserService.InfoById(uid)
	}
	if u == nil || u.Id == 0 {
		err = errors.New("ParamsError")
		return
	}
	if u.GroupId != gid {
		err = errors.New("ParamsError")
		return
	}
	if !scope.Global {
		if u.OrganizationId != scope.OrgId || u.Role != model.RoleSelfService {
			err = errors.New("ParamsError")
			return
		}
		group := service.AllService.GroupService.InfoById(gid)
		if group == nil || group.Id == 0 || group.OrganizationId != scope.OrgId {
			err = errors.New("ParamsError")
			return
		}
	}
	if cid == 0 && cu.Id != uid {
		err = errors.New("ParamsError")
		return
	}
	if cid > 0 {
		c := service.AllService.AddressBookService.CollectionInfoById(cid)
		if c == nil || c.Id == 0 {
			err = errors.New("ParamsError")
			return
		}
		if c.UserId != uid {
			err = errors.New("ParamsError")
			return
		}
	}
	return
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Query("ab")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserReadPrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}

	q := &requstform.AddressBookPeerQuery{}
	if err := c.ShouldBindQuery(q); err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	al, err := service.AllService.AddressBookService.ListPeersInScope(scope, q.Current, q.PageSize, func(tx *gorm.DB) {
		tx.Where("user_id = ? and collection_id = ?", uid, cid)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
		return
	}
	if err := service.AllService.AddressBookService.MarkDeletedPeerDevicesInScope(scope, al.AddressBooks); err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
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
	onlineById, err := service.AllService.PeerService.UniqueMatchedOnlineByIdInScope(scope, ids)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load address book"})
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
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
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserWritePrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}

	//fmt.Println(f)
	f.UserId = uid
	ab := f.ToAddressBook()
	ab.CollectionId = cid
	if service.OrganizationsFeatureEnabled() {
		if err := service.ValidatePeerOrganizationForOwner(service.DB, scope, uid, ab.Id, false); err != nil {
			if errors.Is(err, service.ErrPeerOrganizationMismatch) {
				response.Error(c, response.TranslateMsg(c, "ParamsError"))
				return
			}
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
			return
		}
	}
	if ab.Platform == "" || ab.Username == "" || ab.Hostname == "" {
		peer := service.AllService.PeerService.FindById(ab.Id)
		if peer.RowId != 0 {
			ab.Platform = service.AllService.AddressBookService.PlatformFromOs(peer.Os)
			ab.Username = peer.Username
			ab.Hostname = peer.Hostname
		}
	}

	err = service.AllService.AddressBookService.AddAddressBookInScope(scope, ab)
	if err != nil {
		if response.ErrorEntitlement(c, err) {
			return
		}
		response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &[]string{}
	err := c.ShouldBind(f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserFullControlPrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}

	if service.OrganizationsFeatureEnabled() {
		rows, err := service.AllService.AddressBookService.EntriesByIDsInScope(scope, uid, cid, *f)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
				return
			}
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
			return
		}
		for _, ab := range rows {
			if err := service.AllService.AddressBookService.Delete(ab); err != nil {
				response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
				return
			}
		}
		c.String(http.StatusOK, "")
		return
	}
	for _, id := range *f {
		ab := service.AllService.AddressBookService.InfoByUserIdAndIdAndCid(uid, id, cid)
		if ab == nil || ab.RowId == 0 {
			response.Error(c, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		err = service.AllService.AddressBookService.Delete(ab)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &requstform.PeerUpdateForm{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+" "+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	guid := c.Param("guid")
	_, uid, cid, err := a.CheckGuid(scope, u, guid)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	//check privileges
	if !service.AllService.AddressBookService.CheckUserWritePrivilegeInScope(scope, u, uid, cid) {
		response.Error(c, response.TranslateMsg(c, "NoAccess"))
		return
	}
	if f.Id == "" {
		response.Error(c, response.TranslateMsg(c, "ParamsError"))
		return
	}

	ab := service.AllService.AddressBookService.InfoByUserIdAndIdAndCid(uid, f.Id, cid)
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
	if service.OrganizationsFeatureEnabled() {
		err = service.AllService.AddressBookService.UpdateByMapInScope(scope, ab, updates)
	} else {
		err = service.AllService.AddressBookService.UpdateByMap(ab, updates)
	}
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	c.String(http.StatusOK, "")
}
