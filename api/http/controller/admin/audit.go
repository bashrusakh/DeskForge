package admin

import (
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Audit struct {
}

// ConnList
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for audit connection records"
// @Param page_size query int false "Number of audit connection records per page"
// @Param peer_id query string false "Peer ID substring filter for audit connections"
// @Param from_peer query string false "Source peer ID substring filter for audit connections"
// @Param guid query string false "Exact registration GUID filter for audit connections"
// @Param source query string false "Exact reporter source filter (client) for audit connections"
// @Param created_from query string false "Inclusive creation time (RFC3339)" format(date-time)
// @Param created_to query string false "Exclusive creation time (RFC3339)" format(date-time)
// @Param sort_by query string false "Sort field: created_at, close_time"
// @Param sort_order query string false "Sort direction: asc, desc (default with no sort field)"
// @Success 200 {object} response.Response{data=model.AuditConnHistoryList}
// @Failure 500 {object} response.Response
// @Router /admin/audit_conn/list [get]
// @Security token
func (a *Audit) ConnList(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	auditConnListInScope(c, scope)
}

// auditConnListInScope renders connection audit history visible in scope with
// the shared peer, GUID, source and range filters.
func auditConnListInScope(c *gin.Context, scope service.Scope) {
	query := &admin.AuditQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	from, to, err := query.Bounds()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	order, err := query.HistoryOrder(true, false)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.AuditService.AuditConnListChecked(scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		admin.ApplyHistoryRange(tx, from, to)
		if query.PeerId != "" {
			tx.Where("peer_id like ?", "%"+query.PeerId+"%")
		}
		if query.FromPeer != "" {
			tx.Where("from_peer like ?", "%"+query.FromPeer+"%")
		}
		if query.Guid != "" {
			// Stored registration GUIDs are canonical lower-case hex; match
			// that form so a differently cased filter still selects the row.
			tx.Where("registration_guid = ?", strings.ToLower(query.Guid))
		}
		if query.Source != "" {
			tx.Where("source = ?", query.Source)
		}
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load history")
		return
	}
	response.Success(c, res.History())
}

// ConnDelete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body model.AuditConn true "Audit connection deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/audit_conn/delete [post]
// @Security token
func (a *Audit) ConnDelete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &model.AuditConn{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.Id
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if err := service.AllService.AuditService.DeleteAuditConn(scope, id); err != nil {
		if failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// BatchConnDelete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AuditConnLogIds true "Audit connection log ID batch deletion payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/audit_conn/batchDelete [post]
// @Security token
func (a *Audit) BatchConnDelete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &admin.AuditConnLogIds{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if err := admin.CheckBatchIDs(len(f.Ids)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	if len(f.Ids) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	if err := service.AllService.AuditService.BatchDeleteAuditConn(scope, f.Ids); err != nil {
		if failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// FileList
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param page query int false "Page number for audit file records"
// @Param page_size query int false "Number of audit file records per page"
// @Param peer_id query string false "Peer ID substring filter for audit file records"
// @Param from_peer query string false "Source peer ID substring filter for audit file records"
// @Param guid query string false "Exact registration GUID filter for audit file records"
// @Param source query string false "Exact reporter source filter (client) for audit file records"
// @Param created_from query string false "Inclusive creation time (RFC3339)" format(date-time)
// @Param created_to query string false "Exclusive creation time (RFC3339)" format(date-time)
// @Param sort_by query string false "Sort field: created_at"
// @Param sort_order query string false "Sort direction: asc, desc (default with no sort field)"
// @Success 200 {object} response.Response{data=model.AuditFileList}
// @Failure 500 {object} response.Response
// @Router /admin/audit_file/list [get]
// @Security token
func (a *Audit) FileList(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	auditFileListInScope(c, scope)
}

// auditFileListInScope renders file audit history visible in scope with the
// shared peer, GUID, source and range filters.
func auditFileListInScope(c *gin.Context, scope service.Scope) {
	query := &admin.AuditQuery{}
	if err := c.ShouldBindQuery(query); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	from, to, err := query.Bounds()
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	order, err := query.HistoryOrder(false, false)
	if err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	res, err := service.AllService.AuditService.AuditFileListChecked(scope, query.Page, query.PageSize, func(tx *gorm.DB) {
		admin.ApplyHistoryRange(tx, from, to)
		if query.PeerId != "" {
			tx.Where("peer_id like ?", "%"+query.PeerId+"%")
		}
		if query.FromPeer != "" {
			tx.Where("from_peer like ?", "%"+query.FromPeer+"%")
		}
		if query.Guid != "" {
			// Stored registration GUIDs are canonical lower-case hex; match
			// that form so a differently cased filter still selects the row.
			tx.Where("registration_guid = ?", strings.ToLower(query.Guid))
		}
		if query.Source != "" {
			tx.Where("source = ?", query.Source)
		}
		tx.Clauses(order)
	})
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load history")
		return
	}
	response.Success(c, res)
}

// FileDelete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body model.AuditFile true "Audit file deletion form payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/audit_file/delete [post]
// @Security token
func (a *Audit) FileDelete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &model.AuditFile{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	id := f.Id
	errList := global.Validator.ValidVar(c, id, "required,gt=0")
	if len(errList) > 0 {
		response.Fail(c, 101, errList[0])
		return
	}
	if err := service.AllService.AuditService.DeleteAuditFile(scope, id); err != nil {
		if failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}

// BatchFileDelete
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.AuditFileLogIds true "Audit file log ID batch deletion payload"
// @Success 200 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/audit_file/batchDelete [post]
// @Security token
func (a *Audit) BatchFileDelete(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	f := &admin.AuditFileLogIds{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if err := admin.CheckBatchIDs(len(f.Ids)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	if len(f.Ids) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}

	if err := service.AllService.AuditService.BatchDeleteAuditFile(scope, f.Ids); err != nil {
		if failAdminValidation(c, err) {
			return
		}
		response.Fail(c, 101, err.Error())
		return
	}
	response.Success(c, nil)
}
