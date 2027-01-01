package admin

import (
	"errors"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	adResp "rustdesk-server/api/http/response/admin"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type MFA struct{}

// Status manages the authenticated account's second factor.
// @Tags Auth
// @Summary Get account two-factor status
// @Description Returns enrollment, encryption-key availability and whether server policy requires 2FA for the account.
// @Produce json
// @Success 200 {object} response.Response{data=adResp.MFAStatusPayload}
// @Security token
// @Router /admin/user/2fa [get]
func (m *MFA) Status(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)
	response.Success(c, adResp.MFAStatusPayload{
		Enabled: u.MFASecret != "", Configured: utils.HasSecretEncryptionKey(),
		Required: service.AllService.UserService.MandatoryMFARequired(u),
	})
}

// Setup manages the authenticated account's second factor.
// @Tags Auth
// @Summary Start two-factor enrollment
// @Description Requires a recent full login and encryption key. Returns a manual secret, QR image and session-bound enrollment proof.
// @Produce json
// @Success 200 {object} response.Response{data=service.MFAEnrollment}
// @Security token
// @Router /admin/user/2fa/setup [post]
func (m *MFA) Setup(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	u := service.AllService.UserService.CurUser(c)
	token := c.GetString("token")
	enrollment, err := service.AllService.UserService.StartMFA(u.Id, token)
	if err != nil {
		response.Fail(c, 101, "Two-factor setup requires a recent login and SECRET_ENCRYPTION_KEY")
		return
	}
	response.Success(c, enrollment)
}

// Enable manages the authenticated account's second factor.
// @Tags Auth
// @Summary Enable account two-factor authentication
// @Description Requires a recent full login and valid enrollment proof and TOTP. Returns ten one-time recovery codes and revokes API sessions.
// @Accept json
// @Produce json
// @Param body body admin.MFAEnableForm true "Enrollment proof and authenticator code"
// @Success 200 {object} response.Response{data=adResp.MFARecoveryPayload}
// @Security token
// @Router /admin/user/2fa/enable [post]
func (m *MFA) Enable(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	var f admin.MFAEnableForm
	if err := c.ShouldBindJSON(&f); err != nil {
		response.Fail(c, 101, "Invalid verification")
		return
	}
	u := service.AllService.UserService.CurUser(c)
	codes, err := service.AllService.UserService.EnableMFA(u.Id, c.GetString("token"), f.Proof, f.Code)
	if err != nil {
		response.Fail(c, 101, "Invalid or expired setup; sign in again if necessary")
		return
	}
	global.Logger.Info("Account 2FA enabled; sessions revoked", "user_id", u.Id)
	response.Success(c, adResp.MFARecoveryPayload{RecoveryCodes: codes})
}

// Disable manages the authenticated account's second factor.
// @Tags Auth
// @Summary Disable account two-factor authentication
// @Description Requires a recent full login; forbidden when administrator policy requires the factor. Clears the factor and revokes API sessions.
// @Produce json
// @Success 200 {object} response.Response
// @Security token
// @Router /admin/user/2fa/disable [post]
func (m *MFA) Disable(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if err := service.AllService.UserService.DisableMFA(u.Id, c.GetString("token")); err != nil {
		if errors.Is(err, service.ErrMFARequiredByPolicy) {
			response.Fail(c, 101, err.Error())
			return
		}
		response.Fail(c, 101, "Sign in again before changing two-factor authentication")
		return
	}
	global.Logger.Info("Account 2FA disabled; sessions revoked", "user_id", u.Id)
	response.Success(c, nil)
}

// RegenerateRecovery manages the authenticated account's second factor.
// @Tags Auth
// @Summary Replace account recovery codes
// @Description Requires a recent full login. Returns ten new one-time recovery codes, invalidates the previous codes and revokes API sessions.
// @Produce json
// @Success 200 {object} response.Response{data=adResp.MFARecoveryPayload}
// @Security token
// @Router /admin/user/2fa/recovery [post]
func (m *MFA) RegenerateRecovery(c *gin.Context) {
	if _, ok := adminRequestScope(c); !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	u := service.AllService.UserService.CurUser(c)
	codes, err := service.AllService.UserService.RegenerateRecoveryCodes(u.Id, c.GetString("token"))
	if err != nil {
		response.Fail(c, 101, "Sign in again before changing two-factor authentication")
		return
	}
	global.Logger.Info("Account recovery codes replaced; sessions revoked", "user_id", u.Id)
	response.Success(c, adResp.MFARecoveryPayload{RecoveryCodes: codes})
}
