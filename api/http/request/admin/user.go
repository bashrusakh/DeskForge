package admin

import (
	"rustdesk-server/api/model"
)

type UserForm struct {
	Id       uint   `json:"id"`
	Username string `json:"username" validate:"required,gte=2,lte=32"`
	Email    string `json:"email"` //validate:"required,email" email
	Nickname string           `json:"nickname"`
	Avatar   string           `json:"avatar"`
	GroupId  uint             `json:"group_id" validate:"required"`
	IsAdmin  *bool            `json:"is_admin" `
	Status   model.StatusCode `json:"status" validate:"required,gte=0"`
	Remark   string           `json:"remark"`
}

func (uf *UserForm) FromUser(user *model.User) *UserForm {
	uf.Id = user.Id
	uf.Username = user.Username
	uf.Nickname = user.Nickname
	uf.Email = user.Email
	uf.Avatar = user.Avatar
	uf.GroupId = user.GroupId
	uf.IsAdmin = user.IsAdmin
	uf.Status = user.Status
	uf.Remark = user.Remark
	return uf
}
func (uf *UserForm) ToUser() *model.User {
	user := &model.User{}
	user.Id = uf.Id
	user.Username = uf.Username
	user.Nickname = uf.Nickname
	user.Email = uf.Email
	user.Avatar = uf.Avatar
	user.GroupId = uf.GroupId
	user.IsAdmin = uf.IsAdmin
	user.Status = uf.Status
	user.Remark = uf.Remark
	return user
}

// UserUpdateForm distinguishes omitted optional fields from explicit clears.
// The JSON shape is unchanged for existing callers.
type UserUpdateForm struct {
	UserForm
	Email    *string `json:"email"`
	Nickname *string `json:"nickname"`
	Remark   *string `json:"remark"`
}

// CreateUserForm accepts a local password only when creating an account.
// Omitting it preserves pre-provisioned SSO accounts and leaves no local credential.
type CreateUserForm struct {
	UserForm
	Password string `json:"password,omitempty" validate:"omitempty,gte=4,lte=32"`
}

func (f *CreateUserForm) ToUser() *model.User {
	u := f.UserForm.ToUser()
	u.Id = 0
	u.Password = f.Password
	return u
}

type PageQuery struct {
	Page     uint `form:"page"`
	PageSize uint `form:"page_size"`
}

type UserQuery struct {
	PageQuery
	SortQuery
	Username string `form:"username"`
	Email string `form:"email"`
}
type UserStatusForm struct {
	Id     uint             `json:"id"`
	Status model.StatusCode `json:"status"`
}

type UserPasswordForm struct {
	Id       uint   `json:"id" validate:"required"`
	Password string `json:"password" validate:"required,gte=4,lte=32"`
}

type ChangeCurPasswordForm struct {
	OldPassword string `json:"old_password,omitempty" validate:"omitempty,gte=4"`
	NewPassword string `json:"new_password" validate:"required,gte=4,lte=32"`
}

// UpdateCurrentForm — self-editable profile fields.
type UpdateCurrentForm struct {
	Nickname string `json:"nickname" validate:"omitempty,lte=128"`
	Email    string `json:"email" validate:"omitempty,email,lte=128"`
}
type GroupUsersQuery struct {
	IsMy   int  `json:"is_my"`
	UserId uint `json:"user_id"`
}

type RegisterForm struct {
	Username        string `json:"username" validate:"required,gte=2,lte=32"`
	Email           string `json:"email"` // validate:"required,email"
	Password        string `json:"password" validate:"required,gte=4,lte=32"`
	ConfirmPassword string `json:"confirm_password" validate:"required,gte=4,lte=32"`
}

type UserTokenBatchDeleteForm struct {
	Ids []uint `json:"ids" validate:"required"`
}

type MFAVerifyForm struct {
	Challenge string `json:"challenge"`
	Code      string `json:"code"`
	Proof     string `json:"proof,omitempty"`
}

type MFAEnableForm struct {
	Proof string `json:"proof"`
	Code  string `json:"code"`
}
