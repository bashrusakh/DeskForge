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
		errors.Is(err, service.ErrOrganizationNoUpdate):
		response.Fail(c, 101, err.Error())
	case errors.Is(err, service.ErrOrgContextDenied),
		errors.Is(err, service.ErrOrgSelectionRequired),
		errors.Is(err, service.ErrOrgSelectionInvalid),
		errors.Is(err, service.ErrOrganizationDisabled),
		errors.Is(err, service.ErrOrgScopeRequired):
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

// Current
// @Tags ORG_PORTAL
// @Summary Current organization metadata
// @Description Read-only metadata of the selected organization. Organization admins always address their own persisted organization; a global administrator must supply a valid enabled org_id query parameter.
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
