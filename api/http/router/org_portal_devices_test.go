package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

type b3PeerListRow struct {
	Id       string `json:"id"`
	Presence string `json:"presence"`
}

type b3PeerListView struct {
	List                  []b3PeerListRow `json:"list"`
	Total                 int64           `json:"total"`
	SnapshotAt            int64           `json:"snapshot_at"`
	PresenceWindowSeconds int64           `json:"presence_window_seconds"`
}

type b3PeerDetailView struct {
	RowId              uint   `json:"row_id"`
	Id                 string `json:"id"`
	Presence           string `json:"presence"`
	PresenceSnapshotAt int64  `json:"presence_snapshot_at"`
}

func b3AddActor(t *testing.T, h *p4Harness, username string, role model.Role, orgID uint, orgRole string, status model.StatusCode) string {
	t.Helper()
	u := h.createUser(username, role, orgID, orgRole, status)
	token := h.newToken(u)
	h.tokens[username] = token
	return token
}

func b3DecodePeerList(t *testing.T, env orgEnvelope) b3PeerListView {
	t.Helper()
	var view b3PeerListView
	if err := json.Unmarshal(env.Data, &view); err != nil {
		t.Fatalf("decode peer list: %v (%s)", err, string(env.Data))
	}
	return view
}

func b3PeerIDPresence(view b3PeerListView) map[string]string {
	ids := make(map[string]string, len(view.List))
	for _, row := range view.List {
		ids[row.Id] = row.Presence
	}
	return ids
}

func b3AuditRows(t *testing.T, h *p4Harness, orgID uint, action string) []model.ServerAudit {
	t.Helper()
	var rows []model.ServerAudit
	if err := h.db.Where("action = ? AND organization_id = ?", action, orgID).Order("id asc").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func b3AuditCount(t *testing.T, h *p4Harness, action string) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(&model.ServerAudit{}).Where("action = ?", action).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func b3CountRows(t *testing.T, h *p4Harness, value any) int64 {
	t.Helper()
	var count int64
	if err := h.db.Model(value).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	return count
}

func b3MustOK(t *testing.T, h *p4Harness, actor, method, path, body string) orgEnvelope {
	t.Helper()
	status, env, raw := h.adminCall(actor, method, path, body)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("%s %s as %s status=%d code=%d msg=%q raw=%s", method, path, actor, status, env.Code, env.Message, raw)
	}
	return env
}

func TestOrgPortalPeerListAndDetailScopeAndGuards(t *testing.T) {
	h := newP4Harness(t, true)
	b3AddActor(t, h, "b3-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	b3AddActor(t, h, "b3-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	b3AddActor(t, h, "b3-disabled-admin", model.RoleSelfService, h.orgDisabled.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	zeroPeer := p6RouterPeer(t, h, "b3-zero-peer", 0xB3, 0, 0, 0)
	now := time.Now().Unix()
	if err := h.db.Create(&model.PresenceSnapshot{Id: model.PresenceSnapshotID, SyncedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := h.db.Model(&model.Peer{}).Where("id = ?", h.peerA.Id).Update("hbbs_online", true).Error; err != nil {
		t.Fatal(err)
	}

	loadList := func(token, path string) (b3PeerListView, string) {
		t.Helper()
		status, env, raw := h.request(token, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("GET %s status=%d code=%d msg=%q raw=%s", path, status, env.Code, env.Message, raw)
		}
		return b3DecodePeerList(t, env), raw
	}
	assertOwn := func(view b3PeerListView) {
		t.Helper()
		rows := b3PeerIDPresence(view)
		if view.Total != 2 || len(rows) != 2 {
			t.Fatalf("org A peer list total=%d rows=%v, want 2", view.Total, rows)
		}
		if rows["p4-peer-a"] != model.PeerPresenceOnline || rows["p4-peer-a2"] != model.PeerPresenceOffline {
			t.Fatalf("org A presence = %v", rows)
		}
		for _, leaked := range []string{"p4-peer-b", zeroPeer.Id} {
			if _, ok := rows[leaked]; ok {
				t.Fatalf("org A peer list leaked %s: %v", leaked, rows)
			}
		}
		if view.SnapshotAt != now || view.PresenceWindowSeconds != model.PeerPresenceWindowSeconds {
			t.Fatalf("peer list snapshot=%d window=%d, want %d/%d", view.SnapshotAt, view.PresenceWindowSeconds, now, model.PeerPresenceWindowSeconds)
		}
	}

	own, _ := loadList(h.tokens["org-admin-a"], "/api/admin/org/peer/list?page=1&page_size=100&sort_by=id&sort_order=asc")
	assertOwn(own)
	if len(own.List) != 2 || own.List[0].Id != "p4-peer-a" || own.List[1].Id != "p4-peer-a2" {
		t.Fatalf("sorted org A list = %+v", own.List)
	}
	injectedList := "/api/admin/org/peer/list?page=1&page_size=100&org_id=" + fmt.Sprint(h.orgB.Id) +
		"&organization_id=" + fmt.Sprint(h.orgB.Id)
	status, env, raw := h.request(h.tokens["org-admin-a"], http.MethodGet, injectedList,
		fmt.Sprintf(`{"organization_id":%d,"org_id":%d}`, h.orgB.Id, h.orgB.Id),
		map[string]string{"org_id": fmt.Sprint(h.orgB.Id), "X-Org-Id": fmt.Sprint(h.orgB.Id), "X-Organization-Id": fmt.Sprint(h.orgB.Id)})
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("injected list status=%d code=%d raw=%s", status, env.Code, raw)
	}
	assertOwn(b3DecodePeerList(t, env))
	filtered, _ := loadList(h.tokens["org-admin-a"], "/api/admin/org/peer/list?id=p4-peer-a&presence=online")
	if filtered.Total != 1 || len(filtered.List) != 1 || filtered.List[0].Id != "p4-peer-a" {
		t.Fatalf("filtered org A list = %+v", filtered)
	}

	selectedA, _ := loadList(h.tokens["global-admin"], "/api/admin/org/peer/list?org_id="+fmt.Sprint(h.orgA.Id)+"&sort_by=id")
	if selectedA.Total != 2 {
		t.Fatalf("global admin selected A total=%d", selectedA.Total)
	}
	selectedB, _ := loadList(h.tokens["global-admin"], "/api/admin/org/peer/list?org_id="+fmt.Sprint(h.orgB.Id))
	if selectedB.Total != 1 || len(selectedB.List) != 1 || selectedB.List[0].Id != "p4-peer-b" {
		t.Fatalf("global admin selected B = %+v", selectedB)
	}

	detailPath := func(id any) string {
		return "/api/admin/org/peer/detail/" + fmt.Sprint(id)
	}
	status, env, raw = h.request(h.tokens["org-admin-a"], http.MethodGet,
		detailPath(h.peerA.RowId)+"?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"organization_id":%d}`, h.orgB.Id),
		map[string]string{"org_id": fmt.Sprint(h.orgB.Id), "X-Organization-Id": fmt.Sprint(h.orgB.Id)})
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("own detail status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var ownDetail b3PeerDetailView
	if err := json.Unmarshal(env.Data, &ownDetail); err != nil {
		t.Fatal(err)
	}
	if ownDetail.RowId != h.peerA.RowId || ownDetail.Id != h.peerA.Id ||
		ownDetail.Presence != model.PeerPresenceOnline || ownDetail.PresenceSnapshotAt != now {
		t.Fatalf("own detail = %+v", ownDetail)
	}
	b3MustOK(t, h, "global-admin", http.MethodGet,
		detailPath(h.peerB.RowId)+"?org_id="+fmt.Sprint(h.orgB.Id), "")

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"org_member", h.tokens["member-a"]},
		{"operator", h.tokens["b3-operator"]},
		{"auditor", h.tokens["b3-auditor"]},
		{"disabled org admin", h.tokens["b3-disabled-admin"]},
		{"anonymous", ""},
	} {
		for _, path := range []string{"/api/admin/org/peer/list", detailPath(h.peerA.RowId)} {
			status, env, raw := h.request(tc.token, http.MethodGet, path, "", nil)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("denied %s GET %s status=%d code=%d raw=%s, want 403", tc.name, path, status, env.Code, raw)
			}
		}
	}
	badSelections := []string{
		"", "?org_id=0", "?org_id=abc", "?org_id=999999",
		"?org_id=" + fmt.Sprint(h.orgDisabled.Id),
	}
	for _, path := range []string{"/api/admin/org/peer/list", detailPath(h.peerA.RowId)} {
		for _, suffix := range badSelections {
			status, env, raw := h.adminCall("global-admin", http.MethodGet, path+suffix, "")
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("global admin bad selection %s%s status=%d code=%d raw=%s, want 403", path, suffix, status, env.Code, raw)
			}
		}
	}

	notFoundPaths := []string{
		detailPath(h.peerB.RowId), detailPath(zeroPeer.RowId),
		detailPath(999999), detailPath(0), "/api/admin/org/peer/detail/abc",
	}
	var referenceBody string
	for _, path := range notFoundPaths {
		status, env, raw := h.adminCall("org-admin-a", http.MethodGet, path, "")
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("not-found detail %s status=%d code=%d msg=%q raw=%s", path, status, env.Code, env.Message, raw)
		}
		if referenceBody == "" {
			referenceBody = raw
		} else if raw != referenceBody {
			t.Fatalf("detail %s response %s differs from %s", path, raw, referenceBody)
		}
	}
	status, env, raw = h.adminCall("global-admin", http.MethodGet,
		detailPath(h.peerB.RowId)+"?org_id="+fmt.Sprint(h.orgA.Id), "")
	if status != http.StatusOK || env.Code != 101 || raw != referenceBody {
		t.Fatalf("global admin selected A foreign detail = %s", raw)
	}
}

func TestOrgPortalPeerMutationsScopeAuditAndLifecycle(t *testing.T) {
	h := newP4Harness(t, true)
	b3AddActor(t, h, "b3-operator", model.RoleOperator, 0, "", model.COMMON_STATUS_ENABLE)
	b3AddActor(t, h, "b3-auditor", model.RoleAuditor, 0, "", model.COMMON_STATUS_ENABLE)
	b3AddActor(t, h, "b3-disabled-admin", model.RoleSelfService, h.orgDisabled.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake

	statusPeer := p6RouterPeer(t, h, "b3-status-peer", 0x51, h.orgA.Id, 0, 0)
	statusPeerB := p6RouterPeer(t, h, "b3-status-peer-b", 0x52, h.orgB.Id, 0, 0)
	assignPeer := p6RouterPeer(t, h, "b3-assign-peer", 0x53, h.orgA.Id, 0, 0)
	assignPeerB := p6RouterPeer(t, h, "b3-assign-peer-b", 0x54, h.orgB.Id, 0, 0)
	deletePeer := p6RouterPeer(t, h, "b3-delete-peer", 0x55, h.orgA.Id, h.memberA.Id, 0)
	deletePeerB := p6RouterPeer(t, h, "b3-delete-peer-b", 0x56, h.orgB.Id, h.memberB.Id, 0)
	deleteForeign := p6RouterPeer(t, h, "b3-delete-foreign", 0x57, h.orgB.Id, h.memberB.Id, 0)

	postRoutes := []struct {
		path string
		body string
	}{
		{"/api/admin/org/peer/status", fmt.Sprintf(`{"row_id":%d,"status":1}`, statusPeer.RowId)},
		{"/api/admin/org/peer/assign", fmt.Sprintf(`{"row_id":%d}`, assignPeer.RowId)},
		{"/api/admin/org/peer/delete", fmt.Sprintf(`{"row_id":%d}`, deletePeer.RowId)},
	}
	badSelections := []string{
		"", "?org_id=0", "?org_id=abc", "?org_id=999999",
		"?org_id=" + fmt.Sprint(h.orgDisabled.Id),
	}
	for _, route := range postRoutes {
		for _, actor := range []string{"member-a", "b3-operator", "b3-auditor", "b3-disabled-admin"} {
			status, env, raw := h.adminCall(actor, http.MethodPost, route.path, route.body)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("denied %s %s status=%d code=%d raw=%s, want 403", actor, route.path, status, env.Code, raw)
			}
		}
		status, env, raw := h.request("", http.MethodPost, route.path, route.body, nil)
		if status != http.StatusOK || env.Code != 403 {
			t.Fatalf("anonymous %s status=%d code=%d raw=%s, want 403", route.path, status, env.Code, raw)
		}
		for _, suffix := range badSelections {
			status, env, raw := h.adminCall("global-admin", http.MethodPost, route.path+suffix, route.body)
			if status != http.StatusOK || env.Code != 403 {
				t.Fatalf("global admin bad selection %s%s status=%d code=%d raw=%s, want 403", route.path, suffix, status, env.Code, raw)
			}
		}
	}
	if len(fake.statusCalls) != 0 || len(fake.deleteCalls) != 0 || b3AuditCount(t, h, model.ServerAuditActionPeerStatus) != 0 {
		t.Fatal("denied peer mutation reached the handler or HBBS")
	}

	// Status: own org works, foreign is rejected before HBBS, and audits
	// carry the peer organization and the acting operator.
	fake.getResults[*statusPeer.Guid] = &service.PeerRegistration{
		Guid: *statusPeer.Guid, Id: statusPeer.Id, Uuid: statusPeer.Uuid, Status: 1,
	}
	status, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/status",
		fmt.Sprintf(`{"row_id":%d,"status":1,"organization_id":%d,"org_id":%d}`, statusPeer.RowId, h.orgB.Id, h.orgB.Id))
	if status != http.StatusOK || env.Code != 0 || string(env.Data) != "null" {
		t.Fatalf("own status status=%d code=%d data=%s raw=%s", status, env.Code, string(env.Data), raw)
	}
	if saved := loadRouterPeer(t, h, statusPeer.RowId); saved.HbbsStatus == nil || *saved.HbbsStatus != 1 || saved.OrganizationId != h.orgA.Id {
		t.Fatalf("own status row = %+v", saved)
	}
	if len(fake.statusCalls) != 1 || fake.statusCalls[0] != *statusPeer.Guid {
		t.Fatalf("own status calls = %v", fake.statusCalls)
	}
	rows := b3AuditRows(t, h, h.orgA.Id, model.ServerAuditActionPeerStatus)
	if len(rows) != 1 || rows[0].OperatorUserId != h.orgAdminA.Id || rows[0].Result != model.ServerAuditResultSuccess {
		t.Fatalf("own status audit = %+v", rows)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/status",
		fmt.Sprintf(`{"row_id":%d,"status":1}`, statusPeerB.RowId))
	if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" || len(fake.statusCalls) != 1 {
		t.Fatalf("foreign status status=%d code=%d msg=%q calls=%d raw=%s", status, env.Code, env.Message, len(fake.statusCalls), raw)
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/status",
		fmt.Sprintf(`{"row_id":%d,"status":2}`, statusPeer.RowId))
	if status != http.StatusOK || env.Code != 101 || len(fake.statusCalls) != 1 {
		t.Fatalf("invalid status form status=%d code=%d calls=%d raw=%s", status, env.Code, len(fake.statusCalls), raw)
	}
	fake.getResults[*statusPeerB.Guid] = &service.PeerRegistration{
		Guid: *statusPeerB.Guid, Id: statusPeerB.Id, Uuid: statusPeerB.Uuid, Status: 1,
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost,
		"/api/admin/org/peer/status?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"row_id":%d,"status":1}`, statusPeerB.RowId))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected B status status=%d code=%d raw=%s", status, env.Code, raw)
	}
	rowsB := b3AuditRows(t, h, h.orgB.Id, model.ServerAuditActionPeerStatus)
	if len(rowsB) != 1 || rowsB[0].OperatorUserId != h.globalAdmin.Id {
		t.Fatalf("global admin selected B status audit = %+v", rowsB)
	}

	// Assign: own org works and ignores injected organization fields; audit
	// attribution follows the peer organization and operator.
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost,
		"/api/admin/org/peer/assign?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"row_id":%d,"user_id":%d,"group_id":%d,"organization_id":%d,"org_id":%d}`,
			assignPeer.RowId, h.memberA.Id, h.deviceGroupA.Id, h.orgB.Id, h.orgB.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("own assign status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var assignResult service.PeerAssignResult
	if err := json.Unmarshal(env.Data, &assignResult); err != nil {
		t.Fatal(err)
	}
	if assignResult.RowId != assignPeer.RowId || assignResult.UserId != h.memberA.Id ||
		assignResult.GroupId != h.deviceGroupA.Id || assignResult.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("own assign result = %+v", assignResult)
	}
	if saved := loadRouterPeer(t, h, assignPeer.RowId); saved.UserId != h.memberA.Id || saved.GroupId != h.deviceGroupA.Id ||
		saved.OrganizationId != h.orgA.Id || saved.AssignmentState != model.PeerAssignmentStateVerified {
		t.Fatalf("own assign row = %+v", saved)
	}
	assignRowsA := b3AuditRows(t, h, h.orgA.Id, model.ServerAuditActionPeerAssign)
	if len(assignRowsA) != 1 || assignRowsA[0].OperatorUserId != h.orgAdminA.Id || assignRowsA[0].Result != model.ServerAuditResultSuccess {
		t.Fatalf("own assign audit = %+v", assignRowsA)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost,
		"/api/admin/org/peer/assign?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"row_id":%d,"user_id":%d,"group_id":%d}`, assignPeerB.RowId, h.memberB.Id, h.deviceGroupB.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected B assign status=%d code=%d raw=%s", status, env.Code, raw)
	}
	if saved := loadRouterPeer(t, h, assignPeerB.RowId); saved.OrganizationId != h.orgB.Id || saved.UserId != h.memberB.Id {
		t.Fatalf("global admin selected B assign row = %+v", saved)
	}
	assignRowsB := b3AuditRows(t, h, h.orgB.Id, model.ServerAuditActionPeerAssign)
	if len(assignRowsB) != 1 || assignRowsB[0].OperatorUserId != h.globalAdmin.Id {
		t.Fatalf("global admin selected B assign audit = %+v", assignRowsB)
	}

	// Delete: own org reconciles the row and audits to its org; foreign and
	// missing rows write the existing org-0 failure audit and never call HBBS.
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/delete",
		fmt.Sprintf(`{"row_id":%d,"organization_id":%d}`, deletePeer.RowId, h.orgB.Id))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("own delete status=%d code=%d raw=%s", status, env.Code, raw)
	}
	var deleteOutcome service.PeerDeleteOutcome
	if err := json.Unmarshal(env.Data, &deleteOutcome); err != nil {
		t.Fatal(err)
	}
	if deleteOutcome.Result != service.PeerDeleteResultDeleted || deleteOutcome.RowId != deletePeer.RowId {
		t.Fatalf("own delete outcome = %+v", deleteOutcome)
	}
	savedDelete := loadRouterPeer(t, h, deletePeer.RowId)
	if savedDelete.MatchState != model.PeerMatchStateRegistrationGone || savedDelete.OrganizationId != h.orgA.Id ||
		savedDelete.UserId != 0 || savedDelete.GroupId != 0 || savedDelete.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("own delete row = %+v", savedDelete)
	}
	if len(fake.deleteCalls) != 1 || fake.deleteCalls[0] != *deletePeer.Guid {
		t.Fatalf("own delete calls = %v", fake.deleteCalls)
	}
	deleteRowsA := b3AuditRows(t, h, h.orgA.Id, model.ServerAuditActionPeerDelete)
	if len(deleteRowsA) != 1 || deleteRowsA[0].OperatorUserId != h.orgAdminA.Id || deleteRowsA[0].Result != model.ServerAuditResultSuccess {
		t.Fatalf("own delete audit = %+v", deleteRowsA)
	}
	deleteCallsBefore := len(fake.deleteCalls)
	for _, rowID := range []uint{deleteForeign.RowId, 999999} {
		status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/delete",
			fmt.Sprintf(`{"row_id":%d}`, rowID))
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign/missing delete %d status=%d code=%d msg=%q raw=%s", rowID, status, env.Code, env.Message, raw)
		}
	}
	if len(fake.deleteCalls) != deleteCallsBefore {
		t.Fatalf("foreign/missing delete called HBBS: %v", fake.deleteCalls)
	}
	if saved := loadRouterPeer(t, h, deleteForeign.RowId); saved.MatchState != model.PeerMatchStateMatched ||
		saved.UserId != h.memberB.Id || saved.OrganizationId != h.orgB.Id {
		t.Fatalf("foreign delete changed row: %+v", saved)
	}
	failureRows := b3AuditRows(t, h, 0, model.ServerAuditActionPeerDelete)
	if len(failureRows) != 2 {
		t.Fatalf("org-0 failure delete audits = %+v", failureRows)
	}
	for _, row := range failureRows {
		if row.OrganizationId != 0 || row.OperatorUserId != h.orgAdminA.Id ||
			row.Result != model.ServerAuditResultFailure || !strings.Contains(row.Context, "reason=not_found") {
			t.Fatalf("failure delete audit = %+v", row)
		}
	}
	status, env, raw = h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/delete", `{"row_id":0}`)
	if status != http.StatusOK || env.Code != 101 || len(fake.deleteCalls) != deleteCallsBefore {
		t.Fatalf("invalid delete form status=%d code=%d calls=%d raw=%s", status, env.Code, len(fake.deleteCalls), raw)
	}
	status, env, raw = h.adminCall("global-admin", http.MethodPost,
		"/api/admin/org/peer/delete?org_id="+fmt.Sprint(h.orgB.Id),
		fmt.Sprintf(`{"row_id":%d}`, deletePeerB.RowId))
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("global admin selected B delete status=%d code=%d raw=%s", status, env.Code, raw)
	}
	deleteRowsB := b3AuditRows(t, h, h.orgB.Id, model.ServerAuditActionPeerDelete)
	if len(deleteRowsB) != 1 || deleteRowsB[0].OperatorUserId != h.globalAdmin.Id {
		t.Fatalf("global admin selected B delete audit = %+v", deleteRowsB)
	}
}

func TestOrgPortalPeerAssignRejectionsAndExpiredLicense(t *testing.T) {
	h := newP4Harness(t, true)
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake
	peer := p6RouterPeer(t, h, "b3-assign-target", 0x61, h.orgA.Id, 0, 0)
	foreignPeer := p6RouterPeer(t, h, "b3-assign-foreign", 0x62, h.orgB.Id, 0, 0)
	zeroPeer := p6RouterPeer(t, h, "b3-assign-zero", 0x63, 0, 0, 0)
	disabledUser := h.createUser("b3-disabled-user", model.RoleSelfService, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_DISABLED)
	staffInOrg := h.createUser("b3-staff-in-org", model.RoleAdmin, h.orgA.Id, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	zeroUser := h.createUser("b3-zero-user", model.RoleSelfService, 0, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	zeroGroup := h.addDeviceGroup(0, "B3 Zero Device Group")

	badCases := []struct {
		name string
		body string
	}{
		{"disabled user", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, disabledUser.Id)},
		{"global staff in org", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, staffInOrg.Id)},
		{"global staff account", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, h.globalAdmin.Id)},
		{"foreign user", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, h.memberB.Id)},
		{"org zero user", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, peer.RowId, zeroUser.Id)},
		{"foreign device group", fmt.Sprintf(`{"row_id":%d,"group_id":%d}`, peer.RowId, h.deviceGroupB.Id)},
		{"org zero device group", fmt.Sprintf(`{"row_id":%d,"group_id":%d}`, peer.RowId, zeroGroup.Id)},
		{"foreign peer", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, foreignPeer.RowId, h.memberA.Id)},
		{"org zero peer", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, zeroPeer.RowId, h.memberA.Id)},
		{"missing peer", fmt.Sprintf(`{"row_id":999999,"user_id":%d}`, h.memberA.Id)},
	}
	for _, tc := range badCases {
		status, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/assign", tc.body)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("%s status=%d code=%d msg=%q raw=%s", tc.name, status, env.Code, env.Message, raw)
		}
	}
	if saved := loadRouterPeer(t, h, peer.RowId); saved.UserId != 0 || saved.GroupId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone || saved.OrganizationId != h.orgA.Id {
		t.Fatalf("rejected assign changed own peer: %+v", saved)
	}
	if saved := loadRouterPeer(t, h, foreignPeer.RowId); saved.UserId != 0 || saved.GroupId != 0 {
		t.Fatalf("rejected assign changed foreign peer: %+v", saved)
	}
	if saved := loadRouterPeer(t, h, zeroPeer.RowId); saved.UserId != 0 || saved.GroupId != 0 {
		t.Fatalf("rejected assign changed org-0 peer: %+v", saved)
	}
	if b3AuditCount(t, h, model.ServerAuditActionPeerAssign) != 0 {
		t.Fatal("rejected assign wrote audit rows")
	}
	if len(fake.statusCalls) != 0 || len(fake.deleteCalls) != 0 {
		t.Fatal("rejected assign called HBBS")
	}

	now := time.Now().UTC()
	applyTestLicense(t, service.AllService.LicenseService, model.LicensePayload{
		Version:       service.LicenseArtifactVersion,
		LicenseId:     "b3-expired-assign-license",
		Scope:         model.LicenseScope{Type: model.LicenseScopeSelfHosted, Identifier: "b3-expired-assign"},
		Features:      model.LicenseFeatureIDs(),
		IssuedAt:      now.Add(-60 * 24 * time.Hour).Unix(),
		NotBefore:     now.Add(-60 * 24 * time.Hour).Unix(),
		ExpiresAt:     now.Add(-30 * 24 * time.Hour).Unix(),
		PolicyVersion: "2026.1",
	})
	if err := service.AllService.LicenseService.SetProfile(model.LicenseProfileSelfHosted, true); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	auditsBefore := b3AuditCount(t, h, model.ServerAuditActionPeerAssign)
	status, env, raw := h.adminCall("org-admin-a", http.MethodPost, "/api/admin/org/peer/assign",
		fmt.Sprintf(`{"row_id":%d,"user_id":%d,"group_id":%d}`, peer.RowId, h.memberA.Id, h.deviceGroupA.Id))
	if status != http.StatusOK || env.Code != 402 || env.Message != "license expired" {
		t.Fatalf("expired assign status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	if saved := loadRouterPeer(t, h, peer.RowId); saved.UserId != 0 || saved.GroupId != 0 ||
		saved.AssignmentState != model.PeerAssignmentStateNone {
		t.Fatalf("expired assign changed peer: %+v", saved)
	}
	if b3AuditCount(t, h, model.ServerAuditActionPeerAssign) != auditsBefore {
		t.Fatal("expired assign wrote audit rows")
	}
}

func TestOrgPortalPeerRoutesFlagOffAndLegacyUnchanged(t *testing.T) {
	h := newP4Harness(t, false)
	routes := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/admin/org/peer/list", ""},
		{http.MethodGet, fmt.Sprintf("/api/admin/org/peer/detail/%d", h.peerA.RowId), ""},
		{http.MethodPost, "/api/admin/org/peer/status", `{"row_id":1,"status":1}`},
		{http.MethodPost, "/api/admin/org/peer/assign", `{"row_id":1}`},
		{http.MethodPost, "/api/admin/org/peer/delete", `{"row_id":1}`},
	}
	for _, route := range routes {
		for _, actor := range []string{"global-admin", "org-admin-a"} {
			status, _, raw := h.adminCall(actor, route.method, route.path, route.body)
			if status != http.StatusNotFound {
				t.Fatalf("flag off %s %s as %s status=%d raw=%s, want 404", route.method, route.path, actor, status, raw)
			}
		}
	}
	legacy := b3DecodePeerList(t, b3MustOK(t, h, "global-admin", http.MethodGet, "/api/admin/peer/list?page=1&page_size=100", ""))
	ids := b3PeerIDPresence(legacy)
	if _, ok := ids["p4-peer-a"]; !ok {
		t.Fatalf("legacy flag-off peer list missing org A peer: %v", ids)
	}
	if _, ok := ids["p4-peer-b"]; !ok {
		t.Fatalf("legacy flag-off peer list missing org B peer: %v", ids)
	}
	b3MustOK(t, h, "global-admin", http.MethodGet, fmt.Sprintf("/api/admin/peer/detail/%d", h.peerB.RowId), "")
	status, env, raw := h.adminCall("org-admin-a", http.MethodGet, "/api/admin/peer/list", "")
	if status != http.StatusOK || env.Code != 403 {
		t.Fatalf("legacy flag-off org admin peer list status=%d code=%d raw=%s, want 403", status, env.Code, raw)
	}
}
