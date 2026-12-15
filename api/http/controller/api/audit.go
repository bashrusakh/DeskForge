package api

import (
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	request "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Audit struct {
}

func logAuditDrop(peerID, reason string) {
	if global.Logger != nil {
		global.Logger.WithField("peer_id", peerID).Warn(reason)
	}
}

// logAuditWriteError records a dropped audit write caused by a database
// error: peer id and the error only, never the supplied uuid or payload.
func logAuditWriteError(peerID, reason string, err error) {
	if global.Logger != nil {
		global.Logger.WithFields(logrus.Fields{"peer_id": peerID, "error": err.Error()}).Warn(reason)
	}
}

// auditPeerAuthorized requires an existing peer whose stored uuid equals the
// supplied uuid. Audit writes are fire-and-forget, so callers drop
// unauthorized writes silently behind the usual success response. Drops are
// logged with the peer id only (no payload): in steady state the client
// posts sysinfo before audit events, so a drop here means an unknown peer,
// a uuid mismatch, or a lookup failure (fail closed). Events racing ahead
// of first sysinfo registration during client startup are the residual
// loss window; they are deliberately not buffered.
func auditPeerAuthorized(peerID, uuid string) bool {
	if !validPeerIdentity(peerID, uuid) {
		logAuditDrop(peerID, "dropping audit write: invalid peer identity")
		return false
	}
	peer, err := service.AllService.PeerService.FindByIdChecked(peerID)
	if err != nil || peer == nil || !peerUUIDMatches(peer.Uuid, uuid) {
		logAuditDrop(peerID, "dropping audit write: peer identity check failed")
		return false
	}
	return true
}

// AuditConn
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body request.AuditConnForm true "Audit connection form payload"
// @Success 200 {string} string ""
// @Failure 500 {object} response.Response
// @Router /audit/conn [post]
func (a *Audit) AuditConn(c *gin.Context) {
	af := &request.AuditConnForm{}
	err := c.ShouldBindBodyWith(af, binding.JSON)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if !auditPeerAuthorized(af.Id, af.Uuid) {
		response.Success(c, "")
		return
	}
	/*ttt := &gin.H{}
	c.ShouldBindBodyWith(ttt, binding.JSON)
	fmt.Println(ttt)*/
	ac := af.ToAuditConn()
	if af.Action == model.AuditActionNew {
		if err := service.AllService.AuditService.CreateAuditConn(ac); err != nil {
			logAuditWriteError(af.Id, "audit conn create failed", err)
		}
	} else if af.Action == model.AuditActionClose {
		// Scope by the stored row's uuid as well as the peer gate above.
		ex, err := service.AllService.AuditService.InfoByPeerIdConnIdAndUuid(af.Id, af.ConnId, af.Uuid)
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			logAuditDrop(af.Id, "dropping audit conn close: no stored audit row matches peer and conn")
		case err != nil:
			logAuditWriteError(af.Id, "dropping audit conn close: stored audit lookup failed", err)
		case ex.Id != 0:
			ex.CloseTime = time.Now().Unix()
			if err := service.AllService.AuditService.UpdateAuditConn(ex); err != nil {
				logAuditWriteError(af.Id, "audit conn close update failed", err)
			}
		}
	} else if af.Action == "" {
		ex, err := service.AllService.AuditService.InfoByPeerIdConnIdAndUuid(af.Id, af.ConnId, af.Uuid)
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			logAuditDrop(af.Id, "dropping audit conn update: no stored audit row matches peer and conn")
		case err != nil:
			logAuditWriteError(af.Id, "dropping audit conn update: stored audit lookup failed", err)
		case ex.Id != 0:
			up := &model.AuditConn{
				IdModel:   model.IdModel{Id: ex.Id},
				FromPeer:  ac.FromPeer,
				FromName:  ac.FromName,
				SessionId: ac.SessionId,
				Type:      ac.Type,
			}
			if err := service.AllService.AuditService.UpdateAuditConn(up); err != nil {
				logAuditWriteError(af.Id, "audit conn update failed", err)
			}
		}
	}
	response.Success(c, "")
}

// AuditFile
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body request.AuditFileForm true "Audit file form payload"
// @Success 200 {string} string ""
// @Failure 500 {object} response.Response
// @Router /audit/file [post]
func (a *Audit) AuditFile(c *gin.Context) {
	aff := &request.AuditFileForm{}
	err := c.ShouldBindBodyWith(aff, binding.JSON)
	if err != nil {
		response.Error(c, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if !auditPeerAuthorized(aff.Id, aff.Uuid) {
		response.Success(c, "")
		return
	}
	//ttt := &gin.H{}
	//c.ShouldBindBodyWith(ttt, binding.JSON)
	//fmt.Println(ttt)
	af := aff.ToAuditFile()
	if err := service.AllService.AuditService.CreateAuditFile(af); err != nil {
		logAuditWriteError(aff.Id, "audit file create failed", err)
	}
	response.Success(c, "")
}
