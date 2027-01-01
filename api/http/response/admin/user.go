package admin

import "rustdesk-server/api/model"

type LoginPayload struct {
	Id                   uint       `json:"id"`
	Username             string     `json:"username"`
	Email                string     `json:"email"`
	Avatar               string     `json:"avatar"`
	Token                string     `json:"token"`
	RouteNames           []string   `json:"route_names"`
	Nickname             string     `json:"nickname"`
	Role                 model.Role `json:"role"`
	HasLocalPassword     bool       `json:"has_local_password"`
	OrganizationId       uint       `json:"organization_id,omitempty"`
	OrgRole              string     `json:"org_role,omitempty"`
	OrganizationsEnabled bool       `json:"organizations_enabled,omitempty"`
	OrgPermissions       []string   `json:"org_permissions,omitempty"`
	OrgAssignableRoles   []string   `json:"org_assignable_roles,omitempty"`
}

func (lp *LoginPayload) FromUser(user *model.User) {
	lp.Id = user.Id
	lp.Username = user.Username
	lp.Email = user.Email
	lp.Avatar = user.Avatar
	lp.Nickname = user.Nickname
	lp.Role = user.Role
	lp.HasLocalPassword = user.Password != ""
}

type UserOauthItem struct {
	Op     string `json:"op"`
	Status int    `json:"status"`
}

type ShareUserItem struct {
	Id       uint   `json:"id"`
	Username string `json:"username"`
	GroupId  uint   `json:"group_id"`
}

type ShareGroupItem struct {
	Id   uint   `json:"id"`
	Name string `json:"name"`
	Type int    `json:"type"`
}

type MFAEnrollmentPayload struct {
	Secret string `json:"secret"`
	QR     string `json:"qr"`
	Proof  string `json:"proof"`
}

type MFAChallengePayload struct {
	MFARequired bool                  `json:"mfa_required"`
	Challenge   string                `json:"challenge"`
	Enrollment  *MFAEnrollmentPayload `json:"enrollment,omitempty"`
}

// LoginResult documents the two alternative first-factor response payloads.
// When mfa_required is true, no token is returned; required setup includes enrollment.
// Otherwise the response is a LoginPayload with an access token.
type LoginResult struct {
	LoginPayload
	MFAChallengePayload
}

type MFAStatusPayload struct {
	Enabled    bool `json:"enabled"`
	Configured bool `json:"configured"`
	Required   bool `json:"required"`
}

type MFARecoveryPayload struct {
	RecoveryCodes []string `json:"recovery_codes"`
}

// MFAVerifyResult documents the alternative login and enrollment responses.
// Enrollment returns only recovery codes, never an access token.
type MFAVerifyResult struct {
	LoginPayload
	MFARecoveryPayload
}
