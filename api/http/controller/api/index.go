package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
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
// @Description The request body is limited to 64 KiB. The claim is validated and recorded in memory; no HBBS lookup and no database I/O happen on this path.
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
	// The observation is coalesced in memory and persisted lazily from the
	// admin detail view, so every failure path keeps the stock empty answer.
	_ = service.AllService.PeerService.ObserveHeartbeat(
		info.Id,
		info.Uuid,
		c.ClientIP(),
		time.Now().Unix(),
	)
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
