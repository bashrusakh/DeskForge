package admin

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/service"
)

// ServerAudit exposes the history of actions a trusted server process
// performed to administrators and the read-only auditor role. There is no
// personal view; deleting rows (administrator-only) and the bounded retention
// pass are the retention mechanisms.
type ServerAudit struct {
}

// List
// @Tags ServerAudit
// @Summary List server-observed audit events
// @Description History of actions a trusted server process performed, readable by administrators and auditors, with the operator snapshot, object identity at event time, observed result and bounded context. Deleting rows is administrator-only, and the bounded retention pass also removes rows older than the configured retention window; there is no personal list or export.
// @Accept  json
// @Produce  json
// @Param page query int false "Page number"
// @Param page_size query int false "Rows per page"
// @Param operator_user_id query int false "Exact operator account id; 0 selects system actions"
// @Param action query string false "Exact action, for example peer_delete"
// @Param object_guid query string false "Exact object registration GUID"
// @Param object_id query string false "Object id substring"
// @Param result query string false "Exact result: success, failure, unknown, partial"
// @Param created_from query string false "Inclusive creation time (RFC3339)" format(date-time)
// @Param created_to query string false "Exclusive creation time (RFC3339)" format(date-time)
// @Param sort_order query string false "created_at sort direction: asc, desc (default desc)"
// @Success 200 {object} response.Response{data=model.ServerAuditList}
// @Failure 500 {object} response.Response
// @Router /admin/server_audit/list [get]
// @Security token
func (ct *ServerAudit) List(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	serverAuditListInScope(c, scope)
}

// serverAuditListInScope renders server-observed audit history visible in
// scope with the shared query fields.
func serverAuditListInScope(c *gin.Context, scope service.Scope) {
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
	res, err := service.AllService.ServerAuditService.ListChecked(scope, query.Page, query.PageSize, service.ServerAuditFilter{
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
// @Description Permanently removes one audit row. Audit history is also bounded by the retention pass; the deletion itself is not audited.
// @Accept  json
// @Produce  json
// @Param body body admin.ServerAuditId true "Server audit row to delete"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/server_audit/delete [post]
// @Security token
func (ct *ServerAudit) Delete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &admin.ServerAuditId{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.Id == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	err := service.AllService.ServerAuditService.Delete(scope, f.Id)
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
// @Description Permanently removes the given audit rows; unknown ids are ignored. Audit history is also bounded by the retention pass. The deletion itself is not audited.
// @Accept  json
// @Produce  json
// @Param body body admin.ServerAuditLogIds true "Server audit row ids to delete"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/server_audit/batchDelete [post]
// @Security token
func (ct *ServerAudit) BatchDelete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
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
	if err := service.AllService.ServerAuditService.BatchDelete(scope, f.Ids); err != nil {
		if failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}
