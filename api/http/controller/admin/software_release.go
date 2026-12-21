package admin

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// SoftwareRelease administers the approved client update releases. Every route
// is administrator-only; responses are safe views without custom_json,
// secrets, download keys or store paths.
type SoftwareRelease struct{}

// softwareReleaseFailed maps a release service error to the response contract
// without echoing stored values or filesystem details.
func softwareReleaseFailed(c *gin.Context, err error) {
	switch {
	case service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorInvalid):
		response.FailStatus(c, http.StatusBadRequest, http.StatusBadRequest, "release request is invalid")
	case service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorNotFound):
		response.FailStatus(c, http.StatusNotFound, http.StatusNotFound, "release was not found")
	case service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorConflict):
		response.FailStatus(c, http.StatusConflict, http.StatusConflict, "release conflicts with the current channel state")
	case service.IsSoftwareReleaseErrorKind(err, service.SoftwareReleaseErrorUnavailable):
		response.FailStatus(c, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "release storage is unavailable")
	default:
		if global.Logger != nil {
			global.Logger.Error(fmt.Sprintf("software release operation failed: %v", err))
		}
		response.FailStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "release operation failed")
	}
}

// List returns the paginated approved-release rows.
// @Tags CustomBuild
// @Summary List approved software releases
// @Description Admin-only list of the administrator-approved client releases per update channel and platform. Each row carries the opaque channel capability and its relative update URL; the safe view never includes custom_json, secrets, download keys or store paths.
// @Produce json
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page (max 100)"
// @Success 200 {object} response.Response{data=model.SoftwareReleaseSafeList} "Approved release list envelope"
// @Failure 500 {object} response.Response "Release list is unavailable"
// @Router /admin/custom_build/releases [get]
// @Security token
func (ct *SoftwareRelease) List(c *gin.Context) {
	q := &admin.SoftwareReleaseQuery{}
	if err := c.ShouldBindQuery(q); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	res, err := service.AllService.SoftwareReleaseService.List(q.Page, q.PageSize)
	if err != nil {
		softwareReleaseFailed(c, err)
		return
	}
	view, err := res.Safe()
	if err != nil {
		softwareReleaseFailed(c, err)
		return
	}
	response.Success(c, view)
}

// Approve approves one completed and published build for a channel. The full
// canonical output is read on this administrative path before the snapshot is
// stored. An empty channel allocates a new opaque capability key.
// @Tags CustomBuild
// @Summary Approve a software release
// @Description Admin-only approval of a completed custom build for an update channel. The build must be done with a committed publication marker matching its published digest. The channel is an opaque capability: empty allocates a 32-character random key, a provided key must be an existing channel or a valid deliberately chosen token. Re-approving an active channel requires replace, and a different client template requires revoking first. The response carries the safe release view (channel key and relative update URL) and a non-secret settings diff.
// @Accept json
// @Produce json
// @Param body body admin.SoftwareReleaseApproveForm true "Release approval"
// @Success 200 {object} response.Response{data=service.SoftwareReleaseApproval} "Approved release envelope"
// @Failure 400 {object} response.Response "Invalid approval request"
// @Failure 404 {object} response.Response "Build was not found"
// @Failure 409 {object} response.Response "Build is not releasable or the channel is already bound"
// @Failure 500 {object} response.Response "Release approval failed"
// @Router /admin/custom_build/release/approve [post]
// @Security token
func (ct *SoftwareRelease) Approve(c *gin.Context) {
	f := &admin.SoftwareReleaseApproveForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	approval, err := service.AllService.SoftwareReleaseService.Approve(
		f.BuildId, f.Channel, service.AllService.UserService.CurUser(c), f.Replace,
	)
	if err != nil {
		softwareReleaseFailed(c, err)
		return
	}
	response.Success(c, approval)
}

// Revoke revokes one approved release. The stored approval snapshot is kept;
// the version stops being advertised immediately.
// @Tags CustomBuild
// @Summary Revoke a software release
// @Description Admin-only revocation of the approved release for one (channel, platform). The release stops being advertised immediately; repeating the revocation of an already revoked release returns the stored revoked view.
// @Accept json
// @Produce json
// @Param body body admin.SoftwareReleaseRevokeForm true "Release revocation"
// @Success 200 {object} response.Response{data=model.SoftwareReleaseSafe} "Revoked release envelope"
// @Failure 400 {object} response.Response "Invalid revocation request"
// @Failure 404 {object} response.Response "Release was not found"
// @Failure 500 {object} response.Response "Release revocation failed"
// @Router /admin/custom_build/release/revoke [post]
// @Security token
func (ct *SoftwareRelease) Revoke(c *gin.Context) {
	f := &admin.SoftwareReleaseRevokeForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	release, err := service.AllService.SoftwareReleaseService.Revoke(
		f.Channel, f.Platform, service.AllService.UserService.CurUser(c), f.Reason,
	)
	if err != nil {
		softwareReleaseFailed(c, err)
		return
	}
	response.Success(c, release)
}
