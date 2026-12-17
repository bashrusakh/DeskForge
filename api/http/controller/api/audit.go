package api

import (
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"rustdesk-server/api/global"
	request "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
	"time"
)

type Audit struct {
}

// logAuditStoreError surfaces a failed audit write. The client is a
// fire-and-forget telemetry sender, so the response envelope is unchanged, but
// losing a row must not be silent.
func logAuditStoreError(operation, peerId string, err error) {
	if err == nil || global.Logger == nil {
		return
	}
	global.Logger.Errorf("audit %s failed: peer_id=%s: %v", operation, peerId, err)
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
	/*ttt := &gin.H{}
	c.ShouldBindBodyWith(ttt, binding.JSON)
	fmt.Println(ttt)*/
	ac := af.ToAuditConn()
	// The stored peer_id is bounded (AuditPeerIDMaxLen); look the row up with
	// the same bounded value so close/session updates match ids longer than it.
	if af.Action == model.AuditActionNew {
		logAuditStoreError("conn create", ac.PeerId, service.AllService.AuditService.CreateAuditConn(ac))
	} else if af.Action == model.AuditActionClose {
		ex := service.AllService.AuditService.InfoByPeerIdAndConnId(ac.PeerId, af.ConnId)
		if ex.Id != 0 {
			ex.CloseTime = time.Now().Unix()
			logAuditStoreError("conn close", ac.PeerId, service.AllService.AuditService.UpdateAuditConn(ex))
		}
	} else if af.Action == "" {
		ex := service.AllService.AuditService.InfoByPeerIdAndConnId(ac.PeerId, af.ConnId)
		if ex.Id != 0 {
			up := &model.AuditConn{
				IdModel:   model.IdModel{Id: ex.Id},
				FromPeer:  ac.FromPeer,
				FromName:  ac.FromName,
				SessionId: ac.SessionId,
				Type:      ac.Type,
			}
			logAuditStoreError("conn update", ac.PeerId, service.AllService.AuditService.UpdateAuditConn(up))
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
	//ttt := &gin.H{}
	//c.ShouldBindBodyWith(ttt, binding.JSON)
	//fmt.Println(ttt)
	af := aff.ToAuditFile()
	logAuditStoreError("file create", af.PeerId, service.AllService.AuditService.CreateAuditFile(af))
	response.Success(c, "")
}
