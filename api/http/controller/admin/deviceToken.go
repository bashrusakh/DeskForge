package admin

import (
	"errors"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// DeviceToken administers the device API credentials. Its routes are guarded
// to administrators and operators; the secret is returned exactly once by
// Create and is never listed, audited or logged.
type DeviceToken struct{}

// deviceTokenFailed maps a device-token service error to the response
// contract without echoing stored values: a database error text could contain
// a token hash, so it is never appended.
func deviceTokenFailed(c *gin.Context, err error) {
	if response.FailEntitlement(c, err) {
		return
	}
	switch {
	case errors.Is(err, service.ErrDeviceTokenNotFound):
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	case errors.Is(err, service.ErrDeviceTokenNameInvalid),
		errors.Is(err, service.ErrDeviceTokenScopeInvalid),
		errors.Is(err, service.ErrDeviceTokenExpiryInvalid),
		errors.Is(err, service.ErrOrgSelectionRequired),
		errors.Is(err, service.ErrOrgSelectionInvalid),
		errors.Is(err, service.ErrOrgContextDenied),
		errors.Is(err, service.ErrOrganizationDisabled),
		errors.Is(err, service.ErrScopeInvalid):
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
	default:
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed"))
	}
}

// List
// @Tags DeviceToken
// @Summary List device API tokens
// @Description One page of token metadata, newest first. The stored hash and the secret are never returned.
// @Accept  json
// @Produce  json
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page (max 100)"
// @Success 200 {object} response.Response{data=model.DeviceApiTokenSafeList}
// @Failure 500 {object} response.Response
// @Router /admin/device_token/list [get]
// @Security token
func (ct *DeviceToken) List(c *gin.Context) {
	query := &admin.DeviceTokenQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	var res *model.DeviceApiTokenList
	var err error
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		res, err = service.AllService.DeviceTokenService.ListInScope(scope, query.Page, query.PageSize)
	} else {
		res, err = service.AllService.DeviceTokenService.List(query.Page, query.PageSize)
	}
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load device tokens")
		return
	}
	response.Success(c, res.Safe())
}

// Create
// @Tags DeviceToken
// @Summary Create a device API token
// @Description Creates one token with canonical scopes and an optional future Unix expiry (a passed or exactly-now expiry is rejected). The response contains the plaintext secret exactly once; only its SHA-256 hash is stored. The creation is audited.
// @Accept  json
// @Produce  json
// @Param body body admin.DeviceTokenCreateForm true "Device token payload"
// @Success 200 {object} response.Response{data=model.DeviceApiTokenCreated}
// @Failure 500 {object} response.Response
// @Router /admin/device_token/create [post]
// @Security token
func (ct *DeviceToken) Create(c *gin.Context) {
	f := &admin.DeviceTokenCreateForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	var token *model.DeviceApiToken
	var secret string
	var err error
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		orgID, ok := adminTenantCreateOrganization(c, scope)
		if !ok {
			return
		}
		token, secret, err = service.AllService.DeviceTokenService.CreateInScope(
			scope, orgID, f.Name, f.Scopes, f.ExpiresAt, service.AllService.UserService.CurUser(c),
		)
	} else {
		token, secret, err = service.AllService.DeviceTokenService.Create(
			f.Name, f.Scopes, f.ExpiresAt, service.AllService.UserService.CurUser(c),
		)
	}
	if err != nil {
		deviceTokenFailed(c, err)
		return
	}
	response.Success(c, model.DeviceApiTokenCreated{Token: token.Safe(), Secret: secret})
}

// Revoke
// @Tags DeviceToken
// @Summary Revoke a device API token
// @Description Marks one token revoked and audits the change. Revoking an already revoked token is an idempotent success.
// @Accept  json
// @Produce  json
// @Param body body admin.DeviceTokenRevokeForm true "Token id"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/device_token/revoke [post]
// @Security token
func (ct *DeviceToken) Revoke(c *gin.Context) {
	f := &admin.DeviceTokenRevokeForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	var err error
	if service.OrganizationsFeatureEnabled() {
		scope, ok := adminRequestScope(c)
		if !ok {
			return
		}
		err = service.AllService.DeviceTokenService.RevokeInScope(
			scope, f.Id, service.AllService.UserService.CurUser(c),
		)
	} else {
		err = service.AllService.DeviceTokenService.Revoke(
			f.Id, service.AllService.UserService.CurUser(c),
		)
	}
	if err != nil {
		deviceTokenFailed(c, err)
		return
	}
	response.Success(c, nil)
}
