package admin

import (
	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
	"rustdesk-server/api/utils"
)

type MFA struct{}

func (m *MFA) Status(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	response.Success(c, gin.H{"enabled": u.MFASecret != "", "configured": utils.HasSecretEncryptionKey()})
}

func (m *MFA) Setup(c *gin.Context) {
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

func (m *MFA) Enable(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var f struct {
		Proof string `json:"proof"`
		Code string `json:"code"`
	}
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
	global.Logger.WithField("user_id", u.Id).Info("Account 2FA enabled; sessions revoked")
	response.Success(c, gin.H{"recovery_codes": codes})
}

func (m *MFA) Disable(c *gin.Context) {
	u := service.AllService.UserService.CurUser(c)
	if err := service.AllService.UserService.DisableMFA(u.Id, c.GetString("token")); err != nil {
		response.Fail(c, 101, "Sign in again before changing two-factor authentication")
		return
	}
	global.Logger.WithField("user_id", u.Id).Info("Account 2FA disabled; sessions revoked")
	response.Success(c, nil)
}

func (m *MFA) RegenerateRecovery(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	u := service.AllService.UserService.CurUser(c)
	codes, err := service.AllService.UserService.RegenerateRecoveryCodes(u.Id, c.GetString("token"))
	if err != nil {
		response.Fail(c, 101, "Sign in again before changing two-factor authentication")
		return
	}
	global.Logger.WithField("user_id", u.Id).Info("Account recovery codes replaced; sessions revoked")
	response.Success(c, gin.H{"recovery_codes": codes})
}
