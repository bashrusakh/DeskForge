package api

import (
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

func uuidBoundToOtherPeer(uuid string, rowID uint) bool {
	holder := service.AllService.PeerService.FindByUuid(uuid)
	return holder != nil && holder.RowId != 0 && holder.RowId != rowID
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
	fpe := f.ToPeer()
	pe := service.AllService.PeerService.FindById(f.Id)
	if pe.RowId == 0 {
		// First-seen binding: a uuid already held by another peer id must
		// not be claimed by a new peer.
		if uuidBoundToOtherPeer(f.Uuid, 0) {
			rejectPeerIdentity(c)
			return
		}
		pe = f.ToPeer()
		pe.UserId = service.AllService.UserService.FindLatestUserIdFromLoginLogByUuid(pe.Uuid, pe.Id)
		err = service.AllService.PeerService.Create(pe)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
			return
		}
	} else {
		// Updates require claim continuity: the supplied uuid must equal
		// the stored one. A legacy peer with no stored uuid may be claimed
		// once by the first supplied uuid not bound to another peer.
		if pe.Uuid != "" && pe.Uuid != f.Uuid {
			rejectPeerIdentity(c)
			return
		}
		if pe.Uuid == "" && uuidBoundToOtherPeer(f.Uuid, pe.RowId) {
			rejectPeerIdentity(c)
			return
		}
		if pe.UserId == 0 {
			uuidForUser := pe.Uuid
			if uuidForUser == "" {
				uuidForUser = f.Uuid
			}
			pe.UserId = service.AllService.UserService.FindLatestUserIdFromLoginLogByUuid(uuidForUser, pe.Id)
		}
		fpe.RowId = pe.RowId
		fpe.UserId = pe.UserId
		if pe.Uuid != "" {
			fpe.Uuid = pe.Uuid
		}
		err = service.AllService.PeerService.Update(fpe)
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
			return
		}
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
