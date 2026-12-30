package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	apiReq "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	apiResp "rustdesk-server/api/http/response/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Group struct {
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)
	gr := service.AllService.GroupService.InfoById(u.GroupId)
	futureShare := gr.Type == model.GroupTypeShare
	if service.OrganizationsFeatureEnabled() && !scope.Global {
		futureShare = futureShare && gr.Id > 0 && gr.OrganizationId == scope.OrgId
	}
	userList := &model.UserList{}
	if !service.AllService.UserService.IsAdmin(u) && !futureShare {

		userList.Users = append(userList.Users, u)
		userList.Total = 1
	} else {
		var listed *model.UserList
		var err error
		if service.OrganizationsFeatureEnabled() {
			listed, err = service.AllService.UserService.ListByGroupIdInScope(scope, u.GroupId, q.Page, q.PageSize)
		} else {
			listed, err = service.AllService.UserService.ListByGroupIdChecked(u.GroupId, q.Page, q.PageSize)
		}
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)
	q := &apiReq.PeerListQuery{}
	err := c.ShouldBindQuery(&q)
	if err != nil {
		response.Error(c, err.Error())
		return
	}
	gr := service.AllService.GroupService.InfoById(u.GroupId)
	futureShare := gr.Type == model.GroupTypeShare
	if service.OrganizationsFeatureEnabled() && !scope.Global {
		futureShare = futureShare && gr.Id > 0 && gr.OrganizationId == scope.OrgId
	}
	users := make([]*model.User, 0, 1)
	if !service.AllService.UserService.IsAdmin(u) && !futureShare {

		users = append(users, u)
	} else {
		var listed []*model.User
		if service.OrganizationsFeatureEnabled() {
			listed, err = service.AllService.UserService.ListIdAndNameByGroupIdInScope(scope, u.GroupId)
		} else {
			listed, err = service.AllService.UserService.ListIdAndNameByGroupIdChecked(u.GroupId)
		}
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
	var whereGroups func(tx *gorm.DB)
	if service.OrganizationsFeatureEnabled() && !scope.Global {
		whereGroups = func(tx *gorm.DB) {
			tx.Where("organization_id = ?", scope.OrgId)
		}
	}
	allGroup, err := service.AllService.GroupService.DeviceGroupListChecked(1, 999, whereGroups)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load device groups"})
		return
	}
	for _, group := range allGroup.DeviceGroups {
		dGroupNameById[group.Id] = group.Name
	}
	var peerList *model.PeerList
	if service.OrganizationsFeatureEnabled() {
		peerList, err = service.AllService.PeerService.ListByUserIdsInScope(scope, userIds, q.Page, q.PageSize)
	} else {
		peerList, err = service.AllService.PeerService.ListByUserIdsChecked(userIds, q.Page, q.PageSize)
	}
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
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if !service.AllService.UserService.IsAdmin(u) ||
		(service.OrganizationsFeatureEnabled() && !scope.Global) {
		response.Error(c, "Permission denied")
		return
	}
	var whereGroups func(tx *gorm.DB)
	if service.OrganizationsFeatureEnabled() && !scope.Global {
		whereGroups = func(tx *gorm.DB) {
			tx.Where("organization_id = ?", scope.OrgId)
		}
	}
	allGroup, err := service.AllService.GroupService.DeviceGroupListChecked(1, 999, whereGroups)
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load device groups"})
		return
	}

	c.JSON(http.StatusOK, response.DataResponse{
		Total: 0,
		Data:  allGroup.DeviceGroups,
	})
}
