package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	apiResp "rustdesk-server/api/http/response/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Login struct {
}

// Login
// @Tags
// @Summary
// @Description Password login requires username and password (type account or omitted). Second-factor completion uses type email_code or tfa_code, secret and tfaCode; username and password are not required. The first factor can return email_check with tfa_type tfa_check and an opaque secret instead of a session.
// @Accept  json
// @Produce  json
// @Param body body api.LoginRequest true "Password credentials or second-factor challenge and code"
// @Success 200 {object} apiResp.LoginRes
// @Failure 500 {object} response.ErrorResponse
// @Router /login [post]
func (l *Login) Login(c *gin.Context) {
	loginLimiter := global.LoginLimiter
	clientIp := c.ClientIP()

	f := &api.LoginForm{}
	err := c.ShouldBindJSON(f)
	//fmt.Println(f)
	if err != nil {
		if global.Config.App.DisablePwdLogin {
			response.Error(c, response.TranslateMsg(c, "PwdLoginDisabled"))
			return
		}
		loginLimiter.RecordFailedAttempt(clientIp)
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "ParamsError", c.RemoteIP(), c.ClientIP()))
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}

	// RustDesk's existing TOTP verification request uses email_code plus
	// tfaCode and the opaque secret issued after first-factor authentication.
	if f.Type == "email_code" || f.Type == "tfa_code" {
		if strings.TrimSpace(f.TfaCode) == "" || f.Secret == "" {
			response.Error(c, "Invalid verification")
			return
		}
		u, ut, err := service.AllService.UserService.FinishLogin(f.Secret, f.TfaCode)
		if err != nil {
			switch {
			case errors.Is(err, service.ErrMFABlocked):
				c.JSON(http.StatusBadRequest, gin.H{"error": response.TranslateMsg(c, "MFATemporarilyBlocked"), "mfa_error": "blocked"})
			case errors.Is(err, service.ErrMFAExpired):
				c.JSON(http.StatusBadRequest, gin.H{"error": service.ErrMFA.Error(), "mfa_error": "expired"})
			default:
				if errors.Is(err, service.ErrMFAInvalidCode) {
					global.Logger.Warn("Invalid second-factor code", "ip", clientIp)
				}
				response.Error(c, service.ErrMFA.Error())
			}
			return
		}
		loginLimiter.RemoveAttempts(clientIp)
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, apiResp.LoginRes{
			AccessToken: ut.Token, Type: "access_token",
			User: *(&apiResp.UserPayload{}).FromUser(u),
		})
		return
	}
	if global.Config.App.DisablePwdLogin {
		response.Error(c, response.TranslateMsg(c, "PwdLoginDisabled"))
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		loginLimiter.RecordFailedAttempt(clientIp)
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "ParamsError", c.RemoteIP(), c.ClientIP()))
		response.Error(c, errList[0])
		return
	}

	u := service.AllService.UserService.InfoByUsernamePassword(f.Username, f.Password)

	if u.Id == 0 {
		loginLimiter.RecordFailedAttempt(clientIp)
		global.Logger.Warn(fmt.Sprintf("Login Fail: %s %s %s", "UsernameOrPasswordError", c.RemoteIP(), c.ClientIP()))
		response.Error(c, response.TranslateMsg(c, "UsernameOrPasswordError"))
		return
	}

	if !service.AllService.UserService.CheckUserEnable(u) {
		response.Error(c, response.TranslateMsg(c, "UserDisabled"))
		return
	}

	//referwebclientapp
	ref := c.GetHeader("referer")
	if ref != "" {
		f.DeviceInfo.Type = model.LoginLogClientWeb
	}

	ut, challenge, err := service.AllService.UserService.BeginLogin(u, &model.LoginLog{
		UserId:   u.Id,
		Client:   f.DeviceInfo.Type,
		DeviceId: f.Id,
		Uuid:     f.Uuid,
		Ip:       c.ClientIP(),
		Type:     model.LoginLogTypeAccount,
		Platform: f.DeviceInfo.Os,
	})

	if err != nil {
		if errors.Is(err, service.ErrMFAEnrollmentRequired) || errors.Is(err, service.ErrMFAEnrollmentUnavailable) {
			response.Error(c, err.Error())
			return
		}
		if errors.Is(err, service.ErrMFABlocked) {
			response.Error(c, response.TranslateMsg(c, "MFATemporarilyBlocked"))
			return
		}
		response.Error(c, "Login failed")
		return
	}
	if challenge != "" {
		writeMFAChallenge(c, u, challenge)
		return
	}
	loginLimiter.RemoveAttempts(clientIp)
	c.JSON(http.StatusOK, apiResp.LoginRes{
		AccessToken: ut.Token,
		Type:        "access_token",
		User:        *(&apiResp.UserPayload{}).FromUser(u),
	})
}

// LoginOptions
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Success 200 {object} []string
// @Failure 500 {object} response.ErrorResponse
// @Router /login-options [get]
func (l *Login) LoginOptions(c *gin.Context) {
	ops, err := service.AllService.OauthService.GetOauthProviders()
	if err != nil {
		c.JSON(http.StatusInternalServerError, response.ErrorResponse{Error: "failed to load providers"})
		return
	}
	if global.Config.App.WebSso && !slices.Contains(ops, model.OauthTypeWebauth) {
		ops = append(ops, model.OauthTypeWebauth)
	}
	var oidcItems []map[string]string
	for _, v := range ops {
		oidcItems = append(oidcItems, map[string]string{"name": v})
	}
	common, err := json.Marshal(oidcItems)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "SystemError")+err.Error())
		return
	}
	var res []string
	res = append(res, "common-oidc/"+string(common))
	for _, v := range ops {
		res = append(res, "oidc/"+v)
	}
	c.JSON(http.StatusOK, res)
}

// Logout
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Success 200 {string} string
// @Failure 500 {object} response.ErrorResponse
// @Router /logout [post]
// @Security BearerAuth
func (l *Login) Logout(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	token, ok := c.Get("token")
	if ok {
		if err := service.AllService.UserService.Logout(u, token.(string)); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "logout failed"})
			return
		}
	}
	c.JSON(http.StatusOK, nil)

}

func writeMFAChallenge(c *gin.Context, u *model.User, challenge string) {
	c.Header("Cache-Control", "no-store")
	if service.IsMFAEnrollmentChallenge(challenge) {
		response.Error(c, service.ErrMFAEnrollmentRequired.Error())
		return
	}
	c.JSON(http.StatusOK, apiResp.LoginRes{
		Type: "email_check", TfaType: "tfa_check", Secret: challenge,
		User: *(&apiResp.UserPayload{}).FromUser(u),
	})
}
