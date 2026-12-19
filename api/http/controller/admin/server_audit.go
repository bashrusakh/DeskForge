package admin

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// ServerAudit exposes the admin-only history of actions a trusted server
// process performed. There is no personal view: server-observed audit is an
// administrator surface, and explicit deletion is its retention mechanism
// (the optional audit retention purge covers the client-reported tables only).
type ServerAudit struct {
}

// List
// @Tags ServerAudit
// @Summary List server-observed audit events
// @Description Admin-only history of actions a trusted server process performed, with the operator snapshot, object identity at event time, observed result and bounded context. There is no personal list or export; an administrator deletes rows explicitly (the optional audit retention purge does not cover server-observed rows).
// @Accept  json
// @Produce  json
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page"
// @Param operator_user_id query int false "Exact operator account id; 0 selects system actions"
// @Param action query string false "Exact action, for example peer_delete"
// @Param object_guid query string false "Exact object registration GUID"
// @Param object_id query string false "Object id substring"
// @Param result query string false "Exact result: success, failure, unknown, partial"
// @Param created_from query string false "Inclusive creation time (RFC3339)"
// @Param created_to query string false "Exclusive creation time (RFC3339)"
// @Param sort_order query string false "created_at sort direction: asc, desc (default desc)"
// @Success 200 {object} response.Response{data=model.ServerAuditList}
// @Failure 500 {object} response.Response
// @Router /admin/server_audit/list [get]
// @Security token
func (ct *ServerAudit) List(c *gin.Context) {
	query := &admin.ServerAuditQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	from, to, err := query.Bounds()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if query.SortOrder != "" && query.SortOrder != "asc" && query.SortOrder != "desc" {
		response.Fail(c, 101, "unsupported sort_order")
		return
	}
	res, err := service.AllService.ServerAuditService.ListChecked(query.Page, query.PageSize, service.ServerAuditFilter{
		OperatorUserId: query.OperatorUserId,
		Action:         query.Action,
		ObjectGuid:     query.ObjectGuid,
		ObjectId:       query.ObjectId,
		Result:         query.Result,
		CreatedFrom:    from,
		CreatedTo:      to,
		SortOrder:      query.SortOrder,
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load server audit history")
		return
	}
	response.Success(c, res)
}

// Delete
// @Tags ServerAudit
// @Summary Delete one server-observed audit event
// @Description Permanently removes one audit row. Audit history is kept until an administrator deletes it; the optional audit retention purge does not cover server-observed rows. The deletion itself is not audited.
// @Accept  json
// @Produce  json
// @Param body body admin.ServerAuditId true "Server audit row to delete"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/server_audit/delete [post]
// @Security token
func (ct *ServerAudit) Delete(c *gin.Context) {
	f := &admin.ServerAuditId{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	err := service.AllService.ServerAuditService.Delete(f.Id)
	if err == nil {
		response.Success(c, nil)
		return
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	response.Fail(c, 101, err.Error())
}

// BatchDelete
// @Tags ServerAudit
// @Summary Delete server-observed audit events
// @Description Permanently removes the given audit rows; unknown ids are ignored. The optional audit retention purge does not cover server-observed rows, so an administrator deletes them explicitly. The deletion itself is not audited.
// @Accept  json
// @Produce  json
// @Param body body admin.ServerAuditLogIds true "Server audit row ids to delete"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/server_audit/batchDelete [post]
// @Security token
func (ct *ServerAudit) BatchDelete(c *gin.Context) {
	f := &admin.ServerAuditLogIds{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if len(f.Ids) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if err := admin.CheckBatchIDs(len(f.Ids)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	if err := service.AllService.ServerAuditService.BatchDelete(f.Ids); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}
