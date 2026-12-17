package api

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	requstform "rustdesk-server/api/http/request/api"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
	"net/http"
)

type Peer struct {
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
	fpe := f.ToPeer()
	pe := service.AllService.PeerService.FindById(f.Id)
	if pe.RowId == 0 {
		pe = f.ToPeer()
		pe.UserId = service.AllService.UserService.FindLatestUserIdFromLoginLogByUuid(pe.Uuid, pe.Id)
		err = service.AllService.PeerService.Create(pe)
		if service.IsEntitlementError(err) {
			// Device registration itself must not fail on a quota: keep the
			// device unmanaged and record why instead of truncating silently.
			logEntitlementSkip(err)
			pe.UserId = 0
			err = service.AllService.PeerService.Create(pe)
		}
		if err != nil {
			response.Error(c, response.TranslateMsg(c, "OperationFailed")+err.Error())
			return
		}
	} else {
		if pe.UserId == 0 {
			if uid := service.AllService.UserService.FindLatestUserIdFromLoginLogByUuid(pe.Uuid, pe.Id); uid > 0 {
				// The assignment check and write share the quota lock; a
				// device already managed through its group adds no device slot.
				if quotaErr := service.AllService.PeerService.AssignUser(pe, uid); quotaErr != nil {
					logEntitlementSkip(quotaErr)
				} else {
					pe.UserId = uid
				}
			}
		}
		fpe.RowId = pe.RowId
		fpe.UserId = pe.UserId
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

// logEntitlementSkip records a quota-rejected device assignment without
// failing the device registration or the login that triggered it.
func logEntitlementSkip(err error) {
	if service.Logger != nil {
		service.Logger.Warnf("device registered without account assignment: %v", err)
	}
}
