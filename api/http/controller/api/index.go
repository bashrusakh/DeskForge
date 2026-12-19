package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"rustdesk-server/api/global"
	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

type Index struct {
}

// Index 
// @Tags 
// @Summary 
// @Description 
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router / [get]
func (i *Index) Index(c *gin.Context) {
	response.Success(
		c,
		"Hello Gwen",
	)
}

// Heartbeat 
// @Tags 
// @Summary 
// @Description The request body is limited to 64 KiB.
// @Accept  json
// @Produce  json
// @Success 200 {object} nil
// @Failure 413 {string} string ""
// @Failure 500 {object} response.Response
// @Router /heartbeat [post]
func (i *Index) Heartbeat(c *gin.Context) {
	info := &requstform.PeerInfoInHeartbeat{}
	limitPeerReportBody(c)
	err := c.ShouldBindJSON(info)
	if err != nil {
		if peerReportBodyTooLarge(err) {
			c.Status(http.StatusRequestEntityTooLarge)
			return
		}
		c.JSON(http.StatusOK, gin.H{})
		return
	}
	err = service.AllService.PeerService.HeartbeatPeer(
		info.Id,
		info.Uuid,
		c.ClientIP(),
		time.Now().Unix(),
	)
	if err != nil {
		// Keep the stock empty answer. Log only a fixed message: the claimed
		// id, UUID and address are never written to the log.
		global.Logger.Debug("heartbeat ignored: peer claim not resolved")
	}
	c.JSON(http.StatusOK, gin.H{})
}

// Version 
// @Tags 
// @Summary 
// @Description 
// @Accept  json
// @Produce  json
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /version [get]
func (i *Index) Version(c *gin.Context) {
	//resources/version
	v := service.AllService.AppService.GetAppVersion()
	response.Success(
		c,
		v,
	)
}
