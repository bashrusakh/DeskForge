package admin

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"rustdesk-server/api/global"
	"rustdesk-server/api/http/middleware"
	"rustdesk-server/api/http/request/admin"
	"rustdesk-server/api/http/response"
	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type Peer struct{}

// peerDetailInScope renders one peer row with its computed presence state and
// the HBBS snapshot time used to classify it.
func peerDetailInScope(c *gin.Context, scope service.Scope, rowId uint) {
	peerService := service.AllService.PeerService
	u, err := peerService.FindByRowIdInScope(scope, rowId)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		response.FailStatus(c, 500, 500, "failed to load device")
		return
	}
	if u.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		return
	}
	snapshot, err := model.PresenceSyncedAt(global.DB)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load device")
		return
	}
	// Memory is authoritative for the live diagnostic; opening one device
	// detail lazily persists that single row. The write is best-effort: a
	// failed persistence must not fail the read.
	if peerService.OverlayHeartbeatPresence(u) {
		if err := peerService.PersistHeartbeatPresence(u); err != nil && global.Logger != nil {
			global.Logger.Warn("failed to persist heartbeat presence", "peer_id", u.Id, "error", err)
		}
	}
	u.Presence = model.PeerPresenceAt(*u, snapshot, model.PeerPresenceNow())
	u.PresenceSnapshotAt = snapshot
	response.Success(c, u)
}

// Detail returns one device row with its computed presence state and the HBBS
// snapshot time used to classify it.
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
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	peerDetailInScope(c, scope, uint(iid))
}

// Create is deprecated: it is the single-row, update-only alias of Import for
// the legacy admin UI CSV flow. It resolves one existing HBBS registration and
// updates the projection metadata; it never creates an HBBS registration or a
// device identity, though the derived projection row of that known
// registration may be created. group_id, row_id and uuid are ignored. The
// legacy form has no "omitted" state, so every other field is applied as sent
// (an empty value clears). Unknown ids keep the legacy error envelope.
// @Tags
// @Summary
// @Description Deprecated: update-only alias of /admin/peer/import for one existing HBBS registration. Never creates an HBBS registration or device identity (the derived projection of a known registration may be created); row_id, uuid and group_id are ignored and empty form fields clear their column.
// @Accept  json
// @Produce  json
// @Param body body admin.PeerForm true "Peer form payload"
// @Success 200 {object} response.Response{data=service.PeerImportResult}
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
	if f.Id == "" {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	results, err := service.AllService.PeerService.ImportPeerRegistrations([]service.PeerImportRowInput{{
		Id: f.Id, Alias: &f.Alias,
		Hostname: &f.Hostname, Username: &f.Username, Cpu: &f.Cpu,
		Memory: &f.Memory, Os: &f.Os, Version: &f.Version, Uuid: &f.Uuid,
	}})
	if err != nil {
		importFailed(c, err)
		return
	}
	result := results[0]
	switch result.Result {
	case service.PeerImportResultUpdated:
		response.Success(c, result)
	case service.PeerImportResultNotFound:
		response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
	default:
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+result.Reason)
	}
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
// @Param ip query string false "Last-online IP filter"
// @Param username query string false "Username filter"
// @Param alias query string false "Alias filter"
// @Param group_id query int false "Device group ID; 0 means ungrouped"
// @Param match_state query int false "Projection match state: 0 unreconciled, 1 matched, 2 quarantined, 3 registration_gone (HBBS no longer has the registration)"
// @Param assignment_state query int false "Assignment state: 0 none, 1 unverified legacy assignment (not a permission), 2 verified"
// @Param uuids query string false "Exact device UUID; only one value is accepted"
// @Param sort_by query string false "Sort field: id, hostname, last_online_time, created_at"
// @Param sort_order query string false "Sort direction: asc (default), desc"
// @Success 200 {object} response.Response{data=model.PeerList}
// @Failure 500 {object} response.Response
// @Router /admin/peer/list [get]
// @Security token
func (ct *Peer) List(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	peerListInScope(c, scope)
}

// peerListInScope renders the catalog devices inside scope with the shared
// filter, presence and snapshot contract.
func peerListInScope(c *gin.Context, scope service.Scope) {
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
	res, err := service.AllService.PeerService.ListInScope(scope, query.Page, query.PageSize, func(tx *gorm.DB) {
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

// Update
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerUpdateForm true "Peer update form payload"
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
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	u := f.ToPeer()
	err := service.AllService.PeerService.UpdateAdminInScope(scope, u, f.Hostname, f.Username, f.Alias, f.Note, service.AllService.UserService.CurUser(c))
	if err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, nil)
}

// Assign sets or clears one matched device's administrative owner and device
// group. Omitted fields keep their value; explicit 0 clears. assignment_state
// changes only when user_id is explicit: non-zero verifies it (even when it
// names the current owner), 0 sets none, and an omitted user_id preserves the
// stored state exactly. A no-op request succeeds without writing a duplicate
// audit entry.
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerAssignForm true "Peer assignment form payload"
// @Success 200 {object} response.Response{data=service.PeerAssignResult}
// @Failure 500 {object} response.Response
// @Router /admin/peer/assign [post]
// @Security token
func (ct *Peer) Assign(c *gin.Context) {
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	peerAssignInScope(c, scope, service.AllService.UserService.CurUser(c))
}

// peerAssignInScope assigns or clears one device inside scope.
func peerAssignInScope(c *gin.Context, scope service.Scope, operator *model.User) {
	f := &admin.PeerAssignForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.RowId == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	result, err := service.AllService.PeerService.AssignDeviceInScope(
		scope, f.RowId, f.UserId, f.GroupId, operator,
	)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrPeerNotMatched),
			errors.Is(err, service.ErrPeerAssignUserNotFound),
			errors.Is(err, service.ErrPeerAssignGroupNotFound),
			errors.Is(err, gorm.ErrRecordNotFound):
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
		case errors.Is(err, service.ErrPeerOrganizationMismatch):
			response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		case errors.Is(err, service.ErrOrgPermissionDenied):
			response.Fail(c, 403, response.TranslateMsg(c, "NoAccess"))
		case service.IsEntitlementError(err):
			response.FailEntitlement(c, err)
		default:
			response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		}
		return
	}
	response.Success(c, result)
}

// Import applies one bounded batch of registration-bound metadata rows. The id
// of each row is resolved against HBBS; unknown ids are per-row not_found. It
// never creates an HBBS registration or device identity (the derived projection
// of a known registration may be created). HBBS unavailable, or the 30 s read
// deadline exceeded, returns 503 with no writes at all. group_id is ignored.
// @Tags
// @Summary
// @Description
// @Accept  json
// @Produce  json
// @Param body body admin.PeerImportForm true "Peer import payload"
// @Success 200 {object} response.Response{data=[]service.PeerImportResult}
// @Failure 500 {object} response.Response
// @Failure 503 {object} response.Response "HBBS registration lookup is unavailable or the read deadline expired"
// @Router /admin/peer/import [post]
// @Security token
func (ct *Peer) Import(c *gin.Context) {
	f := &admin.PeerImportForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if len(f.Rows) == 0 || len(f.Rows) > service.PeerImportMaxRows {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	rows := make([]service.PeerImportRowInput, len(f.Rows))
	for i, row := range f.Rows {
		rows[i] = service.PeerImportRowInput{
			Id: row.Id, Alias: row.Alias, GroupId: row.GroupId,
			Hostname: row.Hostname, Username: row.Username, Cpu: row.Cpu,
			Memory: row.Memory, Os: row.Os, Version: row.Version, Uuid: row.Uuid,
		}
	}
	results, err := service.AllService.PeerService.ImportPeerRegistrations(rows)
	if err != nil {
		importFailed(c, err)
		return
	}
	response.Success(c, results)
}

// importFailed maps a request-level import error to the response contract.
func importFailed(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrPeerImportUnavailable):
		response.FailStatus(c, http.StatusServiceUnavailable, 101, "HBBS registration lookup is unavailable")
	case errors.Is(err, service.ErrPeerImportStore):
		response.FailStatus(c, http.StatusInternalServerError, 101, "failed to load device directory")
	default:
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
	}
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
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	peerStatusInScope(c, scope, service.AllService.UserService.CurUser(c))
}

// peerStatusInScope enables or disables one matched device inside scope.
func peerStatusInScope(c *gin.Context, scope service.Scope, operator *model.User) {
	f := &admin.PeerStatusForm{}
	if err := c.ShouldBindJSON(f); err != nil {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError")+err.Error())
		return
	}
	if f.RowId == 0 || f.Status == nil || (*f.Status != 0 && *f.Status != 1) {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	if err := service.AllService.PeerService.SetHbbsStatusInScope(scope, f.RowId, *f.Status, operator); err != nil {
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
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	peerDeleteInScope(c, scope, service.AllService.UserService.CurUser(c))
}

// peerDeleteInScope removes one device registration inside scope.
func peerDeleteInScope(c *gin.Context, scope service.Scope, operator *model.User) {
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
	outcome, err := service.AllService.PeerService.DeleteDeviceInScope(scope, f.RowId, operator)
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
	if err := admin.CheckBatchIDs(len(f.RowIds)); err != nil {
		response.Fail(c, 101, err.Error())
		return
	}
	if len(f.RowIds) == 0 {
		response.Fail(c, 101, response.TranslateMsg(c, "ParamsError"))
		return
	}
	operator := service.AllService.UserService.CurUser(c)
	if !service.OrganizationsFeatureEnabled() {
		outcomes := service.AllService.PeerService.BatchDeleteDevices(f.RowIds, operator)
		response.Success(c, outcomes)
		return
	}
	scope, ok := adminRequestScope(c)
	if !ok {
		return
	}
	outcomes, err := service.AllService.PeerService.BatchDeleteDevicesInScope(scope, f.RowIds, operator)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.Fail(c, 101, response.TranslateMsg(c, "ItemNotFound"))
			return
		}
		response.Fail(c, 101, response.TranslateMsg(c, "OperationFailed")+err.Error())
		return
	}
	response.Success(c, outcomes)
}

// SimpleData returns the requested peer IDs and versions with their computed
// presence. Administrators and operators may request any peer IDs; every other
// caller receives only rows whose ID is in the caller's own address book.
// Rows are one page of at most MaxBatchIDs; presence is set only for an Id
// whose complete matched set is exactly one matched row, so page truncation
// never makes a duplicated Id look unique.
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
	scope := service.GlobalScope()
	var principal *service.Principal
	if service.OrganizationsFeatureEnabled() {
		resolved, ok := middleware.RequirePrincipal(c, false)
		if !ok {
			return
		}
		principal = resolved
		scope = principal.Scope
	}
	f := &admin.SimpleDataQuery{}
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
	snapshot, err := model.PresenceSyncedAt(global.DB)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load device")
		return
	}
	ids := f.Ids
	userService := service.AllService.UserService
	caller := userService.CurUser(c)
	operatorEquivalent := userService.HasRole(caller, model.RoleAdmin, model.RoleOperator)
	if principal != nil && principal.IsOrgAdmin() {
		operatorEquivalent = true
	}
	if !operatorEquivalent {
		var userId uint
		if caller != nil {
			userId = caller.Id
		}
		if service.OrganizationsFeatureEnabled() {
			ids, err = service.AllService.AddressBookService.AllowedPeerIdsForUserInScope(scope, userId, f.Ids)
		} else {
			ids, err = service.AllService.AddressBookService.AllowedPeerIdsForUser(userId, f.Ids)
		}
		if err != nil {
			response.FailStatus(c, 500, 500, "failed to load device")
			return
		}
		if len(ids) == 0 {
			res := &model.PeerList{Peers: []*model.Peer{}}
			res.SetRequest(1, admin.MaxBatchIDs)
			response.Success(c, res)
			return
		}
	}
	res, err := simpleDataPresence(scope, ids, snapshot)
	if err != nil {
		response.FailStatus(c, 500, 500, "failed to load device")
		return
	}
	response.Success(c, res)
}

// simpleDataPresence selects the presence inputs of ids, classifies each row's
// presence and clears the internal columns again, so only id, version and
// presence are populated.
func simpleDataPresence(scope service.Scope, ids []string, snapshot int64) (*model.PeerList, error) {
	res, err := service.AllService.PeerService.ListInScope(scope, 1, admin.MaxBatchIDs, func(tx *gorm.DB) {
		tx.Select("id,version,match_state,hbbs_online")
		tx.Where("id in (?)", ids)
	})
	if err != nil {
		return nil, err
	}
	if err := service.AllService.PeerService.ApplyUniqueMatchedPresenceInScope(scope, res.Peers, snapshot, model.PeerPresenceNow()); err != nil {
		return nil, err
	}
	// match_state and hbbs_online are presence inputs, not response data.
	for _, peer := range res.Peers {
		peer.MatchState = model.PeerMatchStateUnreconciled
		peer.HbbsOnline = false
	}
	return res, nil
}
