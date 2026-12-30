package admin

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// Access owns the administrative surface of the device access control:
// the singleton policy, the directional user-group rules, the device-group
// grants and the pre-activation report. The evaluator matrix itself is not
// changed here.
type Access struct{}

// accessFailed maps an access service error to the response contract.
func accessFailed(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	case errors.Is(err, service.ErrAccessRuleOrganizationInvalid),
		errors.Is(err, service.ErrAccessGrantOrganizationInvalid):
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
}

// Policy returns the singleton access policy. configured is false while the
// stored unassigned mode is empty or unknown; the evaluator then denies
// unassigned devices (fail-closed).
// @Tags Access
// @Summary Get the access policy
// @Description Returns the singleton unassigned-device mode, the read-only switch bypass flag, the new-registration deployment gate and whether the stored mode is valid.
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response{data=service.AccessPolicyView}
// @Failure 500 {object} response.Response
// @Router /admin/access/policy [get]
// @Security token
func (ct *Access) Policy(c *gin.Context) {
	view, err := service.AllService.AccessService.Policy()
	if err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, view)
}

// UpdatePolicy sets the unassigned-device mode and, when present, the device
// deployment gate. switch_bypass is not an editable field.
// @Tags Access
// @Summary Update the access policy
// @Description Updates AccessPolicy.Unassigned after validating any, logged_in or admin_only, and RequireDeployment when the optional boolean is present. RequireDeployment gates only new registrations; enabling it does not cancel existing ones. switch_bypass stays read-only.
// @Accept  json
// @Produce  json
// @Param body body admin.AccessPolicyForm true "Access policy payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/access/policy [post]
// @ID AdminAccessPolicyUpdate
// @Security token
func (ct *Access) UpdatePolicy(c *gin.Context) {
	f := &admin.AccessPolicyForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if err := service.AllService.AccessService.UpdatePolicy(
		f.Unassigned, f.RequireDeployment, service.AllService.UserService.CurUser(c),
	); err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, nil)
}

// ResetPolicy re-derives the unassigned-device mode from the current HBBS
// MUST_LOGIN value and returns the updated policy view.
// @Tags Access
// @Summary Reset the unassigned mode from HBBS MUST_LOGIN
// @Description Re-derives AccessPolicy.Unassigned from the CURRENT HBBS MUST_LOGIN value (Y -> logged_in, N -> any) and audits the change like POST /policy. Startup initialization stays one-way; this is the explicit reset-to-inheritance path. MUST_LOGIN remains HBBS's outer anonymous gate: the unassigned policy applies after it and can only be stricter. HBBS unreachable is 503.
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response{data=service.AccessPolicyView}
// @Failure 503 {object} response.Response "HBBS MUST_LOGIN is unavailable"
// @Router /admin/access/policy/reset [post]
// @Security token
func (ct *Access) ResetPolicy(c *gin.Context) {
	if _, err := service.AllService.AccessService.ResetUnassignedToMustLogin(
		service.AllService.UserService.CurUser(c),
	); err != nil {
		if errors.Is(err, service.ErrMustLoginUnavailable) {
			response.FailStatus(c, http.StatusServiceUnavailable, 101, "HBBS MUST_LOGIN is unavailable")
			return
		}
		accessFailed(c, err)
		return
	}
	view, err := service.AllService.AccessService.Policy()
	if err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, view)
}

// UserGroupRuleList lists directional group rules.
// @Tags Access
// @Summary List user group rules
// @Description One page of directional rules, optionally filtered by from_group_id or to_group_id.
// @Accept  json
// @Produce  json
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page (max 100)"
// @Param from_group_id query int false "Source group ID"
// @Param to_group_id query int false "Target group ID"
// @Success 200 {object} response.Response{data=model.UserGroupRuleList}
// @Failure 500 {object} response.Response
// @Router /admin/access/user_group_rule/list [get]
// @Security token
func (ct *Access) UserGroupRuleList(c *gin.Context) {
	query := &admin.UserGroupRuleQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	res, err := service.AllService.AccessService.ListUserGroupRules(
		query.Page, query.PageSize, query.FromGroupId, query.ToGroupId,
	)
	if err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, res)
}

// UserGroupRuleCreate creates one directional rule. Both groups must exist and
// the pair must be unique; from_group_id equal to to_group_id is the
// intra-group rule.
// @Tags Access
// @Summary Create a user group rule
// @Description Creates a directional group-to-group rule after checking both groups exist and the pair is unique. A self pair is the intra-group rule.
// @Accept  json
// @Produce  json
// @Param body body admin.UserGroupRuleForm true "Rule payload"
// @Success 200 {object} response.Response{data=model.UserGroupRule}
// @Failure 500 {object} response.Response
// @Router /admin/access/user_group_rule/create [post]
// @Security token
func (ct *Access) UserGroupRuleCreate(c *gin.Context) {
	f := &admin.UserGroupRuleForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	rule, err := service.AllService.AccessService.CreateUserGroupRule(
		f.FromGroupId, f.ToGroupId, service.AllService.UserService.CurUser(c),
	)
	if err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, rule)
}

// UserGroupRuleDelete deletes one rule by id.
// @Tags Access
// @Summary Delete a user group rule
// @Description Deletes one directional rule and records an audit entry.
// @Accept  json
// @Produce  json
// @Param body body admin.AccessIdForm true "Rule id"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/access/user_group_rule/delete [post]
// @Security token
func (ct *Access) UserGroupRuleDelete(c *gin.Context) {
	f := &admin.AccessIdForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if err := service.AllService.AccessService.DeleteUserGroupRule(
		f.Id, service.AllService.UserService.CurUser(c),
	); err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, nil)
}

// DeviceGroupGrantList lists device-group grants.
// @Tags Access
// @Summary List device group grants
// @Description One page of grants, optionally filtered by device_group_id, grantee_type or grantee_id.
// @Accept  json
// @Produce  json
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page (max 100)"
// @Param device_group_id query int false "Device group ID"
// @Param grantee_type query string false "Grantee type: user or group"
// @Param grantee_id query int false "Grantee user or group ID"
// @Success 200 {object} response.Response{data=model.DeviceGroupGrantList}
// @Failure 500 {object} response.Response
// @Router /admin/access/device_group_grant/list [get]
// @Security token
func (ct *Access) DeviceGroupGrantList(c *gin.Context) {
	query := &admin.DeviceGroupGrantQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	res, err := service.AllService.AccessService.ListDeviceGroupGrants(
		query.Page, query.PageSize, query.DeviceGroupId, query.GranteeType, query.GranteeId,
	)
	if err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, res)
}

// DeviceGroupGrantCreate creates one grant. The device group and the user or
// group grantee must exist and the triple must be unique.
// @Tags Access
// @Summary Create a device group grant
// @Description Creates a grant of one device group to a user or a group after checking both objects exist and the triple is unique.
// @Accept  json
// @Produce  json
// @Param body body admin.DeviceGroupGrantForm true "Grant payload"
// @Success 200 {object} response.Response{data=model.DeviceGroupGrant}
// @Failure 500 {object} response.Response
// @Router /admin/access/device_group_grant/create [post]
// @Security token
func (ct *Access) DeviceGroupGrantCreate(c *gin.Context) {
	f := &admin.DeviceGroupGrantForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	grant, err := service.AllService.AccessService.CreateDeviceGroupGrant(
		f.DeviceGroupId, model.GranteeType(f.GranteeType), f.GranteeId,
		service.AllService.UserService.CurUser(c),
	)
	if err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, grant)
}

// DeviceGroupGrantDelete deletes one grant by id.
// @Tags Access
// @Summary Delete a device group grant
// @Description Deletes one grant and records an audit entry.
// @Accept  json
// @Produce  json
// @Param body body admin.AccessIdForm true "Grant id"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/access/device_group_grant/delete [post]
// @Security token
func (ct *Access) DeviceGroupGrantDelete(c *gin.Context) {
	f := &admin.AccessIdForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if err := service.AllService.AccessService.DeleteDeviceGroupGrant(
		f.Id, service.AllService.UserService.CurUser(c),
	); err != nil {
		accessFailed(c, err)
		return
	}
	response.Success(c, nil)
}

// Report returns the pre-activation report. It reads the live MUST_LOGIN
// value from HBBS: an unreachable daemon is an error, never a zero-filled
// report. Unverified assignments are listed with their before/after
// consequence and are never presented as a permission.
// @Tags Access
// @Summary Pre-activation access report
// @Description Reports the actual HBBS MUST_LOGIN value, the current or would-be unassigned mode, matched-device counts and a bounded list of assigned-unverified devices with their before/after access consequence. HBBS unreachable is 503.
// @Accept  json
// @Produce  json
// @Param page query int false "Unverified list page"
// @Param page_size query int false "Unverified list page size (max 100)"
// @Success 200 {object} response.Response{data=service.AccessReport}
// @Failure 503 {object} response.Response "HBBS MUST_LOGIN is unavailable"
// @Router /admin/access/report [get]
// @Security token
func (ct *Access) Report(c *gin.Context) {
	query := &admin.AccessReportQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	report, err := service.AllService.AccessService.Report(query.Page, query.PageSize)
	if err != nil {
		if errors.Is(err, service.ErrMustLoginUnavailable) {
			response.FailStatus(c, http.StatusServiceUnavailable, 101, "HBBS MUST_LOGIN is unavailable")
			return
		}
		response.FailStatus(c, http.StatusInternalServerError, 101, "failed to build the access report")
		return
	}
	response.Success(c, report)
}
