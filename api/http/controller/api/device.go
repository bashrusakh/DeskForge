package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

// Device serves the device management API. Every route authenticates with a
// device API token (never a user session); the token's scopes are enforced by
// the router middleware.
type Device struct{}

// Deploy
// @Tags Device
// @Summary Deploy a device identity
// @Description Announces the UUID and public key a stock client is about to register, authenticated by a device API token with devices:write. Answers exactly {"result":"<CODE>"} with OK (matching registration or stored deployment), NOT_ENABLED (RequireDeployment off), INVALID_INPUT, ID_TAKEN (the id is bound to another identity) or SERVER_ERROR. It never creates an HBBS registration.
// @Accept  json
// @Produce  json
// @Param body body requstform.DeviceDeployForm true "Device identity"
// @Success 200 {object} model.DeviceDeployAnswer
// @Failure 401 {string} string "Missing or unusable device API token"
// @Failure 403 {string} string "Token lacks devices:write"
// @Router /devices/deploy [post]
// @Security BearerAuth
func (d *Device) Deploy(c *gin.Context) {
	token := service.AllService.DeviceTokenService.CurDeviceToken(c)
	if token == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	f := &requstform.DeviceDeployForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		c.JSON(http.StatusOK, model.DeviceDeployAnswer{Result: string(service.DeviceDeployResultInvalidInput)})
		return
	}
	result := service.AllService.DeviceDeploymentService.Deploy(
		f.Id, f.Uuid, f.Pk, token, service.AllService.PeerService.RegistrationLookup(),
	)
	c.JSON(http.StatusOK, model.DeviceDeployAnswer{Result: string(result)})
}
