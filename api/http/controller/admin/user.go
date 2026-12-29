package admin

import (
	"errors"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	adResp "rustdesk-server/api/http/response/admin"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type User struct {
}

// Detail
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param id path int true "ID"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 500 {object} response.Response
// @Router /admin/user/detail/{id} [get]
// @Security token
func (ct *User) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	u := service.AllService.UserService.InfoById(uint(iid))
	if u.Id > 0 {
		response.Success(c, u)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	return
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.CreateUserForm true "New account with optional local password"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 500 {object} response.Response
// @Router /admin/user/create [post]
// @Security token
func (ct *User) Create(c *gin.Context) {
	f := &admin.CreateUserForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.ToUser()
	err := service.AllService.UserService.Create(u)
	if err != nil {
		if response.FailEntitlement(c, err) {
			return
		}
		if !service.OrganizationsFeatureEnabled() {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
			return
		}
		switch {
		case errors.Is(err, service.ErrInvalidRole), errors.Is(err, service.ErrUsernameExists):
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		case errors.Is(err, service.ErrOrgUserGroupInvalid),
			errors.Is(err, service.ErrOrganizationDisabled),
			errors.Is(err, service.ErrOrgUserUsernameInvalid),
			errors.Is(err, service.ErrOrgUserUsernameExists),
			errors.Is(err, service.ErrOrgUserPasswordInvalid),
			errors.Is(err, service.ErrOrgUserStatusInvalid):
			response.Fail(c, 101, err.Error())
		default:
			if global.Logger != nil {
				global.Logger.Error("user creation failed", "error", err)
			}
			response.FailStatus(c, 500, 500, "user creation failed")
		}
		return
	}
	response.Success(c, nil)
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the user list"
// @Param page_size query int false "Number of users per page"
// @Param username query string false "Username filter"
// @Param email query string false "Email filter"
// @Param sort_by query string false "Sort field: username, nickname, created_at"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.UserList}
// @Failure 500 {object} response.Response
// @Router /admin/user/list [get]
// @Security token
func (ct *User) List(c *gin.Context) {
	query := &admin.UserQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	order, err := query.UserOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.UserService.ListChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
		if query.Username != "" {
			tx.Where("username like ?", "%"+query.Username+"%")
		}
		if query.Email != "" {
			tx.Where("email like ?", "%"+query.Email+"%")
		}
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	response.Success(c, res)
}

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.UserForm true "User update form payload"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 500 {object} response.Response
// @Router /admin/user/update [post]
// @Security token
func (ct *User) Update(c *gin.Context) {
	f := &admin.UserUpdateForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.UserForm.ToUser()
	curUser := service.AllService.UserService.CurUser(c)
	if curUser != nil && curUser.Id == u.Id {
		// Self-lockout guards: an admin must not be able to lock
		// themselves out via the admin Update endpoint. Frontend
		// controls for the current user's own row are not yet disabled.
		if u.Status == model.COMMON_STATUS_DISABLED {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+": cannot disable your own account")
			return
		}
		if service.AllService.UserService.IsAdmin(curUser) && u.Role != "" && u.Role != model.RoleAdmin {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+": cannot remove admin from your own account")
			return
		}
	}
	err := service.AllService.UserService.UpdateAdmin(u, f.Email, f.Nickname, f.Remark)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// UpdateStatus changes account availability without rewriting profile or role fields.
// @Tags
// @Accept json
// @Produce json
// @Param body body admin.UserStatusForm true "Account status update"
// @Success 200 {object} response.Response
// @Router /admin/user/status [post]
// @Security token
func (ct *User) UpdateStatus(c *gin.Context) {
	f := &admin.UserStatusForm{}
	if err := c.ShouldBindJSON(f); err != nil || f.Id == 0 ||
		(f.Status != model.COMMON_STATUS_ENABLE && f.Status != model.COMMON_STATUS_DISABLED) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	current := service.AllService.UserService.CurUser(c)
	if current == nil || current.Id == 0 || !service.AllService.UserService.IsAdmin(current) || current.Id == f.Id {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	if err := service.AllService.UserService.UpdateStatus(f.Id, f.Status); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+": "+err.Error())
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
// @Param body body admin.UserForm true "User deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/user/delete [post]
// @Security token
func (ct *User) Delete(c *gin.Context) {
	f := &admin.UserForm{}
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
	u := service.AllService.UserService.InfoById(f.Id)
	if u.Id > 0 {
		curUser := service.AllService.UserService.CurUser(c)
		if curUser != nil && curUser.Id == u.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+": cannot delete your own account")
			return
		}
		err := service.AllService.UserService.Delete(u, curUser)
		if err == nil {
			response.Success(c, nil)
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
}

// UpdatePassword
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.UserPasswordForm true "User password update form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/user/changePwd [post]
// @Security token
func (ct *User) UpdatePassword(c *gin.Context) {
	f := &admin.UserPasswordForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.UserService.InfoById(f.Id)
	if u.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	err := service.AllService.UserService.UpdatePassword(u, f.Password)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Current
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response{data=adResp.LoginPayload}
// @Failure 500 {object} response.Response
// @Router /admin/user/current [get]
// @Security token
func (ct *User) Current(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	token, _ := c.Get("token")
	t := token.(string)
	responseLoginSuccess(c, u, t)
}

// ChangeCurPwd
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.ChangeCurPasswordForm true "Current user password change form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/user/changeCurPwd [post]
// @Security token
func (ct *User) ChangeCurPwd(c *gin.Context) {
	f := &admin.ChangeCurPasswordForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if u == nil || u.Id == 0 {
		response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
		return
	}
	// The server, not the UI's credential-state flag, determines whether
	// an existing local password must be verified.
	if u.Password != "" {
		if len(global.Validator.ValidVar(c, f.OldPassword, "required,gte=4")) > 0 {
			response.Fail(c, 101, response.TranslateMsg(c, "OldPasswordError"))
			return
		}
		ok, _, err := utils.VerifyPassword(u.Password, f.OldPassword)
		if err != nil || !ok {
			response.Fail(c, 101, response.TranslateMsg(c, "OldPasswordError"))
			return
		}
	}
	err := service.AllService.UserService.ChangeCurrentPassword(u, c.GetString("token"), f.NewPassword)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// UpdateCurrent — обновление профиля текущего пользователя.
// Редактируемы только nickname и email; username — идентификатор, role/status/group
// меняет лишь админ. Flag-on: только nickname, смена email отклоняется.
// @Tags User
// @Summary Update the current user profile
// @Description Authenticated users may update only their nickname and email.
// @Accept json
// @Produce json
// @Param body body admin.UpdateCurrentForm true "Current user profile update payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/user/updateCurrent [post]
// @Security token
func (ct *User) UpdateCurrent(c *gin.Context) {
	f := &admin.UpdateCurrentForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	organizationsEnabled := service.OrganizationsFeatureEnabled()
	if organizationsEnabled {
		// Self-service email is frozen while organizations are enabled, so the
		// stored email is never validated or written here; only nickname rules apply.
		nicknameForm := *f
		nicknameForm.Email = ""
		if errList := global.Validator.ValidStruct(c, &nicknameForm); len(errList) > 0 {
			response.Fail(c, 101, errList[0])
			return
		}
	} else if errList := global.Validator.ValidStruct(c, f); len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if u == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
		return
	}
	email := strings.TrimSpace(f.Email)
	if organizationsEnabled {
		if email != "" && email != strings.TrimSpace(u.Email) {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+service.ErrSelfServiceEmailChangeDisabled.Error())
			return
		}
	} else if email != "" && email != u.Email {
		if ex := service.AllService.UserService.InfoByEmail(email); ex.Id != 0 && ex.Id != u.Id {
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+"email already in use")
			return
		}
	}
	if err := service.AllService.UserService.UpdateProfile(u.Id, strings.TrimSpace(f.Nickname), email); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// MyOauth
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response{data=[]adResp.UserOauthItem}
// @Failure 500 {object} response.Response
// @Router /admin/user/myOauth [post]
// @Security token
func (ct *User) MyOauth(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	if u == nil || u.Id == 0 {
		response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
		return
	}
	oal, err := service.AllService.OauthService.ListChecked(1, 100, nil)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load sign-in methods")
		return
	}
	uts, err := service.AllService.UserService.UserThirdsByUserIdChecked(u.Id)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load sign-in methods")
		return
	}
	res := make([]*adResp.UserOauthItem, 0, len(oal.Oauths))
	for _, oa := range oal.Oauths {
		item := &adResp.UserOauthItem{
			Op: oa.Op,
		}
		for _, ut := range uts {
			if ut.Op == oa.Op {
				item.Status = 1
				break
			}
		}
		res = append(res, item)
	}
	response.Success(c, res)
}

// groupUsers returns the groups and users available to the console directory.
// @Tags User
// @Summary List users grouped by group
// @Description Group and user picker data for administrators and operators.
// @Produce json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/user/groupUsers [post]
// @Security token
func (ct *User) GroupUsers(c *gin.Context) {
	var groups []*model.Group
	var users []*model.User
	var err error
	if service.OrganizationsFeatureEnabled() {
		cu := service.AllService.UserService.CurUser(c)
		principal, resolveErr := service.RequestScopedPrincipal(c, cu)
		if resolveErr != nil {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			return
		}
		groups, users, err = service.AllService.UserService.GroupUsersCheckedInScope(principal.Scope)
	} else {
		groups, users, err = service.AllService.UserService.GroupUsersChecked()
	}
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load recipients")
		return
	}
	response.Success(c, gin.H{
		"groups": groups,
		"users":  users,
	})
}

// GroupUsersForShare returns the restricted group and user picker data for a
// personal address-book share.
// @Tags User
// @Summary List shareable users and groups
// @Description Authenticated users receive only the group and user entries allowed for personal sharing.
// @Produce json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/groupUsers [post]
// @Security token
func (ct *User) GroupUsersForShare(c *gin.Context) {
	cu := service.AllService.UserService.CurUser(c)
	if cu == nil || cu.Id == 0 {
		response.Fail(c, 403, response.TranslateMsg(c, "NeedLogin"))
		return
	}
	var groups []*model.Group
	var users []*model.User
	var err error
	if service.OrganizationsFeatureEnabled() {
		principal, resolveErr := service.RequestScopedPrincipal(c, cu)
		if resolveErr != nil {
			if service.IsOrgScopeDenial(resolveErr) {
				response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
				return
			}
			response.FailStatus(c, 500, 500, "failed to load recipients")
			return
		}
		groups, users, err = service.AllService.UserService.GroupUsersForShareForPrincipal(principal)
	} else {
		groups, users, err = service.AllService.UserService.GroupUsersForShareChecked(cu)
	}
	if err != nil {
		if service.IsOrgScopeDenial(err) {
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
			return
		}
		response.FailStatus(c, 500, 500, "failed to load recipients")
		return
	}
	groupItems := make([]*adResp.ShareGroupItem, 0, len(groups))
	for _, group := range groups {
		groupItems = append(groupItems, &adResp.ShareGroupItem{
			Id:   group.Id,
			Name: group.Name,
			Type: group.Type,
		})
	}
	userItems := make([]*adResp.ShareUserItem, 0, len(users))
	for _, user := range users {
		userItems = append(userItems, &adResp.ShareUserItem{
			Id:       user.Id,
			Username: user.Username,
			GroupId:  user.GroupId,
		})
	}
	response.Success(c, gin.H{
		"groups": groupItems,
		"users":  userItems,
	})
}

// Register creates a public user registration request when registration is enabled.
// @Tags User
// @Summary Register a user
// @Description Public registration route; the server decides whether the new account is enabled immediately.
// @Accept json
// @Produce json
// @Param body body admin.RegisterForm true "User registration payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/user/register [post]
func (ct *User) Register(c *gin.Context) {
	if !global.Config.App.Register || service.OrganizationsFeatureEnabled() {
		response.Fail(c, 101, response.TranslateMsg(c, "RegisterClosed"))
		return
	}
	f := &admin.RegisterForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	regStatus := model.StatusCode(global.Config.App.RegisterStatus)
	// пјЊ
	if regStatus != model.COMMON_STATUS_DISABLED && regStatus != model.COMMON_STATUS_ENABLE {
		regStatus = model.COMMON_STATUS_ENABLE
	}

	// Register returns only the account, so report an entitlement rejection
	// here with its distinct envelope instead of a generic failure. A quota
	// check that failed for a database reason is a 500, never an empty 200.
	if err := service.AllService.LicenseService.CheckQuota(model.LicenseQuotaUsers); err != nil {
		response.FailEntitlementOrInternal(c, err)
		return
	}

	u, err := service.AllService.UserService.RegisterChecked(f.Username, f.Email, f.Password, regStatus)
	if err != nil {
		if response.FailEntitlement(c, err) {
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	if u == nil || u.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
		return
	}
	if regStatus == model.COMMON_STATUS_DISABLED {

		response.Fail(c, 101, response.TranslateMsg(c, "RegisterSuccessWaitAdminConfirm"))
		return
	}

	ut := service.AllService.UserService.Login(u, &model.LoginLog{
		UserId: u.Id,
		Client: model.LoginLogClientWebAdmin,
		Uuid:   "",
		Ip:     c.ClientIP(),
		Type:   model.LoginLogTypeAccount,
	})
	if ut == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "RegisterSuccessSignIn"))
		return
	}
	responseLoginSuccess(c, u, ut.Token)
}
