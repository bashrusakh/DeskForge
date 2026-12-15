package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

type Peer struct {
}

// Peer identity fields use the default varchar(255) column width.
const maxPeerIdentityFieldLen = 255

func validPeerIdentity(id, uuid string) bool {
	return strings.TrimSpace(id) != "" && strings.TrimSpace(uuid) != "" &&
		len(id) <= maxPeerIdentityFieldLen && len(uuid) <= maxPeerIdentityFieldLen
}

// peerUUIDMatches is the strict check for writes to an existing peer: both
// values must be present and equal. Legacy empty stored uuids never match.
func peerUUIDMatches(stored, supplied string) bool {
	return stored != "" && supplied != "" && stored == supplied
}

func rejectPeerIdentity(c *gin.Context) {
	response.Error(c, response.TranslateMsg(c, "ParamsError")+": invalid peer identity")
}

// SysInfo
// @Tags System
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body requstform.PeerForm true "Peer request form payload"
// @Success 200 {string} string "SYSINFO_UPDATED,ID_NOT_FOUND"
// @Failure 500 {object} response.ErrorResponse
// @Router /sysinfo [post]
func (p *Peer) SysInfo(c *gin.Context) {
	f := &requstform.PeerForm{}
	err := c.ShouldBindBodyWith(f, binding.JSON)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if !validPeerIdentity(f.Id, f.Uuid) {
		rejectPeerIdentity(c)
		return
	}
	// The service owns the atomic claim: create, continuity-checked
	// update, legacy first claim, and device-id migration (same uuid
	// under a new id) all resolve inside one transaction. A same-id
	// report carrying a brand-new uuid is rejected there: it cannot be
	// distinguished from a takeover attempt, so recovery is an
	// administrator deleting the stale peer row before re-registering.
	candidateUserID := service.AllService.UserService.FindLatestUserIdFromLoginLogByUuid(f.Uuid, f.Id)
	err = service.AllService.PeerService.ClaimPeerSysInfo(f.ToPeer(), candidateUserID)
	if errors.Is(err, service.ErrPeerIdentityConflict) {
		rejectPeerIdentity(c)
		return
	}
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	//SYSINFO_UPDATED
	//ID_NOT_FOUND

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
