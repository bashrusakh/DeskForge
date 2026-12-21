package admin

import (
	"errors"

	"github.com/gin-gonic/gin"

	"rustdesk-server/api/global"
	requestadmin "rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// License serves the commercial activation endpoints. Every route is
// admin-only (see router.LicenseBind); responses are secret-free.
type License struct{}

// failLicenseError maps a license lifecycle error to a safe response. Known
// license errors carry a bounded, content-free message; anything else is a
// storage failure whose details stay in the server log.
func failLicenseError(c *gin.Context, err error) {
	var licenseErr *service.LicenseArtifactError
	if errors.As(err, &licenseErr) {
		response.Fail(c, 400, licenseErr.Message)
		return
	}
	if global.Logger != nil {
		global.Logger.Error("license operation failed", "error", err)
	}
	response.Fail(c, 500, "license operation failed")
}

// Status returns the current activation profile, evaluated state, granted
// features, quotas, expiry/grace information and warnings. It never includes
// the artifact, its signature or the configured public keys.
// @Tags ADMIN
// @Summary Commercial license status
// @Description Admin-only secret-free license status. Commercial mode is opt-in; profile "off" preserves an unrestricted installation.
// @Produce json
// @Success 200 {object} response.Response{data=service.LicenseStatus}
// @Failure 403 {object} response.Response
// @Router /admin/license/status [get]
// @Security token
func (co *License) Status(c *gin.Context) {
	response.Success(c, service.AllService.LicenseService.Status())
}

// Import verifies an offline license artifact and applies it, replacing the
// current license. Invalid artifacts never overwrite an applied license.
// @Tags ADMIN
// @Summary Import an offline license
// @Description Admin-only import of a signed offline license file. Only payload-derived fields and the payload hash are stored; the file and signature are discarded.
// @Accept json
// @Produce json
// @Param body body requestadmin.LicenseImportForm true "Signed license artifact"
// @Success 200 {object} response.Response{data=service.LicenseStatus}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Router /admin/license/import [post]
// @Security token
func (co *License) Import(c *gin.Context) {
	f := requestadmin.LicenseImportForm{}
	if err := c.ShouldBindJSON(&f); err != nil {
		response.Fail(c, 400, err.Error())
		return
	}
	if errList := global.Validator.ValidStruct(c, f); len(errList) > 0 {
		response.Fail(c, 400, errList[0])
		return
	}
	if err := service.AllService.LicenseService.Import(f.Artifact); err != nil {
		failLicenseError(c, err)
		return
	}
	response.Success(c, service.AllService.LicenseService.Status())
}

// Profile changes the explicit activation profile (off / self_hosted /
// cloud). Leaving "off" requires confirmation.
// @Tags ADMIN
// @Summary Set the activation profile
// @Description Admin-only activation profile change. "off" preserves existing behavior; "self_hosted" and "cloud" enforce the imported license and require confirmation.
// @Accept json
// @Produce json
// @Param body body requestadmin.LicenseProfileForm true "Activation profile"
// @Success 200 {object} response.Response{data=service.LicenseStatus}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Router /admin/license/profile [post]
// @Security token
func (co *License) Profile(c *gin.Context) {
	f := requestadmin.LicenseProfileForm{}
	if err := c.ShouldBindJSON(&f); err != nil {
		response.Fail(c, 400, err.Error())
		return
	}
	if errList := global.Validator.ValidStruct(c, f); len(errList) > 0 {
		response.Fail(c, 400, errList[0])
		return
	}
	if err := service.AllService.LicenseService.SetProfile(f.Profile, f.Confirm); err != nil {
		failLicenseError(c, err)
		return
	}
	response.Success(c, service.AllService.LicenseService.Status())
}

// Revoke marks the applied license revoked (explicit confirmation required).
// The license row is kept as evidence and importing a new artifact replaces
// it.
// @Tags ADMIN
// @Summary Revoke the applied license
// @Description Admin-only local revocation. Effective state becomes "revoked" and no commercial feature is granted until a new license is imported.
// @Accept json
// @Produce json
// @Param body body requestadmin.LicenseRevokeForm true "Revocation confirmation"
// @Success 200 {object} response.Response{data=service.LicenseStatus}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Router /admin/license/revoke [post]
// @Security token
func (co *License) Revoke(c *gin.Context) {
	f := requestadmin.LicenseRevokeForm{}
	if err := c.ShouldBindJSON(&f); err != nil {
		response.Fail(c, 400, err.Error())
		return
	}
	if err := service.AllService.LicenseService.Revoke(f.Confirm); err != nil {
		failLicenseError(c, err)
		return
	}
	response.Success(c, service.AllService.LicenseService.Status())
}

// ResetClock lowers the persisted clock watermark after a forward clock error
// left the installation in clock_rollback. Explicit confirmation is required;
// the license itself is never changed or deleted.
// @Tags ADMIN
// @Summary Reset the license clock watermark
// @Description Admin-only recovery from a forward clock error. Requires confirmation; lowers only the watermark and recomputes the state.
// @Accept json
// @Produce json
// @Param body body requestadmin.LicenseResetClockForm true "Clock reset confirmation"
// @Success 200 {object} response.Response{data=service.LicenseStatus}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Router /admin/license/reset-clock [post]
// @Security token
func (co *License) ResetClock(c *gin.Context) {
	f := requestadmin.LicenseResetClockForm{}
	if err := c.ShouldBindJSON(&f); err != nil {
		response.Fail(c, 400, err.Error())
		return
	}
	if err := service.AllService.LicenseService.ResetClock(f.Confirm); err != nil {
		failLicenseError(c, err)
		return
	}
	response.Success(c, service.AllService.LicenseService.Status())
}
