package admin

import "rustdesk-server/api/model"

type LoginPayload struct {
	Id               uint     `json:"id"`
	Username         string   `json:"username"`
	Email            string   `json:"email"`
	Avatar           string   `json:"avatar"`
	Token            string   `json:"token"`
	RouteNames       []string `json:"route_names"`
	Nickname         string   `json:"nickname"`
	HasLocalPassword bool     `json:"has_local_password"`
}

func (lp *LoginPayload) FromUser(user *model.User) {
	lp.Id = user.Id
	lp.Username = user.Username
	lp.Email = user.Email
	lp.Avatar = user.Avatar
	lp.Nickname = user.Nickname
	lp.HasLocalPassword = user.Password != ""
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

type MFAChallengePayload struct {
	MFARequired bool   `json:"mfa_required"`
	Challenge   string `json:"challenge"`
}

// LoginResult documents the two alternative first-factor response payloads.
// When mfa_required is true, only that flag and challenge are returned.
// Otherwise the response is a LoginPayload with an access token.
type LoginResult struct {
	LoginPayload
	MFAChallengePayload
}

type MFAStatusPayload struct {
	Enabled    bool `json:"enabled"`
	Configured bool `json:"configured"`
}

type MFARecoveryPayload struct {
	RecoveryCodes []string `json:"recovery_codes"`
}
