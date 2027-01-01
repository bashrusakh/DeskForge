package admin

import (
	"github.com/gin-gonic/gin"
)

// LoginLogList
// @Tags ORG_PORTAL
// @Summary List organization login history
// @Description Read-only paginated login history of the selected organization only. Foreign-organization and organization-0 rows are excluded; soft-deleted rows stay hidden.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param page query int false "Page number for the login-log list"
// @Param page_size query int false "Number of login-log records per page"
// @Param user_id query int false "Organization user id filter"
// @Param created_from query string false "Inclusive creation time (RFC3339)" format(date-time)
// @Param created_to query string false "Exclusive creation time (RFC3339)" format(date-time)
// @Param sort_by query string false "Sort field: created_at"
// @Param sort_order query string false "Sort direction: asc, desc (default with no sort field)"
// @Success 200 {object} response.Response{data=model.LoginLogList}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/login_log/list [get]
// @Security token
func (ct *OrgPortal) LoginLogList(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	loginLogListInScope(c, ctx.Scope)
}

// AuditConnList
// @Tags ORG_PORTAL
// @Summary List organization connection audit
// @Description Read-only paginated connection audit history of the selected organization only. Foreign-organization and organization-0 rows are excluded. Requires the audit feature unless the activation profile is off.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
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
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/audit_conn/list [get]
// @Security token
func (ct *OrgPortal) AuditConnList(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	auditConnListInScope(c, ctx.Scope)
}

// AuditFileList
// @Tags ORG_PORTAL
// @Summary List organization file audit
// @Description Read-only paginated file audit history of the selected organization only. Foreign-organization and organization-0 rows are excluded. Requires the audit feature unless the activation profile is off.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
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
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/audit_file/list [get]
// @Security token
func (ct *OrgPortal) AuditFileList(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	auditFileListInScope(c, ctx.Scope)
}

// ServerAuditList
// @Tags ORG_PORTAL
// @Summary List organization server audit
// @Description Read-only paginated server-observed audit history of the selected organization only. Foreign-organization and organization-0 rows are excluded; there is no delete or export surface under the organization portal.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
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
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/server_audit/list [get]
// @Security token
func (ct *OrgPortal) ServerAuditList(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	serverAuditListInScope(c, ctx.Scope)
}
