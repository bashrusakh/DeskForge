package admin

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Peer struct{}

// Detail
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param id path int true "ID"
// @Success 200 {object} response.Response{data=model.Peer}
// @Failure 500 {object} response.Response
// @Router /admin/peer/detail/{id} [get]
// @Security token
func (ct *Peer) Detail(c *gin.Context) {
	id := c.Param("id")
	iid, _ := strconv.Atoi(id)
	u := service.AllService.PeerService.InfoByRowId(uint(iid))
	if u.RowId > 0 {
		response.Success(c, u)
		return
	}
	response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	return
}

// Create
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerForm true "Peer form payload"
// @Success 200 {object} response.Response{data=model.Peer}
// @Failure 500 {object} response.Response
// @Router /admin/peer/create [post]
// @Security token
func (ct *Peer) Create(c *gin.Context) {
	f := &admin.PeerForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	p := f.ToPeer()
	err := service.AllService.PeerService.Create(p)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the peer list"
// @Param page_size query int false "Number of peers per page"
// @Param time_ago query int false "Last-online time offset filter"
// @Param presence query string false "HBBS presence state: online, offline, unknown"
// @Param id query string false "ID"
// @Param hostname query string false "Hostname filter"
// @Param alias query string false "Alias filter"
// @Param group_id query int false "Device group ID; 0 means ungrouped"
// @Param match_state query int false "Projection match state: 0 unreconciled, 1 matched, 2 quarantined, 3 registration_gone (HBBS no longer has the registration)"
// @Param assignment_state query int false "Assignment state: 0 none, 1 unverified legacy assignment (not a permission), 2 verified"
// @Param uuids query string false "uuids "
// @Param sort_by query string false "Sort field: id, hostname, last_online_time, created_at"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.PeerList}
// @Failure 500 {object} response.Response
// @Router /admin/peer/list [get]
// @Security token
func (ct *Peer) List(c *gin.Context) {
	query := &admin.PeerQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	order, err := query.PeerOrder()
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	snapshot, err := model.PresenceSyncedAt(global.DB)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	now := model.PeerPresenceNow()
	res, err := service.AllService.PeerService.ListChecked(query.Page, query.PageSize, func(tx *gorm.DB) {
		// All Devices is the catalog: only matched registrations, unless an
		// operator asks for one explicit match state to resolve rows.
		if query.MatchState != nil {
			tx.Where("match_state = ?", *query.MatchState)
		} else {
			model.PeerCatalogScope()(tx)
		}
		query.ApplyPresence(tx, snapshot, now)
		if query.TimeAgo > 0 {
			lt := now - int64(query.TimeAgo)
			tx.Where("last_online_time < ?", lt)
		}
		if query.TimeAgo < 0 {
			lt := now + int64(query.TimeAgo)
			tx.Where("last_online_time > ?", lt)
		}
		if query.Id != "" {
			tx.Where("id like ?", "%"+query.Id+"%")
		}
		if query.Hostname != "" {
			tx.Where("hostname like ?", "%"+query.Hostname+"%")
		}
		if query.Uuids != "" {
			tx.Where("uuid in (?)", query.Uuids)
		}
		if query.Username != "" {
			tx.Where("username like ?", "%"+query.Username+"%")
		}
		if query.Ip != "" {
			tx.Where("last_online_ip like ?", "%"+query.Ip+"%")
		}
		if query.Alias != "" {
			tx.Where("alias like ?", "%"+query.Alias+"%")
		}
		if query.GroupId != nil {
			tx.Where("group_id = ?", *query.GroupId)
		}
		if query.AssignmentState != nil {
			tx.Where("assignment_state = ?", *query.AssignmentState)
		}
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	for _, peer := range res.Peers {
		peer.Presence = model.PeerPresenceAt(*peer, snapshot, now)
	}
	res.SnapshotAt = snapshot
	res.PresenceWindowSeconds = model.PeerPresenceWindowSeconds
	response.Success(c, res)
}

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerForm true "Peer update form payload"
// @Success 200 {object} response.Response{data=model.Peer}
// @Failure 500 {object} response.Response
// @Router /admin/peer/update [post]
// @Security token
func (ct *Peer) Update(c *gin.Context) {
	f := &admin.PeerUpdateForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	errList := global.Validator.ValidStruct(c, f)
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	u := f.PeerForm.ToPeer()
	err := service.AllService.PeerService.UpdateAdmin(u, f.Hostname, f.Username, f.Alias)
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Status enables or disables one matched device registration. The HBBS
// command is applied first and read back; the projection and the success audit
// entry are written only for a confirmed state. An unconfirmed outcome is
// audited as unknown and returns an error without changing the projection.
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerStatusForm true "Peer status form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/peer/status [post]
// @Security token
func (ct *Peer) Status(c *gin.Context) {
	f := &admin.PeerStatusForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.RowId == 0 || f.Status == nil || (*f.Status != 0 && *f.Status != 1) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	operator := service.AllService.UserService.CurUser(c)
	if err := service.AllService.PeerService.SetHbbsStatus(f.RowId, *f.Status, operator); err != nil {
		if errors.Is(err, service.ErrPeerNotMatched) || errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Delete removes one device registration through HBBS and reconciles its
// projection row: the row is kept as history with its owner, group and
// assignment cleared and its presence fields reset. An unconfirmed deletion
// keeps the row unchanged and returns an error.
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerForm true "Peer deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/peer/delete [post]
// @Security token
func (ct *Peer) Delete(c *gin.Context) {
	f := &admin.PeerForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.RowId
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	outcome, err := service.AllService.PeerService.DeleteDevice(f.RowId, service.AllService.UserService.CurUser(c))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, outcome)
}

// BatchDelete removes the requested device registrations independently and
// reports one outcome per unique row: deleted, unknown (kept) or not_found.
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerBatchDeleteForm true "id"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/peer/batchDelete [post]
// @Security token
func (ct *Peer) BatchDelete(c *gin.Context) {
	f := &admin.PeerBatchDeleteForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if len(f.RowIds) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	outcomes := service.AllService.PeerService.BatchDeleteDevices(f.RowIds, service.AllService.UserService.CurUser(c))
	response.Success(c, outcomes)
}

// SimpleData returns the requested peer IDs and versions for authenticated clients.
// @Tags Peer
// @Summary Get peer version data
// @Description Authenticated peer version lookup used by the admin panel.
// @Accept json
// @Produce json
// @Param body body admin.SimpleDataQuery true "Peer ID lookup payload"
// @Success 200 {object} response.Response{data=model.PeerList}
// @Failure 500 {object} response.Response
// @Router /admin/peer/simpleData [post]
// @Security token
func (ct *Peer) SimpleData(c *gin.Context) {
	f := &admin.SimpleDataQuery{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if len(f.Ids) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	res := service.AllService.PeerService.List(1, 99999, func(tx *gorm.DB) {

		tx.Select("id,version")
		tx.Where("id in (?)", f.Ids)
	})
	response.Success(c, res)
}
