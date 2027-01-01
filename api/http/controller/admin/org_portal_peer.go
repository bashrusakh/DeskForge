package admin

import (
	"github.com/gin-gonic/gin"

	"rustdesk-server/api/http/response"
)

// PeerList
// @Tags ORG_PORTAL
// @Summary List organization devices
// @Description Catalog devices of the selected organization only with the shared presence overlay, snapshot time and presence window. Foreign-organization and organization-0 devices are excluded.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param page query int false "Page number for the peer list"
// @Param page_size query int false "Number of peers per page"
// @Param time_ago query int false "Last-online time offset filter"
// @Param presence query string false "HBBS presence state: online, offline, unknown"
// @Param id query string false "ID"
// @Param hostname query string false "Hostname filter"
// @Param ip query string false "Last-online IP filter"
// @Param username query string false "Username filter"
// @Param alias query string false "Alias filter"
// @Param group_id query int false "Device group ID; 0 means ungrouped"
// @Param match_state query int false "Projection match state: 0 unreconciled, 1 matched, 2 quarantined, 3 registration_gone"
// @Param assignment_state query int false "Assignment state: 0 none, 1 unverified legacy assignment, 2 verified"
// @Param uuids query string false "Exact device UUID; only one value is accepted"
// @Param sort_by query string false "Sort field: id, hostname, last_online_time, created_at"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.PeerList}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/peer/list [get]
// @Security token
func (ct *OrgPortal) PeerList(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	peerListInScope(c, ctx.Scope)
}

// PeerDetail
// @Tags ORG_PORTAL
// @Summary Organization device detail
// @Description One device row of the selected organization with computed presence and snapshot time. Foreign-organization, organization-0, missing and invalid ids return the indistinguishable not-found result.
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param id path int true "Device row id"
// @Success 200 {object} response.Response{data=model.Peer}
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/peer/detail/{id} [get]
// @Security token
func (ct *OrgPortal) PeerDetail(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	id, ok := parseOrganizationPathID(c.Param("id"))
	if !ok {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	peerDetailInScope(c, ctx.Scope, id)
}

// PeerStatus
// @Tags ORG_PORTAL
// @Summary Enable or disable an organization device
// @Description Applies the HBBS status command and read-back for one matched device of the selected organization and stores the confirmed projection with its success audit entry.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.PeerStatusForm true "Peer status form payload"
// @Success 200 {object} response.Response
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/peer/status [post]
// @Security token
func (ct *OrgPortal) PeerStatus(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	peerStatusInScope(c, ctx.Scope, ctx.User)
}

// PeerAssign
// @Tags ORG_PORTAL
// @Summary Assign an organization device
// @Description Sets or clears the administrative owner and device group of one matched device of the selected organization. The target user must be an enabled self-service member and the device group must belong to the same organization.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.PeerAssignForm true "Peer assignment form payload"
// @Success 200 {object} response.Response{data=service.PeerAssignResult}
// @Failure 400 {object} response.Response
// @Failure 402 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/peer/assign [post]
// @Security token
func (ct *OrgPortal) PeerAssign(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	peerAssignInScope(c, ctx.Scope, ctx.User)
}

// PeerDelete
// @Tags ORG_PORTAL
// @Summary Delete an organization device
// @Description Removes one device registration of the selected organization through HBBS and reconciles its projection row as history. Foreign and missing rows return the identical not-found result.
// @Accept json
// @Produce json
// @Param org_id query int false "Organization id selected by a global administrator"
// @Param body body admin.PeerForm true "Peer deletion form payload"
// @Success 200 {object} response.Response{data=service.PeerDeleteOutcome}
// @Failure 400 {object} response.Response
// @Failure 403 {object} response.Response
// @Failure 500 {object} response.Response
// @Router /admin/org/peer/delete [post]
// @Security token
func (ct *OrgPortal) PeerDelete(c *gin.Context) {
	ctx, ok := orgPortalRequestContext(c)
	if !ok {
		return
	}
	peerDeleteInScope(c, ctx.Scope, ctx.User)
}
