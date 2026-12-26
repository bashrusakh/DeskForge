package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	apiReq "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	apiResp "rustdesk-server/api/http/response/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Group struct {
}

func nativeScopedPrincipal(c *gin.Context) (*service.ScopedPrincipal, bool) {
	cur := service.AllService.UserService.CurUser(c)
	principal, err := service.RequestScopedPrincipal(c, cur)
	if err != nil {
		if service.IsOrgScopeDenial(err) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		} else {
			abAuthUnavailable(c)
		}
		return nil, false
	}
	return principal, true
}

func directoryAdmin(principal *service.ScopedPrincipal) bool {
	role := service.AllService.UserService.Role(principal.User)
	if role == model.RoleAdmin {
		return true
	}
	return !principal.Scope.Global && role == model.RoleSelfService &&
		principal.User.OrgRole == model.OrgRoleAdmin
}

func callerGroupInScope(principal *service.ScopedPrincipal) (*model.Group, error) {
	if principal.User.GroupId == 0 {
		return &model.Group{}, nil
	}
	var (
		group *model.Group
		err   error
	)
	if principal.Scope.Global {
		group, err = service.AllService.GroupService.InfoByIdChecked(principal.User.GroupId)
	} else {
		group, err = service.AllService.GroupService.InfoByIdInScopeChecked(principal.Scope, principal.User.GroupId)
	}
	if err != nil {
		return nil, err
	}
	if group == nil {
		return &model.Group{}, nil
	}
	return group, nil
}

func directoryWidens(principal *service.ScopedPrincipal, group *model.Group) bool {
	return directoryAdmin(principal) || group.Type == model.GroupTypeShare
}

// Users
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the user list"
// @Param pageSize query int false "Number of users per page"
// @Param status query int false "User status filter"
// @Param accessible query string false "accessible"
// @Success 200 {object} response.DataResponse{data=[]apiResp.UserPayload}
// @Failure 500 {object} response.ErrorResponse
// @Router /users [get]
// @Security BearerAuth
func (g *Group) Users(c *gin.Context) {
	q := &apiReq.UserListQuery{}
	err := c.ShouldBindQuery(&q)
	if err != nil {
		response.Error(c, err.Error())
		return
	}
	if service.OrganizationsFeatureEnabled() {
		g.usersScoped(c, q)
		return
	}
	u := service.AllService.UserService.CurUser(c)
	gr := service.AllService.GroupService.InfoById(u.GroupId)
	userList := &model.UserList{}
	if !service.AllService.UserService.IsAdmin(u) && gr.Type != model.GroupTypeShare {

		userList.Users = append(userList.Users, u)
		userList.Total = 1
	} else {
		listed, err := service.AllService.UserService.ListByGroupIdChecked(u.GroupId, q.Page, q.PageSize)
		if err != nil {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load users"})
			return
		}
		userList = listed
	}

	data := make([]*apiResp.UserPayload, 0, len(userList.Users))
	for _, user := range userList.Users {
		up := &apiResp.UserPayload{}
		up.FromUser(user)
		data = append(data, up)
	}
	c.JSON(http.StatusOK, response.DataResponse{
		Total: uint(userList.Total),
		Data:  data,
	})
}

func (g *Group) usersScoped(c *gin.Context, q *apiReq.UserListQuery) {
	principal, ok := nativeScopedPrincipal(c)
	if !ok {
		return
	}
	u := principal.User
	gr, err := callerGroupInScope(principal)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	userList := &model.UserList{}
	if !directoryWidens(principal, gr) {
		userList.Users = append(userList.Users, u)
		userList.Total = 1
	} else {
		listed, err := service.AllService.UserService.ListByGroupIdCheckedInScope(
			principal.Scope, u.GroupId, q.Page, q.PageSize)
		if err != nil {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load users"})
			return
		}
		userList = listed
	}
	data := make([]*apiResp.UserPayload, 0, len(userList.Users))
	for _, user := range userList.Users {
		up := &apiResp.UserPayload{}
		up.FromUser(user)
		data = append(data, up)
	}
	c.JSON(http.StatusOK, response.DataResponse{
		Total: uint(userList.Total),
		Data:  data,
	})
}

// Peers
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the peer list"
// @Param pageSize query int false "Number of peers per page"
// @Param status query int false "Peer status filter"
// @Param accessible query string false "accessible"
// @Success 200 {object} response.DataResponse
// @Failure 500 {object} response.Response
// @Router /peers [get]
// @Security BearerAuth
func (g *Group) Peers(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	q := &apiReq.PeerListQuery{}
	err := c.ShouldBindQuery(&q)
	if err != nil {
		response.Error(c, err.Error())
		return
	}
	if service.OrganizationsFeatureEnabled() {
		g.peersScoped(c, q)
		return
	}
	gr := service.AllService.GroupService.InfoById(u.GroupId)
	users := make([]*model.User, 0, 1)
	if !service.AllService.UserService.IsAdmin(u) && gr.Type != model.GroupTypeShare {

		users = append(users, u)
	} else {
		listed, err := service.AllService.UserService.ListIdAndNameByGroupIdChecked(u.GroupId)
		if err != nil {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load users"})
			return
		}
		users = listed
	}

	namesById := make(map[uint]string, len(users))
	userIds := make([]uint, 0, len(users))
	for _, user := range users {
		namesById[user.Id] = user.Username
		userIds = append(userIds, user.Id)
	}
	dGroupNameById := make(map[uint]string)
	allGroup, err := service.AllService.GroupService.DeviceGroupListChecked(1, 999, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load device groups"})
		return
	}
	for _, group := range allGroup.DeviceGroups {
		dGroupNameById[group.Id] = group.Name
	}
	peerList, err := service.AllService.PeerService.ListByUserIdsChecked(userIds, q.Page, q.PageSize)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load peers"})
		return
	}
	data := make([]*apiResp.GroupPeerPayload, 0, len(peerList.Peers))
	for _, peer := range peerList.Peers {
		uname, ok := namesById[peer.UserId]
		if !ok {
			uname = ""
		}
		dGroupName, ok2 := dGroupNameById[peer.GroupId]
		if !ok2 {
			dGroupName = ""
		}
		pp := &apiResp.GroupPeerPayload{}
		pp.FromPeer(peer, uname, dGroupName)
		data = append(data, pp)

	}
	c.JSON(http.StatusOK, response.DataResponse{
		Total: uint(peerList.Total),
		Data:  data,
	})
}

func (g *Group) peersScoped(c *gin.Context, q *apiReq.PeerListQuery) {
	principal, ok := nativeScopedPrincipal(c)
	if !ok {
		return
	}
	u := principal.User
	gr, err := callerGroupInScope(principal)
	if err != nil {
		abAuthUnavailable(c)
		return
	}
	users := make([]*model.User, 0, 1)
	if !directoryWidens(principal, gr) {
		users = append(users, u)
	} else {
		listed, err := service.AllService.UserService.ListIdAndNameByGroupIdCheckedInScope(
			principal.Scope, u.GroupId)
		if err != nil {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load users"})
			return
		}
		users = listed
	}
	namesById := make(map[uint]string, len(users))
	userIds := make([]uint, 0, len(users))
	for _, user := range users {
		namesById[user.Id] = user.Username
		userIds = append(userIds, user.Id)
	}
	dGroupNameById := make(map[uint]string)
	allGroup, err := service.AllService.GroupService.DeviceGroupListCheckedInScope(
		principal.Scope, 1, 999, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load device groups"})
		return
	}
	for _, group := range allGroup.DeviceGroups {
		dGroupNameById[group.Id] = group.Name
	}
	peerList, err := service.AllService.PeerService.ListByUserIdsCheckedInScope(
		principal.Scope, userIds, q.Page, q.PageSize)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load peers"})
		return
	}
	data := make([]*apiResp.GroupPeerPayload, 0, len(peerList.Peers))
	for _, peer := range peerList.Peers {
		uname, ok := namesById[peer.UserId]
		if !ok {
			uname = ""
		}
		dGroupName, ok2 := dGroupNameById[peer.GroupId]
		if !ok2 {
			dGroupName = ""
		}
		pp := &apiResp.GroupPeerPayload{}
		pp.FromPeer(peer, uname, dGroupName)
		data = append(data, pp)
	}
	c.JSON(http.StatusOK, response.DataResponse{
		Total: uint(peerList.Total),
		Data:  data,
	})
}

// Device
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the group list"
// @Param pageSize query int false "Number of groups per page"
// @Param status query int false "Group status filter"
// @Param accessible query string false "accessible"
// @Success 200 {object} response.DataResponse
// @Failure 500 {object} response.Response
// @Router /device-group/accessible [get]
// @Security BearerAuth
func (g *Group) Device(c *gin.Context) {
	if service.OrganizationsFeatureEnabled() {
		g.deviceScoped(c)
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if !service.AllService.UserService.IsAdmin(u) {
		response.Error(c, "Permission denied")
		return
	}
	allGroup, err := service.AllService.GroupService.DeviceGroupListChecked(1, 999, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load device groups"})
		return
	}

	c.JSON(http.StatusOK, response.DataResponse{
		Total: 0,
		Data:  allGroup.DeviceGroups,
	})
}

func (g *Group) deviceScoped(c *gin.Context) {
	principal, ok := nativeScopedPrincipal(c)
	if !ok {
		return
	}
	u := principal.User
	role := service.AllService.UserService.Role(u)
	if role == model.RoleAdmin {
		allGroup, err := service.AllService.GroupService.DeviceGroupListChecked(1, 999, nil)
		if err != nil {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load device groups"})
			return
		}
		c.JSON(http.StatusOK, response.DataResponse{Total: 0, Data: allGroup.DeviceGroups})
		return
	}
	if !principal.Scope.Global && role == model.RoleSelfService && u.OrgRole == model.OrgRoleAdmin {
		allGroup, err := service.AllService.GroupService.DeviceGroupListCheckedInScope(
			principal.Scope, 1, 999, nil)
		if err != nil {
			c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load device groups"})
			return
		}
		c.JSON(http.StatusOK, response.DataResponse{Total: 0, Data: allGroup.DeviceGroups})
		return
	}
	response.Error(c, "Permission denied")
}
