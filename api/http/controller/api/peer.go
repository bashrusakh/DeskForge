package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

type Peer struct {
}

// maxPeerReportBodyBytes bounds the unauthenticated peer report bodies
// (/api/sysinfo and /api/heartbeat) before they are bound. 64 KiB is far above
// any real inventory report and keeps a single request from buffering an
// arbitrary payload.
const maxPeerReportBodyBytes int64 = 64 << 10

// limitPeerReportBody caps the request body for an unauthenticated peer report.
// The reader fails once the cap is crossed, so binding cannot buffer more.
func limitPeerReportBody(c *gin.Context) {
	if c.Request != nil && c.Request.Body != nil {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPeerReportBodyBytes)
	}
}

// peerReportBodyTooLarge reports whether binding failed because the body
// exceeded maxPeerReportBodyBytes.
func peerReportBodyTooLarge(err error) bool {
	var tooLarge *http.MaxBytesError
	return errors.As(err, &tooLarge)
}

// SysInfo
// @Tags System
// @Summary
// @Description Inventory fields are bounded in bytes: hostname, username and os at most 255, cpu and memory at most 128, version at most 64. Over-cap values and NUL/control characters are rejected, never truncated. The request body is limited to 64 KiB.
// @Accept  json
// @Produce  json
// @Param body body requstform.PeerForm true "Peer request form payload"
// @Success 200 {string} string "SYSINFO_UPDATED,ID_NOT_FOUND"
// @Failure 400 {object} response.ErrorResponse "ErrorResponse when the JSON body cannot be bound; empty body when the device claim or inventory is invalid"
// @Failure 403 {string} string ""
// @Failure 413 {string} string ""
// @Failure 500 {string} string ""
// @Failure 503 {string} string ""
// @Router /sysinfo [post]
func (p *Peer) SysInfo(c *gin.Context) {
	f := &requstform.PeerForm{}
	limitPeerReportBody(c)
	err := c.ShouldBindBodyWith(f, binding.JSON)
	if err != nil {
		if peerReportBodyTooLarge(err) {
			c.Status(http.StatusRequestEntityTooLarge)
			return
		}
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	inventory := service.PeerSysinfoInventory{
		Hostname: f.Hostname,
		Cpu:      f.Cpu,
		Memory:   f.Memory,
		Os:       f.Os,
		Username: f.Username,
		Version:  f.Version,
	}
	// Reject invalid inventory before resolving the claim: no HBBS lookup and
	// no projection row is created for a report that can never be stored.
	if err := service.ValidatePeerSysinfoInventory(inventory); err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	claim, err := service.AllService.PeerService.ResolveClaim(f.Id, f.Uuid)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrPeerClaimRegistrationNotFound):
			// The stock client's documented retry contract for an unknown id.
			c.String(http.StatusOK, "ID_NOT_FOUND")
		case errors.Is(err, service.ErrPeerClaimIdentityMismatch):
			c.Status(http.StatusForbidden)
		case errors.Is(err, service.ErrPeerClaimUnavailable):
			c.Status(http.StatusServiceUnavailable)
		case errors.Is(err, service.ErrPeerClaimInvalid):
			c.Status(http.StatusBadRequest)
		default:
			c.Status(http.StatusInternalServerError)
		}
		return
	}
	err = service.AllService.PeerService.UpdateSysinfoInventory(
		claim.Registration.Guid,
		inventory,
		time.Now().Unix(),
	)
	if err != nil {
		if errors.Is(err, service.ErrPeerClaimInvalid) {
			c.Status(http.StatusBadRequest)
			return
		}
		c.Status(http.StatusInternalServerError)
		return
	}
	c.String(http.StatusOK, "SYSINFO_UPDATED")
}

// SysInfoVer
// @Tags System
// @Summary 
// @Description 
// @Accept  json
// @Produce  json
// @Success 200 {string} string ""
// @Failure 500 {object} response.ErrorResponse
// @Router /sysinfo_ver [post]
func (p *Peer) SysInfoVer(c *gin.Context) {
	//resources/version
	v := service.AllService.AppService.GetAppVersion()
	// пјЊclient
	v = fmt.Sprintf("%s\n%s", v, service.AllService.AppService.GetStartTime())
	c.String(http.StatusOK, v)
}
