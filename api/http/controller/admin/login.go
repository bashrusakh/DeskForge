package admin

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/controller/api"
	"rustdesk-server/api/http/request/admin"
	apiReq "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	adResp "rustdesk-server/api/http/response/admin"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Login struct {
}

// Login authenticates an administrator before the admin middleware is applied.
// @Tags Auth
// @Summary Log in to the admin panel
// @Description Returns a session when no factor is required, or mfa_required and an opaque challenge without a token. Required administrator enrollment includes QR, secret and proof. Complete at /admin/login/2fa.
// @Accept  json
// @Produce  json
// @Param body body admin.Login true "Admin login credentials payload"
// @Success 200 {object} response.Response{data=adResp.LoginResult}
// @Failure 500 {object} response.Response
// @Router /admin/login [post]
func (ct *Login) Login(c *gin.Context) {
	if global.Config.App.DisablePwdLogin {
		response.Fail(c, 101, response.TranslateMsg(c, "PwdLoginDisabled"))
		return
	}

	loginLimiter := global.LoginLimiter
	clientIp := c.ClientIP()
	_, needCaptcha := loginLimiter.CheckSecurityStatus(clientIp)

	f := &admin.Login{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		loginLimiter.RecordFailedAttempt(clientIp)
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "ParamsError", c.RemoteIP(), clientIp))
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		loginLimiter.RecordFailedAttempt(clientIp)
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "ParamsError", c.RemoteIP(), clientIp))
		response.Fail(c, 101, errList[0])
		return
	}

	if needCaptcha {
		if f.CaptchaId == "" || f.Captcha == "" || !loginLimiter.VerifyCaptcha(f.CaptchaId, f.Captcha) {
			response.Fail(c, 101, response.TranslateMsg(c, "CaptchaError"))
			return
		}
	}

	u := service.AllService.UserService.InfoByUsernamePassword(f.Username, f.Password)

	if u.Id == 0 {
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "UsernameOrPasswordError", c.RemoteIP(), clientIp))
		loginLimiter.RecordFailedAttempt(clientIp)
		if _, needCaptcha = loginLimiter.CheckSecurityStatus(clientIp); needCaptcha {
			response.Fail(c, 110, response.TranslateMsg(c, "UsernameOrPasswordError"))
		} else {
			response.Fail(c, 101, response.TranslateMsg(c, "UsernameOrPasswordError"))
		}
		return
	}

	if !service.AllService.UserService.CheckUserEnable(u) {
		if needCaptcha {
			response.Fail(c, 110, response.TranslateMsg(c, "UserDisabled"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "UserDisabled"))
		return
	}

	ut, challenge, err := service.AllService.UserService.BeginAdminLogin(u, &model.LoginLog{
		UserId:   u.Id,
		Client:   model.LoginLogClientWebAdmin,
		Uuid:     "", //must be empty
		Ip:       clientIp,
		Type:     model.LoginLogTypeAccount,
		Platform: f.Platform,
	}, nil, 0)

	if err != nil {
		if errors.Is(err, service.ErrOrganizationDisabled) {
			response.Fail(c, 101, "organization is disabled")
			return
		}
		if errors.Is(err, service.ErrMFAEnrollmentRequired) || errors.Is(err, service.ErrMFAEnrollmentUnavailable) {
			response.Fail(c, 101, err.Error())
			return
		}
		if errors.Is(err, service.ErrMFABlocked) {
			response.Fail(c, 101, response.TranslateMsg(c, "MFATemporarilyBlocked"))
			return
		}
		response.Fail(c, 101, "Login failed")
		return
	}
	if challenge != "" {
		responseMFARequired(c, challenge)
		return
	}
	loginLimiter.RemoveAttempts(clientIp)
	responseLoginSuccess(c, u, ut.Token)
}

// Captcha returns a CAPTCHA challenge when the login limiter requires one.
// @Tags Auth
// @Summary Get an admin login CAPTCHA
// @Description Public pre-authentication route; a challenge is returned only when the client IP requires CAPTCHA verification.
// @Produce json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/captcha [get]
func (ct *Login) Captcha(c *gin.Context) {
	loginLimiter := global.LoginLimiter
	clientIp := c.ClientIP()
	banned, needCaptcha := loginLimiter.CheckSecurityStatus(clientIp)
	if banned {
		response.Fail(c, 101, response.TranslateMsg(c, "LoginBanned"))
		return
	}
	if !needCaptcha {
		response.Fail(c, 101, response.TranslateMsg(c, "NoCaptchaRequired"))
		return
	}
	err, captcha := loginLimiter.RequireCaptcha()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "CaptchaError")+err.Error())
		return
	}
	err, b64 := loginLimiter.DrawCaptcha(captcha.Content)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "CaptchaError")+err.Error())
		return
	}
	response.Success(c, gin.H{
		"captcha": gin.H{
			"id":  captcha.Id,
			"b64": b64,
		},
	})
}

// Logout ends the current admin session when an api-token is supplied.
// @Tags Auth
// @Summary Log out of the admin panel
// @Description Clears the supplied admin access token when it identifies a current user; the route is registered before the admin authentication middleware.
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/logout [post]
// @Security token
func (ct *Login) Logout(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	token, ok := c.Get("token")
	if ok {
		if err := service.AllService.UserService.Logout(u, token.(string)); err != nil {
			response.FailStatus(c, http.StatusInternalServerError, 101, "logout failed")
			return
		}
	}
	response.Success(c, nil)
}

// LoginOptions returns public admin login capabilities and configured OIDC providers.
// @Tags Auth
// @Summary Get admin login options
// @Description Public pre-authentication route returning registration, password-login, CAPTCHA, and OIDC-provider capabilities.
// @Produce  json
// @Success 200 {object} response.Response "Public admin login capabilities"
// @Failure 500 {object} response.Response "Login options could not be read"
// @Router /admin/login-options [get]
func (ct *Login) LoginOptions(c *gin.Context) {
	loginLimiter := global.LoginLimiter
	clientIp := c.ClientIP()
	banned, needCaptcha := loginLimiter.CheckSecurityStatus(clientIp)
	if banned {
		response.Fail(c, 101, response.TranslateMsg(c, "LoginBanned"))
		return
	}
	ops, err := service.AllService.OauthService.GetOauthProviders()
	if err != nil {
		response.FailStatus(c, http.StatusInternalServerError, 500, "failed to load providers")
		return
	}
	response.Success(c, gin.H{
		"ops":          ops,
		"register":     service.AllService.UserService.RegistrationAvailable(),
		"need_captcha": needCaptcha,
		"disable_pwd":  global.Config.App.DisablePwdLogin,
		"auto_oidc":    global.Config.App.DisablePwdLogin && len(ops) == 1,
	})
}

// OidcAuth starts the public admin OIDC authorization flow.
// @Tags Oauth
// @Summary Start admin OIDC authorization
// @Description Public pre-authentication route returning the state code and provider URL for the admin OIDC flow.
// @Accept  json
// @Produce  json
// @Param body body apiReq.OidcAuthRequest true "OIDC authorization request"
// @Success 200 {object} response.Response{data=map[string]string} "Authorization state code and provider URL"
// @Failure 400 {object} response.ErrorResponse "OIDC authorization could not be started"
// @Router /admin/oidc/auth [post]
func (ct *Login) OidcAuth(c *gin.Context) {
	// o := &api.Oauth{}
	// o.OidcAuth(c)
	f := &apiReq.OidcAuthRequest{}
	err := c.ShouldBindJSON(f)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	err, state, verifier, nonce, url := service.AllService.OauthService.BeginAuth(f.Op)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, err.Error()))
		return
	}

	service.AllService.OauthService.SetOauthCache(state, &service.OauthCacheItem{
		Action:     service.OauthActionTypeLogin,
		Op:         f.Op,
		Id:         f.Id,
		DeviceType: "webadmin",
		// DeviceOs: ct.Platform(c),
		DeviceOs: f.DeviceInfo.Os,
		Uuid:     f.Uuid,
		Verifier: verifier,
		Nonce:    nonce,
	}, 5*60)

	response.Success(c, gin.H{
		"code": state,
		"url":  url,
	})
}

// OidcAuthQuery completes the public admin OIDC authorization flow.
// @Tags Oauth
// @Summary Complete admin OIDC authorization
// @Description Exchanges completed OIDC state for a session or mfa_required and an opaque challenge without a token. Required administrator enrollment includes QR, secret and proof.
// @Produce  json
// @Param code query string true "OIDC state code"
// @Param uuid query string false "Device UUID"
// @Success 200 {object} response.Response{data=adResp.LoginResult}
// @Failure 400 {object} response.ErrorResponse "OIDC authorization query failed"
// @Router /admin/oidc/auth-query [get]
func (ct *Login) OidcAuthQuery(c *gin.Context) {
	o := &api.Oauth{}
	u, ut, challenge := o.OidcAuthQueryPre(c, true)
	if challenge != "" {
		responseMFARequired(c, challenge)
		return
	}
	if ut == nil {
		return
	}
	responseLoginSuccess(c, u, ut.Token)
}

func responseLoginSuccess(c *gin.Context, u *model.User, token string) {
	lp := &adResp.LoginPayload{}
	lp.FromUser(u)
	lp.Token = token
	lp.RouteNames = service.AllService.UserService.RouteNames(u)
	if service.OrganizationsFeatureEnabled() {
		lp.OrganizationsEnabled = true
		if u != nil && u.Role == model.RoleSelfService && model.ValidOrganizationRole(u.OrgRole) {
			lp.OrganizationId = u.OrganizationId
			lp.OrgRole = u.OrgRole
			if permissions := model.OrgPermissionStrings(u.OrgRole); len(permissions) > 0 {
				lp.OrgPermissions = permissions
			}
			if assignable := model.AssignableOrgRoles(u.OrgRole); len(assignable) > 0 {
				lp.OrgAssignableRoles = assignable
			}
		} else if u != nil && u.Role == model.RoleAdmin {
			lp.OrgAssignableRoles = model.OrgRoles()
		}
	}
	response.Success(c, lp)
}

func responseMFARequired(c *gin.Context, challenge string) {
	c.Header("Cache-Control", "no-store")
	payload := adResp.MFAChallengePayload{MFARequired: true, Challenge: challenge}
	if service.IsMFAEnrollmentChallenge(challenge) {
		enrollment, err := service.AllService.UserService.StartRequiredMFA(challenge)
		if err != nil {
			response.Fail(c, http.StatusLocked, "Administrator two-factor setup unavailable; sign in again")
			return
		}
		payload.Enrollment = &adResp.MFAEnrollmentPayload{
			Secret: enrollment.Secret, QR: enrollment.QR, Proof: enrollment.Proof,
		}
	}
	response.Success(c, payload)
}

// VerifyMFA completes a password or OIDC login; the challenge is not a token.
// @Tags Auth
// @Summary Complete two-factor login
// @Description Public pre-authentication route. Submit challenge and factor code for login, or enrollment challenge, proof and authenticator code for required setup. Enrollment returns recovery codes only; sign in again for a session.
// @Accept json
// @Produce json
// @Param body body admin.MFAVerifyForm true "Two-factor login proof"
// @Success 200 {object} response.Response{data=adResp.MFAVerifyResult}
// @Router /admin/login/2fa [post]
func (ct *Login) VerifyMFA(c *gin.Context) {
	var f admin.MFAVerifyForm
	if err := c.ShouldBindJSON(&f); err != nil || strings.TrimSpace(f.Challenge) == "" || strings.TrimSpace(f.Code) == "" {
		response.Fail(c, 101, "Invalid verification")
		return
	}
	if service.IsMFAEnrollmentChallenge(f.Challenge) {
		c.Header("Cache-Control", "no-store")
		codes, err := service.AllService.UserService.EnableRequiredMFA(f.Challenge, f.Proof, f.Code)
		if err != nil {
			response.Fail(c, 101, "Invalid or expired setup; sign in again if necessary")
			return
		}
		response.Success(c, adResp.MFARecoveryPayload{RecoveryCodes: codes})
		return
	}
	u, ut, err := service.AllService.UserService.FinishLogin(f.Challenge, f.Code)
	if err != nil {
		if errors.Is(err, service.ErrMFAInvalidCode) {
			global.Logger.Warn("Invalid second-factor code", "ip", c.ClientIP())
		}
		if errors.Is(err, service.ErrMFABlocked) {
			response.Fail(c, 101, response.TranslateMsg(c, "MFATemporarilyBlocked"))
			return
		}
		response.Fail(c, 101, service.ErrMFA.Error())
		return
	}
	global.LoginLimiter.RemoveAttempts(c.ClientIP())
	c.Header("Cache-Control", "no-store")
	responseLoginSuccess(c, u, ut.Token)
}
