package admin

type OrganizationCreateForm struct {
	Name      string `json:"name"`
	SeatLimit int    `json:"seat_limit"`
}

// OrganizationUpdateForm carries optional updates; pointers distinguish an
// omitted field from an explicit zero value. Unknown fields (including an
// injected organization_id) are ignored by JSON binding.
type OrganizationUpdateForm struct {
	Id        uint    `json:"id"`
	Name      *string `json:"name"`
	SeatLimit *int    `json:"seat_limit"`
	Status    *int    `json:"status"`
}

type OrganizationDisableForm struct {
	Id uint `json:"id"`
}

type OrganizationDeleteForm struct {
	Id uint `json:"id"`
}

type OrganizationQuery struct {
	PageQuery
}

type OrgUserCreateForm struct {
	Username string  `json:"username"`
	Email    string  `json:"email"`
	Nickname string  `json:"nickname"`
	Remark   string  `json:"remark"`
	Password string  `json:"password"`
	GroupId  uint    `json:"group_id"`
	OrgRole  *string `json:"org_role"`
	Status   *int    `json:"status"`
	Role     string  `json:"role"`
}

type OrgUserUpdateForm struct {
	Id       uint    `json:"id"`
	Username *string `json:"username"`
	Email    *string `json:"email"`
	Nickname *string `json:"nickname"`
	Remark   *string `json:"remark"`
	GroupId  *uint   `json:"group_id"`
	OrgRole  *string `json:"org_role"`
	Status   *int    `json:"status"`
	Role     string  `json:"role"`
}

type OrgUserStatusForm struct {
	Id     uint `json:"id"`
	Status int  `json:"status"`
}

type OrgUserDeleteForm struct {
	Id        uint `json:"id"`
	Permanent bool `json:"permanent"`
}

type OrgUserPasswordForm struct {
	Id       uint   `json:"id"`
	Password string `json:"password"`
}
