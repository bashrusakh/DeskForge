package my

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Peer struct {
}

// List
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for the personal peer list"
// @Param page_size query int false "Number of personal peers per page"
// @Param time_ago query int false "Last-online time offset filter"
// @Param presence query string false "HBBS presence state: online, offline, unknown"
// @Param id query string false "ID"
// @Param hostname query string false "Hostname filter"
// @Param uuids query string false "Exact device UUID; only one value is accepted"
// @Param sort_by query string false "Sort field: id, hostname, last_online_time, created_at"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.PeerList}
// @Failure 500 {object} response.Response
// @Router /admin/my/peer/list [get]
// @Security token
func (ct *Peer) List(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	query := &admin.PeerQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if u == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "Unauthorized"))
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
	res, err := service.AllService.PeerService.ListInScope(scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		// This legacy personal list is a catalog surface: quarantined, unverified or
		// unreconciled rows with a retained user_id are not devices.
		tx.Scopes(model.PeerCatalogScope())
		tx.Where("assignment_state = ?", model.PeerAssignmentStateVerified)
		query.ApplyPresence(tx, snapshot, now)
		tx.Where("user_id = ?", u.Id)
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
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load directory")
		return
	}
	for _, peer := range res.Peers {
		// The heartbeat overlay is response-only: sorting, filtering and
		// paging above ran in SQL against the persisted values, and the list
		// path never writes.
		service.AllService.PeerService.OverlayHeartbeatPresence(peer)
		peer.Presence = model.PeerPresenceAt(*peer, snapshot, now)
	}
	res.SnapshotAt = snapshot
	res.PresenceWindowSeconds = model.PeerPresenceWindowSeconds
	response.Success(c, res)
}

// Delete revokes the caller's own sessions for one device row. It never
// deletes the device or touches another user's sessions. A row that no longer
// exists is an error (the audit records not_found), never a success.
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerForm true "Personal device session revocation payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/peer/delete [post]
// @Security token
func (ct *Peer) Delete(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &admin.PeerForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if u == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "Unauthorized"))
		return
	}
	var revoked int64
	var err error
	if service.OrganizationsFeatureEnabled() {
		revoked, err = service.AllService.PeerService.RevokeUserDeviceSessionsOwnedInScope(scope, f.RowId, u)
	} else {
		revoked, err = service.AllService.PeerService.RevokeUserDeviceSessions(f.RowId, u)
	}
	if err != nil {
		if service.OrganizationsFeatureEnabled() && errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, gin.H{"revoked": revoked})
}

// BatchDelete revokes the caller's own sessions for every requested device
// row and aggregates the count. A requested row that no longer exists fails
// the whole batch and rolls back the other revocations.
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerBatchDeleteForm true "Personal device session revocation payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/my/peer/batchDelete [post]
// @Security token
func (ct *Peer) BatchDelete(c *gin.Context) {
	scope, ok := requestScope(c)
	if !ok {
		return
	}
	f := &admin.PeerBatchDeleteForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if len(f.RowIds) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if err := admin.CheckBatchIDs(len(f.RowIds)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	u := service.AllService.UserService.CurUser(c)
	if u == nil {
		response.Fail(c, 101, response.TranslateMsg(c, "Unauthorized"))
		return
	}
	var revoked int64
	var err error
	if service.OrganizationsFeatureEnabled() {
		revoked, err = service.AllService.PeerService.RevokeUserDeviceSessionsBatchOwnedInScope(scope, f.RowIds, u)
	} else {
		revoked, err = service.AllService.PeerService.RevokeUserDeviceSessionsBatch(f.RowIds, u)
	}
	if err != nil {
		if service.OrganizationsFeatureEnabled() && errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, gin.H{"revoked": revoked})
}
