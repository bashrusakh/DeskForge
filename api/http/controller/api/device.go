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

// maxDeviceBodyBytes bounds an authenticated device-management body before it
// is bound. The supported fields are small; 64 KiB matches the client report
// endpoints and still allows a client to send many unimplemented parameters.
const maxDeviceBodyBytes int64 = 64 << 10

// Cli
// @Tags Device
// @Summary Assign a device from the stock client CLI
// @Description The stock client's --assign flow, authenticated by a device API token with devices:write. Resolves the id/uuid claim against the HBBS registration and applies user_name (exact account; empty unassigns), device_group_name (exact device group; empty clears), device_name (administrator display name), note and device_username in one transaction. strategy_name, address_book_* and any other parameter are answered as not supported, never as applied. The answer is plain text, one line per requested field; unknown user/group or an invalid value aborts the whole transaction.
// @Accept  json
// @Produce  plain
// @Param body body requstform.DeviceCliForm true "Device CLI assignment"
// @Success 200 {string} string "Per-field plain-text result"
// @Failure 401 {string} string "Missing or unusable device API token"
// @Failure 403 {string} string "Token lacks devices:write"
// @Router /devices/cli [post]
// @Security BearerAuth
func (d *Device) Cli(c *gin.Context) {
	token := service.AllService.DeviceTokenService.CurDeviceToken(c)
	if token == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxDeviceBodyBytes)
	f := &requstform.DeviceCliForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		c.String(http.StatusOK, "error: invalid request\n")
		return
	}
	result := service.AllService.PeerService.AssignDeviceCliForToken(service.DeviceCliAssignment{
		Id:              f.Id,
		Uuid:            f.Uuid,
		UserName:        f.UserName,
		DeviceGroupName: f.DeviceGroupName,
		DeviceName:      f.DeviceName,
		Note:            f.Note,
		DeviceUsername:  f.DeviceUsername,
		StrategyName:    f.StrategyName,
		Unsupported:     f.Unsupported,
	}, token)
	c.String(http.StatusOK, result.Text())
}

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
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxDeviceBodyBytes)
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
