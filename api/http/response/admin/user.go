package admin

import "rustdesk-server/api/model"

type LoginPayload struct {
	Id         uint     `json:"id"`
	Username   string   `json:"username"`
	Email      string   `json:"email"`
	Avatar     string   `json:"avatar"`
	Token      string   `json:"token"`
	RouteNames []string `json:"route_names"`
	Nickname   string   `json:"nickname"`
}

func (lp *LoginPayload) FromUser(user *model.User) {
	lp.Id = user.Id
	lp.Username = user.Username
	lp.Email = user.Email
	lp.Avatar = user.Avatar
	lp.Nickname = user.Nickname
}

type UserOauthItem struct {
	Op     string `json:"op"`
	Status int    `json:"status"`
}

type ShareUserItem struct {
	Id      uint   `json:"id"`
	Username string `json:"username"`
	GroupId uint   `json:"group_id"`
}

type ShareGroupItem struct {
	Id   uint   `json:"id"`
	Name string `json:"name"`
	Type int    `json:"type"`
}
