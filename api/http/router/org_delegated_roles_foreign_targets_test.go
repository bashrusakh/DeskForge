package router

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rustdesk-server/api/model"
	"rustdesk-server/api/service"
)

func s6NotFoundDetail(t *testing.T, h *p4Harness, token, path string, headers map[string]string) string {
	t.Helper()
	status, env, raw := h.request(token, http.MethodGet, path, "", headers)
	if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
		t.Fatalf("GET %s status=%d code=%d msg=%q raw=%s, want 101 Item not found",
			path, status, env.Code, env.Message, raw)
	}
	return raw
}

func s6AssertNotFoundDetails(t *testing.T, h *p4Harness, token, basePath string, ids []string, headers map[string]string) {
	t.Helper()
	reference := s6NotFoundDetail(t, h, token, basePath+"/999999", nil)
	for _, id := range ids {
		raw := s6NotFoundDetail(t, h, token, basePath+"/"+id, headers)
		if raw != reference {
			t.Fatalf("GET %s/%s response %s differs from missing-id response %s", basePath, id, raw, reference)
		}
	}
}

func TestOrgDelegatedRolesForeignDetailTargets(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	operator := h.createUser("s6-detail-operator", model.RoleSelfService, h.orgA.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	auditor := h.createUser("s6-detail-auditor", model.RoleSelfService, h.orgA.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)
	staffInOrg := h.createUser("s6-detail-staff-in-a", model.RoleAdmin, h.orgA.Id, model.OrgRoleAdmin, model.COMMON_STATUS_ENABLE)
	zeroUser := h.createUser("s6-detail-zero-user", model.RoleSelfService, 0, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	zeroGroup := h.addDeviceGroup(0, "S6 Detail Zero Group")
	zeroPeer := p6RouterPeer(t, h, "s6-detail-zero-peer", 0x91, 0, 0, 0)

	for _, actor := range []struct {
		name  string
		token string
	}{
		{"org_operator", h.newToken(operator)},
		{"org_auditor", h.newToken(auditor)},
	} {
		actor := actor
		t.Run(actor.name, func(t *testing.T) {
			// Own-organization detail reads are allowed for both roles.
			for _, path := range []string{
				fmt.Sprintf("/api/admin/org/users/detail/%d", h.memberA.Id),
				fmt.Sprintf("/api/admin/org/peer/detail/%d", h.peerA.RowId),
				fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id),
			} {
				status, env, raw := h.request(actor.token, http.MethodGet, path, "", nil)
				if status != http.StatusOK || env.Code != 0 {
					t.Fatalf("%s own GET %s status=%d code=%d msg=%q raw=%s",
						actor.name, path, status, env.Code, env.Message, raw)
				}
			}
			// Injected org selection cannot change the fixed own-organization scope.
			status, env, raw := h.request(actor.token, http.MethodGet,
				fmt.Sprintf("/api/admin/org/users/detail/%d?org_id=%d&organization_id=%d",
					h.memberA.Id, h.orgB.Id, h.orgB.Id), "",
				map[string]string{
					"org_id":            fmt.Sprint(h.orgB.Id),
					"X-Organization-Id": fmt.Sprint(h.orgB.Id),
					"X-Org-Id":          fmt.Sprint(h.orgB.Id),
				})
			if status != http.StatusOK || env.Code != 0 {
				t.Fatalf("%s injected own detail status=%d code=%d raw=%s", actor.name, status, env.Code, raw)
			}
			if own := orgUserJSONUser(t, env); own.Id != h.memberA.Id || own.OrganizationId != h.orgA.Id {
				t.Fatalf("%s injected own detail = %+v", actor.name, own)
			}

			// Foreign, organization-0 and global-staff targets are indistinguishable not-found.
			s6AssertNotFoundDetails(t, h, actor.token, "/api/admin/org/users/detail",
				[]string{
					fmt.Sprint(h.memberB.Id), fmt.Sprint(zeroUser.Id),
					fmt.Sprint(h.globalAdmin.Id), fmt.Sprint(staffInOrg.Id),
				}, nil)
			s6AssertNotFoundDetails(t, h, actor.token, "/api/admin/org/users/detail",
				[]string{fmt.Sprint(h.memberB.Id)},
				map[string]string{
					"org_id":            fmt.Sprint(h.orgB.Id),
					"X-Organization-Id": fmt.Sprint(h.orgB.Id),
				})
			s6AssertNotFoundDetails(t, h, actor.token, "/api/admin/org/peer/detail",
				[]string{fmt.Sprint(h.peerB.RowId), fmt.Sprint(zeroPeer.RowId)}, nil)
			s6AssertNotFoundDetails(t, h, actor.token, "/api/admin/org/device_group/detail",
				[]string{fmt.Sprint(h.deviceGroupB.Id), fmt.Sprint(zeroGroup.Id)}, nil)
		})
	}
}

func TestOrgOperatorForeignMutationsNoMutationOrAudit(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	operator := h.createUser("s6-mut-operator", model.RoleSelfService, h.orgA.Id, model.OrgRoleOperator, model.COMMON_STATUS_ENABLE)
	operatorToken := h.newToken(operator)
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake
	zeroUser := h.createUser("s6-mut-zero-user", model.RoleSelfService, 0, model.OrgRoleMember, model.COMMON_STATUS_ENABLE)
	zeroGroup := h.addDeviceGroup(0, "S6 Mut Zero Group")

	// Own-organization status is allowed and proves the actor is not blanket-denied.
	ownStatusPeer := p6RouterPeer(t, h, "s6-mut-own-status", 0x92, h.orgA.Id, 0, 0)
	foreignStatusPeer := p6RouterPeer(t, h, "s6-mut-foreign-status", 0x93, h.orgB.Id, 0, 0)
	zeroStatusPeer := p6RouterPeer(t, h, "s6-mut-zero-status", 0x94, 0, 0, 0)
	for _, peer := range []*model.Peer{ownStatusPeer, foreignStatusPeer, zeroStatusPeer} {
		fake.getResults[*peer.Guid] = &service.PeerRegistration{
			Guid: *peer.Guid, Id: peer.Id, Uuid: peer.Uuid, Status: 1,
		}
	}
	status, env, raw := h.request(operatorToken, http.MethodPost, "/api/admin/org/peer/status",
		fmt.Sprintf(`{"row_id":%d,"status":1}`, ownStatusPeer.RowId), nil)
	if status != http.StatusOK || env.Code != 0 {
		t.Fatalf("operator own status status=%d code=%d msg=%q raw=%s", status, env.Code, env.Message, raw)
	}
	if len(fake.statusCalls) != 1 || fake.statusCalls[0] != *ownStatusPeer.Guid {
		t.Fatalf("operator own status HBBS calls = %v, want own peer only", fake.statusCalls)
	}
	ownStatusAudits := b3AuditRows(t, h, h.orgA.Id, model.ServerAuditActionPeerStatus)
	if len(ownStatusAudits) != 1 || ownStatusAudits[0].OperatorUserId != operator.Id ||
		ownStatusAudits[0].Result != model.ServerAuditResultSuccess {
		t.Fatalf("operator own status audit = %+v", ownStatusAudits)
	}

	// Foreign and org-0 status rows are rejected before HBBS and stay unchanged.
	for _, peer := range []*model.Peer{foreignStatusPeer, zeroStatusPeer} {
		status, env, raw := h.request(operatorToken, http.MethodPost, "/api/admin/org/peer/status",
			fmt.Sprintf(`{"row_id":%d,"status":1}`, peer.RowId), nil)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign/org-0 status row=%d status=%d code=%d msg=%q raw=%s",
				peer.RowId, status, env.Code, env.Message, raw)
		}
		saved := loadRouterPeer(t, h, peer.RowId)
		if saved.HbbsStatus != nil || saved.OrganizationId != peer.OrganizationId ||
			saved.AssignmentState != peer.AssignmentState {
			t.Fatalf("rejected status changed row %d: %+v", peer.RowId, saved)
		}
	}
	if len(fake.statusCalls) != 1 {
		t.Fatalf("foreign/org-0 status reached HBBS: %v", fake.statusCalls)
	}
	if got := b3AuditCount(t, h, model.ServerAuditActionPeerStatus); got != 1 {
		t.Fatalf("rejected status wrote audit: count=%d, want 1", got)
	}

	// Assign rejects foreign/org-0 peers and foreign/org-0/global-staff targets without change.
	ownAssignPeer := p6RouterPeer(t, h, "s6-mut-own-assign", 0x95, h.orgA.Id, 0, 0)
	foreignAssignPeer := p6RouterPeer(t, h, "s6-mut-foreign-assign", 0x96, h.orgB.Id, 0, 0)
	zeroAssignPeer := p6RouterPeer(t, h, "s6-mut-zero-assign", 0x97, 0, 0, 0)
	assignCases := []struct {
		name string
		body string
	}{
		{"foreign peer", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, foreignAssignPeer.RowId, h.memberA.Id)},
		{"org-0 peer", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, zeroAssignPeer.RowId, h.memberA.Id)},
		{"own peer foreign user", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, ownAssignPeer.RowId, h.memberB.Id)},
		{"own peer org-0 user", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, ownAssignPeer.RowId, zeroUser.Id)},
		{"own peer global staff", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, ownAssignPeer.RowId, h.globalAdmin.Id)},
		{"own peer foreign group", fmt.Sprintf(`{"row_id":%d,"group_id":%d}`, ownAssignPeer.RowId, h.deviceGroupB.Id)},
		{"own peer org-0 group", fmt.Sprintf(`{"row_id":%d,"group_id":%d}`, ownAssignPeer.RowId, zeroGroup.Id)},
	}
	for _, tc := range assignCases {
		status, env, raw := h.request(operatorToken, http.MethodPost, "/api/admin/org/peer/assign", tc.body, nil)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("assign %s status=%d code=%d msg=%q raw=%s", tc.name, status, env.Code, env.Message, raw)
		}
	}
	for _, peer := range []*model.Peer{ownAssignPeer, foreignAssignPeer, zeroAssignPeer} {
		saved := loadRouterPeer(t, h, peer.RowId)
		if saved.UserId != 0 || saved.GroupId != 0 || saved.AssignmentState != model.PeerAssignmentStateNone ||
			saved.OrganizationId != peer.OrganizationId || saved.MatchState != model.PeerMatchStateMatched {
			t.Fatalf("rejected assign changed row %d: %+v", peer.RowId, saved)
		}
	}
	if got := b3AuditCount(t, h, model.ServerAuditActionPeerAssign); got != 0 {
		t.Fatalf("rejected assign wrote audit: count=%d", got)
	}

	// Delete rejects foreign/org-0 rows without HBBS calls or row changes; the
	// existing bounded org-0 failure audit is still recorded.
	foreignDeletePeer := p6RouterPeer(t, h, "s6-mut-foreign-delete", 0x98, h.orgB.Id, h.memberB.Id, 0)
	zeroDeletePeer := p6RouterPeer(t, h, "s6-mut-zero-delete", 0x99, 0, 0, 0)
	for _, peer := range []*model.Peer{foreignDeletePeer, zeroDeletePeer} {
		status, env, raw := h.request(operatorToken, http.MethodPost, "/api/admin/org/peer/delete",
			fmt.Sprintf(`{"row_id":%d}`, peer.RowId), nil)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign/org-0 delete row=%d status=%d code=%d msg=%q raw=%s",
				peer.RowId, status, env.Code, env.Message, raw)
		}
		saved := loadRouterPeer(t, h, peer.RowId)
		if saved.MatchState != model.PeerMatchStateMatched || saved.UserId != peer.UserId ||
			saved.GroupId != peer.GroupId || saved.OrganizationId != peer.OrganizationId ||
			saved.AssignmentState != peer.AssignmentState {
			t.Fatalf("rejected delete changed row %d: %+v", peer.RowId, saved)
		}
	}
	if len(fake.deleteCalls) != 0 {
		t.Fatalf("foreign/org-0 delete reached HBBS: %v", fake.deleteCalls)
	}
	if len(b3AuditRows(t, h, h.orgA.Id, model.ServerAuditActionPeerDelete)) != 0 ||
		len(b3AuditRows(t, h, h.orgB.Id, model.ServerAuditActionPeerDelete)) != 0 {
		t.Fatal("rejected delete wrote an organization success audit")
	}
	failureRows := b3AuditRows(t, h, 0, model.ServerAuditActionPeerDelete)
	if len(failureRows) != 2 {
		t.Fatalf("rejected delete org-0 failure audits = %+v, want 2", failureRows)
	}
	for _, row := range failureRows {
		if row.OrganizationId != 0 || row.OperatorUserId != operator.Id ||
			row.Result != model.ServerAuditResultFailure || !strings.Contains(row.Context, "reason=not_found") {
			t.Fatalf("rejected delete failure audit = %+v", row)
		}
	}

	// Device-group update/delete reject foreign/org-0 groups with no change or audit.
	auditsBefore := b3CountRows(t, h, &model.ServerAudit{})
	for _, tc := range []struct {
		name string
		body string
	}{
		{"foreign", fmt.Sprintf(`{"id":%d,"name":"s6-hacked-foreign"}`, h.deviceGroupB.Id)},
		{"org-0", fmt.Sprintf(`{"id":%d,"name":"s6-hacked-zero"}`, zeroGroup.Id)},
	} {
		status, env, raw := h.request(operatorToken, http.MethodPost,
			"/api/admin/org/device_group/update?org_id="+fmt.Sprint(h.orgB.Id), tc.body,
			map[string]string{"org_id": fmt.Sprint(h.orgB.Id), "X-Organization-Id": fmt.Sprint(h.orgB.Id)})
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("update %s device group status=%d code=%d msg=%q raw=%s",
				tc.name, status, env.Code, env.Message, raw)
		}
	}
	var savedForeignGroup model.DeviceGroup
	if err := h.db.First(&savedForeignGroup, h.deviceGroupB.Id).Error; err != nil ||
		savedForeignGroup.Name != h.deviceGroupB.Name || savedForeignGroup.OrganizationId != h.orgB.Id {
		t.Fatalf("foreign device group after rejected update = %+v err=%v", savedForeignGroup, err)
	}
	var savedZeroGroup model.DeviceGroup
	if err := h.db.First(&savedZeroGroup, zeroGroup.Id).Error; err != nil ||
		savedZeroGroup.Name != zeroGroup.Name || savedZeroGroup.OrganizationId != 0 {
		t.Fatalf("org-0 device group after rejected update = %+v err=%v", savedZeroGroup, err)
	}
	foreignGrant := &model.DeviceGroupGrant{
		DeviceGroupId: h.deviceGroupB.Id, GranteeType: model.GranteeTypeUser, GranteeId: h.memberB.Id,
	}
	if err := h.db.Create(foreignGrant).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{h.deviceGroupB.Id, zeroGroup.Id} {
		status, env, raw := h.request(operatorToken, http.MethodPost, "/api/admin/org/device_group/delete",
			fmt.Sprintf(`{"id":%d}`, id), nil)
		if status != http.StatusOK || env.Code != 101 || env.Message != "Item not found" {
			t.Fatalf("foreign/org-0 device group delete id=%d status=%d code=%d msg=%q raw=%s",
				id, status, env.Code, env.Message, raw)
		}
	}
	if err := h.db.First(&savedForeignGroup, h.deviceGroupB.Id).Error; err != nil ||
		savedForeignGroup.Name != h.deviceGroupB.Name {
		t.Fatalf("foreign device group after rejected delete = %+v err=%v", savedForeignGroup, err)
	}
	if err := h.db.First(&savedZeroGroup, zeroGroup.Id).Error; err != nil {
		t.Fatalf("org-0 device group after rejected delete = %+v err=%v", savedZeroGroup, err)
	}
	savedPeerB := loadRouterPeer(t, h, h.peerB.RowId)
	if savedPeerB.GroupId != h.deviceGroupB.Id || savedPeerB.OrganizationId != h.orgB.Id {
		t.Fatalf("foreign peer after rejected device group delete = %+v", savedPeerB)
	}
	var grantCount int64
	if err := h.db.Model(&model.DeviceGroupGrant{}).Where("id = ?", foreignGrant.Id).Count(&grantCount).Error; err != nil || grantCount != 1 {
		t.Fatalf("foreign grant after rejected device group delete = %d err=%v", grantCount, err)
	}
	if got := b3CountRows(t, h, &model.ServerAudit{}); got != auditsBefore {
		t.Fatalf("rejected device group mutations wrote audit rows: %d -> %d", auditsBefore, got)
	}
}

func TestOrgAuditorReadOnlyAndMutationsDenied(t *testing.T) {
	h := newP4Harness(t, true)
	s5EnsureAuditTables(t, h)
	auditor := h.createUser("s6-ro-auditor", model.RoleSelfService, h.orgA.Id, model.OrgRoleAuditor, model.COMMON_STATUS_ENABLE)
	auditorToken := h.newToken(auditor)
	fake := &p6RouterLifecycle{
		statusResult: service.PeerMutationApplied,
		getResults:   map[string]*service.PeerRegistration{},
	}
	service.AllService.PeerService.Lifecycle = fake

	// Allowed reads on own organization succeed for the read-only role.
	for _, path := range []string{
		"/api/admin/org/current",
		"/api/admin/org/license",
		"/api/admin/org/users?page=1&page_size=100",
		fmt.Sprintf("/api/admin/org/users/detail/%d", h.memberA.Id),
		"/api/admin/org/dashboard",
		"/api/admin/org/peer/list?page=1&page_size=100",
		fmt.Sprintf("/api/admin/org/peer/detail/%d", h.peerA.RowId),
		"/api/admin/org/device_group/list?page=1&page_size=100",
		fmt.Sprintf("/api/admin/org/device_group/detail/%d", h.deviceGroupA.Id),
		"/api/admin/org/group/list?page=1&page_size=100",
		"/api/admin/org/login_log/list?page=1&page_size=100",
		"/api/admin/org/server_audit/list?page=1&page_size=100",
		"/api/admin/org/audit_conn/list?page=1&page_size=100",
		"/api/admin/org/audit_file/list?page=1&page_size=100",
	} {
		status, env, raw := h.request(auditorToken, http.MethodGet, path, "", nil)
		if status != http.StatusOK || env.Code != 0 {
			t.Fatalf("auditor own GET %s status=%d code=%d msg=%q raw=%s", path, status, env.Code, env.Message, raw)
		}
	}

	// Mutations are denied with 403 and no side effects, including with injected org selection.
	var memberBefore model.User
	if err := h.db.First(&memberBefore, h.memberA.Id).Error; err != nil {
		t.Fatal(err)
	}
	peerBefore := loadRouterPeer(t, h, h.peerA.RowId)
	var groupBefore model.DeviceGroup
	if err := h.db.First(&groupBefore, h.deviceGroupA.Id).Error; err != nil {
		t.Fatal(err)
	}
	usersBefore := b3CountRows(t, h, &model.User{})
	peersBefore := b3CountRows(t, h, &model.Peer{})
	groupsBefore := b3CountRows(t, h, &model.DeviceGroup{})
	auditsBefore := b3CountRows(t, h, &model.ServerAudit{})
	mutations := []struct {
		name string
		path string
		body string
	}{
		{"users/create", "/api/admin/org/users/create", `{"username":"s6-auditor-created"}`},
		{"users/update", "/api/admin/org/users/update", fmt.Sprintf(`{"id":%d,"nickname":"s6-hacked"}`, h.memberA.Id)},
		{"users/status", "/api/admin/org/users/status", fmt.Sprintf(`{"id":%d,"status":2}`, h.memberA.Id)},
		{"users/delete", "/api/admin/org/users/delete", fmt.Sprintf(`{"id":%d,"permanent":true}`, h.memberA.Id)},
		{"users/changePwd", "/api/admin/org/users/changePwd", fmt.Sprintf(`{"id":%d,"password":"s6-hacked-pass"}`, h.memberA.Id)},
		{"peer/status", "/api/admin/org/peer/status", fmt.Sprintf(`{"row_id":%d,"status":1}`, h.peerA.RowId)},
		{"peer/assign", "/api/admin/org/peer/assign", fmt.Sprintf(`{"row_id":%d,"user_id":%d}`, h.peerA.RowId, h.memberA.Id)},
		{"peer/delete", "/api/admin/org/peer/delete", fmt.Sprintf(`{"row_id":%d}`, h.peerA.RowId)},
		{"device_group/create", "/api/admin/org/device_group/create", `{"name":"s6-auditor-created-group"}`},
		{"device_group/update", "/api/admin/org/device_group/update", fmt.Sprintf(`{"id":%d,"name":"s6-hacked-group"}`, h.deviceGroupA.Id)},
		{"device_group/delete", "/api/admin/org/device_group/delete", fmt.Sprintf(`{"id":%d}`, h.deviceGroupA.Id)},
	}
	for i, tc := range mutations {
		path := tc.path
		var headers map[string]string
		if i%2 == 1 {
			path += "?org_id=" + fmt.Sprint(h.orgB.Id)
			headers = map[string]string{
				"org_id":            fmt.Sprint(h.orgB.Id),
				"X-Organization-Id": fmt.Sprint(h.orgB.Id),
			}
		}
		status, env, raw := h.request(auditorToken, http.MethodPost, path, tc.body, headers)
		if status != http.StatusOK || env.Code != 403 || env.Message != "No access" {
			t.Fatalf("auditor mutation %s status=%d code=%d msg=%q raw=%s, want 403 No access",
				tc.name, status, env.Code, env.Message, raw)
		}
	}
	var memberAfter model.User
	if err := h.db.First(&memberAfter, h.memberA.Id).Error; err != nil {
		t.Fatal(err)
	}
	if memberBefore.Username != memberAfter.Username || memberBefore.Email != memberAfter.Email ||
		memberBefore.Nickname != memberAfter.Nickname || memberBefore.GroupId != memberAfter.GroupId ||
		memberBefore.Role != memberAfter.Role || memberBefore.OrgRole != memberAfter.OrgRole ||
		memberBefore.Status != memberAfter.Status || memberBefore.Password != memberAfter.Password {
		t.Fatalf("denied auditor mutations changed member: before=%+v after=%+v", memberBefore, memberAfter)
	}
	peerAfter := loadRouterPeer(t, h, h.peerA.RowId)
	if peerAfter.UserId != peerBefore.UserId || peerAfter.GroupId != peerBefore.GroupId ||
		peerAfter.OrganizationId != peerBefore.OrganizationId || peerAfter.MatchState != peerBefore.MatchState ||
		peerAfter.AssignmentState != peerBefore.AssignmentState || peerAfter.HbbsStatus != nil {
		t.Fatalf("denied auditor mutations changed peer: before=%+v after=%+v", peerBefore, peerAfter)
	}
	var groupAfter model.DeviceGroup
	if err := h.db.First(&groupAfter, h.deviceGroupA.Id).Error; err != nil || groupAfter.Name != groupBefore.Name {
		t.Fatalf("denied auditor mutations changed device group: before=%+v after=%+v err=%v", groupBefore, groupAfter, err)
	}
	if b3CountRows(t, h, &model.User{}) != usersBefore ||
		b3CountRows(t, h, &model.Peer{}) != peersBefore ||
		b3CountRows(t, h, &model.DeviceGroup{}) != groupsBefore ||
		b3CountRows(t, h, &model.ServerAudit{}) != auditsBefore {
		t.Fatal("denied auditor mutations changed row counts or audits")
	}
	var createdUsers, createdGroups int64
	if err := h.db.Model(&model.User{}).Where("username = ?", "s6-auditor-created").Count(&createdUsers).Error; err != nil || createdUsers != 0 {
		t.Fatalf("denied auditor user create rows = %d err=%v", createdUsers, err)
	}
	if err := h.db.Model(&model.DeviceGroup{}).Where("name = ?", "s6-auditor-created-group").Count(&createdGroups).Error; err != nil || createdGroups != 0 {
		t.Fatalf("denied auditor device group create rows = %d err=%v", createdGroups, err)
	}
	if len(fake.statusCalls) != 0 || len(fake.deleteCalls) != 0 {
		t.Fatalf("denied auditor mutations reached HBBS: status=%v delete=%v", fake.statusCalls, fake.deleteCalls)
	}
}
