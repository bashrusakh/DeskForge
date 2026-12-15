package api

import (
	"github.com/gin-gonic/gin"
	"net/http"
	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
	"time"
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
// @Description
// @Accept  json
// @Produce  json
// @Success 200 {object} nil
// @Failure 500 {object} response.Response
// @Router /heartbeat [post]
func (i *Index) Heartbeat(c *gin.Context) {
	info := &requstform.PeerInfoInHeartbeat{}
	err := c.ShouldBindJSON(info)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{})
		return
	}
	if !validPeerIdentity(info.Id, info.Uuid) {
		c.JSON(http.StatusOK, gin.H{})
		return
	}
	// Silent no-op on any mismatch or database error: the conditional
	// update in the service writes nothing unless the (id, uuid) binding
	// and the 30-second throttle both hold.
	_ = service.AllService.PeerService.TouchPeerHeartbeat(info.Id, info.Uuid, c.ClientIP(), time.Now().Unix())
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
