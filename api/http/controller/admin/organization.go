package admin

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Organization struct{}

type OrgPortal struct{}

func failOrganizationOperation(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	case errors.Is(err, service.ErrOrganizationIDInvalid),
		errors.Is(err, service.ErrOrganizationNameRequired),
		errors.Is(err, service.ErrOrganizationNameTooLong),
		errors.Is(err, service.ErrOrganizationSeatLimitInvalid),
		errors.Is(err, service.ErrOrganizationStatusInvalid),
		errors.Is(err, service.ErrOrganizationNoUpdate),
		errors.Is(err, service.ErrOrganizationDeleteEnabled),
		errors.Is(err, service.ErrOrganizationDeleteDefault),
		errors.Is(err, service.ErrOrganizationNotEmpty):
		response.Fail(c, 101, err.Error())
	case errors.Is(err, service.ErrOrgContextDenied),
		errors.Is(err, service.ErrOrgPermissionDenied),
		errors.Is(err, service.ErrOrgSelectionRequired),
		errors.Is(err, service.ErrOrgSelectionInvalid),
		errors.Is(err, service.ErrOrganizationDisabled),
		errors.Is(err, service.ErrOrgScopeRequired),
		errors.Is(err, service.ErrScopeInvalid):
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
	default:
		if global.Logger != nil {
			global.Logger.Error("organization operation failed", "error", err)
		}
		response.FailStatus(c, 500, 500, "organization operation failed")
	}
}

func parseOrganizationPathID(raw string) (uint, bool) {
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || value == 0 || value > uint64(^uint(0)) {
		return 0, false
	}
	return uint(value), true
}

func isOrgUserValidationError(err error) bool {
	switch {
	case errors.Is(err, service.ErrOrgUserIDInvalid),
		errors.Is(err, service.ErrOrgUserNoUpdate),
		errors.Is(err, service.ErrOrgUserUsernameInvalid),
		errors.Is(err, service.ErrOrgUserUsernameExists),
		errors.Is(err, service.ErrOrgUserEmailExists),
		errors.Is(err, service.ErrOrgUserPasswordInvalid),
		errors.Is(err, service.ErrOrgUserStatusInvalid),
		errors.Is(err, service.ErrOrgUserStatusNotAllowed),
		errors.Is(err, service.ErrOrgUserOrgRoleInvalid),
		errors.Is(err, service.ErrOrgUserRoleForbidden),
		errors.Is(err, service.ErrOrgUserGroupInvalid),
		errors.Is(err, service.ErrOrgUserSelfRoleChange),
		errors.Is(err, service.ErrOrgUserSelfStatusChange),
		errors.Is(err, service.ErrOrgUserSelfDelete),
		errors.Is(err, service.ErrOrgUserLastAdmin),
		errors.Is(err, service.ErrOrgUserVerifiedAssignment):
		return true
	default:
		return false
	}
}

func failOrgUserOperation(c *gin.Context, err error) {
	if response.FailEntitlement(c, err) {
		return
	}
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	case errors.Is(err, service.ErrOrgContextDenied),
		errors.Is(err, service.ErrOrgPermissionDenied),
		errors.Is(err, service.ErrOrgScopeRequired),
		errors.Is(err, service.ErrOrgSelectionRequired),
		errors.Is(err, service.ErrOrgSelectionInvalid),
		errors.Is(err, service.ErrOrganizationDisabled),
		errors.Is(err, service.ErrScopeInvalid):
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
	case isOrgUserValidationError(err):
		response.Fail(c, 101, err.Error())
	default:
		if global.Logger != nil {
			global.Logger.Error("organization user operation failed", "error", err)
		}
		response.FailStatus(c, 500, 500, "organization user operation failed")
	}
}

// List
// @Tags ORGANIZATION
// @Summary List organizations
// @Description Global administrator only. Paginated organizations without secrets.
// @Produce json
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page"
// @Success 200 {object} response.Response{data=model.OrganizationList}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/organization/list [get]
// @Security token
func (ct *Organization) List(c *gin.Context) {
	query := &admin.OrganizationQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	res, err := service.ListOrganizationsChecked(service.DB, query.Page, query.PageSize)
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, res)
}

// Create
// @Tags ORGANIZATION
// @Summary Create an organization
// @Description Global administrator only. Validates trimmed name (1-128 characters) and non-negative seat_limit; provisions default/share groups transactionally.
// @Accept json
// @Produce json
// @Param body body admin.OrganizationCreateForm true "Organization create payload"
// @Success 200 {object} response.Response{data=model.Organization}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/organization/create [post]
// @Security token
func (ct *Organization) Create(c *gin.Context) {
	f := &admin.OrganizationCreateForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	org := &model.Organization{Name: f.Name, SeatLimit: f.SeatLimit}
	created, err := service.CreateOrganizationAudited(service.DB, service.AllService.UserService.CurUser(c), org)
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, created)
}

// Detail
// @Tags ORGANIZATION
// @Summary Organization detail
// @Description Global administrator only. Returns one organization or the indistinguishable not-found result.
// @Produce json
// @Param id path int true "Organization id"
// @Success 200 {object} response.Response{data=model.Organization}
// @Failure 403 {object} response.Response
// @Failure 404 {object} response.Response
// @Router /admin/organization/detail/{id} [get]
// @Security token
func (ct *Organization) Detail(c *gin.Context) {
	id, ok := parseOrganizationPathID(c.Param("id"))
	if !ok {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	org, err := service.OrganizationByIdInScope(service.DB, service.GlobalScope(), id)
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, org)
}

// Update
// @Tags ORGANIZATION
// @Summary Update an organization
// @Description Global administrator only. Updates name, seat_limit and/or status (0 disabled, 1 enabled/re-enabled). Disabling revokes organization member sessions transactionally.
// @Accept json
// @Produce json
// @Param body body admin.OrganizationUpdateForm true "Organization update payload"
// @Success 200 {object} response.Response{data=model.Organization}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/organization/update [post]
// @Security token
func (ct *Organization) Update(c *gin.Context) {
	f := &admin.OrganizationUpdateForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	org, err := service.UpdateOrganizationAudited(service.DB, service.AllService.UserService.CurUser(c), service.OrganizationUpdateInput{
		Id:        f.Id,
		Name:      f.Name,
		SeatLimit: f.SeatLimit,
		Status:    f.Status,
	})
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, org)
}

// Disable
// @Tags ORGANIZATION
// @Summary Disable an organization
// @Description Global administrator only. Sets status to disabled and revokes organization member sessions/tokens in the same audited transaction. Re-enable through update with status 1.
// @Accept json
// @Produce json
// @Param body body admin.OrganizationDisableForm true "Organization disable payload"
// @Success 200 {object} response.Response{data=model.Organization}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/organization/disable [post]
// @Security token
func (ct *Organization) Disable(c *gin.Context) {
	f := &admin.OrganizationDisableForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	org, _, err := service.DisableOrganizationAudited(service.DB, service.AllService.UserService.CurUser(c), f.Id)
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, org)
}

// Delete
// @Tags ORGANIZATION
// @Summary Delete a disabled unused organization
// @Description Global administrator only. Permanently deletes a disabled organization that has no user accounts of any role or status referencing it, no peers, device groups, device API tokens or device deployments, and only its provisioned default/share user groups. The lowest-id default organization cannot be deleted. In the same transaction every user row referencing either group has group_id cleared to 0, rules and grants referencing the organization's groups are removed, and one organization_delete audit entry with organization 0 is recorded; historical login and audit rows are retained.
// @Accept json
// @Produce json
// @Param body body admin.OrganizationDeleteForm true "Organization delete payload"
// @Success 200 {object} response.Response
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/organization/delete [post]
// @Security token
func (ct *Organization) Delete(c *gin.Context) {
	f := &admin.OrganizationDeleteForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if err := service.DeleteOrganizationAudited(service.DB, service.AllService.UserService.CurUser(c), f.Id); err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, nil)
}

// Current
// @Tags ORG_PORTAL
// @Summary Current organization metadata
// @Description Read-only metadata of the selected organization. Organization principals address their own persisted organization; a global administrator must supply a valid enabled org_id query parameter.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Success 200 {object} response.Response{data=model.Organization}
// @Failure 403 {object} response.Response
// @Router /admin/org/current [get]
// @Security token
func (ct *OrgPortal) Current(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil || ctx.Organization == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	response.Success(c, ctx.Organization)
}

// License
// @Tags ORG_PORTAL
// @Summary Organization license projection
// @Description Read-only license state, expiry, granted and denied license features, quotas and only this organization's usage. Excludes artifact, hash, license id, scope, public key material and other organizations' usage.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Success 200 {object} response.Response{data=service.OrgLicenseStatus}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/license [get]
// @Security token
func (ct *OrgPortal) License(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	status, err := service.OrgLicenseStatusForScope(service.DB, ctx.Scope)
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, status)
}

// Users
// @Tags ORG_PORTAL
// @Summary List organization users
// @Description Read-only paginated directory of the selected organization. Global staff accounts are excluded even if attributed to the organization.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page"
// @Param username query string false "Username filter"
// @Param email query string false "Email filter"
// @Param sort_by query string false "Sort field: username, nickname, created_at"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.UserList}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/users [get]
// @Security token
func (ct *OrgPortal) Users(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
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
	res, err := service.ListOrgUsersChecked(service.DB, ctx.Scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		if query.Username != "" {
			tx.Where("username like ?", "%"+query.Username+"%")
		}
		if query.Email != "" {
			tx.Where("email like ?", "%"+query.Email+"%")
		}
		tx.Clauses(order)
	})
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, res)
}

// UserDetail
// @Tags ORG_PORTAL
// @Summary Organization user detail
// @Description Read-only detail of one member of the selected organization. Global staff accounts, organization 0 accounts, foreign-organization accounts and missing or invalid ids all return the indistinguishable not-found result.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param id path int true "Organization user id"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/users/detail/{id} [get]
// @Security token
func (ct *OrgPortal) UserDetail(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	id, ok := parseOrganizationPathID(c.Param("id"))
	if !ok {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	user, err := service.OrgUserByIdInScope(service.DB, ctx.Scope, id)
	if err != nil {
		failOrgUserOperation(c, err)
		return
	}
	response.Success(c, user)
}

// Dashboard
// @Tags ORG_PORTAL
// @Summary Organization dashboard counts
// @Description Organization-only user/status/group/device-group/device counts. Devices are attributed by verified owner organization, else device group organization, else server-level.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Success 200 {object} response.Response{data=service.OrgDashboardStats}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/dashboard [get]
// @Security token
func (ct *OrgPortal) Dashboard(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	stats, err := service.OrgDashboardForScope(service.DB, ctx.Scope)
	if err != nil {
		failOrganizationOperation(c, err)
		return
	}
	response.Success(c, stats)
}

// CreateUser
// @Tags ORG_PORTAL
// @Summary Create an organization user
// @Description Organization principal own organization or global administrator validated org_id selection. Creates a self-service member with optional hashed password, valid organization role and organization-owned group; non-default role assignment requires org.roles.assign and an assignable role; subject to feature, expiry, seat and users quota checks.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.OrgUserCreateForm true "Organization user create payload"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 409 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/users/create [post]
// @Security token
func (ct *OrgPortal) CreateUser(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil || ctx.User == nil || ctx.Organization == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	f := &admin.OrgUserCreateForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	created, err := service.CreateOrgUserAudited(service.DB, ctx.User.Id, ctx.Scope, service.OrgUserCreateInput{
		Username: f.Username,
		Email:    f.Email,
		Nickname: f.Nickname,
		Remark:   f.Remark,
		Password: f.Password,
		GroupId:  f.GroupId,
		OrgRole:  f.OrgRole,
		Status:   f.Status,
		Role:     f.Role,
	})
	if err != nil {
		failOrgUserOperation(c, err)
		return
	}
	response.Success(c, created)
}

// UpdateUser
// @Tags ORG_PORTAL
// @Summary Update an organization user
// @Description Updates allowed profile, group and organization-role fields without changing status, global role or organization ownership. Self organization-role changes, unauthorized role assignments and last active organization administrator demotion are refused; organization-role changes revoke target sessions transactionally.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.OrgUserUpdateForm true "Organization user update payload"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 409 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/users/update [post]
// @Security token
func (ct *OrgPortal) UpdateUser(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil || ctx.User == nil || ctx.Organization == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	f := &admin.OrgUserUpdateForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	updated, err := service.UpdateOrgUserAudited(service.DB, ctx.User.Id, ctx.Scope, service.OrgUserUpdateInput{
		Id:       f.Id,
		Username: f.Username,
		Email:    f.Email,
		Nickname: f.Nickname,
		Remark:   f.Remark,
		GroupId:  f.GroupId,
		OrgRole:  f.OrgRole,
		Status:   f.Status,
		Role:     f.Role,
	})
	if err != nil {
		failOrgUserOperation(c, err)
		return
	}
	response.Success(c, updated)
}

// StatusUser
// @Tags ORG_PORTAL
// @Summary Change an organization user status
// @Description Enables (1) or disables/block (2) one member. Self status changes and disabling the last active organization administrator are refused; disabling revokes all target sessions/tokens in the same audited transaction.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.OrgUserStatusForm true "Organization user status payload"
// @Success 200 {object} response.Response{data=model.User}
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 409 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/users/status [post]
// @Security token
func (ct *OrgPortal) StatusUser(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil || ctx.User == nil || ctx.Organization == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	f := &admin.OrgUserStatusForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	updated, err := service.UpdateOrgUserStatusAudited(service.DB, ctx.User.Id, ctx.Scope, service.OrgUserStatusInput{
		Id:     f.Id,
		Status: model.StatusCode(f.Status),
	})
	if err != nil {
		failOrgUserOperation(c, err)
		return
	}
	response.Success(c, updated)
}

// DeleteUser
// @Tags ORG_PORTAL
// @Summary Delete or disable an organization user
// @Description Disables the account and revokes its sessions/tokens by default. permanent=true deletes the account and owned rows transactionally, refuses while verified device assignments exist, and clears non-verified peer owners while preserving assignment_state.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.OrgUserDeleteForm true "Organization user delete payload"
// @Success 200 {object} response.Response
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 409 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/users/delete [post]
// @Security token
func (ct *OrgPortal) DeleteUser(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil || ctx.User == nil || ctx.Organization == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	f := &admin.OrgUserDeleteForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if err := service.DeleteOrgUserAudited(service.DB, ctx.User.Id, ctx.Scope, service.OrgUserDeleteInput{
		Id:        f.Id,
		Permanent: f.Permanent,
	}); err != nil {
		failOrgUserOperation(c, err)
		return
	}
	response.Success(c, nil)
}

// ChangePwdUser
// @Tags ORG_PORTAL
// @Summary Reset an organization user password
// @Description Sets a new bcrypt password hash (4-32 characters) and revokes all target sessions/tokens in the same audited transaction.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.OrgUserPasswordForm true "Organization user password payload"
// @Success 200 {object} response.Response
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 409 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/users/changePwd [post]
// @Security token
func (ct *OrgPortal) ChangePwdUser(c *gin.Context) {
	ctx := middleware.OrgContext(c)
	if ctx == nil || ctx.User == nil || ctx.Organization == nil {
		response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		return
	}
	f := &admin.OrgUserPasswordForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if _, err := service.ResetOrgUserPasswordAudited(service.DB, ctx.User.Id, ctx.Scope, service.OrgUserPasswordInput{
		Id:       f.Id,
		Password: f.Password,
	}); err != nil {
		failOrgUserOperation(c, err)
		return
	}
	response.Success(c, nil)
}
